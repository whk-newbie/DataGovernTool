// Command server 启动 RPA 数据治理平台后端 HTTP 服务。
//
// 启动流程：加载配置 → 初始化日志 → 连接依赖 → 装配路由 → 启动服务 → 优雅退出。
// 依赖不可用时记录告警但继续启动，就绪状态由 /readyz 反映（24 §七 降级矩阵）。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/handler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/router"
	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/secret"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// version 由构建时注入：-ldflags "-X main.version=v0.1.0"（见 Dockerfile）。
var version = "dev"

func main() {
	configPath := flag.String("config", "configs/config.yaml", "配置文件路径")
	healthCheckURL := flag.String("health-check", "", "仅做存活探测：请求该 URL 后退出，供容器 HEALTHCHECK 使用")
	flag.Parse()

	// scratch 运行镜像内没有 shell 与 curl，容器健康检查复用本二进制。
	if *healthCheckURL != "" {
		if err := probe(*healthCheckURL); err != nil {
			slog.Error("健康探测失败", slog.String("url", *healthCheckURL), slog.Any("error", err))
			os.Exit(1)
		}
		return
	}

	if err := run(*configPath); err != nil {
		slog.Error("服务启动失败", slog.Any("error", err))
		os.Exit(1)
	}
}

// probe 请求指定 URL，2xx 视为健康。
func probe(url string) error {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("健康探测返回状态码 %d", resp.StatusCode)
	}
	return nil
}

// run 执行完整启动流程，便于测试与复用。
func run(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}

	log, err := logger.New(cfg.Logger)
	if err != nil {
		return err
	}
	slog.SetDefault(log)

	ctx := context.Background()

	// 依赖连接：失败不阻塞启动，交由 /readyz 暴露（M0 便于无依赖环境自检）。
	postgres, pgErr := database.NewPostgres(ctx, cfg.Database)
	if pgErr != nil {
		log.Warn("PostgreSQL 连接失败，服务以降级模式启动", slog.Any("error", pgErr))
	}
	redisClient, redisErr := database.NewRedis(ctx, cfg.Redis)
	if redisErr != nil {
		log.Warn("Redis 连接失败，服务以降级模式启动", slog.Any("error", redisErr))
	}
	mongoClient, mongoErr := database.NewMongo(ctx, cfg.Mongo)
	if mongoErr != nil {
		log.Warn("MongoDB 连接失败，服务以降级模式启动", slog.Any("error", mongoErr))
	}

	// M1：认证与审计装配。依赖不可用时对应路由不注册（fail-closed，不降级为无鉴权）。
	authHandler, auditHandler, assetHandler, tokenManager, auditService := buildAuthStack(cfg, log, postgres, pgErr, redisClient, redisErr)

	var auditRecorder middleware.AuditRecorder
	if auditService != nil {
		auditRecorder = auditService
	}

	engine := router.New(router.Options{
		Config:       cfg,
		Logger:       log,
		Health:       handler.NewHealth(pingerOrNil(postgres, pgErr), pingerOrNil(redisClient, redisErr), pingerOrNil(mongoClient, mongoErr)),
		Metrics:      metrics.New(),
		Auth:         tokenManager,
		AuthHandler:  authHandler,
		AuditHandler: auditHandler,
		AssetHandler: assetHandler,
		Audit:        auditRecorder,
	})

	server := &http.Server{
		Addr:         cfg.Server.Addr(),
		Handler:      engine,
		ReadTimeout:  cfg.Server.ReadTimeout,
		WriteTimeout: cfg.Server.WriteTimeout,
	}

	// 优雅退出：收到 SIGINT/SIGTERM 后停止接收新请求并释放依赖。
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		quit := make(chan os.Signal, 1)
		signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
		sig := <-quit
		log.Info("收到退出信号，开始优雅关闭", slog.String("signal", sig.String()))

		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Error("HTTP 服务关闭异常", slog.Any("error", err))
		}
	}()

	log.Info("HTTP 服务启动",
		slog.String("addr", cfg.Server.Addr()),
		slog.String("mode", cfg.Server.Mode),
		slog.String("version", version),
	)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	<-shutdownDone
	// 审计队列排空：确保退出前的审计不丢失（11 §4.6 追加写语义）。
	if auditService != nil {
		auditService.Close()
	}
	closeDependencies(context.Background(), log, postgres, redisClient, mongoClient)
	log.Info("服务已退出")
	return nil
}

