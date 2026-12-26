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
	"github.com/gin-gonic/gin"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/mongo"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/handler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/router"
	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/executor"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/agenttls"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/mq"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/secret"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
	"strings"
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

	// 密钥解析器（env:/file:///vault://）只构造一次，JWT 与凭证服务共享同一配置，
	// 避免凭证服务自建一个没有 Vault 的解析器（20 §七）。
	resolver := buildSecretResolver(cfg, log)

	// M1：认证与审计装配。依赖不可用时对应路由不注册（fail-closed，不降级为无鉴权）。
	metricsInstance := metrics.New()
	authHandler, auditHandler, assetHandler, taskHandler, agentHandler, qcHandler, taskLogHandler, packageHandler, streamHandler, jobHandler, batchHandler, systemHandler, monitorService, taskLogService, tokenManager, auditService, agentAuth, jobExecutor := buildAuthStack(cfg, log, resolver, postgres, pgErr, redisClient, mongoClient, metricsInstance, redisErr)

	var auditRecorder middleware.AuditRecorder
	if auditService != nil {
		auditRecorder = auditService
	}

	// 下发模板 CRUD（08 §六）：依赖 Postgres；不可用时 handler 保持 nil，对应路由不注册（fail-closed）。
	var dispatchTemplateHandler *handler.DispatchTemplateHandler
	if postgres != nil && postgres.Pool != nil {
		dispatchTemplateHandler = handler.NewDispatchTemplateHandler(service.NewDispatchTemplateService(
			postgres.Pool, repository.NewDispatchTemplateRepository(), auditService, log))
	}

	// 平台配置（19 §二）：审批/脱敏策略的唯一读取入口，供导出审批与契约变更共用。
	var settingHandler *handler.SettingHandler
	var settingService *service.SettingService
	if postgres != nil && postgres.Pool != nil {
		settingService = service.NewSettingService(postgres.Pool, repository.NewSettingRepository(), auditService, log)
		settingHandler = handler.NewSettingHandler(settingService)
		// 规则变更审批策略（approval.qc_rule_change.required）注入 QcHandler：
		// 开启后直接发布被拒绝（QC_RULE_APPROVAL_REQUIRED），必须走"提交申请 → 审批通过 → 自动发布"。
		if qcHandler != nil {
			qcHandler.SetSettings(settingService)
		}
	}

	// 目标系统凭证（20 §七、25 §3.6；迁移 000027）：只登记 secret 引用，不存明文。
	// 依赖 Postgres；不可用时 handler 保持 nil，对应路由不注册（fail-closed）。
	var credentialHandler *handler.CredentialHandler
	if postgres != nil && postgres.Pool != nil {
		credentialRepo := repository.NewCredentialRepository()
		credentialHandler = handler.NewCredentialHandler(service.NewCredentialService(
			postgres.Pool, credentialRepo, auditService, log, resolver))
		// Agent 运行时目标凭证取用（20 §七、task-12）：即使开关关闭也装配服务，
		// 让端点明确返回 503（而不是因 handler 缺失变成 404）；开关默认 false。
		// 与凭证管理共享同一个 Resolver（env:/file:///vault://）与同步审计服务。
		if agentHandler != nil {
			agentHandler.SetCredentialService(service.NewAgentCredentialService(
				postgres.Pool, credentialRepo, repository.NewTaskRepository(), auditService, log,
				resolver, cfg.Auth.Agent.AllowCredentialAcquisition))
		}
	}

	// 导出审批（20 §4.2）：同上，依赖 Postgres。
	var exportApprovalHandler *handler.ExportApprovalHandler
	if postgres != nil && postgres.Pool != nil {
		exportApprovalService := service.NewExportApprovalService(
			postgres.Pool, repository.NewExportApprovalRepository(), auditService, log)
		exportApprovalService.SetSettings(settingService)
		exportApprovalHandler = handler.NewExportApprovalHandler(exportApprovalService)
	}
	// 契约变更豁免审批（19 §二）：经 AssetHandler 透传注入（资产服务构造于 buildAuthStack 内）。
	if assetHandler != nil {
		assetHandler.SetSettings(settingService)
	}

	engine := router.New(router.Options{
		Config:                  cfg,
		Logger:                  log,
		Health:                  handler.NewHealth(pingerOrNil(postgres, pgErr), pingerOrNil(redisClient, redisErr), pingerOrNil(mongoClient, mongoErr)),
		Metrics:                 metricsInstance,
		Auth:                    tokenManager,
		AuthHandler:             authHandler,
		AuditHandler:            auditHandler,
		AssetHandler:            assetHandler,
		TaskHandler:             taskHandler,
		DispatchTemplateHandler: dispatchTemplateHandler,
		ExportApprovalHandler:   exportApprovalHandler,
		SettingHandler:          settingHandler,
		CredentialHandler:       credentialHandler,
		AgentHandler:            agentHandler,
		AgentAuth:               agentAuth,
		QcHandler:               qcHandler,
		TaskLogHandler:          taskLogHandler,
		QcPackageHandler:        packageHandler,
		StreamHandler:           streamHandler,
		JobHandler:              jobHandler,
		BatchHandler:            batchHandler,
		SystemHandler:           systemHandler,
		Audit:                   auditRecorder,
	})

	// M3：收敛执行器与周期调度（18 §三；多实例以 advisory lock 保证互斥）。
	convergence := buildConvergenceExecutor(cfg, log, postgres, pgErr, metricsInstance)
	var stopScheduler func()
	if convergence != nil {
		// 告警巡检复用监控服务（09 §6.1）。
		if monitorService != nil {
			convergence.SetAlertSweeper(alertSweeperAdapter{monitor: monitorService})
		}
		stopScheduler = convergence.StartScheduler(ctx)
	}
	// M6：后台作业调度（03 §7.1；导入执行等异步作业）。
	var stopJobs func()
	if jobExecutor != nil {
		stopJobs = jobExecutor.StartScheduler(ctx)
	}
	// M5：日志归档调度（热层 → 冷层）。
	var stopLogArchive func()
	if postgres != nil && postgres.Pool != nil && taskLogService != nil {
		archiveExecutor := executor.NewLogArchiveExecutor(postgres.Pool, taskLogService, cfg.Log, log)
		stopLogArchive = archiveExecutor.StartScheduler(ctx)
	}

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

	// ---- 机器面 mTLS 监听（16 §4.1）：独立端口，避免浏览器被迫出示客户端证书 ----
	if agentTLS := startAgentTLSServer(*cfg, engine, log); agentTLS != nil {
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
			defer cancel()
			if err := agentTLS.Shutdown(shutdownCtx); err != nil {
				log.Error("机器面 TLS 服务关闭异常", slog.Any("error", err))
			}
		}()
	}

	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	<-shutdownDone
	if stopScheduler != nil {
		stopScheduler()
	}
	if stopLogArchive != nil {
		stopLogArchive()
	}
	if stopJobs != nil {
		stopJobs()
	}
	// 审计队列排空：确保退出前的审计不丢失（11 §4.6 追加写语义）。
	if auditService != nil {
		auditService.Close()
	}
	closeDependencies(context.Background(), log, postgres, redisClient, mongoClient)
	log.Info("服务已退出")
	return nil
}

