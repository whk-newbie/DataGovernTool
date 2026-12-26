package router

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/handler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// testLogger 构造测试日志器（失败即终止：测试环境不应出现日志配置错误）。
func testLogger(t *testing.T) *slog.Logger {
	t.Helper()
	instance, err := logger.New(config.LoggerConfig{Level: "error", Format: "json"})
	if err != nil {
		t.Fatalf("构造日志器失败: %v", err)
	}
	return instance
}

// TestNewRegistersRoutesWithoutPanic 守住"路由注册期 panic"这一类缺陷。
//
// 背景（实测缺陷）：注册 `/qc/rules/:rule_version_id` 与 `/qc/rules/:rule_code/versions` 时，
// gin 会因同一路径位置的通配符名不同而 **panic**，而集成测试不构建路由，只在容器启动时才暴露
// （容器反复重启、nginx 502）。本用例在单测阶段构建完整路由，任何注册冲突都会立即失败。
func TestNewRegistersRoutesWithoutPanic(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := &config.Config{}
	cfg.Server.Mode = "release"

	manager, err := token.NewManager(token.Config{
		Issuer: "router-test", Secret: []byte("router-test-secret-key-0123456789abcd"),
		AccessTTL: time.Minute, RefreshTTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("构造令牌管理器失败: %v", err)
	}

	engine := New(Options{
		Config: cfg,
		Logger: testLogger(t),
		Auth:   manager,
		// 用真实 handler 类型（服务为 nil）触发全部路由注册；处理器不会被调用。
		QcHandler:        handler.NewQcHandler(nil, nil, nil),
		Health:           handler.NewHealth(nil, nil, nil),
		QcPackageHandler: handler.NewQcPackageHandler(nil, nil),
		JobHandler:       handler.NewJobHandler(nil),
		TaskHandler:      handler.NewTaskHandler(nil, nil),
		BatchHandler:     handler.NewBatchHandler(nil),
		SystemHandler:    handler.NewSystemHandler(nil),
		// 目标系统凭证（20 §七、25 §3.6；迁移 000027）
		CredentialHandler: handler.NewCredentialHandler(nil),
		StreamHandler:     handler.NewStreamHandler(nil, nil),
		// 资产与契约路由同样按"处理器非空才注册"fail-closed 装配，这里显式提供以覆盖注册断言。
		AssetHandler: handler.NewAssetHandler(nil),
		// 下发模板 CRUD（08 §六）
		DispatchTemplateHandler: handler.NewDispatchTemplateHandler(nil),
		ExportApprovalHandler:   handler.NewExportApprovalHandler(nil),
		SettingHandler:          handler.NewSettingHandler(nil),
	})
	if engine == nil {
		t.Fatal("路由构建不应返回 nil")
	}

	// 已注册的关键路径：未鉴权访问应得到 401/403/404 之外的业务响应（而非 gin 404 页面）。
	// 这里只断言路由**存在**：带鉴权中间件的路由对匿名请求返回 401。
	paths := []string{
		"/api/v1/qc/rules",
		"/api/v1/qc/rules/1",
		"/api/v1/qc/rule-codes/R_ANY/versions",
		"/api/v1/qc/packages/imports/1/field-report",
		"/api/v1/workflows",
		"/api/v1/batches",
		"/api/v1/batches/1",
		"/api/v1/system/users",
		"/api/v1/system/roles",
		"/api/v1/system/permissions",
		"/api/v1/system/tenants",
		"/api/v1/system/orgs",
		"/api/v1/system/dicts",
		"/api/v1/system/dicts/1/entries",
		// 目标系统凭证管理（20 §七、25 §3.6）：列表/详情/轮换/吊销/引用检查
		"/api/v1/system/credentials",
		"/api/v1/system/credentials/1",
		"/api/v1/system/credentials/1/rotate",
		"/api/v1/system/credentials/1/revoke",
		"/api/v1/system/credential-refs/check",
		"/api/v1/qc/templates",
		"/api/v1/qc/runs",
		// 资产与契约（19 §二）：资产列表/详情、跨资产契约列表（审批页待审清单）、单契约详情
		"/api/v1/assets",
		"/api/v1/assets/1",
		"/api/v1/assets/1/contracts",
		"/api/v1/contracts",
		"/api/v1/contracts/1",
	}
	// Agent 管理（16 §四）：注册签发 / 凭证轮换 / 吊销（POST 均注册在 taskGroup 下）。
	agentPaths := []string{
		"/api/v1/agents/enrollment",
		"/api/v1/agents/1/rotate",
		"/api/v1/agents/1/revoke",
	}
	paths = append(paths, agentPaths...)
	// 下发模板 CRUD（08 §六）
	paths = append(paths, "/api/v1/dispatch-templates", "/api/v1/dispatch-templates/1")
	// 导出审批（20 §4.2）
	paths = append(paths, "/api/v1/export-approvals", "/api/v1/export-approvals/1")
	// 规则变更审批（000026）：列表/最新状态/详情
	paths = append(paths, "/api/v1/qc/rule-change-requests",
		"/api/v1/qc/rule-change-requests/latest", "/api/v1/qc/rule-change-requests/1")
	// 机器面证书绑定（16 §4.1）
	paths = append(paths, "/api/v1/agents/1/certificate")
	// 平台配置（19 §二）
	paths = append(paths, "/api/v1/settings", "/api/v1/settings/policies")
	// 质控配置可新增（21 §二）
	paths = append(paths,
		"/api/v1/qc/rules",
		"/api/v1/qc/rule-groups",
		"/api/v1/qc/rule-groups/1",
		"/api/v1/qc/templates",
		"/api/v1/qc/templates/1",
		"/api/v1/qc/templates/1/members",
	)
	// 写路径路由（21 §二/§三）：同样只断言"已注册"（匿名请求得到 401 而非 gin 404）。
	paths = append(paths,
		"/api/v1/qc/rules/1/draft",
		"/api/v1/qc/rules/1/publish",
		"/api/v1/qc/rules/1/deprecate",
	)
	for _, path := range paths {
		// 用多种方法探测：不同路由注册的方法不同（GET/PUT/POST），
		// 只要有一种方法不返回 gin 的 404 页面，就说明该路径已注册。
		registered := false
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
			request := httptest.NewRequest(method, path, nil)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			if recorder.Code == http.StatusNotFound && strings.Contains(recorder.Body.String(), "404 page not found") {
				continue
			}
			registered = true
			break
		}
		if !registered {
			t.Fatalf("路由未注册: %s", path)
		}
	}
}

