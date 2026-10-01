// Package agenttls 的 mTLS 真实握手测试（16 §4.1）。
//
// 用 Go 标准库自签 CA/服务端/客户端证书，**真实完成 TLS 握手**验证：
//   ① 带合法客户端证书 → 通过并要求应用层按指纹解析身份；
//   ② 无客户端证书 → 握手阶段即失败（RequireAndVerifyClientCert，不允许匿名降级）；
//   ③ 由其它 CA 签发的客户端证书 → 握手失败（链校验生效）；
//   ④ 指纹口径与 openssl 输出去冒号小写等价（SHA-256）。
package agenttls_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/agenttls"
)

// testPKI 是一次测试用的证书材料。
type testPKI struct {
	caCert     *x509.Certificate
	caKey      *ecdsa.PrivateKey
	serverCert tls.Certificate
	clientCert tls.Certificate
	otherCert  tls.Certificate // 由另一个 CA 签发（用于链校验反例）
	dir        string
}

// newTestPKI 生成 CA + 服务端 + 客户端证书并落盘（agenttls.ServerTLSConfig 需要文件路径）。
func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	dir := t.TempDir()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成 CA 私钥失败: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "DGP-Test-CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("签发 CA 失败: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("解析 CA 失败: %v", err)
	}

	writePEM(t, filepath.Join(dir, "ca.crt"), "CERTIFICATE", caDER)

	serverCert := issueCert(t, dir, "server", caCert, caKey, 11, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, true)
	clientCert := issueCert(t, dir, "client", caCert, caKey, 12, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, false)

	// 另一套 CA + 客户端证书（反例）。
	otherCAKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	otherCATmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "Other-CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true,
	}
	otherCADER, _ := x509.CreateCertificate(rand.Reader, otherCATmpl, otherCATmpl, &otherCAKey.PublicKey, otherCAKey)
	otherCACert, _ := x509.ParseCertificate(otherCADER)
	otherCert := issueCert(t, dir, "other-client", otherCACert, otherCAKey, 13, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, false)

	return &testPKI{
		caCert: caCert, caKey: caKey, serverCert: serverCert, clientCert: clientCert,
		otherCert: otherCert, dir: dir,
	}
}

// issueCert 签发一张叶子证书并落盘（返回 tls.Certificate）。
func issueCert(t *testing.T, dir, name string, ca *x509.Certificate, caKey *ecdsa.PrivateKey,
	serial int64, usages []x509.ExtKeyUsage, isServer bool) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成 %s 私钥失败: %v", name, err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  usages,
	}
	if isServer {
		tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		tmpl.DNSNames = []string{"localhost"}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("签发 %s 失败: %v", name, err)
	}
	certPath := filepath.Join(dir, name+".crt")
	keyPath := filepath.Join(dir, name+".key")
	writePEM(t, certPath, "CERTIFICATE", der)
	keyDER, _ := x509.MarshalECPrivateKey(key)
	writePEM(t, keyPath, "EC PRIVATE KEY", keyDER)
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatalf("加载 %s 证书失败: %v", name, err)
	}
	return pair
}

// writePEM 写 PEM 文件。
func writePEM(t *testing.T, path, blockType string, der []byte) {
	t.Helper()
	data := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("写入 %s 失败: %v", path, err)
	}
}

