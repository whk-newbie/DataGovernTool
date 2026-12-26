package service

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/agentca"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
)

// testServiceLogger 返回丢弃输出的测试日志器。
func testServiceLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// writeServiceTestCA 在临时目录生成一套 ECDSA CA 证书/私钥文件，返回路径（测试用）。
func writeServiceTestCA(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成 CA 私钥失败: %v", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "DGP-Agent-Test-CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("生成 CA 证书失败: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("编码 CA 私钥失败: %v", err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "ca.crt")
	keyPath := filepath.Join(dir, "ca.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatalf("写入 CA 证书失败: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("写入 CA 私钥失败: %v", err)
	}
	return certPath, keyPath
}

// mtlsAuthConfig 构造启用 mTLS 且 CA 可用的测试配置。
func mtlsAuthConfig(t *testing.T) config.AuthConfig {
	t.Helper()
	certPath, keyPath := writeServiceTestCA(t)
	return config.AuthConfig{Agent: config.AgentAuthConfig{
		MTLSEnabled:   true,
		CACertPath:    certPath,
		CAKeyPath:     keyPath,
		CertValidity:  agentca.DefaultValidity,
		TokenTTL:      time.Hour,
		EnrollmentTTL: 15 * time.Minute,
	}}
}

func TestCreateEnrollmentTokenMTLSRequiresCA(t *testing.T) {
	// 1) 未配置 CA：给出可操作错误（不触达数据库）。
	svc := NewAgentAuthService(nil, nil, nil, config.AuthConfig{Agent: config.AgentAuthConfig{MTLSEnabled: true}}, testServiceLogger())
	_, err := svc.CreateEnrollmentToken(t.Context(), CreateEnrollmentInput{
		TenantID: 1, AgentName: "agent-1", AuthType: entity.AgentAuthMTLS,
	})
	if apperr.CodeOf(err) != apperr.CodeCommonUnavailable {
		t.Fatalf("CA 未配置应以 COMMON_UNAVAILABLE 拒绝，实际: %v", err)
	}
	if !strings.Contains(apperr.MessageOf(err), "内部签发 CA") || !strings.Contains(apperr.MessageOf(err), "ca_cert_path") {
		t.Fatalf("错误信息应包含可操作的配置项提示: %s", apperr.MessageOf(err))
	}

	// 2) CA 已配置但 mtls_enabled=false：明确提示先启用 mTLS。
	cfg := mtlsAuthConfig(t)
	cfg.Agent.MTLSEnabled = false
	svc = NewAgentAuthService(nil, nil, nil, cfg, testServiceLogger())
	_, err = svc.CreateEnrollmentToken(t.Context(), CreateEnrollmentInput{
		TenantID: 1, AgentName: "agent-1", AuthType: entity.AgentAuthMTLS,
	})
	if apperr.CodeOf(err) != apperr.CodeCommonUnavailable {
		t.Fatalf("mtls_enabled=false 应以 COMMON_UNAVAILABLE 拒绝，实际: %v", err)
	}
	if !strings.Contains(apperr.MessageOf(err), "mTLS 入网未启用") || !strings.Contains(apperr.MessageOf(err), "mtls_enabled") {
		t.Fatalf("错误信息应提示启用 mtls_enabled: %s", apperr.MessageOf(err))
	}
}

func TestCreateEnrollmentTokenMTLSRejectsLongAgentName(t *testing.T) {
	svc := NewAgentAuthService(nil, nil, nil, mtlsAuthConfig(t), testServiceLogger())
	// 超长名称在触达数据库前被拒绝（证书 CN 上限 64 字节）。
	_, err := svc.CreateEnrollmentToken(t.Context(), CreateEnrollmentInput{
		TenantID: 1, AgentName: strings.Repeat("a", 65), AuthType: entity.AgentAuthMTLS,
	})
	if apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument || !strings.Contains(apperr.MessageOf(err), "64") {
		t.Fatalf("超长 agent_name 应以 400 拒绝并说明 64 字节限制，实际: %v", err)
	}

	// auth_type 非法 / agent_name 为空仍保持原有校验。
	if _, err := svc.CreateEnrollmentToken(t.Context(), CreateEnrollmentInput{
		TenantID: 1, AgentName: "agent-1", AuthType: "bogus",
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("非法 auth_type 应被拒，实际: %v", err)
	}
	if _, err := svc.CreateEnrollmentToken(t.Context(), CreateEnrollmentInput{
		TenantID: 1, AgentName: "   ", AuthType: entity.AgentAuthMTLS,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("空 agent_name 应被拒，实际: %v", err)
	}
}

func TestEnsureIssuerLoadsConfiguredCA(t *testing.T) {
	svc := NewAgentAuthService(nil, nil, nil, mtlsAuthConfig(t), testServiceLogger())
	issuer, err := svc.ensureIssuer()
	if err != nil {
		t.Fatalf("CA 配置齐备时应可加载: %v", err)
	}
	if issuer == nil || issuer.CAPEM() == "" {
		t.Fatal("签发 CA 应返回 CA 证书 PEM")
	}
	if svc.certValidity() != agentca.DefaultValidity {
		t.Fatalf("默认证书有效期应为 1 年，实际 %s", svc.certValidity())
	}

	// CA 文件损坏：加载失败但构造不 panic；mTLS 操作报可操作错误。
	badCert, badKey := t.TempDir()+"/bad.crt", t.TempDir()+"/bad.key"
	if err := os.WriteFile(badCert, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badKey, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := NewAgentAuthService(nil, nil, nil, config.AuthConfig{Agent: config.AgentAuthConfig{
		MTLSEnabled: true, CACertPath: badCert, CAKeyPath: badKey,
	}}, testServiceLogger())
	if _, err := bad.ensureIssuer(); apperr.CodeOf(err) != apperr.CodeCommonUnavailable {
		t.Fatalf("损坏的 CA 应以 COMMON_UNAVAILABLE 拒绝，实际: %v", err)
	}
}

func TestRegisterRejectsInvalidCSRBeforeDB(t *testing.T) {
	// pool 为 nil：任何触达数据库的路径都会 panic；本用例验证无效 CSR 在事务前就被拒绝。
	svc := NewAgentAuthService(nil, nil, nil, mtlsAuthConfig(t), testServiceLogger())
	token := enrollmentPrefix + strings.Repeat("A", 40)

	cases := []struct {
		name string
		csr  string
	}{
		{"非 PEM", "not-a-csr"},
		{"截断的 PEM", "-----BEGIN CERTIFICATE REQUEST-----\nAAAA\n-----END CERTIFICATE REQUEST-----"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Register(t.Context(), RegisterInput{EnrollmentToken: token, CSRPEM: tc.csr})
			if apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
				t.Fatalf("无效 CSR 应返回 400，实际: %v", err)
			}
		})
	}

	// 注册码本身格式非法 → 401（也在事务前）。带 enroll_ 前缀的注册码需要查库校验，不在此列。
	for _, bad := range []string{"", "agentak_not_enroll", "enroll"} {
		_, err := svc.Register(t.Context(), RegisterInput{EnrollmentToken: bad, CSRPEM: "x"})
		if apperr.CodeOf(err) != apperr.CodeAgentUnauthorized {
			t.Fatalf("注册码 %q 应返回 401，实际: %v", bad, err)
		}
	}
}

func TestRenewCertificatePreconditions(t *testing.T) {
	svc := NewAgentAuthService(nil, nil, nil, mtlsAuthConfig(t), testServiceLogger())
	validCSR := "-----BEGIN CERTIFICATE REQUEST-----\nAAAA\n-----END CERTIFICATE REQUEST-----"

	// 缺少身份。
	if _, err := svc.RenewCertificate(t.Context(), RenewCertificateInput{CSRPEM: validCSR}); apperr.CodeOf(err) != apperr.CodeAgentUnauthorized {
		t.Fatalf("缺少身份应返回 AGENT_AUTH_UNAUTHORIZED，实际: %v", err)
	}
	// 已吊销。
	revokedAt := time.Now()
	if _, err := svc.RenewCertificate(t.Context(), RenewCertificateInput{
		Agent:  &entity.Agent{ID: 1, TenantID: 1, AgentName: "a", CertFingerprint: strings.Repeat("a", 64), RevokedAt: &revokedAt},
		CSRPEM: validCSR,
	}); apperr.CodeOf(err) != apperr.CodeAgentRevoked {
		t.Fatalf("已吊销 Agent 不得续期，实际: %v", err)
	}
	// 未登记证书。
	if _, err := svc.RenewCertificate(t.Context(), RenewCertificateInput{
		Agent:  &entity.Agent{ID: 1, TenantID: 1, AgentName: "a"},
		CSRPEM: validCSR,
	}); apperr.CodeOf(err) != apperr.CodePermissionDenied {
		t.Fatalf("未登记证书不得续期，实际: %v", err)
	}
	// 无效 CSR（在触达数据库前被拒绝）。
	if _, err := svc.RenewCertificate(t.Context(), RenewCertificateInput{
		Agent:  &entity.Agent{ID: 1, TenantID: 1, AgentName: "a", CertFingerprint: strings.Repeat("a", 64)},
		CSRPEM: validCSR,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("无效 CSR 应返回 400，实际: %v", err)
	}
	// CA 未配置（CSR 合法时）→ 503。用真实 CSR 验证。
	realCSR := serviceTestCSR(t)
	noCA := NewAgentAuthService(nil, nil, nil, config.AuthConfig{Agent: config.AgentAuthConfig{
		MTLSEnabled:  true,
		CertValidity: time.Hour,
	}}, testServiceLogger())
	if _, err := noCA.RenewCertificate(t.Context(), RenewCertificateInput{
		Agent:  &entity.Agent{ID: 1, TenantID: 1, AgentName: "a", CertFingerprint: strings.Repeat("a", 64)},
		CSRPEM: realCSR,
	}); apperr.CodeOf(err) != apperr.CodeCommonUnavailable {
		t.Fatalf("CA 不可用应返回 COMMON_UNAVAILABLE，实际: %v", err)
	}
}

// serviceTestCSR 生成一个合法 CSR（ECDSA P-256）。
func serviceTestCSR(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: "agent-self"},
	}, key)
	if err != nil {
		t.Fatalf("生成 CSR 失败: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}
