package agentca

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testCA 是测试用签发 CA（ECDSA P-256，签发快；私钥仅存在于测试进程内）。
type testCA struct {
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	certPEM []byte
	keyPEM  []byte
}

func newTestCA(t *testing.T, notBefore, notAfter time.Time) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成 CA 私钥失败: %v", err)
	}
	ski := sha256.Sum256([]byte("test-ca-" + notAfter.String()))
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "DGP-Agent-Test-CA", Organization: []string{"DataGovernance"}},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		SubjectKeyId:          ski[:20],
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("生成 CA 证书失败: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("解析 CA 证书失败: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("编码 CA 私钥失败: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return &testCA{cert: cert, key: key, certPEM: certPEM, keyPEM: keyPEM}
}

func (ca *testCA) writeFiles(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	certPath := filepath.Join(dir, "ca.crt")
	keyPath := filepath.Join(dir, "ca.key")
	if err := os.WriteFile(certPath, ca.certPEM, 0o644); err != nil {
		t.Fatalf("写入 CA 证书失败: %v", err)
	}
	if err := os.WriteFile(keyPath, ca.keyPEM, 0o600); err != nil {
		t.Fatalf("写入 CA 私钥失败: %v", err)
	}
	return certPath, keyPath
}

func (ca *testCA) issuer(t *testing.T) *Issuer {
	t.Helper()
	certPath, keyPath := ca.writeFiles(t)
	issuer, err := LoadFiles(certPath, keyPath)
	if err != nil {
		t.Fatalf("加载测试 CA 失败: %v", err)
	}
	return issuer
}

// csrPEM 用给定私钥签发一份 CSR（CSR 只能自签）。
func csrPEM(t *testing.T, key crypto.Signer, template *x509.CertificateRequest) string {
	t.Helper()
	if template == nil {
		template = &x509.CertificateRequest{Subject: pkix.Name{CommonName: "requested-name"}}
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, template, key)
	if err != nil {
		t.Fatalf("生成 CSR 失败: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

func newEd25519Key(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成 Ed25519 私钥失败: %v", err)
	}
	return key
}

func newECKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成 ECDSA 私钥失败: %v", err)
	}
	return key
}

func newRSAKey(t *testing.T, bits int) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatalf("生成 RSA 私钥失败: %v", err)
	}
	return key
}

