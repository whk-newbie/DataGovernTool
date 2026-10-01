//go:build integration

// Package integration 的机器面 mTLS 身份绑定用例（16 §4.1/§4.2）。
//
// 覆盖：绑定证书指纹 → 按指纹解析身份 → 轮换覆盖 → 同一证书绑定两个 Agent 被拒 →
// 指纹格式校验 → 未注册指纹/已吊销/证书过期 → 明确错误码。
package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// newAgentCertEnv 装配 Agent 认证服务与一个测试 Agent。
func newAgentCertEnv(t *testing.T) (*service.AgentAuthService, *pgxpool.Pool, int64) {
	t.Helper()
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, envOr("DGP_TEST_DSN", "postgres://app:app@localhost:5432/rpa_governance?sslmode=disable"))
	if err != nil {
		t.Fatalf("连接 PostgreSQL 失败: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("PostgreSQL 不可用（请先 make dev-up && make migrate-up）: %v", err)
	}
	t.Cleanup(pool.Close)

	audit := service.NewAuditService(pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)

	svc := service.NewAgentAuthService(pool, repository.NewAgentRepository(), nil, config.AuthConfig{
		Agent: config.AgentAuthConfig{TokenTTL: time.Hour, EnrollmentTTL: 15 * time.Minute, MTLSEnabled: true},
	}, testLogger())
	svc.SetAudit(audit)

	// 注册一个独立 Agent（用注册码流程，避免污染既有 Agent）。
	enrollment, err := svc.CreateEnrollmentToken(ctx, service.CreateEnrollmentInput{
		// 说明：注册码仍走 token 模式（16 §4.1 的 CA 签发 CSR 尚未实现，见文档登记），
		// 证书由运维/流水线签发后通过绑定接口登记指纹——即 mTLS 的"证书 → 身份"绑定。
		TenantID: 1, AgentName: uniqueCode("mtls-agent"), AuthType: "token",
		TTL: 15 * time.Minute, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("签发注册码失败: %v", err)
	}
	registered, err := svc.Register(ctx, service.RegisterInput{
		EnrollmentToken: enrollment.EnrollmentToken, AgentName: enrollment.AgentName, ImageVersion: "mtls-test",
	})
	if err != nil {
		t.Fatalf("注册 Agent 失败: %v", err)
	}
	return svc, pool, registered.AgentID
}

// TestAgentCertificateBinding 覆盖证书绑定与 mTLS 身份解析。
func TestAgentCertificateBinding(t *testing.T) {
	svc, pool, agentID := newAgentCertEnv(t)
	ctx := context.Background()
	actor := testActor()

	// 指纹按 openssl 默认写法（大写 + 冒号）提交，服务端必须归一化。
	raw := strings.ToUpper(strings.Join(chunk(fingerprintOf("a"), 2), ":"))
	bound, err := svc.BindAgentCertificate(ctx, service.BindAgentCertificateInput{
		TenantID: 1, AgentID: agentID, Fingerprint: raw, Serial: "0A1B", Actor: actor,
	})
	if err != nil {
		t.Fatalf("绑定证书失败: %v", err)
	}
	if bound.CertFingerprint != fingerprintOf("a") {
		t.Fatalf("指纹未归一化为小写无冒号：%s", bound.CertFingerprint)
	}
	// 绑定证书后 auth_type 记为 mtls（平台侧可见"该 Agent 已切换为证书认证"）。
	if bound.AuthType != entity.AgentAuthMTLS {
		t.Fatalf("绑定证书后 auth_type 应为 mtls，实际 %s", bound.AuthType)
	}

	// 按指纹解析身份（mTLS 主路径）。
	agent, err := svc.AuthenticateAgentByCert(ctx, fingerprintOf("a"))
	if err != nil {
		t.Fatalf("按证书解析身份失败: %v", err)
	}
	if agent.ID != agentID {
		t.Fatalf("解析到错误的 Agent：%d != %d", agent.ID, agentID)
	}

	// 未注册指纹 → 明确提示"证书未注册"（Agent 侧据此走注册流程）。
	if _, err := svc.AuthenticateAgentByCert(ctx, fingerprintOf("b")); apperr.CodeOf(err) != apperr.CodeAgentUnauthorized ||
		!strings.Contains(err.Error(), "未注册") {
		t.Fatalf("未注册指纹应提示未注册，实际: %v", err)
	}

	// 指纹格式非法 → 400 语义（避免把明显错误的输入落库）。
	if _, err := svc.BindAgentCertificate(ctx, service.BindAgentCertificateInput{
		TenantID: 1, AgentID: agentID, Fingerprint: "not-a-fingerprint", Actor: actor,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("非法指纹应被拒，实际: %v", err)
	}

	// 轮换：改绑新指纹后旧指纹立即失效（16 §七"吊销即删版本"）。
	if _, err := svc.BindAgentCertificate(ctx, service.BindAgentCertificateInput{
		TenantID: 1, AgentID: agentID, Fingerprint: fingerprintOf("c"), Actor: actor,
	}); err != nil {
		t.Fatalf("轮换绑定失败: %v", err)
	}
	if _, err := svc.AuthenticateAgentByCert(ctx, fingerprintOf("a")); err == nil {
		t.Fatal("轮换后旧指纹必须失效")
	}
	if _, err := svc.AuthenticateAgentByCert(ctx, fingerprintOf("c")); err != nil {
		t.Fatalf("新指纹应可认证: %v", err)
	}

	// 同一证书不得绑定第二个 Agent（否则身份二义）。
	second, err := svc.CreateEnrollmentToken(ctx, service.CreateEnrollmentInput{
		TenantID: 1, AgentName: uniqueCode("mtls-agent2"), AuthType: "token",
		TTL: 15 * time.Minute, Actor: actor,
	})
	if err != nil {
		t.Fatalf("签发第二个注册码失败: %v", err)
	}
	other, err := svc.Register(ctx, service.RegisterInput{
		EnrollmentToken: second.EnrollmentToken, AgentName: second.AgentName, ImageVersion: "mtls-test",
	})
	if err != nil {
		t.Fatalf("注册第二个 Agent 失败: %v", err)
	}
	if _, err := svc.BindAgentCertificate(ctx, service.BindAgentCertificateInput{
		TenantID: 1, AgentID: other.AgentID, Fingerprint: fingerprintOf("c"), Actor: actor,
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("同一证书绑定两个 Agent 应冲突，实际: %v", err)
	}

	// 证书到期时间：填写后过期即拒绝（TLS 层之外的二次校验）。
	past := time.Now().Add(-time.Hour)
	if _, err := svc.BindAgentCertificate(ctx, service.BindAgentCertificateInput{
		TenantID: 1, AgentID: agentID, Fingerprint: fingerprintOf("d"), NotAfter: &past, Actor: actor,
	}); err != nil {
		t.Fatalf("绑定到期证书失败: %v", err)
	}
	if _, err := svc.AuthenticateAgentByCert(ctx, fingerprintOf("d")); err == nil ||
		!strings.Contains(err.Error(), "过期") {
		t.Fatalf("过期证书应被拒，实际: %v", err)
	}

	// 收尾：解除本用例的绑定，避免影响后续跑批（置空指纹）。
	if _, err := pool.Exec(ctx, `UPDATE agents SET cert_fingerprint = NULL, cert_serial = NULL, cert_not_after = NULL WHERE id = $1`, agentID); err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE agents SET cert_fingerprint = NULL WHERE id = $1`, other.AgentID); err != nil {
		t.Fatalf("清理失败: %v", err)
	}
}

// fingerprintOf 生成确定性的 64 位十六进制指纹（避免依赖真实证书）。
func fingerprintOf(seed string) string {
	base := map[string]string{
		"a": "a1b2c3d4e5f60718293a4b5c6d7e8f901a2b3c4d5e6f708192a3b4c5d6e7f801",
		"b": "b1b2c3d4e5f60718293a4b5c6d7e8f901a2b3c4d5e6f708192a3b4c5d6e7f802",
		"c": "c1b2c3d4e5f60718293a4b5c6d7e8f901a2b3c4d5e6f708192a3b4c5d6e7f803",
		"d": "d1b2c3d4e5f60718293a4b5c6d7e8f901a2b3c4d5e6f708192a3b4c5d6e7f804",
	}
	return base[seed]
}

// chunk 按固定长度切分字符串（构造带冒号的大写指纹）。
func chunk(value string, size int) []string {
	var parts []string
	for i := 0; i < len(value); i += size {
		end := i + size
		if end > len(value) {
			end = len(value)
		}
		parts = append(parts, value[i:end])
	}
	return parts
}
