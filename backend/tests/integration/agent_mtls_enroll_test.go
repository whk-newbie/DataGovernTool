//go:build integration

// Package integration 的 Agent mTLS 入网（CSR → 内部 CA 签发客户端证书）用例（16 §3.1/§4.1）。
//
// 覆盖：
//   - auth_type=mtls 注册码：CA 未启用/未配置时拒绝；token 注册不受影响；
//   - /agent/v1/register 携带 csr_pem：签发证书、持久化 cert_*、不返回 API Key；
//   - CSR 无效/缺失/错误租户/agent_name 不匹配/注册码复用 → 明确错误且注册码不被误消耗；
//   - 证书链校验（clientAuth）、CN 固定为注册码绑定的 agent_name、KeyUsage/ExtKeyUsage/BasicConstraints；
//   - 续期（当前证书认证下提交新 CSR）：新指纹生效、旧指纹立即失效、吊销/未登记证书不可续期；
//   - token 注册回归：行为不变。
package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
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

// mtlsEnrollEnv 是 mTLS 入网用例的被测环境。
type mtlsEnrollEnv struct {
	svc       *service.AgentAuthService
	pool      *pgxpool.Pool
	caCert    string
	caKey     string
	caCertPEM []byte
}

// testEnrollmentCSR 是测试侧生成的 CSR（私钥留在"Agent"侧）。
type testEnrollmentCSR struct {
	pem string
	key *ecdsa.PrivateKey
}

// newMTLSEnrollEnv 装配启用 mTLS + 内部 CA 的 AgentAuthService（独立临时 CA 文件）。
func newMTLSEnrollEnv(t *testing.T, mtlsEnabled bool, withCA bool) *mtlsEnrollEnv {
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

	env := &mtlsEnrollEnv{pool: pool}
	authCfg := config.AuthConfig{Agent: config.AgentAuthConfig{
		MTLSEnabled:   mtlsEnabled,
		CertValidity:  365 * 24 * time.Hour,
		TokenTTL:      time.Hour,
		EnrollmentTTL: 15 * time.Minute,
	}}
	if withCA {
		certPath, keyPath, certPEM := writeIntegrationCA(t)
		env.caCert, env.caKey, env.caCertPEM = certPath, keyPath, certPEM
		authCfg.Agent.CACertPath = certPath
		authCfg.Agent.CAKeyPath = keyPath
	}
	env.svc = service.NewAgentAuthService(pool, repository.NewAgentRepository(), nil, authCfg, testLogger())
	return env
}

// writeIntegrationCA 生成测试 CA 证书/私钥文件（有效期 2 年），返回路径与证书 PEM。
func writeIntegrationCA(t *testing.T) (string, string, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成测试 CA 私钥失败: %v", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "DGP-Agent-Integration-CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(2 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("生成测试 CA 证书失败: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("编码测试 CA 私钥失败: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	dir := t.TempDir()
	certPath := dir + "/ca.crt"
	keyPath := dir + "/ca.key"
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		t.Fatalf("写入 CA 证书失败: %v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("写入 CA 私钥失败: %v", err)
	}
	return certPath, keyPath, certPEM
}

// makeEnrollmentCSR 生成指定 CN 的 CSR（测试里故意填错 CN 以验证服务端不采信 CSR 身份）。
func makeEnrollmentCSR(t *testing.T, cn string) testEnrollmentCSR {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成 Agent 私钥失败: %v", err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: cn, Organization: []string{"Untrusted"}},
		DNSNames: []string{"evil.example.com"},
	}, key)
	if err != nil {
		t.Fatalf("生成 CSR 失败: %v", err)
	}
	return testEnrollmentCSR{
		pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})),
		key: key,
	}
}

// cleanupAgent 在用例结束时清理测试 Agent 与注册码（避免污染测试库，关联无 task run）。
func (e *mtlsEnrollEnv) cleanupAgent(t *testing.T, tenantID int64, agentName string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = e.pool.Exec(ctx, `DELETE FROM agent_enrollment_tokens WHERE tenant_id = $1 AND agent_name = $2`, tenantID, agentName)
		_, _ = e.pool.Exec(ctx, `DELETE FROM agents WHERE tenant_id = $1 AND agent_name = $2`, tenantID, agentName)
	})
}