func TestLoadFilesAndIssueClientCert(t *testing.T) {
	now := time.Now()
	ca := newTestCA(t, now.Add(-time.Hour), now.Add(10*365*24*time.Hour))
	issuer := ca.issuer(t)
	if issuer.CAPEM() != string(ca.certPEM) {
		t.Fatal("CAPEM 应与加载的 CA 证书 PEM 一致")
	}
	if !issuer.NotAfter().Equal(ca.cert.NotAfter) {
		t.Fatalf("NotAfter 不一致: %v != %v", issuer.NotAfter(), ca.cert.NotAfter)
	}

	agentKey := newECKey(t)
	// CSR 里故意填成另一个身份（CN/SAN/OU），服务端必须一律忽略，CN 固定为注册码绑定的 agent_name。
	requested := &x509.CertificateRequest{
		Subject:        pkix.Name{CommonName: "evil-admin", Organization: []string{"Attacker"}, OrganizationalUnit: []string{"ops"}},
		DNSNames:       []string{"evil.example.com"},
		EmailAddresses: []string{"evil@example.com"},
	}
	csr := csrPEM(t, agentKey, requested)
	csrParsed, err := ParseClientCSR(csr)
	if err != nil {
		t.Fatalf("解析合法 CSR 失败: %v", err)
	}
	issued, err := issuer.SignClientCert(csrParsed, "mtls-agent", DefaultValidity, now)
	if err != nil {
		t.Fatalf("签发客户端证书失败: %v", err)
	}

	leaf, err := parseCertPEM(issued.CertificatePEM)
	if err != nil {
		t.Fatalf("解析签发证书失败: %v", err)
	}
	if leaf.Subject.CommonName != "mtls-agent" {
		t.Fatalf("CN 必须固定为注册码绑定的 agent_name，实际 %q", leaf.Subject.CommonName)
	}
	if len(leaf.Subject.Organization) != 1 || leaf.Subject.Organization[0] != "DGP Agent" {
		t.Fatalf("Subject O 应为固定的 DGP Agent，实际 %v", leaf.Subject.Organization)
	}
	if len(leaf.Subject.OrganizationalUnit) != 0 {
		t.Fatalf("不得继承 CSR 的 OU: %v", leaf.Subject.OrganizationalUnit)
	}
	if len(leaf.DNSNames) != 0 || len(leaf.EmailAddresses) != 0 || len(leaf.IPAddresses) != 0 || len(leaf.URIs) != 0 {
		t.Fatalf("不得继承 CSR 的 SAN/Email: dns=%v email=%v ip=%v uri=%v",
			leaf.DNSNames, leaf.EmailAddresses, leaf.IPAddresses, leaf.URIs)
	}
	if leaf.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Fatalf("KeyUsage 应仅 digitalSignature，实际 %v", leaf.KeyUsage)
	}
	if len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Fatalf("ExtKeyUsage 应仅 clientAuth，实际 %v", leaf.ExtKeyUsage)
	}
	if !leaf.BasicConstraintsValid || leaf.IsCA {
		t.Fatalf("BasicConstraints 应为 CA=false 且存在: valid=%v isCA=%v", leaf.BasicConstraintsValid, leaf.IsCA)
	}
	if leaf.SerialNumber == nil || leaf.SerialNumber.Sign() <= 0 {
		t.Fatal("序列号必须为正整数")
	}
	if issued.Serial != strings.ToUpper(leaf.SerialNumber.Text(16)) {
		t.Fatalf("Serial 口径不一致: %q vs %X", issued.Serial, leaf.SerialNumber)
	}
	sum := sha256.Sum256(leaf.Raw)
	if issued.Fingerprint != hex.EncodeToString(sum[:]) {
		t.Fatalf("指纹口径不一致: %q vs %x", issued.Fingerprint, sum)
	}
	if len(issued.Fingerprint) != 64 {
		t.Fatalf("指纹应为 64 位小写十六进制，实际 %q", issued.Fingerprint)
	}
	// NotAfter 约 1 年；NotBefore 回拨约 5 分钟（容忍时钟偏差）。
	if delta := issued.NotAfter.Sub(now); delta < DefaultValidity-time.Minute || delta > DefaultValidity+time.Minute {
		t.Fatalf("默认有效期应约 1 年，实际 %v", delta)
	}
	if delta := now.Sub(issued.NotBefore); delta < 4*time.Minute || delta > 6*time.Minute {
		t.Fatalf("NotBefore 应回拨约 5 分钟，实际 %v", delta)
	}
	if issued.CACertificatePEM != string(ca.certPEM) {
		t.Fatal("返回的 CA 证书 PEM 应与签发 CA 一致")
	}

	// 证书链校验：既能用本 CA 通过 clientAuth 校验，也必须被其它 CA 拒绝。
	rootPool := x509.NewCertPool()
	if !rootPool.AppendCertsFromPEM([]byte(issued.CACertificatePEM)) {
		t.Fatal("CA PEM 无法加入证书池")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: rootPool, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatalf("签发证书应能通过本 CA 的 clientAuth 校验: %v", err)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: rootPool, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err == nil {
		t.Fatal("客户端证书不应能用于 serverAuth")
	}
	otherCA := newTestCA(t, now.Add(-time.Hour), now.Add(24*time.Hour))
	otherPool := x509.NewCertPool()
	otherPool.AddCert(otherCA.cert)
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: otherPool, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err == nil {
		t.Fatal("由其它 CA 校验必须失败")
	}

	// 公钥来自 CSR（私钥始终留在 Agent 侧）。
	leafKey, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("叶子证书公钥类型应为 ECDSA，实际 %T", leaf.PublicKey)
	}
	if leafKey.X.Cmp(agentKey.PublicKey.X) != 0 || leafKey.Y.Cmp(agentKey.PublicKey.Y) != 0 {
		t.Fatal("叶子证书公钥必须来自 CSR")
	}
}

