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

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/handler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/router"
	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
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

	engine := router.New(router.Options{
		Config:  cfg,
		Logger:  log,
		Health:  handler.NewHealth(pingerOrNil(postgres, pgErr), pingerOrNil(redisClient, redisErr), pingerOrNil(mongoClient, mongoErr)),
		Metrics: metrics.New(),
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
