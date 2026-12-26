// Package agentca 实现机器面 Agent 客户端证书的内部签发 CA（16 §3.1/§4.1）。
//
// 设计要点：
//   - **CA 私钥只从文件/secret 挂载读取**：LoadFiles 接收证书与私钥路径，私钥不进入数据库、
//     不出现在配置文件正文、不写日志/审计；调用方只把签发结果（证书 PEM / 指纹 / 序列号）外发；
//   - **CSR 只采信公钥**：CSR 的 Subject/SAN/扩展一律不采纳，客户端证书 CN 固定为注册码绑定的
//     agent_name（16 §3.1：防止用 CSR 自报身份注册成其它 Agent）；
//   - **与机器面 TLS 校验 CA 共用**：服务端 `auth.agent.ca_cert_path` 既作为机器面
//     `ClientCAs` 的信任根，也作为本包的签发 CA 证书；`auth.agent.ca_key_path` 是它的私钥。
//     因此签发出的客户端证书能被 `agenttls.ServerTLSConfig` 的 RequireAndVerifyClientCert 直接校验；
//   - 仅用标准库（crypto/x509、crypto/tls），不引入额外 Go 依赖。
package agentca

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"
)

const (
	// DefaultValidity 是叶子证书默认有效期：约 1 年（16 §4.1 证书生命周期默认 1 年）。
	DefaultValidity = 365 * 24 * time.Hour
	// MinValidity / MaxValidity 是配置校验允许的有效期范围（防止误配成几秒或几十年）。
	MinValidity = time.Hour
	MaxValidity = 5 * 365 * 24 * time.Hour
	// clockSkewBackdate 容忍签发端与校验端的时钟偏差（NotBefore 回拨 5 分钟）。
	clockSkewBackdate = 5 * time.Minute
	// MaxCommonNameLength 是 CN 的属性长度上限（RFC 5280：ub-common-name = 64）。
	// 客户端证书 CN 固定为 agent_name，因此 mTLS 注册码的 agent_name 不得超过该长度。
	MaxCommonNameLength = 64
	// minRSABits 是最小 RSA 模长（拒绝 1024 位等弱密钥 CSR）。
	minRSABits = 2048
	// minECDSABits 是最小 ECDSA 曲线位数。
	minECDSABits = 256
)

// 哨兵错误：服务层据此把"CA 不可用"与"CSR 无效"映射成不同业务错误码。
var (
	// ErrInvalidCA 表示 CA 证书/私钥配置有问题（未配置、格式错误、不匹配、过期等）。
	ErrInvalidCA = errors.New("签发 CA 配置无效")
	// ErrInvalidCSR 表示客户端提交的 CSR 无效（PEM 格式、签名、公钥强度等）。
	ErrInvalidCSR = errors.New("CSR 无效")
)

// Issuer 是已加载的签发 CA。
type Issuer struct {
	cert  *x509.Certificate
	caPEM []byte
	key   crypto.Signer
}

// IssuedCert 是一次客户端证书签发的结果（私钥始终留在 Agent 侧，本包不接触私钥）。
type IssuedCert struct {
	// CertificatePEM 是签发的客户端证书（PEM）。
	CertificatePEM string
	// CACertificatePEM 是签发 CA 证书（PEM），Agent 用于校验后端服务端证书。
	CACertificatePEM string
	// Serial 是证书序列号（大写十六进制，无冒号），与 agents.cert_serial 同口径。
	Serial string
	// Fingerprint 是证书 SHA-256 指纹（小写十六进制、无冒号），与 agents.cert_fingerprint 同口径。
	Fingerprint string
	NotBefore   time.Time
	NotAfter    time.Time
}

