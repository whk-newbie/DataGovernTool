// Package service 的目标系统凭证纯逻辑（20 §七、25 §3.6；迁移 000027）。
//
// 本文件刻意只放**不依赖数据库**的校验、状态机与审计载荷构造，便于单测覆盖：
//   - 引用格式校验：只接受 env:VAR 与 file:///abs/path；任何明文/字面量一律拒绝；
//   - 错误信息**不回显用户输入**：用户可能误把真实口令粘进引用框，回显会把明文带进响应/日志；
//   - 状态机：吊销是终态（不可恢复）；轮换推进版本并保留旧版本；
//   - 审计载荷：只含引用（secret_ref）、名称、版本、原因，**绝不含解析后的密钥值**。
package service

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// 凭证管理相关长度上限（与迁移 000027 的列宽一致）。
const (
	maxCredentialNameLength        = 150
	maxCredentialTargetSystemLen   = 100
	maxCredentialDescriptionLength = 500
	maxCredentialReasonLength      = 500
	maxCredentialSecretRefLength   = 500
)

// 当前支持的 secret 引用前缀（与 internal/pkg/secret、迁移 000027 的 CHECK 保持一致）。
//
//	vault:// 语法已预留但解析器尚未接入（secret.Resolver 会明确报错），
//	故本期**不允许登记**——不在凭证管理里伪造 Vault 集成；接入时再放开。
const (
	credentialRefPrefixEnv   = "env:"
	credentialRefPrefixFile  = "file://"
	credentialRefPrefixVault = "vault://"
)

// 引用类型标签（响应展示用，不是密钥）。
const (
	CredentialRefKindEnv   = "env"
	CredentialRefKindFile  = "file"
	CredentialRefKindVault = "vault"
)

// 审计动作（11 §4.2；凭证相关动作统一以 credential.* 命名，便于检索）。
const (
	AuditActionCredentialCreate = "credential.create"
	AuditActionCredentialUpdate = "credential.update"
	AuditActionCredentialRotate = "credential.rotate"
	AuditActionCredentialRevoke = "credential.revoke"
)

// envVarNamePattern 是环境变量名格式：[A-Za-z_][A-Za-z0-9_]*（与迁移 CHECK 一致）。
var envVarNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CredentialRef 是校验通过后的 secret 引用（只含引用本身，不含明文）。
type CredentialRef struct {
	// Value 是归一化（去首尾空白）后的引用。
	Value string
	// Prefix 是引用类型：env / file。
	Prefix string
}

// ValidateSecretRef 校验 secret 引用格式并归一化。
//
// 只接受两类当前已支持的引用：
//
//	env:VAR_NAME               环境变量（明文在运行环境/注入的 secret 中）
//	file:///abs/path/to/secret 挂载的 secret 文件（绝对路径）
//
// 明确拒绝：空值、裸字符串/明文（防止把口令或密钥误存进引用字段）、vault://（解析器尚未接入）、
// 含空白/控制字符的值。**所有错误信息都不回显输入**，避免用户误贴明文时经响应/日志泄漏。
func ValidateSecretRef(raw string) (CredentialRef, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return CredentialRef{}, apperr.New(apperr.CodeCommonInvalidArgument,
			"密钥引用不能为空：请登记引用（如 env:TARGET_PASSWORD、file:///run/secrets/target），不是密钥本身")
	}
	if utf8.RuneCountInString(trimmed) > maxCredentialSecretRefLength {
		return CredentialRef{}, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"密钥引用过长（最多 %d 个字符）", maxCredentialSecretRefLength)
	}
	// 引用必须是单个 token：空白/控制字符没有任何合法用途（路径里出现空白也容易出错）。
	for _, r := range trimmed {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return CredentialRef{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"密钥引用不能包含空白或控制字符")
		}
	}

	switch {
	case strings.HasPrefix(trimmed, credentialRefPrefixEnv):
		name := strings.TrimPrefix(trimmed, credentialRefPrefixEnv)
		if !envVarNamePattern.MatchString(name) {
			return CredentialRef{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"env: 引用格式非法：应为 env:变量名（变量名以字母或下划线开头，只含字母、数字、下划线）")
		}
		return CredentialRef{Value: trimmed, Prefix: CredentialRefKindEnv}, nil

	case strings.HasPrefix(trimmed, credentialRefPrefixFile):
		path := strings.TrimPrefix(trimmed, credentialRefPrefixFile)
		if path == "" {
			return CredentialRef{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"file:// 引用缺少文件路径（示例：file:///run/secrets/target）")
		}
		if !strings.HasPrefix(path, "/") {
			return CredentialRef{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"file:// 引用必须使用绝对路径（示例：file:///run/secrets/target）")
		}
		if strings.HasSuffix(path, "/") {
			return CredentialRef{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"file:// 引用必须指向具体密钥文件，不能是目录")
		}
		for _, segment := range strings.Split(path, "/") {
			if segment == "." || segment == ".." {
				return CredentialRef{}, apperr.New(apperr.CodeCommonInvalidArgument,
					"file:// 引用不能包含 . 或 .. 路径段，请写绝对路径的规范形式")
			}
		}
		return CredentialRef{Value: trimmed, Prefix: CredentialRefKindFile}, nil

	case strings.HasPrefix(trimmed, credentialRefPrefixVault):
		// 诚实拒绝：vault:// 的解析器尚未接入，不伪造「已接入 Vault」。
		return CredentialRef{}, apperr.New(apperr.CodeCommonInvalidArgument,
			"vault:// 引用尚未接入解析器，本平台暂不支持登记：请改用 env: 或 file:// 引用（明文仍放外部 secret 存储）")

	default:
		// 关键安全红线：裸字符串一律视为格式错误（很可能就是用户误贴的明文口令）。
		return CredentialRef{}, apperr.New(apperr.CodeCommonInvalidArgument,
			"密钥引用必须以 env: 或 file:// 开头（示例：env:TARGET_PASSWORD、file:///run/secrets/target）；"+
				"本平台不接受明文或其它格式，明文请放外部 secret 存储")
	}
}