// buildQcHandler 构造质控处理器并注入"可新增"写路径服务（21 §二）与规则变更审批（000026）。
//
// 说明：写路径服务依赖 qcConfigService（写对象变更日志），两者都在 buildAuthStack 内构造，
// 故在这里就地注入，而不是让 buildAuthStack 再多返回一个值（返回值元组已经很长）。
func buildQcHandler(qcService *service.QcRunService, configService *service.QcConfigService,
	editService *service.QcConfigEditService, audit *service.AuditService,
	postgres *database.Postgres, log *slog.Logger) *handler.QcHandler {
	versionService := service.NewQcVersionService(postgres.Pool, repository.NewQcVersionRepository(),
		repository.NewQcConfigRepository(), configService, log)
	qcHandler := handler.NewQcHandler(qcService, configService, versionService)
	qcHandler.SetSceneMenuService(service.NewSceneMenuService(postgres.Pool, repository.NewQcConfigRepository()))
	qcHandler.SetQcEdit(editService)
	// 规则变更审批（000026；approval.qc_rule_change.required）：审批通过时复用同一个
	// QcVersionService 的发布闸口与对象变更日志，保证"闸口失败申请保持待审"的原子语义。
	// 平台配置服务在 main 中构造后经 qcHandler.SetSettings 注入（装配顺序解耦）。
	qcHandler.SetRuleApprovals(service.NewQcRuleApprovalService(postgres.Pool,
		repository.NewQcRuleChangeRequestRepository(), versionService,
		repository.NewQcConfigRepository(), audit, log))
	return qcHandler
}

