package token

import (
	"testing"
	"time"
)

// TestIssueAndParseSseTicket 验证 SSE 票据签发与解析（24 §6.1）。
func TestIssueAndParseSseTicket(t *testing.T) {
	manager := newTestManager(t)

	signed, err := manager.IssueTicket(TicketInput{
		TicketID: "ticket-1",
		TenantID: 1,
		UserID:   7,
		Username: "admin",
		Channel:  "task_logs",
		TTL:      60 * time.Second,
	})
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}

	claims, err := manager.ParseTicket(signed)
	if err != nil {
		t.Fatalf("解析票据失败: %v", err)
	}
	if claims.Channel != "task_logs" || claims.TenantID != 1 || claims.UserID != 7 || claims.TicketID != "ticket-1" {
		t.Fatalf("票据声明不正确: %+v", claims)
	}
	if claims.Issuer != "rpa-governance-test" {
		t.Fatalf("issuer 不正确: %s", claims.Issuer)
	}
}

// TestSseTicketTypeIsolation 验证票据不能当访问令牌使用，反之亦然。
func TestSseTicketTypeIsolation(t *testing.T) {
	manager := newTestManager(t)

	ticket, err := manager.IssueTicket(TicketInput{TicketID: "t2", TenantID: 1, UserID: 1, Channel: "agent_status"})
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	if _, err := manager.ParseAccess(ticket); err == nil {
		t.Fatal("SSE 票据不应通过 access token 校验")
	}

	access := issueAccessForTest(t, manager)
	if _, err := manager.ParseTicket(access); err == nil {
		t.Fatal("access token 不应通过票据校验")
	}
	// 票据也不应能当 refresh token 使用。
	if _, err := manager.ParseRefresh(access); err == nil {
		t.Fatal("access token 不应通过 refresh 校验")
	}
}

// TestSseTicketRequiresChannel 验证票据必须绑定频道且过期即失效。
func TestSseTicketRequiresChannel(t *testing.T) {
	manager := newTestManager(t)
	if _, err := manager.IssueTicket(TicketInput{TicketID: "t3", TenantID: 1, UserID: 1}); err == nil {
		t.Fatal("缺少频道应拒签")
	}

	manager.now = func() time.Time { return time.Now().Add(-2 * time.Minute) }
	signed, err := manager.IssueTicket(TicketInput{TicketID: "t4", TenantID: 1, UserID: 1, Channel: "task_logs", TTL: 30 * time.Second})
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	if _, err := manager.ParseTicket(signed); err == nil {
		t.Fatal("过期票据应被拒绝")
	}
}

// issueAccessForTest 签发一个可用访问令牌（辅助）。
func issueAccessForTest(t *testing.T, manager *Manager) string {
	t.Helper()
	signed, err := manager.IssueAccess(AccessInput{UserID: 1, Username: "admin", TenantID: 1})
	if err != nil {
		t.Fatalf("签发访问令牌失败: %v", err)
	}
	return signed
}
