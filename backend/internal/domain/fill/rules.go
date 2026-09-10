// Package fill 实现回填（补救）闭环的领域规则（03 §6）。
//
// 闭环：QC 问题 → 补救批次/项 → 提交回填值 → 契约校验 → 执行回填（含 stale 检测）
//
//	→ 复检（recheck）→ 结算已解决/剩余问题。
//
// 本包只做纯判定（校验、状态机、stale 检测），不访问数据库，便于穷举边界。
package fill

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
)

// 补救项状态（03 §6.3：pending, validated, queued, filling, succeeded, failed, stale）。
const (
	StatusPending   = "pending"
	StatusValidated = "validated"
	StatusQueued    = "queued"
	StatusFilling   = "filling"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusStale     = "stale"
)

// 补救批次状态（03 §6.2：draft, exported, uploaded, validating, queued, filling, completed）。
const (
	BatchDraft      = "draft"
	BatchExported   = "exported"
	BatchUploaded   = "uploaded"
	BatchValidating = "validating"
	BatchQueued     = "queued"
	BatchFilling    = "filling"
	BatchCompleted  = "completed"
)

// IsTerminalItemStatus 判断补救项是否终态。
func IsTerminalItemStatus(status string) bool {
	return status == StatusSucceeded || status == StatusFailed
}

// FieldConfig 是回填模板对单个字段的约束（03 §6.1 field_configs）。
type FieldConfig struct {
	FieldCode  string `json:"field_code"`
	IsReadonly bool   `json:"is_readonly"`
	IsRequired bool   `json:"is_required"`
}

// ValidationIssue 是单字段校验问题。
type ValidationIssue struct {
	FieldCode string `json:"field_code"`
	Kind      string `json:"kind"` // unknown_field | readonly | required | type_mismatch | too_long | invalid_value
	Message   string `json:"message"`
}

// ValidateFillValues 按契约字段 + 回填模板约束校验回填值（03 §6.3 validation_errors）。
//
// 规则：
//   - 只允许写入契约内的字段（防越权写列）；
//   - 模板标记 readonly 的字段禁止回填；
//   - 模板 required 或契约 NOT NULL 的字段必须提供非空值；
//   - 类型/长度按契约校验（与 DDL 生成同一套类型语义）。
func ValidateFillValues(fields []contract.Field, configs map[string]FieldConfig, fillValues map[string]any) []ValidationIssue {
	issues := make([]ValidationIssue, 0, 4)
	fieldByCode := make(map[string]contract.Field, len(fields))
	for _, field := range fields {
		fieldByCode[field.FieldCode] = field
	}

	for code, raw := range fillValues {
		field, exists := fieldByCode[code]
		if !exists {
			// 允许用物理列名回填（导出模板可能用列名），但必须能映射回契约字段。
			found := false
			for _, candidate := range fields {
				if candidate.PhysicalColumnName == code {
					field, found = candidate, true
					break
				}
			}
			if !found {
				issues = append(issues, ValidationIssue{FieldCode: code, Kind: "unknown_field",
					Message: "字段不在契约内，禁止回填"})
				continue
			}
		}
		if config, ok := configs[field.FieldCode]; ok && config.IsReadonly {
			issues = append(issues, ValidationIssue{FieldCode: field.FieldCode, Kind: "readonly",
				Message: "该字段在回填模板中为只读，禁止修改"})
			continue
		}
		if value, ok := raw.(string); ok && strings.TrimSpace(value) == "" {
			if !field.IsNullable || requiredByConfig(configs, field.FieldCode) {
				issues = append(issues, ValidationIssue{FieldCode: field.FieldCode, Kind: "required",
					Message: "必填字段不允许填空值"})
			}
			continue
		}
		if issue := validateType(field, raw); issue != nil {
			issues = append(issues, *issue)
		}
	}

	// 必填但完全未提供（模板 required 或契约 NOT NULL）。
	for _, field := range fields {
		if _, provided := fillValues[field.FieldCode]; provided {
			continue
		}
		if _, providedByColumn := fillValues[field.PhysicalColumnName]; providedByColumn {
			continue
		}
		if requiredByConfig(configs, field.FieldCode) || !field.IsNullable {
			issues = append(issues, ValidationIssue{FieldCode: field.FieldCode, Kind: "required",
				Message: "必填字段未提供回填值"})
		}
	}
	return issues
}

// requiredByConfig 判断模板是否把字段标记为必填。
func requiredByConfig(configs map[string]FieldConfig, fieldCode string) bool {
	config, ok := configs[fieldCode]
	return ok && config.IsRequired
}