// startAgentTLSServer 启动机器面 mTLS 监听（16 §4.1）。
//
// 行为：
//   - 未配置 `server.agent_tls_addr` 或 mTLS 材料不齐 → 返回 nil（不阻塞启动，仅告警）；
//   - 监听地址上的请求**只允许 `/agent/v1/*` 与 `/healthz`**：同一个 gin 引擎同时承载用户面，
//     若不做路径限制，Agent 端口会顺带暴露用户面接口（权限模型不同，必须隔离，16 §4.3）；
//   - TLS 层要求客户端证书并校验到配置的 CA（RequireAndVerifyClientCert），
//     应用层再按证书指纹解析 Agent 身份（middleware.AgentAuthMiddleware）。
func startAgentTLSServer(cfg config.Config, engine *gin.Engine, log *slog.Logger) *http.Server {
	addr := cfg.Server.AgentTLSListenAddr()
	if addr == "" {
		return nil
	}
	tlsConfig, err := agenttls.ServerTLSConfig(cfg.Auth.Agent.MTLSConfig())
	if err != nil {
		log.Error("机器面 mTLS 未启用（配置不完整）：Agent 端口仅接受 token 认证",
			slog.Any("error", err))
		return nil
	}
	guard := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || strings.HasPrefix(r.URL.Path, "/agent/v1/") {
			engine.ServeHTTP(w, r)
			return
		}
		// 用户面路径不在 Agent 端口暴露（16 §4.3 平面隔离）。
		w.WriteHeader(http.StatusNotFound)
	}
	server := &http.Server{
		Addr:              addr,
		Handler:           http.HandlerFunc(guard),
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: cfg.Server.ReadTimeout,
		WriteTimeout:      cfg.Server.WriteTimeout,
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Error("机器面 mTLS 监听失败", slog.String("addr", addr), slog.Any("error", err))
		return nil
	}
	go func() {
		log.Info("机器面 mTLS 服务启动",
			slog.String("addr", addr), slog.String("client_auth", "RequireAndVerifyClientCert"),
			slog.Bool("token_fallback", cfg.Auth.Agent.AllowTokenFallback))
		if err := server.ServeTLS(listener, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("机器面 mTLS 服务异常退出", slog.Any("error", err))
		}
	}()
	return server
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

// buildSecretResolver 构造统一的 secret 解析器（env:/file:///vault://）。
//
// 约定：
//   - AllowLiteral 仅在 debug 模式开启（JWT 可用字面量调试）；凭证服务在构造时会强制关闭它，
//     凭证引用永远不允许明文；
//   - Vault 未配置（vault.address 为空）时 Vault 客户端为 nil，vault:// 引用返回可操作错误，
//     env:/file:// 行为不变；
//   - Vault 客户端初始化失败（如 CA 证书不可读）时只记录错误（不含 token/密钥值）并继续启动，
//     env:/file:// 仍可用，vault:// 会被解析器按"未配置或客户端不可用"拒绝。
func buildSecretResolver(cfg *config.Config, log *slog.Logger) secret.Resolver {
	resolved := secret.Resolver{AllowLiteral: cfg.Server.Mode == "debug"}
	if !cfg.Vault.Configured() {
		return resolved
	}
	client, err := secret.NewVaultClient(secret.VaultConfig{
		Address:            cfg.Vault.Address,
		TokenRef:           cfg.Vault.TokenRef,
		Namespace:          cfg.Vault.Namespace,
		Timeout:            cfg.Vault.Timeout,
		CACertPath:         cfg.Vault.CACertPath,
		InsecureSkipVerify: cfg.Vault.InsecureSkipVerify,
	})
	if err != nil {
		log.Error("Vault 客户端初始化失败，vault:// 引用将不可用（env:/file:// 仍可用）",
			slog.String("vault_address", cfg.Vault.Address), slog.Any("error", err))
		return resolved
	}
	resolved.Vault = client
	return resolved
}