// pingerOrNil 仅在组件可用时返回探测接口，避免降级态误报。
func pingerOrNil[T any](value *T, err error) handler.Pinger {
	if err != nil || value == nil {
		return nil
	}
	if p, ok := any(value).(handler.Pinger); ok {
		return p
	}
	return nil
}

// closeDependencies 释放依赖连接。
func closeDependencies(ctx context.Context, log *slog.Logger, deps ...any) {
	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, dep := range deps {
		switch v := dep.(type) {
		case *database.Postgres:
			v.Close()
		case *database.Redis:
			if err := v.Close(); err != nil {
				log.Warn("Redis 关闭异常", slog.Any("error", err))
			}
		case *database.Mongo:
			if err := v.Close(shutdownCtx); err != nil {
				log.Warn("MongoDB 关闭异常", slog.Any("error", err))
			}
		}
	}
}

// buildAuthStack 装配认证与审计依赖（M1）。
//
// 装配原则：任一必需依赖缺失时返回 nil，路由不注册 → 接口返回 404 而非“无鉴权放行”，
// 避免降级期出现越权（24 §七 降级矩阵中安全相关项不降级）。
func buildAuthStack(
	cfg *config.Config,
	log *slog.Logger,
	postgres *database.Postgres,
	pgErr error,
	redisClient *database.Redis,
	redisErr error,
) (*handler.AuthHandler, *handler.AuditHandler, *handler.AssetHandler, *token.Manager, *service.AuditService) {
	if pgErr != nil || postgres == nil || postgres.Pool == nil {
		log.Warn("PostgreSQL 不可用，M1 认证与审计路由未启用")
		return nil, nil, nil, nil, nil
	}

	resolver := secret.Resolver{AllowLiteral: cfg.Server.Mode == "debug"}
	rawSecret, err := resolver.Resolve(cfg.Auth.JWT.SecretRef)
	if err != nil {
		log.Error("JWT 密钥不可用，M1 认证路由未启用", slog.String("secret_ref", cfg.Auth.JWT.SecretRef), slog.Any("error", err))
		return nil, nil, nil, nil, nil
	}
	tokenManager, err := token.NewManager(token.Config{
		Issuer:     cfg.Auth.JWT.Issuer,
		Secret:     []byte(rawSecret),
		AccessTTL:  cfg.Auth.JWT.AccessTTL,
		RefreshTTL: cfg.Auth.JWT.RefreshTTL,
	})
	if err != nil {
		log.Error("JWT 配置非法，M1 认证路由未启用", slog.Any("error", err))
		return nil, nil, nil, nil, nil
	}

	identityRepo := repository.NewIdentityRepository()
	auditRepo := repository.NewAuditRepository()
	auditService := service.NewAuditService(postgres.Pool, auditRepo, log)

	var redisConn *redis.Client
	if redisErr == nil && redisClient != nil {
		redisConn = redisClient.Client
	} else {
		log.Warn("Redis 不可用，登录可用但刷新令牌无法吊销（会话存储缺失）")
	}

	authService := service.NewAuthService(postgres.Pool, tokenManager, redisConn, identityRepo, auditService, log)

	// M2：资产与契约（DDL 仅在 publish 触发，服务内部保证，见 06 §十五 C-2）。
	assetRepo := repository.NewAssetRepository()
	assetService := service.NewAssetService(postgres.Pool, assetRepo, cfg.Contract, log)

	return handler.NewAuthHandler(authService, identityRepo, postgres),
		handler.NewAuditHandler(auditService),
		handler.NewAssetHandler(assetService),
		tokenManager,
		auditService
}
