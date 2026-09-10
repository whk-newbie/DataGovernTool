package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
)

// newTestTokenManager 构造测试用令牌管理器。
func newTestTokenManager(t *testing.T) *token.Manager {
	t.Helper()
	manager, err := token.NewManager(token.Config{
		Issuer:     "rpa-governance-test",
		Secret:     []byte("middleware-test-secret-key-32bytes-min"),
		AccessTTL:  10 * time.Minute,
		RefreshTTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("构造令牌管理器失败: %v", err)
	}
	return manager
}

// issueToken 签发测试访问令牌。
func issueToken(t *testing.T, manager *token.Manager, permissions []string, platformAdmin bool) string {
	t.Helper()
	signed, err := manager.IssueAccess(token.AccessInput{
		UserID:          11,
		Username:        "admin",
		TenantID:        1,
		MembershipID:    2,
		IsPlatformAdmin: platformAdmin,
		Permissions:     permissions,
		OrgUnitScopes:   []int64{5},
	})
	if err != nil {
		t.Fatalf("签发令牌失败: %v", err)
	}
	return signed
}

// newAuthEngine 构造带鉴权与权限校验的最小路由。
func newAuthEngine(manager *token.Manager, permission string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/secured", AuthMiddleware(manager), RequirePermission(permission), func(c *gin.Context) {
		claims := ClaimsFrom(c)
		c.JSON(http.StatusOK, gin.H{"username": claims.Username, "tenant_id": claims.TenantID})
	})
	return engine
}

// doRequest 发起一次带可选令牌的请求。
func doRequest(engine *gin.Engine, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/secured", nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	return recorder
}

// TestAuthMiddlewareAcceptsValidToken 验证携带有效令牌可访问受保护接口。
func TestAuthMiddlewareAcceptsValidToken(t *testing.T) {
	manager := newTestTokenManager(t)
	engine := newAuthEngine(manager, "audit:view")
	tokenValue := issueToken(t, manager, []string{"audit:view"}, false)

	recorder := doRequest(engine, "Bearer "+tokenValue)
	if recorder.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d，响应 %s", recorder.Code, recorder.Body.String())
	}
}

// TestAuthMiddlewareRejectsMissingOrBadToken 验证缺失/非法令牌返回 401。
func TestAuthMiddlewareRejectsMissingOrBadToken(t *testing.T) {
	manager := newTestTokenManager(t)
	engine := newAuthEngine(manager, "audit:view")

	cases := map[string]string{
		"无 Authorization": "",
		"非 Bearer 形态":     "Token abc",
		"空令牌":             "Bearer ",
		"非法令牌":            "Bearer not-a-jwt",
	}
	for name, header := range cases {
		t.Run(name, func(t *testing.T) {
			if recorder := doRequest(engine, header); recorder.Code != http.StatusUnauthorized {
				t.Fatalf("期望 401，实际 %d", recorder.Code)
			}
		})
	}
}

// TestRequirePermissionDeniesMissingPermission 验证缺少权限点返回 403（19 §八 用例 1）。
func TestRequirePermissionDeniesMissingPermission(t *testing.T) {
	manager := newTestTokenManager(t)
	engine := newAuthEngine(manager, "qc_rule:publish")
	tokenValue := issueToken(t, manager, []string{"qc_rule:edit", "qc_rule:test"}, false)

	recorder := doRequest(engine, "Bearer "+tokenValue)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("期望 403，实际 %d，响应 %s", recorder.Code, recorder.Body.String())
	}
}

// TestPlatformAdminBypassesPermissionCheck 验证平台管理员默认全权。
func TestPlatformAdminBypassesPermissionCheck(t *testing.T) {
	manager := newTestTokenManager(t)
	engine := newAuthEngine(manager, "setting:manage")
	tokenValue := issueToken(t, manager, nil, true)

	if recorder := doRequest(engine, "Bearer "+tokenValue); recorder.Code != http.StatusOK {
		t.Fatalf("平台管理员应放行，实际 %d", recorder.Code)
	}
}

// TestHasPermissionNilClaims 验证空声明一律拒绝（防越权）。
func TestHasPermissionNilClaims(t *testing.T) {
	if HasPermission(nil, "audit:view") {
		t.Fatal("空声明不应通过权限判断")
	}
}