// buildAuthStack 装配认证与审计依赖（M1）。
//
// 装配原则：任一必需依赖缺失时返回 nil，路由不注册 → 接口返回 404 而非“无鉴权放行”，
// 避免降级期出现越权（24 §七 降级矩阵中安全相关项不降级）。
func buildAuthStack(
	cfg *config.Config,
	log *slog.Logger,
	resolver secret.Resolver,
	postgres *database.Postgres,
	pgErr error,
	redisClient *database.Redis,
	mongoClient *database.Mongo,
	metricsInstance *metrics.Metrics,
	redisErr error,
) (*handler.AuthHandler, *handler.AuditHandler, *handler.AssetHandler, *handler.TaskHandler, *handler.AgentHandler, *handler.QcHandler, *handler.TaskLogHandler, *handler.QcPackageHandler, *handler.StreamHandler, *handler.JobHandler, *handler.BatchHandler, *handler.SystemHandler, *service.AgentMonitorService, *service.TaskLogService, *token.Manager, *service.AuditService, *service.AgentAuthService, *executor.JobExecutor) {
	if pgErr != nil || postgres == nil || postgres.Pool == nil {
		log.Warn("PostgreSQL 不可用，M1 认证与审计路由未启用")
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil
	}

	rawSecret, err := resolver.Resolve(cfg.Auth.JWT.SecretRef)
	if err != nil {
		log.Error("JWT 密钥不可用，M1 认证路由未启用", slog.String("secret_ref", cfg.Auth.JWT.SecretRef), slog.Any("error", err))
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil
	}
	tokenManager, err := token.NewManager(token.Config{
		Issuer:     cfg.Auth.JWT.Issuer,
		Secret:     []byte(rawSecret),
		AccessTTL:  cfg.Auth.JWT.AccessTTL,
		RefreshTTL: cfg.Auth.JWT.RefreshTTL,
	})
	if err != nil {
		log.Error("JWT 配置非法，M1 认证路由未启用", slog.Any("error", err))
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil
	}

	identityRepo := repository.NewIdentityRepository()
	auditRepo := repository.NewAuditRepository()
	auditService := service.NewAuditService(postgres.Pool, auditRepo, log)
	// 审计写入延迟指标（24 §五 audit_write_lag）。
	auditService.SetMetrics(metricsInstance)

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

	// M3：机器身份、任务编排与发件箱（MQ 未配置时退化为 Noop，消息留在 outbox 由 relay 补发）。
	publisher := mq.New(cfg.RabbitMQ.URL, cfg.RabbitMQ.Exchange, cfg.RabbitMQ.QueuePrefix, log)
	agentRepo := repository.NewAgentRepository()
	taskRepo := repository.NewTaskRepository()
	agentAuthService := service.NewAgentAuthService(postgres.Pool, agentRepo, metricsInstance, cfg.Auth, log)
	taskService := service.NewTaskService(postgres.Pool, taskRepo, agentRepo, assetRepo, identityRepo,
		publisher, metricsInstance, cfg.Lease, log)

	// M4：质控执行（编译 → 只读执行 → 汇总/问题落库）。
	qcRepo := repository.NewQcRepository()
	qcService := service.NewQcRunService(postgres.Pool, qcRepo, assetRepo, auditService, metricsInstance, cfg.Qc, log)

	// M5：回填（补救）闭环。

	// M5：规则包导入导出。
	qcConfigService := service.NewQcConfigService(postgres.Pool, repository.NewQcConfigRepository())
	qcConfigService.SetAudit(auditService)
	// 质控配置写路径（新建/编辑/成员/复制）：21 §二；变更日志复用 qcConfigService。
	qcEditService := service.NewQcConfigEditService(postgres.Pool, repository.NewQcConfigRepository(),
		qcConfigService, log)
	packageService := service.NewQcPackageService(postgres.Pool, repository.NewQcPackageRepository(), assetRepo,
		auditService, qcConfigService, log)

	// M5：任务运行日志（热层 Redis Stream + 冷层 MongoDB）。
	var mongoDatabase *mongo.Database
	if mongoClient != nil && mongoClient.Client != nil {
		mongoDatabase = mongoClient.Client.Database(mongoClient.Database)
	}
	taskLogService := service.NewTaskLogService(redisConn, mongoDatabase, metricsInstance, cfg.Log, log)

	// M6：SSE 网关（ticket 鉴权 + 频道订阅）。
	sseService := service.NewSseService(redisConn, tokenManager, taskLogService, metricsInstance, cfg.SSE, log)

	// M6：Agent 监控（指标历史 + 阈值告警）。
	monitorService := service.NewAgentMonitorService(postgres.Pool, agentRepo, auditService, sseService,
		metricsInstance, cfg.Alerts, log)
	agentAuthService.SetMonitor(monitorService)
	agentAuthService.SetAudit(auditService)

	// 19 §五/§六：系统管理（用户/角色/权限点/租户/组织/字典）。
	systemService := service.NewSystemService(postgres.Pool, repository.NewSystemRepository(), auditService, log)

	// 18 §3.2：采集批次查询与封存/解封（封存后写审计并推送 batch_progress）。
	batchService := service.NewBatchService(postgres.Pool, repository.NewBatchRepository(), auditService, sseService, log)

	// M6：后台作业（03 §7.1）：导入执行异步化，进度经 SSE `pkg_import_progress` 推送。
	jobService := service.NewJobService(postgres.Pool, repository.NewJobRepository(), log)
	jobExecutor := executor.NewJobExecutor(postgres.Pool, repository.NewJobRepository(), sseService,
		cfg.Scheduler, metricsInstance, log)
	if pkgImportHandler := jobService.PkgImportJobHandler(packageService); pkgImportHandler != nil {
		jobExecutor.Register(service.JobTypePkgImport, pkgImportHandler)
	}

	// M10：场景菜单服务（供 Agent 侧上报接口使用）。
	// M10：场景菜单服务（workflow 侧上报 → 按租户+权限展示；无状态，薄封装 pool+仓储）。
	sceneMenuService := service.NewSceneMenuService(postgres.Pool, repository.NewQcConfigRepository())
	sceneMenuService.SetAudit(auditService)
	// Agent 工作流注册（06 §十六）：契约 + workflow_versions + workflow_asset_bindings 同事务落库。
	workflowService := service.NewWorkflowService(postgres.Pool, taskRepo, assetRepo, assetService, log)
	workflowService.SetAudit(auditService)
	agentHandler := handler.NewAgentHandler(agentAuthService, taskService, monitorService, sceneMenuService)
	agentHandler.SetWorkflowService(workflowService)
	return handler.NewAuthHandler(authService, identityRepo, postgres),
		handler.NewAuditHandler(auditService),
		handler.NewAssetHandler(assetService),
		handler.NewTaskHandler(taskService, agentAuthService),
		agentHandler,
		buildQcHandler(qcService, qcConfigService, qcEditService, auditService, postgres, log),
		handler.NewTaskLogHandler(taskLogService),
		handler.NewQcPackageHandler(packageService, jobService),
		handler.NewStreamHandler(sseService, taskLogService),
		handler.NewJobHandler(jobService),
		handler.NewBatchHandler(batchService),
		handler.NewSystemHandler(systemService),
		monitorService,
		taskLogService,
		tokenManager,
		auditService,
		agentAuthService,
		jobExecutor
}