// LoadFiles 从文件读取 CA 证书与私钥并校验二者匹配（仅从文件/secret 挂载读取）。
//
// 私钥文件权限不强制检查（secret 挂载可能是 0444/0400 或 tmpfs 0400），但错误信息只含路径
// 与解析原因，绝不包含私钥内容。
func LoadFiles(certPath, keyPath string) (*Issuer, error) {
	certPath = strings.TrimSpace(certPath)
	keyPath = strings.TrimSpace(keyPath)
	if certPath == "" || keyPath == "" {
		return nil, fmt.Errorf("%w: 未配置签发 CA（需要 auth.agent.ca_cert_path 与 auth.agent.ca_key_path）", ErrInvalidCA)
	}
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("%w: 读取 CA 证书失败（%s）: %v", ErrInvalidCA, certPath, err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("%w: 读取 CA 私钥失败（%s）: %v", ErrInvalidCA, keyPath, err)
	}
	return New(certPEM, keyPEM)
}

// New 从 PEM 字节加载 CA（测试与 LoadFiles 共用）。
//
// 校验：证书可解析、私钥与证书公钥匹配、证书是 CA（BasicConstraints CA=TRUE 且可 keyCertSign）、
// 当前时间在 CA 有效期内。任何一项失败都返回包装了 ErrInvalidCA 的错误。
// 返回的错误不会包含私钥内容（仅描述失败原因）。
func New(certPEM, keyPEM []byte) (*Issuer, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("%w: CA 证书不是合法 PEM 证书", ErrInvalidCA)
	}
	caCert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: 解析 CA 证书失败: %v", ErrInvalidCA, err)
	}
	if !caCert.IsCA {
		return nil, fmt.Errorf("%w: CA 证书缺少 BasicConstraints CA:TRUE", ErrInvalidCA)
	}
	if caCert.KeyUsage != 0 && caCert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, fmt.Errorf("%w: CA 证书缺少 keyCertSign KeyUsage", ErrInvalidCA)
	}
	// 用 tls.X509KeyPair 校验私钥与证书匹配，并统一支持 PKCS#1/PKCS#8/EC 私钥格式。
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("%w: CA 证书与私钥不匹配或私钥格式非法: %v", ErrInvalidCA, err)
	}
	signer, ok := pair.PrivateKey.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("%w: CA 私钥类型 %T 不支持签名", ErrInvalidCA, pair.PrivateKey)
	}
	now := time.Now()
	if now.Before(caCert.NotBefore) {
		return nil, fmt.Errorf("%w: CA 证书尚未生效（NotBefore=%s）", ErrInvalidCA, caCert.NotBefore.Format(time.RFC3339))
	}
	if !now.Before(caCert.NotAfter) {
		return nil, fmt.Errorf("%w: CA 证书已过期（NotAfter=%s）", ErrInvalidCA, caCert.NotAfter.Format(time.RFC3339))
	}
	return &Issuer{cert: caCert, caPEM: certPEM, key: signer}, nil
}

// CAPEM 返回签发 CA 证书 PEM（下发给 Agent 用于校验服务端证书）。
func (i *Issuer) CAPEM() string {
	if i == nil {
		return ""
	}
	return string(i.caPEM)
}

// NotAfter 返回 CA 证书的过期时间。
func (i *Issuer) NotAfter() time.Time {
	if i == nil || i.cert == nil {
		return time.Time{}
	}
	return i.cert.NotAfter
}