func TestIssueWithZeroValidityUsesDefault(t *testing.T) {
	now := time.Now()
	ca := newTestCA(t, now.Add(-time.Hour), now.Add(3*365*24*time.Hour))
	issuer := ca.issuer(t)
	csr := csrPEM(t, newEd25519Key(t), nil)
	issued, err := issuer.IssueClientCert(csr, "agent-default", 0)
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	if delta := issued.NotAfter.Sub(issued.NotBefore); delta < DefaultValidity-10*time.Minute || delta > DefaultValidity+10*time.Minute {
		t.Fatalf("validity=0 应使用 DefaultValidity（约 1 年），实际 %v", delta)
	}
}

func TestIssueCapsAtCAExpiry(t *testing.T) {
	now := time.Now()
	caExpiry := now.Add(30 * 24 * time.Hour)
	ca := newTestCA(t, now.Add(-time.Hour), caExpiry)
	issuer := ca.issuer(t)
	issued, err := issuer.IssueClientCert(csrPEM(t, newEd25519Key(t), nil), "agent-cap", DefaultValidity)
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	if !issued.NotAfter.Equal(caExpiry.UTC().Truncate(time.Second)) && issued.NotAfter.After(caExpiry) {
		t.Fatalf("叶子证书有效期不得超过 CA 剩余有效期: leaf=%v ca=%v", issued.NotAfter, caExpiry)
	}
	if issued.NotAfter.After(caExpiry) {
		t.Fatalf("NotAfter 超过 CA NotAfter: %v > %v", issued.NotAfter, caExpiry)
	}
}

func TestIssueSerialAndFingerprintUnique(t *testing.T) {
	now := time.Now()
	ca := newTestCA(t, now.Add(-time.Hour), now.Add(365*24*time.Hour))
	issuer := ca.issuer(t)
	csr := csrPEM(t, newECKey(t), nil)
	first, err := issuer.IssueClientCert(csr, "agent-1", DefaultValidity)
	if err != nil {
		t.Fatalf("第一次签发失败: %v", err)
	}
	second, err := issuer.IssueClientCert(csr, "agent-1", DefaultValidity)
	if err != nil {
		t.Fatalf("第二次签发失败: %v", err)
	}
	if first.Serial == second.Serial {
		t.Fatal("序列号必须随机且唯一（同一 CSR 两次签发不得复用序列号）")
	}
	if first.Fingerprint == second.Fingerprint {
		t.Fatal("同一 CSR 两次签发的证书指纹必须不同")
	}
	if first.CertificatePEM == second.CertificatePEM {
		t.Fatal("同一 CSR 两次签发的证书内容必须不同")
	}
}

func TestSignRejectsInvalidAgentNameAndValidity(t *testing.T) {
	now := time.Now()
	ca := newTestCA(t, now.Add(-time.Hour), now.Add(2*365*24*time.Hour))
	issuer := ca.issuer(t)
	csr, err := ParseClientCSR(csrPEM(t, newEd25519Key(t), nil))
	if err != nil {
		t.Fatalf("解析 CSR 失败: %v", err)
	}
	cases := []struct {
		name     string
		agent    string
		validity time.Duration
		wantErr  error
	}{
		{"空名称", "   ", DefaultValidity, ErrInvalidCSR},
		{"名称超长", strings.Repeat("a", MaxCommonNameLength+1), DefaultValidity, ErrInvalidCSR},
		{"名称含换行", "agent\ninjected", DefaultValidity, ErrInvalidCSR},
		{"有效期过短", "agent-1", time.Second, ErrInvalidCA},
		{"有效期过长", "agent-1", MaxValidity + time.Hour, ErrInvalidCA},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := issuer.SignClientCert(csr, tc.agent, tc.validity, now); !errors.Is(err, tc.wantErr) {
				t.Fatalf("期望 %v，实际 %v", tc.wantErr, err)
			}
		})
	}
	// 恰好 64 字节允许。
	if _, err := issuer.SignClientCert(csr, strings.Repeat("a", 64), DefaultValidity, now); err != nil {
		t.Fatalf("64 字节 CN 应允许: %v", err)
	}
}

