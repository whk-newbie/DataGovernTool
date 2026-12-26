package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// fakeRecorder 捕获审计中间件产生的记录。
type fakeRecorder struct {
	entries []repository.AuditEntry
}

// RecordAsync 实现 AuditRecorder。
func (f *fakeRecorder) RecordAsync(_ context.Context, entry repository.AuditEntry) {
	f.entries = append(f.entries, entry)
}

// newAuditEngine 构造带审计中间件的最小路由。
func newAuditEngine(recorder AuditRecorder) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(Audit(recorder))
	engine.POST("/api/v1/qc/rules", func(c *gin.Context) {
		c.JSON(http.StatusCreated, gin.H{"ok": true})
	})
	engine.GET("/api/v1/qc/rules", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	engine.POST("/api/v1/auth/login", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	return engine
}

// TestAuditRedactsSensitivePayload 验证写请求被审计且口令等敏感字段被脱敏（20 §五）。
func TestAuditRedactsSensitivePayload(t *testing.T) {
	recorder := &fakeRecorder{}
	engine := newAuditEngine(recorder)

	body := `{"rule_code":"R001","password":"SuperSecret123","nested":{"token":"abc","note":"keep"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/qc/rules", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	if len(recorder.entries) != 1 {
		t.Fatalf("期望 1 条审计，实际 %d", len(recorder.entries))
	}
	entry := recorder.entries[0]
	if entry.Action != "qc.rules.post" {
		t.Errorf("action 推导错误: %s", entry.Action)
	}
	if entry.ActionResult != "success" || entry.ResponseStatus != http.StatusCreated {
		t.Errorf("结果归类错误: %s/%d", entry.ActionResult, entry.ResponseStatus)
	}

	payload := string(entry.RequestPayload)
	if strings.Contains(payload, "SuperSecret123") || strings.Contains(payload, `"abc"`) {
		t.Fatalf("敏感字段未脱敏: %s", payload)
	}
	if !strings.Contains(payload, "[REDACTED]") || !strings.Contains(payload, "R001") {
		t.Fatalf("脱敏结果不符合预期: %s", payload)
	}

	var decoded map[string]any
	if err := json.Unmarshal(entry.RequestPayload, &decoded); err != nil {
		t.Fatalf("审计负载不是合法 JSON: %v", err)
	}
	if nested, ok := decoded["nested"].(map[string]any); !ok || nested["note"] != "keep" {
		t.Fatalf("非敏感字段不应被改动: %v", decoded)
	}
}

// TestAuditSkipsReadAndAuthRoutes 验证读请求与认证路由不重复记审计。
func TestAuditSkipsReadAndAuthRoutes(t *testing.T) {
	recorder := &fakeRecorder{}
	engine := newAuditEngine(recorder)

	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/api/v1/qc/rules", nil),
		httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"username":"admin"}`)),
	} {
		engine.ServeHTTP(httptest.NewRecorder(), req)
	}
	if len(recorder.entries) != 0 {
		t.Fatalf("不应产生审计记录，实际 %d 条", len(recorder.entries))
	}
}

// TestAuditRedactsSecretRefPayload 验证凭证接口请求体里的 secret_ref 被脱敏。
//
// 引用本身不是明文，但用户可能误把真实口令粘进 secret_ref 字段；
// HTTP 级审计必须脱敏，避免误贴的明文随请求体落进 audit_logs（20 §五/§七）。
func TestAuditRedactsSecretRefPayload(t *testing.T) {
	recorder := &fakeRecorder{}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(Audit(recorder))
	engine.POST("/api/v1/system/credentials", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	body := `{"name":"目标系统凭证","secret_ref":"accidentally-pasted-raw-password"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/credentials", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(httptest.NewRecorder(), req)

	if len(recorder.entries) != 1 {
		t.Fatalf("期望 1 条审计，实际 %d", len(recorder.entries))
	}
	payload := string(recorder.entries[0].RequestPayload)
	if strings.Contains(payload, "accidentally-pasted-raw-password") {
		t.Fatalf("secret_ref 未在 HTTP 审计中脱敏: %s", payload)
	}
	if !strings.Contains(payload, "[REDACTED]") || !strings.Contains(payload, "目标系统凭证") {
		t.Fatalf("脱敏结果不符合预期: %s", payload)
	}
}

// TestAuditClassifiesDeniedAndKeepsBodyReadable 验证结果归类且请求体可被业务继续读取。
func TestAuditClassifiesDeniedAndKeepsBodyReadable(t *testing.T) {
	recorder := &fakeRecorder{}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(Audit(recorder))

	var received string
	engine.POST("/api/v1/tasks", func(c *gin.Context) {
		var payload map[string]any
		_ = c.ShouldBindJSON(&payload)
		received, _ = payload["name"].(string)
		c.JSON(http.StatusForbidden, gin.H{"code": "PERMISSION_DENIED"})
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", bytes.NewBufferString(`{"name":"t1"}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(httptest.NewRecorder(), req)

	if received != "t1" {
		t.Fatalf("审计读取请求体后业务应仍可解析，实际 %q", received)
	}
	if len(recorder.entries) != 1 || recorder.entries[0].ActionResult != "denied" {
		t.Fatalf("403 应归类为 denied，实际 %+v", recorder.entries)
	}
}

// TestAuditTruncatesLargePayload 验证超大请求体只记录摘要。
func TestAuditTruncatesLargePayload(t *testing.T) {
	recorder := &fakeRecorder{}
	engine := newAuditEngine(recorder)

	large := `{"data":"` + strings.Repeat("x", maxAuditPayloadBytes+100) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/qc/rules", bytes.NewBufferString(large))
	engine.ServeHTTP(httptest.NewRecorder(), req)

	if len(recorder.entries) != 1 {
		t.Fatalf("期望 1 条审计，实际 %d", len(recorder.entries))
	}
	var decoded map[string]any
	if err := json.Unmarshal(recorder.entries[0].RequestPayload, &decoded); err != nil {
		t.Fatalf("摘要不是合法 JSON: %v", err)
	}
	if truncated, _ := decoded["truncated"].(bool); !truncated {
		t.Fatalf("超大请求体应记录摘要: %v", decoded)
	}
}

// TestDeriveActionSkipsPathParams 验证路径参数不进入 action。
func TestDeriveActionSkipsPathParams(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	var captured string
	engine.PUT("/api/v1/agents/:agent_id", func(c *gin.Context) {
		captured = deriveAction(c)
		c.Status(http.StatusOK)
	})
	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, "/api/v1/agents/42", nil))

	if captured != "agents.put" {
		t.Fatalf("action 应跳过路径参数，实际 %s", captured)
	}
	if classifyResult(0) != "failure" || classifyResult(http.StatusUnauthorized) != "denied" {
		t.Fatal("状态码归类错误")
	}
}
