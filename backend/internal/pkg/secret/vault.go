package secret

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"
)

// Vault KV v2 接入（20 §七、24 §三/§十四）。
//
// 路径口径（KV v2）：
//
//	vault://<mount>/<path>#<field>  →  GET {address}/v1/<mount>/data/<path>
//	                                    取响应 JSON 的 data.data[<field>]（必须是字符串）
//
// 说明：
//   - <mount> 是 KV v2 挂载名（单段，如 secret）；<path> 是挂载内的 secret 路径（可多段，如 app/prod/target）；
//   - <field> 是 secret 内的字段名（如 password），不支持嵌套字段；
//   - 只读 string 值；缺失/非字符串/空字符串都给出明确错误；
//   - 响应体不进入错误信息；token 只放在请求头 X-Vault-Token，不出现在错误/日志/配置中；
//   - 不新增第三方依赖，使用 net/http。
const (
	defaultVaultTimeout   = 5 * time.Second
	maxVaultResponseBytes = 1 << 20 // 1 MiB：Vault secret 响应上限，防止异常大响应拖垮进程
	vaultTokenHeader      = "X-Vault-Token"
	vaultNamespaceHeader  = "X-Vault-Namespace"
)

// VaultConfig 是 Vault KV v2 客户端配置（由 config.VaultConfig 转换而来）。
type VaultConfig struct {
	// Address 是 Vault 地址（http/https，如 https://vault.internal:8200）；为空表示未配置。
	Address string
	// TokenRef 是 Vault token 的 secret 引用（只能 env:变量名 或 file:///绝对路径）；禁止明文 token。
	TokenRef string
	// Namespace 是可选的 Vault Enterprise namespace（写入 X-Vault-Namespace 请求头）。
	Namespace string
	// Timeout 是单次请求超时（缺省 5s）。
	Timeout time.Duration
	// CACertPath 是可选的自定义 CA 证书路径（PEM），用于校验 Vault 服务端证书。
	CACertPath string
	// InsecureSkipVerify 跳过服务端证书校验；默认 false，仅允许在 debug 模式显式开启。
	InsecureSkipVerify bool
}

// VaultRef 是校验通过后的 vault:// 引用（只含挂载名/路径/字段名，不含任何密钥值）。
type VaultRef struct {
	Mount string
	Path  string
	Field string
}

// String 返回规范化后的引用（不含值，仅用于错误上下文与日志）。
func (v VaultRef) String() string {
	return PrefixVault + v.Mount + "/" + v.Path + "#" + v.Field
}

// ParseVaultRef 校验并解析 vault://<mount>/<path>#<field> 引用。
//
// 格式约束（与服务层、前端、迁移 000028 的 CHECK 同口径）：
//   - mount：单个路径段，字符集 [A-Za-z0-9._-]，不能是 . 或 ..；
//   - path：一个或多个路径段（段间单个 /），每段字符集同上，不能是 . 或 ..，不能以 / 结尾；
//   - field：必填，不含空白/控制字符/#；
//   - 引用中不能包含空白或控制字符。
//
// 错误信息只描述格式问题，**不回显原始输入**（用户可能误把明文贴进引用位置）。
func ParseVaultRef(raw string) (VaultRef, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, PrefixVault) {
		return VaultRef{}, fmt.Errorf("vault:// 引用必须以 vault:// 开头")
	}
	rest := strings.TrimPrefix(trimmed, PrefixVault)
	if rest == "" {
		return VaultRef{}, fmt.Errorf("vault:// 引用缺少挂载名、路径与字段名：应为 vault://挂载名/路径#字段名（如 vault://secret/target#password）")
	}
	for _, r := range rest {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return VaultRef{}, fmt.Errorf("vault:// 引用不能包含空白或控制字符")
		}
	}

	pathPart, field, found := strings.Cut(rest, "#")
	if !found {
		return VaultRef{}, fmt.Errorf("vault:// 引用缺少字段名：应为 vault://挂载名/路径#字段名（如 vault://secret/target#password）")
	}
	if strings.Contains(field, "#") {
		return VaultRef{}, fmt.Errorf("vault:// 引用只能包含一个 #（挂载名/路径#字段名）")
	}
	if field == "" {
		return VaultRef{}, fmt.Errorf("vault:// 引用缺少字段名：应为 vault://挂载名/路径#字段名（如 vault://secret/target#password）")
	}
	if strings.ContainsAny(field, "/?&") {
		return VaultRef{}, fmt.Errorf("vault:// 字段名不能包含 / ? &")
	}

	mount, path, ok := strings.Cut(pathPart, "/")
	if !ok || mount == "" || path == "" {
		return VaultRef{}, fmt.Errorf("vault:// 引用缺少挂载名或路径：应为 vault://挂载名/路径#字段名（如 vault://secret/target#password）")
	}
	if err := validateVaultPathSegment(mount, "挂载名"); err != nil {
		return VaultRef{}, err
	}
	for _, segment := range strings.Split(path, "/") {
		if err := validateVaultPathSegment(segment, "路径"); err != nil {
			return VaultRef{}, err
		}
	}
	return VaultRef{Mount: mount, Path: path, Field: field}, nil
}