// credentialRefPrefixLabel 识别引用前缀（仅用于响应展示/排查，不回显引用内容）。
func credentialRefPrefixLabel(raw string) string {
	trimmed := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(trimmed, credentialRefPrefixEnv):
		return CredentialRefKindEnv
	case strings.HasPrefix(trimmed, credentialRefPrefixFile):
		return CredentialRefKindFile
	case strings.HasPrefix(trimmed, credentialRefPrefixVault):
		return CredentialRefKindVault
	default:
		return ""
	}
}

// ValidateCredentialName 校验并归一化凭证名称（显示用，非密钥）。
func ValidateCredentialName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", apperr.New(apperr.CodeCommonInvalidArgument, "凭证名称必填")
	}
	if utf8.RuneCountInString(name) > maxCredentialNameLength {
		return "", apperr.Newf(apperr.CodeCommonInvalidArgument,
			"凭证名称过长（最多 %d 个字符）", maxCredentialNameLength)
	}
	if hasDisallowedControl(name, false) {
		return "", apperr.New(apperr.CodeCommonInvalidArgument, "凭证名称不能包含换行或控制字符")
	}
	return name, nil
}

// ValidateTargetSystem 校验并归一化目标系统标识（可空）。
func ValidateTargetSystem(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if utf8.RuneCountInString(value) > maxCredentialTargetSystemLen {
		return "", apperr.Newf(apperr.CodeCommonInvalidArgument,
			"目标系统标识过长（最多 %d 个字符）", maxCredentialTargetSystemLen)
	}
	if hasDisallowedControl(value, false) {
		return "", apperr.New(apperr.CodeCommonInvalidArgument, "目标系统标识不能包含换行或控制字符")
	}
	return value, nil
}

// ValidateCredentialDescription 校验并归一化说明（可空，允许多行）。
func ValidateCredentialDescription(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if utf8.RuneCountInString(value) > maxCredentialDescriptionLength {
		return "", apperr.Newf(apperr.CodeCommonInvalidArgument,
			"说明过长（最多 %d 个字符）", maxCredentialDescriptionLength)
	}
	if hasDisallowedControl(value, true) {
		return "", apperr.New(apperr.CodeCommonInvalidArgument, "说明不能包含控制字符")
	}
	return value, nil
}

// ValidateCredentialReason 校验轮换/吊销原因（吊销必填；写入审计）。
func ValidateCredentialReason(raw string, required bool) (string, error) {
	reason := strings.TrimSpace(raw)
	if required && reason == "" {
		return "", apperr.New(apperr.CodeCommonInvalidArgument, "请填写吊销原因（将写入审计，不可恢复的操作需留痕）")
	}
	if utf8.RuneCountInString(reason) > maxCredentialReasonLength {
		return "", apperr.Newf(apperr.CodeCommonInvalidArgument,
			"原因过长（最多 %d 个字符）", maxCredentialReasonLength)
	}
	if hasDisallowedControl(reason, true) {
		return "", apperr.New(apperr.CodeCommonInvalidArgument, "原因不能包含控制字符")
	}
	return reason, nil
}