func TestParseClientCSRSupportsECDSAAndEd25519(t *testing.T) {
	for _, key := range []crypto.Signer{newECKey(t), newEd25519Key(t), newRSAKey(t, 2048)} {
		if _, err := ParseClientCSR(csrPEM(t, key, nil)); err != nil {
			t.Fatalf("合法公钥 %T 的 CSR 应通过: %v", key.Public(), err)
		}
	}
}

func TestParseClientCSRRejectsInvalid(t *testing.T) {
	good := csrPEM(t, newEd25519Key(t), nil)
	goodBlock, _ := pem.Decode([]byte(good))

	// 篡改签名字节（取 DER 最后 1 字节翻转）。
	tampered := append([]byte{}, goodBlock.Bytes...)
	tampered[len(tampered)-1] ^= 0xFF
	tamperedPEM := string(pem.EncodeToMemory(&pem.Block{Type: goodBlock.Type, Bytes: tampered}))

	// 用 1024 位 RSA 生成的弱密钥 CSR。
	weakRSA, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("生成弱 RSA 私钥失败: %v", err)
	}
	weakPEM := csrPEM(t, weakRSA, nil)

	// P-224 弱曲线 CSR。
	p224Key, err := ecdsa.GenerateKey(elliptic.P224(), rand.Reader)
	if err != nil {
		t.Fatalf("生成 P-224 私钥失败: %v", err)
	}
	p224PEM := csrPEM(t, p224Key, nil)

	secondBlock := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not-a-cert")}))

	cases := []struct {
		name string
		raw  string
	}{
		{"空", ""},
		{"纯空白", "  \n\t "},
		{"非 PEM", "not a csr"},
		{"证书 PEM 冒充 CSR", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: goodBlock.Bytes}))},
		{"签名被篡改", tamperedPEM},
		{"RSA 1024 弱密钥", weakPEM},
		{"ECDSA P-224 弱曲线", p224PEM},
		{"多个 PEM 块", good + "\n" + secondBlock},
		{"尾部多余内容", good + "\ntrailing garbage"},
		{"请求体截断", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: goodBlock.Bytes[:len(goodBlock.Bytes)/2]}))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseClientCSR(tc.raw); !errors.Is(err, ErrInvalidCSR) {
				t.Fatalf("期望 ErrInvalidCSR，实际 %v", err)
			}
		})
	}
}