// TestNewWithoutHandlers 验证依赖缺失时不注册对应路由（fail-closed，不 panic）。
func TestNewWithoutHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.Server.Mode = "release"

	engine := New(Options{Config: cfg, Logger: testLogger(t)})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/qc/rules", nil)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("未装配 handler 时应 404，实际 %d", recorder.Code)
	}
}

// TestAgentMachineRoutesRegistered 守住机器面 mTLS 入网/续期路由的注册（16 §3.1/§4.1）。
//
// 这里只断言路由存在（匿名请求得到 401/400 而非 gin 404），确保 /agent/v1/register 的
// csr_pem 分支与 /agent/v1/certificate/renew 在启动期确实可达。
func TestAgentMachineRoutesRegistered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.Server.Mode = "release"

	agentAuth := service.NewAgentAuthService(nil, nil, nil, config.AuthConfig{}, testLogger(t))
	engine := New(Options{
		Config: cfg,
		Logger: testLogger(t),
		// 机器面处理器与鉴权装配（服务为 nil 的方法不会被调用：匿名请求在鉴权/绑定阶段即返回）。
		AgentHandler: handler.NewAgentHandler(agentAuth, nil, nil, nil),
		AgentAuth:    agentAuth,
	})
	if engine == nil {
		t.Fatal("路由构建不应返回 nil")
	}

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/agent/v1/register"},
		{http.MethodPost, "/agent/v1/certificate/renew"},
		// 目标凭证取用（20 §七、task-12）：位于 active 机器面路由组；默认开关关闭时也应已注册（503 而非 404）。
		{http.MethodPost, "/agent/v1/credentials:acquire"},
		// 工作流注册（06 §十六、16 §3.3）：位于 active 机器面路由组（已注册/非吊销/非 offline）。
		{http.MethodPost, "/agent/v1/workflows/register"},
	}
	for _, tc := range cases {
		request := httptest.NewRequest(tc.method, tc.path, nil)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		if recorder.Code == http.StatusNotFound && strings.Contains(recorder.Body.String(), "404 page not found") {
			t.Fatalf("机器面路由未注册: %s %s", tc.method, tc.path)
		}
	}
}

