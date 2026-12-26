// Package secret 解析配置中的 *_ref 密钥引用。
//
// 设计依据：24 §三（配置只写 *_ref，不写明文）、§十四（密钥与配置管理）、20 §七（凭证管理）。
//
// 支持的引用形态：
//
//	env:VAR_NAME                         从环境变量读取（容器/CI 常用）
//	file:///run/secrets/x                从挂载文件读取（Docker secret/卷，末尾换行会被裁剪）
//	vault://<mount>/<path>#<field>       Vault KV v2（GET /v1/<mount>/data/<path> 取 data.data[field]）
//	<其它>                               视为字面量；仅当 allowLiteral 为真（debug 模式）才接受
//
// Vault 连接通过 VaultConfig 配置（见 vault.go）；未配置 Vault 时 vault:// 返回可操作错误，
// env:/file:// 行为不变。
//
// 返回的密钥不进入日志（调用方只记录引用名，见 logger 脱敏规则）。错误信息只含引用/路径/
// 状态码等非敏感上下文，**绝不含解析得到的密钥值，也不含 Vault token**。
package secret

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// 引用前缀。
const (
	PrefixEnv   = "env:"
	PrefixFile  = "file://"
	PrefixVault = "vault://"
)

// envNamePattern 是环境变量名格式：[A-Za-z_][A-Za-z0-9_]*。
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Resolver 负责把引用解析为密钥明文。
type Resolver struct {
	// AllowLiteral 允许把非前缀字符串当字面量密钥使用（仅开发/调试环境开启）。
	AllowLiteral bool
	// Vault 是 Vault KV v2 客户端；为 nil 表示未配置 Vault（vault:// 引用返回可操作错误）。
	// 注意：令牌本身不在这里，而由 VaultClient 按 token_ref 每次解析（env:/file://）。
	Vault *VaultClient
}

// Resolve 解析引用并返回密钥明文。
func (r Resolver) Resolve(ref string) (string, error) {
	return r.ResolveContext(context.Background(), ref)
}

// ResolveContext 与 Resolve 相同，但允许调用方传入上下文（用于请求级取消/超时）。
func (r Resolver) ResolveContext(ctx context.Context, ref string) (string, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return "", fmt.Errorf("密钥引用为空")
	}

	switch {
	case strings.HasPrefix(trimmed, PrefixEnv):
		return resolveEnv(trimmed, ref)
	case strings.HasPrefix(trimmed, PrefixFile):
		return resolveFile(trimmed, ref)
	case strings.HasPrefix(trimmed, PrefixVault):
		// 先校验格式：无论 Vault 是否配置，格式错误都给出清晰的格式提示。
		parsed, err := ParseVaultRef(trimmed)
		if err != nil {
			return "", err
		}
		if r.Vault == nil {
			return "", fmt.Errorf("Vault 未配置或客户端不可用：使用 vault:// 引用前请配置 vault.address 与 vault.token_ref（或 DGP_VAULT_ADDRESS / DGP_VAULT_TOKEN_REF）；当前可改用 env: 或 file:// 引用")
		}
		return r.Vault.Resolve(ctx, parsed)
	default:
		if r.AllowLiteral {
			return trimmed, nil
		}
		return "", fmt.Errorf("密钥引用 %q 未使用受支持的前缀（env: / file:// / vault://），且当前环境不允许字面量密钥", ref)
	}
}

// Check 仅判断引用当前是否可解析，返回（是否可解析, 失败原因）。
//
// 安全约定：**绝不返回密钥值**。凭证管理的「引用可用性检查」只需回答"能否解析"，
// 调用方（凭证服务）据此给出提示；明文只在真正使用凭证时由 Resolve 交给调用方，
// 不进入响应、日志或审计。失败原因来自 Resolve 的错误信息（只含引用名/路径/状态码，
// 不含密钥值，也不含 Vault token）。
func (r Resolver) Check(ref string) (bool, string) {
	return r.CheckContext(context.Background(), ref)
}

// CheckContext 与 Check 相同，但允许调用方传入上下文。
func (r Resolver) CheckContext(ctx context.Context, ref string) (bool, string) {
	if _, err := r.ResolveContext(ctx, ref); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// resolveEnv 解析 env: 引用。
func resolveEnv(trimmed, ref string) (string, error) {
	name := strings.TrimSpace(strings.TrimPrefix(trimmed, PrefixEnv))
	if name == "" {
		return "", fmt.Errorf("密钥引用 %q 缺少环境变量名", ref)
	}
	value, ok := os.LookupEnv(name)
	if !ok || value == "" {
		return "", fmt.Errorf("环境变量 %s 未设置或为空（引用 %q）", name, ref)
	}
	return value, nil
}

// resolveFile 解析 file:// 引用（末尾换行裁剪）。
func resolveFile(trimmed, ref string) (string, error) {
	path := strings.TrimSpace(strings.TrimPrefix(trimmed, PrefixFile))
	if path == "" {
		return "", fmt.Errorf("密钥引用 %q 缺少文件路径", ref)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("读取密钥文件失败 %s: %w", path, err)
	}
	value := strings.TrimRight(string(raw), "\r\n")
	if value == "" {
		return "", fmt.Errorf("密钥文件 %s 内容为空", path)
	}
	return value, nil
}

// resolveEnvOrFile 只解析 env:/file:// 引用，供 Vault token 等内部引用使用。
//
// 安全约定：**不递归解析 vault://，也不接受字面量**，避免 Vault token 引用自引用或明文 token
// 混入配置/错误信息。
func resolveEnvOrFile(ref string) (string, error) {
	trimmed := strings.TrimSpace(ref)
	switch {
	case strings.HasPrefix(trimmed, PrefixEnv):
		return resolveEnv(trimmed, ref)
	case strings.HasPrefix(trimmed, PrefixFile):
		return resolveFile(trimmed, ref)
	default:
		return "", fmt.Errorf("引用 %q 必须是 env:变量名 或 file:///绝对路径（不支持字面量或 vault://）", ref)
	}
}
