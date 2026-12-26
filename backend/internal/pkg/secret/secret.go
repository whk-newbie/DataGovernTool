// Package secret 解析配置中的 *_ref 密钥引用。
//
// 设计依据：24 §三（配置只写 *_ref，不写明文）、§十四（密钥与配置管理）。
//
// 支持的引用形态：
//
//	env:VAR_NAME            从环境变量读取（容器/CI 常用）
//	file:///run/secrets/x   从挂载文件读取（Docker secret/卷，末尾换行会被裁剪）
//	vault://path#field      预留：Vault 动态密钥（M6 接入，未实现前返回明确错误）
//	<其它>                  视为字面量；仅当 allowLiteral 为真（debug 模式）才接受
//
// 返回的密钥不进入日志（调用方只记录引用名，见 logger 脱敏规则）。
package secret

import (
	"fmt"
	"os"
	"strings"
)

// 引用前缀。
const (
	PrefixEnv   = "env:"
	PrefixFile  = "file://"
	PrefixVault = "vault://"
)

// Resolver 负责把引用解析为密钥明文。
type Resolver struct {
	// AllowLiteral 允许把非前缀字符串当字面量密钥使用（仅开发/调试环境开启）。
	AllowLiteral bool
}

// Resolve 解析引用并返回密钥明文。
func (r Resolver) Resolve(ref string) (string, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return "", fmt.Errorf("密钥引用为空")
	}

	switch {
	case strings.HasPrefix(trimmed, PrefixEnv):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, PrefixEnv))
		if name == "" {
			return "", fmt.Errorf("密钥引用 %q 缺少环境变量名", ref)
		}
		value, ok := os.LookupEnv(name)
		if !ok || value == "" {
			return "", fmt.Errorf("环境变量 %s 未设置或为空（引用 %q）", name, ref)
		}
		return value, nil

	case strings.HasPrefix(trimmed, PrefixFile):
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

	case strings.HasPrefix(trimmed, PrefixVault):
		return "", fmt.Errorf("Vault 密钥引用尚未接入（%q）：请在 M6 完成 Vault 集成，或改用 env:/file://", ref)

	default:
		if r.AllowLiteral {
			return trimmed, nil
		}
		return "", fmt.Errorf("密钥引用 %q 未使用受支持的前缀（env: / file://），且当前环境不允许字面量密钥", ref)
	}
}

// Check 仅判断引用当前是否可解析，返回（是否可解析, 失败原因）。
//
// 安全约定：**绝不返回密钥值**。凭证管理的「引用可用性检查」只需回答"能否解析"，
// 调用方（凭证服务）据此给出提示；明文只在真正使用凭证时由 Resolve 交给调用方，
// 不进入响应、日志或审计。失败原因来自 Resolve 的错误信息（只含引用名/路径，不含密钥值）。
func (r Resolver) Check(ref string) (bool, string) {
	if _, err := r.Resolve(ref); err != nil {
		return false, err.Error()
	}
	return true, ""
}
