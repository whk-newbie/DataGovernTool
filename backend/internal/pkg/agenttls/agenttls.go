// Package agenttls 提供机器面（/agent/v1/*）的 mTLS 服务端配置（16 §4.1/§4.2）。
//
// 设计要点：
//   - **主方案 mTLS**（16 §S-2）：Agent 用客户端证书证明身份，TLS 层完成链校验与有效期校验
//     （RequireAndVerifyClientCert），应用层只做"证书指纹 → Agent 身份"的绑定解析；
//   - **备选 per-agent token**：轻量场景（本地调试、桌面运行时）仍可走 Bearer token，
//     是否允许由 `auth.agent.mtls_enabled` 决定：开启 mTLS 后 token 回退默认关闭（fail-closed）；
//   - 机器面与用户面**分开监听**：本包的 TLS 监听供 Agent 直连（如 :8443），
//     用户面（:8080）继续由 nginx 前置，两者不共用监听，避免浏览器被迫出示客户端证书。
package agenttls

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

// Config 是机器面 TLS 监听参数。
type Config struct {
	// CAFile 是签发 Agent 客户端证书的 CA 证书（PEM）；为空表示不启用 mTLS。
	CAFile string `yaml:"ca_file"`
	// CertFile/KeyFile 是本服务的服务端证书（Agent 用于校验服务端身份）。
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
	// MinVersion 允许的最低 TLS 版本（默认 TLS 1.2；24 §四要求）。
	MinVersion uint16 `yaml:"min_version"`
	// OptionalClientCert 为 true 时"客户端证书可选"（用于过渡期：无证书走 token 回退）。
	OptionalClientCert bool `yaml:"optional_client_cert"`
}

// Enabled 判断是否具备启用 mTLS 的最小配置。
func (c Config) Enabled() bool {
	return strings.TrimSpace(c.CAFile) != "" && strings.TrimSpace(c.CertFile) != "" && strings.TrimSpace(c.KeyFile) != ""
}

// ServerTLSConfig 构建机器面监听所需的 *tls.Config。
//
// 默认 **RequireAndVerifyClientCert**（16 §4.1）：无证书/证书不可信直接在握手阶段失败，
// 不进入应用层（避免"无证书被当成匿名 Agent"这类降级）。
func ServerTLSConfig(cfg Config) (*tls.Config, error) {
	if !cfg.Enabled() {
		return nil, fmt.Errorf("机器面 mTLS 配置不完整：需要 ca_file/cert_file/key_file")
	}
	caPEM, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("读取 CA 证书失败: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("CA 证书解析失败（PEM 格式不正确）: %s", cfg.CAFile)
	}
	cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("加载服务端证书失败: %w", err)
	}
	minVersion := cfg.MinVersion
	if minVersion == 0 {
		minVersion = tls.VersionTLS12
	}
	clientAuth := tls.RequireAndVerifyClientCert
	if cfg.OptionalClientCert {
		clientAuth = tls.VerifyClientCertIfGiven
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientCAs:    pool,
		ClientAuth:   clientAuth,
		MinVersion:   minVersion,
	}, nil
}

// Fingerprint 计算证书的 SHA-256 指纹（小写十六进制、无冒号）。
//
// 与 16 §三 `agents.cert_fingerprint` 口径一致，也与
// `openssl x509 -noout -fingerprint -sha256` 输出去掉冒号后小写等价。
func Fingerprint(cert *x509.Certificate) string {
	if cert == nil {
		return ""
	}
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}