// buildConvergenceExecutor 装配收敛执行器（18 §三）。
func buildConvergenceExecutor(
	cfg *config.Config,
	log *slog.Logger,
	postgres *database.Postgres,
	pgErr error,
	metricsInstance *metrics.Metrics,
) *executor.ConvergenceExecutor {
	if pgErr != nil || postgres == nil || postgres.Pool == nil {
		log.Warn("PostgreSQL 不可用，收敛执行器未启动")
		return nil
	}
	publisher := mq.New(cfg.RabbitMQ.URL, cfg.RabbitMQ.Exchange, cfg.RabbitMQ.QueuePrefix, log)
	return executor.NewConvergenceExecutor(postgres.Pool, repository.NewTaskRepository(),
		repository.NewAgentRepository(), publisher, cfg.Scheduler, cfg.Alerts, metricsInstance, log)
}

// alertSweeperAdapter 把 service 层监控服务适配为 executor 的巡检接口
// （executor 不直接依赖 service 包，避免分层倒置）。
type alertSweeperAdapter struct {
	monitor *service.AgentMonitorService
}

// SweepAlerts 实现 executor.AlertSweeper。
func (a alertSweeperAdapter) SweepAlerts(ctx context.Context, input executor.MonitorSweepInput) (*executor.MonitorSweepResult, error) {
	result, err := a.monitor.SweepAlerts(ctx, service.SweepInput{TenantID: input.TenantID, Limit: input.Limit})
	if err != nil {
		return nil, err
	}
	return &executor.MonitorSweepResult{Evaluated: result.Evaluated, Alerts: result.Alerts, Offline: result.Offline}, nil
}