// contains 判断字符串切片是否包含目标（避免引入额外依赖）。
func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// TestQcRuleWriteRoutesRegistered 覆盖 21 §二写路径的路由注册（含方法约束）。
func TestQcRuleWriteRoutesRegistered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.Server.Mode = "release"
	manager, err := token.NewManager(token.Config{
		Issuer: "router-test", Secret: []byte("router-test-secret-key-0123456789abcd"),
		AccessTTL: time.Minute, RefreshTTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("构造令牌管理器失败: %v", err)
	}
	engine := New(Options{
		Config: cfg, Logger: testLogger(t), Auth: manager,
		QcHandler: handler.NewQcHandler(nil, nil, nil),
	})

	expected := map[string]string{
		"PUT /api/v1/qc/rules/:rule_version_id/draft":      "PUT",
		"POST /api/v1/qc/rules/:rule_version_id/publish":   "POST",
		"POST /api/v1/qc/rules/:rule_version_id/deprecate": "POST",
	}
	found := make(map[string]bool, len(expected))
	for _, route := range engine.Routes() {
		key := route.Method + " " + route.Path
		if _, ok := expected[key]; ok {
			found[key] = true
		}
	}
	for key := range expected {
		if !found[key] {
			t.Fatalf("写路径路由未注册: %s", key)
		}
	}
}

// TestQcRuleApprovalRoutesRegistered 覆盖规则变更审批（000026）的路由注册与 HTTP 方法约束。
//
// 静态段 /latest 与参数段 /:request_id 同层注册：若 gin 版本行为变化导致冲突，
// 本用例在单测阶段即会失败，而不是等到容器启动 panic。
func TestQcRuleApprovalRoutesRegistered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.Server.Mode = "release"
	manager, err := token.NewManager(token.Config{
		Issuer: "router-test", Secret: []byte("router-test-secret-key-0123456789abcd"),
		AccessTTL: time.Minute, RefreshTTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("构造令牌管理器失败: %v", err)
	}
	engine := New(Options{
		Config: cfg, Logger: testLogger(t), Auth: manager,
		QcHandler: handler.NewQcHandler(nil, nil, nil),
	})

	expected := []string{
		"GET /api/v1/qc/rule-change-requests",
		"GET /api/v1/qc/rule-change-requests/latest",
		"GET /api/v1/qc/rule-change-requests/:request_id",
		"POST /api/v1/qc/rule-change-requests",
		"POST /api/v1/qc/rule-change-requests/:request_id/approve",
		"POST /api/v1/qc/rule-change-requests/:request_id/reject",
		"POST /api/v1/qc/rule-change-requests/:request_id/withdraw",
	}
	found := make(map[string]bool, len(expected))
	for _, route := range engine.Routes() {
		found[route.Method+" "+route.Path] = true
	}
	for _, key := range expected {
		if !found[key] {
			t.Fatalf("规则变更审批路由未注册: %s", key)
		}
	}
}