// ParseClientCSR 解析并校验 Agent 提交的 CSR（16 §3.1 第 2 步）。
//
// 校验项：
//   - 只允许恰好一个 PEM 块，类型为 CERTIFICATE REQUEST / NEW CERTIFICATE REQUEST；
//   - 能解析为 PKCS#10 且**自签名有效**（CheckSignature）；
//   - 公钥强度满足要求：RSA ≥ 2048、ECDSA ≥ 256、Ed25519；
//   - 不采信 CSR 的 Subject/SAN/扩展，调用方只使用其 PublicKey。
func ParseClientCSR(csrPEM string) (*x509.CertificateRequest, error) {
	raw := strings.TrimSpace(csrPEM)
	if raw == "" {
		return nil, fmt.Errorf("%w: csr_pem 不能为空", ErrInvalidCSR)
	}
	block, rest := pem.Decode([]byte(raw + "\n"))
	if block == nil {
		return nil, fmt.Errorf("%w: csr_pem 不是合法 PEM", ErrInvalidCSR)
	}
	switch block.Type {
	case "CERTIFICATE REQUEST", "NEW CERTIFICATE REQUEST":
	default:
		return nil, fmt.Errorf("%w: PEM 类型 %q 不是证书请求（期望 CERTIFICATE REQUEST）", ErrInvalidCSR, block.Type)
	}
	if next, _ := pem.Decode(rest); next != nil || strings.TrimSpace(string(rest)) != "" {
		return nil, fmt.Errorf("%w: csr_pem 只允许包含一个证书请求", ErrInvalidCSR)
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: 解析 CSR 失败: %v", ErrInvalidCSR, err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("%w: CSR 签名校验失败: %v", ErrInvalidCSR, err)
	}
	if err := checkPublicKey(csr.PublicKey); err != nil {
		return nil, err
	}
	return csr, nil
}

// checkPublicKey 校验 CSR 公钥类型与强度（弱密钥直接拒绝，避免签发不可接受的客户端证书）。
func checkPublicKey(publicKey any) error {
	switch pub := publicKey.(type) {
	case *rsa.PublicKey:
		if pub == nil || pub.N == nil {
			return fmt.Errorf("%w: CSR 公钥为空", ErrInvalidCSR)
		}
		if pub.N.BitLen() < minRSABits {
			return fmt.Errorf("%w: RSA 公钥至少 %d 位（当前 %d 位）", ErrInvalidCSR, minRSABits, pub.N.BitLen())
		}
		if pub.E < 3 || pub.E%2 == 0 {
			return fmt.Errorf("%w: RSA 公钥指数非法", ErrInvalidCSR)
		}
		return nil
	case *ecdsa.PublicKey:
		if pub == nil || pub.Curve == nil {
			return fmt.Errorf("%w: CSR 公钥为空", ErrInvalidCSR)
		}
		if pub.Curve.Params().BitSize < minECDSABits {
			return fmt.Errorf("%w: ECDSA 曲线至少 %d 位（当前 %d 位）", ErrInvalidCSR, minECDSABits, pub.Curve.Params().BitSize)
		}
		return nil
	case ed25519.PublicKey:
		if len(pub) != ed25519.PublicKeySize {
			return fmt.Errorf("%w: Ed25519 公钥长度非法", ErrInvalidCSR)
		}
		return nil
	default:
		return fmt.Errorf("%w: 不支持的 CSR 公钥类型 %T（仅支持 RSA≥2048 / ECDSA≥256 / Ed25519）", ErrInvalidCSR, publicKey)
	}
}