// issueEnrollment 签发一个注册码（失败即终止）。
func (e *mtlsEnrollEnv) issueEnrollment(t *testing.T, tenantID int64, agentName, authType string) *service.CreateEnrollmentResult {
	t.Helper()
	result, err := e.svc.CreateEnrollmentToken(context.Background(), service.CreateEnrollmentInput{
		TenantID: tenantID, AgentName: agentName, AuthType: authType,
		TTL: 15 * time.Minute, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("签发注册码失败（auth_type=%s）: %v", authType, err)
	}
	return result
}

// registerMTLS 完成一次 mTLS 注册，返回注册结果与 CSR。
func (e *mtlsEnrollEnv) registerMTLS(t *testing.T, tenantID int64, agentName string) (*service.RegisterResult, testEnrollmentCSR) {
	t.Helper()
	enrollment := e.issueEnrollment(t, tenantID, agentName, entity.AgentAuthMTLS)
	csr := makeEnrollmentCSR(t, "evil-requested-name")
	result, err := e.svc.Register(context.Background(), service.RegisterInput{
		EnrollmentToken: enrollment.EnrollmentToken,
		AgentName:       agentName,
		ImageVersion:    "mtls-it",
		CSRPEM:          csr.pem,
	})
	if err != nil {
		t.Fatalf("mTLS 注册失败: %v", err)
	}
	return result, csr
}

// TestAgentMTLSEnrollmentIssueAndAuthenticate 覆盖 mTLS 入网主链路与错误语义。
func TestAgentMTLSEnrollmentIssueAndAuthenticate(t *testing.T) {
	env := newMTLSEnrollEnv(t, true, true)
	ctx := context.Background()
	agentName := uniqueCode("mtls_enroll")
	env.cleanupAgent(t, 1, agentName)

	// 1) 签发 mTLS 注册码（CA 可用）。
	enrollment := env.issueEnrollment(t, 1, agentName, entity.AgentAuthMTLS)
	if enrollment.AuthType != entity.AgentAuthMTLS {
		t.Fatalf("注册码 auth_type 应为 mtls，实际 %s", enrollment.AuthType)
	}
	if !strings.HasPrefix(enrollment.EnrollmentToken, "enroll_") {
		t.Fatalf("注册码前缀异常: %s", enrollment.EnrollmentToken)
	}

	goodCSR := makeEnrollmentCSR(t, "evil-requested-name")
	token := enrollment.EnrollmentToken

	// 2) mTLS 注册必须提供 CSR。
	if _, err := env.svc.Register(ctx, service.RegisterInput{EnrollmentToken: token, AgentName: agentName}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument ||
		!strings.Contains(err.Error(), "csr_pem") {
		t.Fatalf("缺少 csr_pem 应返回 400 并提示，实际: %v", err)
	}

	// 3) 无效 CSR → 400，且不得消耗注册码。
	if _, err := env.svc.Register(ctx, service.RegisterInput{
		EnrollmentToken: token, AgentName: agentName, CSRPEM: "not-a-csr",
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("无效 CSR 应返回 400，实际: %v", err)
	}

	// 4) 错误租户 → 403，不消耗注册码。
	if _, err := env.svc.Register(ctx, service.RegisterInput{
		EnrollmentToken: token, AgentName: agentName, TenantID: 424242, CSRPEM: goodCSR.pem,
	}); apperr.CodeOf(err) != apperr.CodePermissionDenied {
		t.Fatalf("错误租户应返回 PERMISSION_DENIED，实际: %v", err)
	}

	// 5) agent_name 与注册码不匹配 → 400，不消耗注册码。
	if _, err := env.svc.Register(ctx, service.RegisterInput{
		EnrollmentToken: token, AgentName: "another-agent", CSRPEM: goodCSR.pem,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("agent_name 不匹配应返回 400，实际: %v", err)
	}

	// 6) 以上失败均未消耗注册码：同一注册码随即成功注册。
	before := time.Now()
	result, err := env.svc.Register(ctx, service.RegisterInput{
		EnrollmentToken: token,
		AgentName:       agentName,
		TenantID:        1,
		DisplayName:     "mTLS IT Agent",
		ImageVersion:    "mtls-it",
		CSRPEM:          goodCSR.pem,
	})
	if err != nil {
		t.Fatalf("合法 CSR 注册失败: %v", err)
	}
	if result.AuthType != entity.AgentAuthMTLS {
		t.Fatalf("注册结果 auth_type 应为 mtls，实际 %s", result.AuthType)
	}
	// mTLS 注册不再返回 API Key。
	if result.APIKey != "" || result.ExpiresAt != nil {
		t.Fatalf("mTLS 注册不得返回 API Key/ExpiresAt: api_key=%q expires_at=%v", result.APIKey, result.ExpiresAt)
	}
	if result.CertificatePEM == "" || result.CACertificatePEM == "" || result.CertSerial == "" || result.CertFingerprint == "" || result.CertNotAfter == nil {
		t.Fatalf("mTLS 注册响应缺少证书材料: %+v", result)
	}
	if result.CACertificatePEM != string(env.caCertPEM) {
		t.Fatal("返回的 CA 证书 PEM 应与内部签发 CA 一致")
	}
	if len(result.CertFingerprint) != 64 {
		t.Fatalf("证书指纹应为 64 位 SHA-256 十六进制，实际 %q", result.CertFingerprint)
	}
	// NotAfter 约 1 年（配置 365d，允许几秒误差）。
	notAfter := *result.CertNotAfter
	if delta := notAfter.Sub(before); delta < 365*24*time.Hour-time.Minute || delta > 365*24*time.Hour+2*time.Minute {
		t.Fatalf("证书有效期应约 1 年，实际 %v", delta)
	}

	// 7) 解析签发证书并校验属性。
	block, _ := pem.Decode([]byte(result.CertificatePEM))
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatal("返回的客户端证书不是合法 PEM 证书")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("解析客户端证书失败: %v", err)
	}
	if leaf.Subject.CommonName != agentName {
		t.Fatalf("证书 CN 必须固定为注册码绑定的 agent_name：CN=%q want=%q", leaf.Subject.CommonName, agentName)
	}
	if len(leaf.DNSNames) != 0 {
		t.Fatalf("不得采信 CSR 的 SAN: %v", leaf.DNSNames)
	}
	if leaf.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Fatalf("KeyUsage 应仅 digitalSignature，实际 %v", leaf.KeyUsage)
	}
	if len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Fatalf("ExtKeyUsage 应仅 clientAuth，实际 %v", leaf.ExtKeyUsage)
	}
	if !leaf.BasicConstraintsValid || leaf.IsCA {
		t.Fatalf("BasicConstraints 应为 CA=false: valid=%v isCA=%v", leaf.BasicConstraintsValid, leaf.IsCA)
	}
	if got := strings.ToUpper(leaf.SerialNumber.Text(16)); got != result.CertSerial {
		t.Fatalf("cert_serial 与证书序列号不一致: %q vs %q", result.CertSerial, got)
	}
	// 公钥来自 CSR。
	leafKey, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || leafKey.X.Cmp(goodCSR.key.PublicKey.X) != 0 || leafKey.Y.Cmp(goodCSR.key.PublicKey.Y) != 0 {
		t.Fatal("证书公钥必须来自 CSR")
	}
	// 证书链：用返回的 CA 证书做 clientAuth 校验（机器面 TLS 层同款校验）。
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(result.CACertificatePEM)) {
		t.Fatal("CA 证书 PEM 无法加入证书池")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: roots, CurrentTime: time.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatalf("签发证书应通过 clientAuth 链校验: %v", err)
	}

	// 8) 持久化：agents.cert_* + auth_type=mtls，且不残留 API Key 材料。
	var authType, fingerprint, serial string
	var dbNotAfter *time.Time
	var apiKeyHash, apiKeyPrefix *string
	if err := env.pool.QueryRow(ctx, `
		SELECT auth_type, COALESCE(cert_fingerprint, ''), COALESCE(cert_serial, ''), cert_not_after,
		       api_key_hash, api_key_prefix
		FROM agents WHERE id = $1`, result.AgentID).
		Scan(&authType, &fingerprint, &serial, &dbNotAfter, &apiKeyHash, &apiKeyPrefix); err != nil {
		t.Fatalf("查询 Agent 持久化字段失败: %v", err)
	}
	if authType != entity.AgentAuthMTLS || fingerprint != result.CertFingerprint || serial != result.CertSerial || dbNotAfter == nil {
		t.Fatalf("Agent 证书字段持久化不正确: auth_type=%s fp=%s serial=%s not_after=%v", authType, fingerprint, serial, dbNotAfter)
	}
	if apiKeyHash != nil || apiKeyPrefix != nil {
		t.Fatal("mTLS 注册不得残留 API Key 材料（token 与证书身份不混用）")
	}

	// 9) 按证书指纹解析身份（机器面 mTLS 主路径）。
	authed, err := env.svc.AuthenticateAgentByCert(ctx, result.CertFingerprint)
	if err != nil {
		t.Fatalf("按证书指纹解析身份失败: %v", err)
	}
	if authed.ID != result.AgentID || authed.AgentName != agentName || authed.TenantID != 1 {
		t.Fatalf("证书解析出的身份不正确: %+v", authed)
	}
	if authed.CertNotAfter == nil || !authed.CertNotAfter.Equal(*result.CertNotAfter) {
		t.Fatalf("解析出的 cert_not_after 与签发结果不一致: %v vs %v", authed.CertNotAfter, result.CertNotAfter)
	}

	// 10) 注册码一次性：复用返回明确错误（不存在或已使用）。
	reuseCSR := makeEnrollmentCSR(t, agentName)
	if _, err := env.svc.Register(ctx, service.RegisterInput{
		EnrollmentToken: token, AgentName: agentName, CSRPEM: reuseCSR.pem,
	}); apperr.CodeOf(err) != apperr.CodeAgentUnauthorized || !strings.Contains(err.Error(), "已使用") {
		t.Fatalf("复用注册码应返回 401 且提示已使用，实际: %v", err)
	}
}

