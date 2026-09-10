package token

import (
	"testing"
	"time"
)

// newTestManager 构造测试用 Manager（固定时钟便于时效断言）。
func newTestManager(t *testing.T) *Manager {
	t.Helper()
	manager, err := NewManager(Config{
		Issuer:     "rpa-governance-test",
		Secret:     []byte("unit-test-secret-key-for-hs256-signing"),
		AccessTTL:  15 * time.Minute,
		RefreshTTL: 7 * 24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("构造 Manager 失败: %v", err)
	}
	return manager
}

// TestAccessTokenRoundTrip 验证 access token 声明可完整往返。
func TestAccessTokenRoundTrip(t *testing.T) {
	manager := newTestManager(t)
	signed, err := manager.IssueAccess(AccessInput{
		UserID:          7,
		Username:        "admin",
		TenantID:        1,
		MembershipID:    3,
		IsPlatformAdmin: true,
		Permissions:     []string{"task:dispatch", "qc_rule:publish"},
		OrgUnitScopes:   []int64{2, 5},
	})
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}

	claims, err := manager.ParseAccess(signed)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if claims.UserID != 7 || claims.Username != "admin" || claims.TenantID != 1 || claims.MembershipID != 3 {
		t.Fatalf("基础声明不匹配: %+v", claims)
	}
	if !claims.IsPlatformAdmin {
		t.Fatal("平台管理员标记丢失")
	}
	if len(claims.Permissions) != 2 || len(claims.OrgUnitScopes) != 2 {
		t.Fatalf("权限或数据范围丢失: %+v", claims)
	}
	if claims.Issuer != "rpa-governance-test" {
		t.Fatalf("issuer 不匹配: %s", claims.Issuer)
	}
}

// TestRefreshTokenTypeIsolation 验证 refresh token 不能当 access token 使用。
func TestRefreshTokenTypeIsolation(t *testing.T) {
	manager := newTestManager(t)
	_, refresh, _, err := manager.IssueRefresh("session-1", 7, 1, 3)
	if err != nil {
		t.Fatalf("签发 refresh 失败: %v", err)
	}
	if _, err := manager.ParseAccess(refresh); err == nil {
		t.Fatal("refresh token 不应通过 access 校验")
	}
	claims, err := manager.ParseRefresh(refresh)
	if err != nil {
		t.Fatalf("refresh 解析失败: %v", err)
	}
	if claims.ID == "" {
		t.Fatal("refresh token 必须带 jti (jwt ID) 用于轮换校验")
	}
	if claims.SessionID != "session-1" {
		t.Fatalf("refresh token 应保留传入的会话 id，实际 %q", claims.SessionID)
	}
}

// TestParseRejectsTamperedToken 验证篡改/换密钥的令牌被拒绝。
func TestParseRejectsTamperedToken(t *testing.T) {
	manager := newTestManager(t)
	signed, err := manager.IssueAccess(AccessInput{UserID: 1, Username: "admin", TenantID: 1})
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}

	other, err := NewManager(Config{
		Issuer:     "rpa-governance-test",
		Secret:     []byte("another-secret-key-with-enough-length"),
		AccessTTL:  time.Minute,
		RefreshTTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("构造 Manager 失败: %v", err)
	}
	if _, err := other.ParseAccess(signed); err == nil {
		t.Fatal("换密钥后不应通过校验")
	}
	if _, err := manager.ParseAccess(signed + "x"); err == nil {
		t.Fatal("篡改后的令牌不应通过校验")
	}
	if _, err := manager.ParseAccess(""); err == nil {
		t.Fatal("空令牌不应通过校验")
	}
}

// TestParseRejectsExpiredToken 验证过期令牌被拒绝。
func TestParseRejectsExpiredToken(t *testing.T) {
	manager := newTestManager(t)
	manager.now = func() time.Time { return time.Now().Add(-2 * time.Hour) }

	signed, err := manager.IssueAccess(AccessInput{UserID: 1, Username: "admin", TenantID: 1})
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	if _, err := manager.ParseAccess(signed); err == nil {
		t.Fatal("过期令牌不应通过校验")
	}
}

// TestNewManagerValidatesConfig 验证必填项校验。
func TestNewManagerValidatesConfig(t *testing.T) {
	cases := map[string]Config{
		"缺少 issuer": {Secret: []byte("0123456789abcdef"), AccessTTL: time.Minute, RefreshTTL: time.Hour},
		"缺少密钥":      {Issuer: "x", AccessTTL: time.Minute, RefreshTTL: time.Hour},
		"密钥过短":      {Issuer: "x", Secret: []byte("short"), AccessTTL: time.Minute, RefreshTTL: time.Hour},
		"缺少 TTL":    {Issuer: "x", Secret: []byte("0123456789abcdef")},
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := NewManager(cfg); err == nil {
				t.Fatal("期望校验失败，实际通过")
			}
		})
	}
}