// SignClientCert 用签发 CA 为 CSR 签发客户端证书（16 §3.1/§4.1）。
//
//   - CN 固定为 agentName（CSR 的 Subject/SAN 一律忽略，防止自报身份）；
//   - KeyUsage 仅 digitalSignature，ExtKeyUsage 仅 clientAuth，BasicConstraints CA=FALSE；
//   - NotBefore 回拨 5 分钟容忍时钟偏差；NotAfter = now + validity，但不超过 CA 的 NotAfter；
//   - 序列号为 128 位随机正整数（每个证书唯一；不依赖可预测的递增序列）；
//   - validity <= 0 时使用 DefaultValidity（约 1 年）。
func (i *Issuer) SignClientCert(csr *x509.CertificateRequest, agentName string, validity time.Duration, now time.Time) (*IssuedCert, error) {
	if i == nil || i.cert == nil || i.key == nil {
		return nil, fmt.Errorf("%w: 签发 CA 未加载", ErrInvalidCA)
	}
	if csr == nil {
		return nil, fmt.Errorf("%w: CSR 为空", ErrInvalidCSR)
	}
	if err := checkPublicKey(csr.PublicKey); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(agentName)
	if name == "" {
		return nil, fmt.Errorf("%w: agent_name 不能为空（证书 CN 必须绑定已注册的 Agent 名称）", ErrInvalidCSR)
	}
	if len(name) > MaxCommonNameLength {
		return nil, fmt.Errorf("%w: agent_name 超过 %d 字节，无法写入证书 CN", ErrInvalidCSR, MaxCommonNameLength)
	}
	if strings.ContainsAny(name, "\x00\r\n") {
		return nil, fmt.Errorf("%w: agent_name 含非法控制字符", ErrInvalidCSR)
	}
	if validity <= 0 {
		validity = DefaultValidity
	}
	if validity < MinValidity || validity > MaxValidity {
		return nil, fmt.Errorf("%w: 证书有效期 %s 超出允许范围 [%s, %s]", ErrInvalidCA, validity, MinValidity, MaxValidity)
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	if now.Before(i.cert.NotBefore) {
		return nil, fmt.Errorf("%w: CA 证书尚未生效", ErrInvalidCA)
	}
	if !now.Before(i.cert.NotAfter) {
		return nil, fmt.Errorf("%w: CA 证书已过期，不能继续签发", ErrInvalidCA)
	}

	notBefore := now.Add(-clockSkewBackdate).Truncate(time.Second)
	if notBefore.Before(i.cert.NotBefore) {
		notBefore = i.cert.NotBefore.UTC()
	}
	notAfter := now.Add(validity).Truncate(time.Second)
	if notAfter.After(i.cert.NotAfter) {
		// 叶子证书不得比签发 CA 活得更久（否则 Agent 会在 CA 过期后才失效，排障困难）。
		notAfter = i.cert.NotAfter.UTC()
	}
	if !notAfter.After(notBefore) {
		return nil, fmt.Errorf("%w: CA 剩余有效期不足以签发客户端证书", ErrInvalidCA)
	}

	serial, err := randomSerial()
	if err != nil {
		return nil, fmt.Errorf("生成证书序列号失败: %w", err)
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name, Organization: []string{"DGP Agent"}},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
	}
	if len(i.cert.SubjectKeyId) > 0 {
		template.AuthorityKeyId = i.cert.SubjectKeyId
	}
	der, err := x509.CreateCertificate(rand.Reader, template, i.cert, csr.PublicKey, i.key)
	if err != nil {
		return nil, fmt.Errorf("签发客户端证书失败: %w", err)
	}
	issued, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("回读已签发证书失败: %w", err)
	}
	sum := sha256.Sum256(der)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	caPEM := i.caPEM
	if len(caPEM) == 0 || caPEM[len(caPEM)-1] != '\n' {
		caPEM = append(append([]byte{}, caPEM...), '\n')
	}
	return &IssuedCert{
		CertificatePEM:   string(certPEM),
		CACertificatePEM: string(caPEM),
		Serial:           strings.ToUpper(issued.SerialNumber.Text(16)),
		Fingerprint:      hex.EncodeToString(sum[:]),
		NotBefore:        issued.NotBefore,
		NotAfter:         issued.NotAfter,
	}, nil
}

// IssueClientCert 是"解析 CSR + 签发"的便捷入口（注册/续期共用）。
func (i *Issuer) IssueClientCert(csrPEM, agentName string, validity time.Duration) (*IssuedCert, error) {
	csr, err := ParseClientCSR(csrPEM)
	if err != nil {
		return nil, err
	}
	return i.SignClientCert(csr, agentName, validity, time.Now())
}

// randomSerial 生成 128 位随机正整数序列号（RFC 5280 序列号 ≤ 20 字节）。
func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	for attempt := 0; attempt < 8; attempt++ {
		serial, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return nil, err
		}
		if serial.Sign() > 0 {
			return serial, nil
		}
	}
	return nil, errors.New("无法生成非零随机序列号")
}