// hasDisallowedControl 判断是否含控制字符（allowNewline 时允许换行与制表符）。
func hasDisallowedControl(value string, allowNewline bool) bool {
	for _, r := range value {
		if allowNewline && (r == '\n' || r == '\t') {
			continue
		}
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// normalizeOptionalTime 把可选时间归一化（零值视为未设置）。
func normalizeOptionalTime(value *time.Time) *time.Time {
	if value == nil || value.IsZero() {
		return nil
	}
	utc := value.UTC()
	return &utc
}

// credentialTenantID 从范围中取租户 id。
//
// 凭证按租户隔离：平台管理员未选择目标租户（TenantID=0）时**直接拒绝**，
// 绝不使用平台范围绕过租户边界（即使 scope.PlatformAdmin=true 也只看 TenantID）。
func credentialTenantID(scope database.Scope) (int64, error) {
	if scope.TenantID > 0 {
		return scope.TenantID, nil
	}
	return 0, apperr.New(apperr.CodeCommonInvalidArgument,
		"缺少租户上下文：凭证按租户隔离。平台管理员请先在页面顶部选择目标租户后再操作")
}

// ensureCredentialMutable 校验凭证当前是否允许变更（吊销是终态、不可恢复）。
func ensureCredentialMutable(status string) error {
	switch status {
	case repository.CredentialStatusActive:
		return nil
	case repository.CredentialStatusRevoked:
		return apperr.New(apperr.CodeCommonConflict,
			"凭证已吊销，不可恢复：不能再修改、轮换或重复吊销")
	default:
		return apperr.New(apperr.CodeCommonConflict, "凭证状态异常，无法执行该操作")
	}
}

// nextCredentialVersion 计算轮换后的版本号（每次轮换 +1）。
func nextCredentialVersion(current int) int {
	if current < 1 {
		return 1
	}
	return current + 1
}

// CredentialRefCheck 是引用可用性检查结果（**绝不含密钥值**）。
type CredentialRefCheck struct {
	// SecretRef 仅在格式合法时回显（合法引用不是明文）；格式非法时留空，避免回显误贴的明文。
	SecretRef string
	// Prefix 引用类型：env / file / vault / ""（无法识别）。
	Prefix string
	// FormatValid 是否符合受支持引用格式。
	FormatValid bool
	// Resolvable 当前是否真的能解析出值（只返回布尔，不返回值）。
	Resolvable bool
	// Reason 不可解析/格式非法的原因（不含密钥值）。
	Reason string
}

// ---- 审计载荷（只含引用/元数据，绝不含密钥值）----

// buildCredentialAuditEntry 构造凭证审计条目（11 §4.2；credential.* 动作）。
func buildCredentialAuditEntry(tenantID int64, actor Actor, action string, cred repository.Credential,
	payload map[string]any) repository.AuditEntry {
	encoded, err := json.Marshal(payload)
	if err != nil {
		encoded = nil
	}
	tenant := tenantID
	resourceID := cred.ID
	entry := repository.AuditEntry{
		TenantID: &tenant, Username: actor.Username, Action: action,
		ResourceType: "target_credential", ResourceID: &resourceID, ResourceName: cred.Name,
		ActionResult: "success", RequestPayload: encoded,
		RequestIP: actor.RequestIP, RequestUserAgent: actor.UserAgent, TraceID: actor.TraceID,
	}
	if actor.UserID > 0 {
		userID := actor.UserID
		entry.UserID = &userID
	}
	return entry
}

// credentialCreateAuditPayload 是登记审计载荷（记录引用，不记录值）。
func credentialCreateAuditPayload(cred repository.Credential) map[string]any {
	return map[string]any{
		"credential_id":    cred.ID,
		"name":             cred.Name,
		"target_system":    cred.TargetSystem,
		"version":          cred.CurrentVersion,
		"secret_ref":       cred.SecretRef,
		"next_rotation_at": cred.NextRotationAt,
	}
}

// credentialUpdateAuditPayload 是元数据修改审计载荷（记录改动前后，便于追溯）。
func credentialUpdateAuditPayload(before, after repository.Credential) map[string]any {
	return map[string]any{
		"credential_id": after.ID,
		"name":          after.Name,
		"before": map[string]any{
			"name": before.Name, "target_system": before.TargetSystem,
			"description": before.Description, "next_rotation_at": before.NextRotationAt,
		},
		"after": map[string]any{
			"name": after.Name, "target_system": after.TargetSystem,
			"description": after.Description, "next_rotation_at": after.NextRotationAt,
		},
	}
}

// credentialRotateAuditPayload 是轮换审计载荷（新旧引用与版本；不含值）。
func credentialRotateAuditPayload(before, after repository.Credential, reason string) map[string]any {
	return map[string]any{
		"credential_id":    after.ID,
		"name":             after.Name,
		"from_version":     before.CurrentVersion,
		"to_version":       after.CurrentVersion,
		"old_secret_ref":   before.SecretRef,
		"new_secret_ref":   after.SecretRef,
		"reason":           reason,
		"next_rotation_at": after.NextRotationAt,
	}
}

// credentialRevokeAuditPayload 是吊销审计载荷（终态动作；记录引用与原因，不含值）。
func credentialRevokeAuditPayload(revoked repository.Credential, reason string) map[string]any {
	return map[string]any{
		"credential_id": revoked.ID,
		"name":          revoked.Name,
		"version":       revoked.CurrentVersion,
		"secret_ref":    revoked.SecretRef,
		"reason":        reason,
	}
}