// TestAgentMTLSCertificateRenew 覆盖证书续期：新证书生效、旧证书立即失效、吊销/未登记证书不可续期。
func TestAgentMTLSCertificateRenew(t *testing.T) {
	env := newMTLSEnrollEnv(t, true, true)
	ctx := context.Background()
	agentName := uniqueCode("mtls_renew")
	env.cleanupAgent(t, 1, agentName)

	result, _ := env.registerMTLS(t, 1, agentName)
	agent, err := env.svc.AuthenticateAgentByCert(ctx, result.CertFingerprint)
	if err != nil {
		t.Fatalf("注册后按证书解析身份失败: %v", err)
	}

	// 无效 CSR → 400，且旧证书保持有效。
	if _, err := env.svc.RenewCertificate(ctx, service.RenewCertificateInput{
		Agent: agent, CSRPEM: "not-a-csr",
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("续期无效 CSR 应返回 400，实际: %v", err)
	}
	if _, err := env.svc.AuthenticateAgentByCert(ctx, result.CertFingerprint); err != nil {
		t.Fatalf("续期失败后旧证书应仍有效: %v", err)
	}

	// 合法续期：CN 仍为 Agent 名称（不采信 CSR 的 CN），生成新指纹/序列号。
	newCSR := makeEnrollmentCSR(t, "evil-new-name")
	renewed, err := env.svc.RenewCertificate(ctx, service.RenewCertificateInput{Agent: agent, CSRPEM: newCSR.pem})
	if err != nil {
		t.Fatalf("证书续期失败: %v", err)
	}
	if renewed.AgentID != agent.ID || renewed.AgentName != agentName || renewed.AuthType != entity.AgentAuthMTLS {
		t.Fatalf("续期结果身份不正确: %+v", renewed)
	}
	if renewed.CertFingerprint == result.CertFingerprint || renewed.CertSerial == result.CertSerial {
		t.Fatal("续期必须生成新的证书指纹与序列号")
	}
	block, _ := pem.Decode([]byte(renewed.CertificatePEM))
	if block == nil {
		t.Fatal("续期响应证书不是合法 PEM")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("解析续期证书失败: %v", err)
	}
	if leaf.Subject.CommonName != agentName {
		t.Fatalf("续期证书 CN 应为 Agent 名称 %q，实际 %q", agentName, leaf.Subject.CommonName)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(renewed.CACertificatePEM)) {
		t.Fatal("续期响应的 CA 证书无效")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: roots, CurrentTime: time.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatalf("续期证书应通过链校验: %v", err)
	}

	// 旧指纹立即失效，新指纹可认证。
	if _, err := env.svc.AuthenticateAgentByCert(ctx, result.CertFingerprint); err == nil {
		t.Fatal("续期成功后旧证书指纹必须立即失效")
	}
	if _, err := env.svc.AuthenticateAgentByCert(ctx, renewed.CertFingerprint); err != nil {
		t.Fatalf("续期后新证书指纹应可认证: %v", err)
	}
	var dbFP string
	if err := env.pool.QueryRow(ctx, `SELECT COALESCE(cert_fingerprint, '') FROM agents WHERE id = $1`, agent.ID).Scan(&dbFP); err != nil {
		t.Fatalf("查询续期后指纹失败: %v", err)
	}
	if dbFP != renewed.CertFingerprint {
		t.Fatalf("数据库证书指纹未更新: %q != %q", dbFP, renewed.CertFingerprint)
	}

	// 已吊销 Agent 不可续期（即使调用方持有吊销前的 Agent 快照）。
	if err := env.svc.Revoke(ctx, service.RevokeInput{AgentID: agent.ID, TenantID: 1, Reason: "it-revoke", Actor: testActor()}); err != nil {
		t.Fatalf("吊销 Agent 失败: %v", err)
	}
	stale := *agent
	if _, err := env.svc.RenewCertificate(ctx, service.RenewCertificateInput{Agent: &stale, CSRPEM: makeEnrollmentCSR(t, agentName).pem}); apperr.CodeOf(err) != apperr.CodeAgentRevoked {
		t.Fatalf("已吊销 Agent 续期应返回 AGENT_AUTH_REVOKED，实际: %v", err)
	}

	// 未登记证书的 Agent 不可续期（service 层兜底；handler 另有"仅 mTLS 认证可续期"校验）。
	if _, err := env.svc.RenewCertificate(ctx, service.RenewCertificateInput{
		Agent: &entity.Agent{ID: 1, TenantID: 1, AgentName: "no-cert-agent"}, CSRPEM: makeEnrollmentCSR(t, "x").pem,
	}); apperr.CodeOf(err) != apperr.CodePermissionDenied {
		t.Fatalf("未登记证书的 Agent 续期应返回 PERMISSION_DENIED，实际: %v", err)
	}

	// 已启用 mTLS 但 CA 不可用（另起一个无 CA 的服务实例）→ 503。
	noCA := newMTLSEnrollEnv(t, true, false)
	if _, err := noCA.svc.RenewCertificate(ctx, service.RenewCertificateInput{
		Agent:  &entity.Agent{ID: agent.ID, TenantID: 1, AgentName: agentName, CertFingerprint: renewed.CertFingerprint},
		CSRPEM: makeEnrollmentCSR(t, agentName).pem,
	}); apperr.CodeOf(err) != apperr.CodeCommonUnavailable {
		t.Fatalf("CA 不可用时续期应返回 COMMON_UNAVAILABLE，实际: %v", err)
	}
}

// TestTokenRegistrationRegression 覆盖 token 注册回归与 mTLS 未启用的错误语义。
func TestTokenRegistrationRegression(t *testing.T) {
	// 未启用 mTLS / 未配置 CA：token 流程必须完全不受影响。
	env := newMTLSEnrollEnv(t, false, false)
	ctx := context.Background()
	agentName := uniqueCode("token_regress")
	env.cleanupAgent(t, 1, agentName)

	// 1) mTLS 注册码在未启用 mTLS 时被拒绝，并给出可操作错误。
	if _, err := env.svc.CreateEnrollmentToken(ctx, service.CreateEnrollmentInput{
		TenantID: 1, AgentName: agentName, AuthType: entity.AgentAuthMTLS, TTL: 15 * time.Minute, Actor: testActor(),
	}); apperr.CodeOf(err) != apperr.CodeCommonUnavailable || !strings.Contains(err.Error(), "mtls_enabled") {
		t.Fatalf("未启用 mTLS 时签发 mtls 注册码应返回 503 并提示启用，实际: %v", err)
	}

	// 2) token 注册码正常签发与注册。
	enrollment := env.issueEnrollment(t, 1, agentName, entity.AgentAuthToken)
	// token 注册码若误带 csr_pem → 明确拒绝且不消耗注册码。
	if _, err := env.svc.Register(ctx, service.RegisterInput{
		EnrollmentToken: enrollment.EnrollmentToken, AgentName: agentName, CSRPEM: makeEnrollmentCSR(t, agentName).pem,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument || !strings.Contains(err.Error(), "token 模式") {
		t.Fatalf("token 注册码带 csr_pem 应返回 400 并说明，实际: %v", err)
	}
	result, err := env.svc.Register(ctx, service.RegisterInput{
		EnrollmentToken: enrollment.EnrollmentToken, AgentName: agentName, ImageVersion: "token-it",
	})
	if err != nil {
		t.Fatalf("token 注册失败（回归）: %v", err)
	}
	if result.AuthType != entity.AgentAuthToken || result.APIKey == "" || !strings.HasPrefix(result.APIKey, "agentak_") {
		t.Fatalf("token 注册应返回 agentak_ 前缀 API Key: %+v", result)
	}
	if result.ExpiresAt == nil || !result.ExpiresAt.After(time.Now()) {
		t.Fatalf("token 注册应返回未来的 expires_at: %v", result.ExpiresAt)
	}
	if result.CertificatePEM != "" || result.CertFingerprint != "" {
		t.Fatal("token 注册不得返回证书材料")
	}

	// 3) token 凭证认证保持可用，且不写入证书字段。
	authed, err := env.svc.AuthenticateAgent(ctx, result.APIKey)
	if err != nil {
		t.Fatalf("token 凭证认证失败（回归）: %v", err)
	}
	if authed.ID != result.AgentID || authed.AuthType != entity.AgentAuthToken {
		t.Fatalf("token 认证解析出的身份不正确: %+v", authed)
	}
	if authed.CertFingerprint != "" {
		t.Fatalf("token 注册不应登记证书指纹: %q", authed.CertFingerprint)
	}
}