// validateVaultPathSegment 校验单个挂载名/路径段：[A-Za-z0-9._-]+ 且不是 . / ..。
func validateVaultPathSegment(segment, label string) error {
	if segment == "" {
		return fmt.Errorf("vault:// %s不能为空（不能出现空路径段、连续 / 或以 / 结尾）", label)
	}
	if segment == "." || segment == ".." {
		return fmt.Errorf("vault:// %s不能是 . 或 ..", label)
	}
	for _, r := range segment {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return fmt.Errorf("vault:// %s只能包含字母、数字、点、下划线与短横线", label)
		}
	}
	return nil
}

// VaultClient 是 Vault KV v2 的最小只读客户端。
type VaultClient struct {
	address   string
	tokenRef  string
	namespace string
	timeout   time.Duration
	http      *http.Client
}

// NewVaultClient 校验配置并构造 Vault 客户端。
//
// 构造阶段**不读取 token**（token 在每次解析时按 token_ref 读取，支持轮换），
// 因此错误信息只可能包含地址/CA 路径等非敏感配置，不含 token 或密钥值。
func NewVaultClient(cfg VaultConfig) (*VaultClient, error) {
	address, err := parseVaultAddress(cfg.Address)
	if err != nil {
		return nil, err
	}
	tokenRef := strings.TrimSpace(cfg.TokenRef)
	if err := validateVaultTokenRef(tokenRef); err != nil {
		return nil, err
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = defaultVaultTimeout
	}
	if timeout < 0 {
		return nil, fmt.Errorf("vault.timeout 不能为负数")
	}
	namespace := strings.TrimSpace(cfg.Namespace)
	for _, r := range namespace {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return nil, fmt.Errorf("vault.namespace 不能包含空白或控制字符")
		}
	}
	caCertPath := strings.TrimSpace(cfg.CACertPath)
	if caCertPath != "" && cfg.InsecureSkipVerify {
		return nil, fmt.Errorf("vault.ca_cert_path 与 vault.insecure_skip_verify 不能同时设置")
	}

	transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if caCertPath != "" {
		pem, err := os.ReadFile(caCertPath)
		if err != nil {
			return nil, fmt.Errorf("读取 Vault CA 证书失败 %s: %w", caCertPath, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("Vault CA 证书文件 %s 不含有效 PEM 证书", caCertPath)
		}
		tlsConfig.RootCAs = pool
	}
	if cfg.InsecureSkipVerify {
		// 仅由配置显式开启；默认 false，release 模式会被 config.Validate 拒绝。
		tlsConfig.InsecureSkipVerify = true
	}
	transport.TLSClientConfig = tlsConfig

	return &VaultClient{
		address:   address,
		tokenRef:  tokenRef,
		namespace: namespace,
		timeout:   timeout,
		http:      &http.Client{Timeout: timeout, Transport: transport},
	}, nil
}