// TestMutualTLSHandshake 验证三种客户端场景（合法 / 无证书 / 其它 CA 签发）。
func TestMutualTLSHandshake(t *testing.T) {
	pki := newTestPKI(t)
	cfg := agenttls.Config{
		CAFile:   filepath.Join(pki.dir, "ca.crt"),
		CertFile: filepath.Join(pki.dir, "server.crt"),
		KeyFile:  filepath.Join(pki.dir, "server.key"),
	}
	tlsConfig, err := agenttls.ServerTLSConfig(cfg)
	if err != nil {
		t.Fatalf("构建服务端 TLS 配置失败: %v", err)
	}
	if tlsConfig.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatalf("默认必须是 RequireAndVerifyClientCert，实际 %v", tlsConfig.ClientAuth)
	}

	var seenFingerprint string
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			sum := sha256.Sum256(r.TLS.PeerCertificates[0].Raw)
			seenFingerprint = hex.EncodeToString(sum[:])
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	server.TLS = tlsConfig
	server.StartTLS()
	defer server.Close()

	// ① 合法客户端证书 → 200，且服务端能取到与 agenttls.Fingerprint 一致的指纹。
	clientTLS := &tls.Config{
		Certificates: []tls.Certificate{pki.clientCert},
		RootCAs:      poolWith(t, filepath.Join(pki.dir, "ca.crt")),
		ServerName:   "localhost",
		MinVersion:   tls.VersionTLS12,
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: clientTLS}}
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("带证书的客户端应握手成功，实际: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", resp.StatusCode)
	}
	leaf, err := x509.ParseCertificate(pki.clientCert.Certificate[0])
	if err != nil {
		t.Fatalf("解析客户端证书失败: %v", err)
	}
	if seenFingerprint != agenttls.Fingerprint(leaf) {
		t.Fatalf("服务端取到的指纹与 agenttls.Fingerprint 不一致：%s vs %s",
			seenFingerprint, agenttls.Fingerprint(leaf))
	}
	if len(seenFingerprint) != 64 {
		t.Fatalf("指纹应为 64 位十六进制（与 agents.cert_fingerprint 同口径），实际 %d", len(seenFingerprint))
	}

	// ② 无客户端证书 → 握手失败（不允许匿名）。
	anon := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: poolWith(t, filepath.Join(pki.dir, "ca.crt")), ServerName: "localhost",
	}}}
	if _, err := anon.Get(server.URL); err == nil {
		t.Fatal("无客户端证书的请求必须握手失败（RequireAndVerifyClientCert）")
	}

	// ③ 其它 CA 签发的客户端证书 → 握手失败（链校验生效）。
	foreign := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		Certificates: []tls.Certificate{pki.otherCert},
		RootCAs:      poolWith(t, filepath.Join(pki.dir, "ca.crt")), ServerName: "localhost",
	}}}
	if _, err := foreign.Get(server.URL); err == nil {
		t.Fatal("非本 CA 签发的客户端证书必须被拒绝")
	}
}

// TestServerTLSConfigRequiresMaterial 验证配置不完整时明确报错（不静默降级）。
func TestServerTLSConfigRequiresMaterial(t *testing.T) {
	if _, err := agenttls.ServerTLSConfig(agenttls.Config{}); err == nil {
		t.Fatal("缺少 CA/证书时应返回错误，避免静默以明文暴露机器面")
	}
	if _, err := agenttls.ServerTLSConfig(agenttls.Config{
		CAFile: "/nonexistent/ca.crt", CertFile: "/nonexistent/s.crt", KeyFile: "/nonexistent/s.key",
	}); err == nil {
		t.Fatal("CA 文件不存在时应返回错误")
	}
}

// TestOptionalClientCert 验证过渡期策略（VerifyClientCertIfGiven）。
func TestOptionalClientCert(t *testing.T) {
	pki := newTestPKI(t)
	tlsConfig, err := agenttls.ServerTLSConfig(agenttls.Config{
		CAFile:             filepath.Join(pki.dir, "ca.crt"),
		CertFile:           filepath.Join(pki.dir, "server.crt"),
		KeyFile:            filepath.Join(pki.dir, "server.key"),
		OptionalClientCert: true,
	})
	if err != nil {
		t.Fatalf("构建失败: %v", err)
	}
	if tlsConfig.ClientAuth != tls.VerifyClientCertIfGiven {
		t.Fatalf("过渡期策略应为 VerifyClientCertIfGiven，实际 %v", tlsConfig.ClientAuth)
	}
}

// poolWith 读取 CA 文件构造证书池。
func poolWith(t *testing.T, caFile string) *x509.CertPool {
	t.Helper()
	data, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatalf("读取 CA 失败: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		t.Fatal("CA PEM 解析失败")
	}
	return pool
}
