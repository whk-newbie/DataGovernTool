package router

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/handler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
)

// stubPinger 是可控的依赖探测桩。
type stubPinger struct{ err error }

// Ping 实现 handler.Pinger。
func (s stubPinger) Ping(context.Context) error { return s.err }

// newTestEngine 构建测试用路由（日志写入临时文件，避免污染测试输出）。
func newTestEngine(t *testing.T, pg, redis, mongo handler.Pinger) http.Handler {
	t.Helper()

	cfg, err := config.Load(filepath.Join("..", "..", "..", "configs", "config.yaml"))
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	cfg.Server.Mode = "release"
	cfg.Logger.Output = filepath.Join(t.TempDir(), "test.log")

	log, err := logger.New(cfg.Logger)
	if err != nil {
		t.Fatalf("初始化日志失败: %v", err)
	}

	return New(Options{
		Config:  cfg,
		Logger:  log,
		Health:  handler.NewHealth(pg, redis, mongo),
		Metrics: metrics.New(),
	})
}

// TestHealthzAlwaysOK 校验存活探针不依赖外部组件。
func TestHealthzAlwaysOK(t *testing.T) {
	engine := newTestEngine(t, nil, nil, nil)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz 状态码 = %d, want 200", rec.Code)
	}
	if traceID := rec.Header().Get("X-Request-ID"); traceID == "" {
		t.Error("响应应携带 X-Request-ID 链路标识")
	}
}

// TestReadyzDegradedWhenNoDependencies 校验未配置依赖时返回 503。
func TestReadyzDegradedWhenNoDependencies(t *testing.T) {
	engine := newTestEngine(t, nil, nil, nil)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz 状态码 = %d, want 503", rec.Code)
	}
}

// TestReadyzOKWhenDependenciesUp 校验依赖正常时就绪返回 200。
func TestReadyzOKWhenDependenciesUp(t *testing.T) {
	engine := newTestEngine(t, stubPinger{}, stubPinger{}, stubPinger{})

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("/readyz 状态码 = %d, want 200", rec.Code)
	}
}

// TestReadyzFailsWhenOneDependencyDown 校验单一依赖故障即视为未就绪。
func TestReadyzFailsWhenOneDependencyDown(t *testing.T) {
	engine := newTestEngine(t, stubPinger{}, stubPinger{err: errors.New("redis down")}, stubPinger{})

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz 状态码 = %d, want 503", rec.Code)
	}
}

// TestMetricsEndpoint 校验指标端点可采集。
func TestMetricsEndpoint(t *testing.T) {
	engine := newTestEngine(t, nil, nil, nil)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics 状态码 = %d, want 200", rec.Code)
	}
	if body := rec.Body.String(); body == "" {
		t.Error("/metrics 响应体不应为空")
	}
}

// TestAPIV1Ping 校验用户面分组已挂载。
func TestAPIV1Ping(t *testing.T) {
	engine := newTestEngine(t, nil, nil, nil)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/ping", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("/api/v1/ping 状态码 = %d, want 200", rec.Code)
	}
	if rec.Body.String() != "pong" {
		t.Errorf("/api/v1/ping 响应 = %q, want pong", rec.Body.String())
	}
}

var _ = slog.LevelInfo // 保持 slog 引用，便于后续扩展日志断言
