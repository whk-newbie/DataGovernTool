// Package router 负责 HTTP 路由装配。
//
// 路由分组：
//   - 运维面：/healthz、/readyz、/metrics
//   - 用户面：/api/v1/*（JWT 鉴权，19 §五）
//   - 机器面：/agent/v1/*（AgentAuth，16 §三；不暴露公网）
//
// M0 仅落地运维面与分组骨架，业务路由随里程碑补入并在此登记。
package router

import (
	"log/slog"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/handler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
)

// Options 是路由装配所需依赖。
type Options struct {
	Config  *config.Config
	Logger  *slog.Logger
	Health  *handler.Health
	Metrics *metrics.Metrics
}

// New 构建 gin 引擎并装配中间件与路由。
func New(opts Options) *gin.Engine {
	gin.SetMode(ginMode(opts.Config.Server.Mode))

	engine := gin.New()
	engine.RedirectTrailingSlash = true

	// 中间件顺序：Recovery 最外层，其后链路 ID、指标、访问日志。
	engine.Use(middleware.Recovery(opts.Logger))
	engine.Use(middleware.RequestID())
	if opts.Metrics != nil {
		engine.Use(opts.Metrics.Middleware())
	}
	engine.Use(middleware.Logging(opts.Logger, "/healthz", "/readyz", "/metrics"))

	// ---- 运维面 ----
	engine.GET("/healthz", opts.Health.Live)
	engine.GET("/readyz", opts.Health.Ready)
	if opts.Metrics != nil && opts.Config.Metrics.Enabled {
		engine.GET(opts.Config.Metrics.Path, opts.Metrics.Handler())
	}

	// ---- 用户面（M1 起：登录/权限/审计；契约见 14 §4.9 与 19 §二）----
	apiV1 := engine.Group("/api/v1")
	apiV1.GET("/ping", func(c *gin.Context) { c.String(200, "pong") })
	// TODO(M1): /api/v1/auth/*、/api/v1/me/*、/api/v1/audit/*
	// TODO(M2): /api/v1/assets/*、/api/v1/contracts/*
	// TODO(M3): /api/v1/tasks/*、/api/v1/batches/*、/api/v1/agents/*
	// TODO(M4): /api/v1/qc/*
	// TODO(M5): /api/v1/qc/packages/*、/api/v1/task-logs/*

	// ---- 机器面（M3 起：claim/结果/心跳/日志；契约见 14 §4.4~§4.7、16 §三）----
	agentV1 := engine.Group("/agent/v1")
	// TODO(M3): AgentAuth 中间件 + /runs/*、/tasks:claim、/capture-results、/heartbeat、/logs

	_ = agentV1
	return engine
}

// ginMode 把配置模式映射为 gin 运行模式。
func ginMode(mode string) string {
	if mode == "release" {
		return gin.ReleaseMode
	}
	return gin.DebugMode
}