// parseVaultAddress 校验并归一化 Vault 地址（允许带路径前缀，去除末尾 /）。
func parseVaultAddress(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("vault.address 不能为空")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("vault.address 必须是合法的 http(s) 地址（如 https://vault.internal:8200）")
	}
	if parsed.User != nil {
		return "", fmt.Errorf("vault.address 不能包含用户信息：Vault token 请通过 vault.token_ref 提供")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("vault.address 不能包含查询参数或片段")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

// validateVaultTokenRef 校验 token 引用只能是 env: 或 file:// 形式（不允许明文或 vault:// 自引用）。
func validateVaultTokenRef(ref string) error {
	if ref == "" {
		return fmt.Errorf("vault.token_ref 不能为空：请提供 env:变量名 或 file:///绝对路径 形式的 secret 引用")
	}
	switch {
	case strings.HasPrefix(ref, PrefixEnv):
		name := strings.TrimSpace(strings.TrimPrefix(ref, PrefixEnv))
		if !envNamePattern.MatchString(name) {
			return fmt.Errorf("vault.token_ref 的 env: 变量名非法：应以字母或下划线开头，只含字母、数字、下划线")
		}
		return nil
	case strings.HasPrefix(ref, PrefixFile):
		path := strings.TrimSpace(strings.TrimPrefix(ref, PrefixFile))
		if path == "" || !strings.HasPrefix(path, "/") {
			return fmt.Errorf("vault.token_ref 的 file:// 引用必须使用绝对路径（示例：file:///run/secrets/vault_token）")
		}
		return nil
	default:
		return fmt.Errorf("vault.token_ref 必须是 env:变量名 或 file:///绝对路径 的 secret 引用（禁止写明文 token，也不支持 vault://）")
	}
}

// Resolve 读取指定 Vault 引用对应的字段值（明文）。
//
// 安全约定：返回的错误只包含状态码、引用路径与字段名，**绝不包含密钥值、token 或响应体**。
func (c *VaultClient) Resolve(ctx context.Context, ref VaultRef) (string, error) {
	// 每次解析时读取 token 引用（env:变量或挂载文件），支持 token 轮换而无需重启。
	token, err := resolveEnvOrFile(c.tokenRef)
	if err != nil {
		return "", fmt.Errorf("Vault token 引用不可用（%s）：%v", c.tokenRef, err)
	}

	endpoint := c.address + "/v1/" + ref.Mount + "/data/" + ref.Path
	reqCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", fmt.Errorf("构造 Vault 请求失败（引用 %s）", ref)
	}
	req.Header.Set(vaultTokenHeader, token)
	if c.namespace != "" {
		req.Header.Set(vaultNamespaceHeader, c.namespace)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if isTimeoutError(err) {
			return "", fmt.Errorf("访问 Vault 超时（timeout=%s，引用 %s）", c.timeout, ref)
		}
		return "", fmt.Errorf("无法连接 Vault（引用 %s）：请检查 vault.address、网络连通性与 TLS 证书配置", ref)
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		return "", fmt.Errorf("Vault 拒绝访问（403，引用 %s）：请检查 token 是否有该路径的 read 权限、是否已过期，以及 namespace 是否匹配", ref)
	case http.StatusNotFound:
		return "", fmt.Errorf("Vault 未找到该 secret（404，引用 %s）：请确认挂载类型是 KV v2、路径正确，且 token 具备 read 权限", ref)
	default:
		return "", fmt.Errorf("Vault 返回异常状态码 %d（引用 %s）", resp.StatusCode, ref)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxVaultResponseBytes+1))
	if err != nil {
		if isTimeoutError(err) {
			return "", fmt.Errorf("读取 Vault 响应超时（timeout=%s，引用 %s）", c.timeout, ref)
		}
		return "", fmt.Errorf("读取 Vault 响应失败（引用 %s）", ref)
	}
	if len(body) > maxVaultResponseBytes {
		return "", fmt.Errorf("Vault 响应过大（超过 %d 字节，引用 %s）", maxVaultResponseBytes, ref)
	}

	// KV v2 响应结构：{"data":{"data":{...},"metadata":{...}}}
	var payload struct {
		Data struct {
			Data map[string]json.RawMessage `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("Vault 响应不是合法 JSON（引用 %s）", ref)
	}
	if payload.Data.Data == nil {
		return "", fmt.Errorf("Vault 响应缺少 KV v2 的 data.data 字段（引用 %s）：请确认挂载类型为 KV v2", ref)
	}
	raw, ok := payload.Data.Data[ref.Field]
	if !ok {
		return "", fmt.Errorf("Vault secret 中不存在字段 %q（引用 %s）", ref.Field, ref)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("Vault secret 字段 %q 不是字符串，不能作为密钥值（引用 %s）", ref.Field, ref)
	}
	if value == "" {
		return "", fmt.Errorf("Vault secret 字段 %q 的值为空（引用 %s）", ref.Field, ref)
	}
	return value, nil
}

// isTimeoutError 判断错误是否属于超时（客户端 Timeout 或上下文 deadline）。
func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