// validateType 按契约类型校验单值。
func validateType(field contract.Field, raw any) *ValidationIssue {
	text := strings.TrimSpace(fmt.Sprintf("%v", raw))
	if text == "" || text == "<nil>" {
		if !field.IsNullable {
			return &ValidationIssue{FieldCode: field.FieldCode, Kind: "required", Message: "必填字段不允许为空"}
		}
		return nil
	}

	mismatch := func(message string) *ValidationIssue {
		return &ValidationIssue{FieldCode: field.FieldCode, Kind: "type_mismatch", Message: message}
	}

	switch field.FieldType {
	case contract.TypeString, contract.TypeText:
		maxLength := field.MaxLength
		if field.FieldType == contract.TypeString && maxLength > 0 && len([]rune(text)) > maxLength {
			return &ValidationIssue{FieldCode: field.FieldCode, Kind: "too_long",
				Message: fmt.Sprintf("长度 %d 超过字段上限 %d", len([]rune(text)), maxLength)}
		}
	case contract.TypeInteger, contract.TypeBigint:
		if _, err := strconv.ParseInt(text, 10, 64); err != nil {
			return mismatch("不是合法整数：" + text)
		}
	case contract.TypeFloat:
		if _, err := strconv.ParseFloat(text, 64); err != nil {
			return mismatch("不是合法小数：" + text)
		}
	case contract.TypeBoolean:
		switch strings.ToLower(text) {
		case "true", "false", "1", "0", "t", "f":
		default:
			return mismatch("不是合法布尔值：" + text)
		}
	case contract.TypeDate:
		if _, err := time.Parse("2006-01-02", text); err != nil {
			return mismatch("日期格式应为 YYYY-MM-DD：" + text)
		}
	case contract.TypeDatetime:
		if _, err := time.Parse(time.RFC3339, text); err != nil {
			return mismatch("时间格式应为 RFC3339：" + text)
		}
	case contract.TypeJSON:
		trimmed := strings.TrimSpace(text)
		if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
			return mismatch("JSON 字段需以 { 或 [ 开头")
		}
	}
	return nil
}

// StaleReason 是 stale 判定结果。
type StaleReason string

const (
	// StaleNone 表示源记录未变化，可安全回填。
	StaleNone StaleReason = ""
	// StaleVersionChanged 表示源契约/记录版本已变化（03 §6.3 source_version 用途）。
	StaleVersionChanged StaleReason = "source_version_changed"
	// StaleRecordMissing 表示源记录已不存在（批次被清理或重采）。
	StaleRecordMissing StaleReason = "source_record_missing"
)

// DetectStale 判断补救项是否已过期（源记录版本变化或记录缺失）。
//
// expectedVersion 为生成补救项时记录的 source_version；currentVersion 为当前采集行版本。
func DetectStale(expectedVersion, currentVersion string, recordExists bool) StaleReason {
	if !recordExists {
		return StaleRecordMissing
	}
	if strings.TrimSpace(expectedVersion) != "" && expectedVersion != currentVersion {
		return StaleVersionChanged
	}
	return StaleNone
}

// RecheckOutcome 是复检结算结果。
type RecheckOutcome struct {
	Resolved  []int64 // 已解决的问题 id
	Remaining []int64 // 仍存在的问题 id
}

// SettleRecheck 对比复检前后的问题集合，结算已解决/剩余（03 §6.4）。
//
// 判定口径：以 (rule_version_id, asset_code, record_id) 为问题身份；
// 复检结果中不再出现同一身份 → 视为已解决。
func SettleRecheck(originalIssues []IssueRef, recheckIssues []IssueRef) RecheckOutcome {
	remainingSet := make(map[string]struct{}, len(recheckIssues))
	for _, issue := range recheckIssues {
		remainingSet[issue.Identity()] = struct{}{}
	}

	outcome := RecheckOutcome{Resolved: make([]int64, 0, len(originalIssues)), Remaining: make([]int64, 0, len(recheckIssues))}
	seen := make(map[string]struct{}, len(originalIssues))
	for _, issue := range originalIssues {
		identity := issue.Identity()
		if _, duplicated := seen[identity]; duplicated {
			continue
		}
		seen[identity] = struct{}{}
		if _, stillThere := remainingSet[identity]; stillThere {
			outcome.Remaining = append(outcome.Remaining, issue.IssueID)
			continue
		}
		outcome.Resolved = append(outcome.Resolved, issue.IssueID)
	}
	return outcome
}

// IssueRef 是问题身份引用。
type IssueRef struct {
	IssueID       int64
	RuleVersionID int64
	AssetCode     string
	RecordID      int64
}

// Identity 返回问题身份键。
func (i IssueRef) Identity() string {
	return fmt.Sprintf("%d|%s|%d", i.RuleVersionID, i.AssetCode, i.RecordID)
}