func TestLoadCARejectsInvalidMaterial(t *testing.T) {
	now := time.Now()
	ca := newTestCA(t, now.Add(-time.Hour), now.Add(time.Hour))
	other := newTestCA(t, now.Add(-time.Hour), now.Add(time.Hour))

	cases := []struct {
		name    string
		certPEM []byte
		keyPEM  []byte
		wantErr error
	}{
		{"证书非 PEM", []byte("garbage"), ca.keyPEM, ErrInvalidCA},
		{"证书空", nil, ca.keyPEM, ErrInvalidCA},
		{"私钥空", ca.certPEM, nil, ErrInvalidCA},
		{"证书与私钥不匹配", ca.certPEM, other.keyPEM, ErrInvalidCA},
		{"证书不是 CA", other.certPEM, other.keyPEM, ErrInvalidCA},
		{"私钥不是 PEM", ca.certPEM, []byte("garbage"), ErrInvalidCA},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			certPEM := tc.certPEM
			if tc.name == "证书不是 CA" {
				// 生成一张 CA:FALSE 的叶子证书配自己的私钥。
				leafKey := newECKey(t)
				leafTmpl := &x509.Certificate{
					SerialNumber: big.NewInt(9),
					Subject:      pkix.Name{CommonName: "not-a-ca"},
					NotBefore:    now.Add(-time.Hour),
					NotAfter:     now.Add(time.Hour),
					KeyUsage:     x509.KeyUsageDigitalSignature,
				}
				der, err := x509.CreateCertificate(rand.Reader, leafTmpl, leafTmpl, &leafKey.PublicKey, leafKey)
				if err != nil {
					t.Fatalf("生成非 CA 证书失败: %v", err)
				}
				certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
				keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
				if err != nil {
					t.Fatalf("编码私钥失败: %v", err)
				}
				tc.keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
			}
			if _, err := New(certPEM, tc.keyPEM); !errors.Is(err, tc.wantErr) {
				t.Fatalf("期望 %v，实际 %v", tc.wantErr, err)
			}
		})
	}

	// CA 已过期 / 尚未生效。
	for _, tc := range []struct {
		name string
		ca   *testCA
	}{
		{"CA 已过期", newTestCA(t, now.Add(-48*time.Hour), now.Add(-time.Hour))},
		{"CA 尚未生效", newTestCA(t, now.Add(time.Hour), now.Add(48*time.Hour))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.ca.certPEM, tc.ca.keyPEM); !errors.Is(err, ErrInvalidCA) {
				t.Fatalf("期望 ErrInvalidCA，实际 %v", err)
			}
		})
	}

	// 未配置路径 / 文件不存在。
	if _, err := LoadFiles("", ""); !errors.Is(err, ErrInvalidCA) {
		t.Fatalf("未配置 CA 应返回 ErrInvalidCA，实际 %v", err)
	}
	if _, err := LoadFiles(filepath.Join(t.TempDir(), "missing.crt"), filepath.Join(t.TempDir(), "missing.key")); !errors.Is(err, ErrInvalidCA) {
		t.Fatalf("文件缺失应返回 ErrInvalidCA，实际 %v", err)
	}

	// 错误信息不得泄漏私钥内容（只应含路径/原因）。
	keyPEM, _ := os.ReadFile(mustWrite(t, ca.keyPEM))
	if _, err := LoadFiles(filepath.Join(t.TempDir(), "missing.crt"), mustWrite(t, keyPEM)); err == nil || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Fatalf("错误信息不应包含私钥内容: %v", err)
	}
}

func TestSignWithNilIssuer(t *testing.T) {
	var issuer *Issuer
	csr, err := ParseClientCSR(csrPEM(t, newEd25519Key(t), nil))
	if err != nil {
		t.Fatalf("解析 CSR 失败: %v", err)
	}
	if _, err := issuer.SignClientCert(csr, "agent-1", DefaultValidity, time.Now()); !errors.Is(err, ErrInvalidCA) {
		t.Fatalf("nil CA 应返回 ErrInvalidCA，实际 %v", err)
	}
	if issuer.CAPEM() != "" || !issuer.NotAfter().IsZero() {
		t.Fatal("nil CA 的访问器应安全返回零值")
	}
}

func TestSignRejectsExpiredCA(t *testing.T) {
	now := time.Now()
	ca := newTestCA(t, now.Add(-time.Hour), now.Add(10*time.Minute))
	issuer := ca.issuer(t)
	csr, err := ParseClientCSR(csrPEM(t, newEd25519Key(t), nil))
	if err != nil {
		t.Fatalf("解析 CSR 失败: %v", err)
	}
	if _, err := issuer.SignClientCert(csr, "agent-1", DefaultValidity, now.Add(time.Hour)); !errors.Is(err, ErrInvalidCA) {
		t.Fatalf("CA 过期后签发应返回 ErrInvalidCA，实际 %v", err)
	}
}

// parseCertPEM 解析 PEM 证书。
func parseCertPEM(text string) (*x509.Certificate, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("不是 PEM")
	}
	return x509.ParseCertificate(block.Bytes)
}

// mustWrite 把内容写入临时文件并返回路径。
func mustWrite(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "material")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("写入临时文件失败: %v", err)
	}
	return path
}
