// Package dto 的 QC 配置读取传输对象（21 §二/§四；25 §3.4 配置页）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// RuleVersionResponse 是规则版本视图（含生命周期审计列）。
type RuleVersionResponse struct {
	RuleVersionID       int64          `json:"rule_version_id"`
	RuleCode            string         `json:"rule_code"`
	RuleName            string         `json:"rule_name"`
	Version             string         `json:"version"`
	RuleType            string         `json:"rule_type"`
	TargetFieldCode     string         `json:"target_field_code,omitempty"`
	RuleConfig          map[string]any `json:"rule_config,omitempty"`
	SQLTemplate         string         `json:"sql_template,omitempty"`
	ErrorMessage        string         `json:"error_message_template,omitempty"`
	Severity            string         `json:"severity"`
	Category            string         `json:"category,omitempty"`
	ScoreDeduction      float64        `json:"score_deduction"`
	RemediationStrategy string         `json:"remediation_strategy,omitempty"`
	Status              string         `json:"status"`
	NeedsVerify         bool           `json:"needs_verify"`
	PublishedAt         *time.Time     `json:"published_at,omitempty"`
	PublishedBy         string         `json:"published_by,omitempty"`
	DeprecatedAt        *time.Time     `json:"deprecated_at,omitempty"`
	DeprecatedBy        string         `json:"deprecated_by,omitempty"`
	CreatedAt           time.Time      `json:"created_at"`
	UpdatedAt           time.Time      `json:"updated_at"`
	// 父级链路（模板 › 规则组）：列表页展示"这条规则属于谁"（000017 严格父子）。
	ParentGroupCode    string `json:"parent_group_code,omitempty"`
	ParentGroupName    string `json:"parent_group_name,omitempty"`
	ParentTemplateCode string `json:"parent_template_code,omitempty"`
	ParentTemplateName string `json:"parent_template_name,omitempty"`
	// IsEnabled 运行期启用开关（000019；与 status 正交）。
	IsEnabled bool   `json:"is_enabled"`
	UpdatedBy string `json:"updated_by,omitempty"`
}

// NewRuleVersionResponse 转换规则版本。
func NewRuleVersionResponse(version repository.RuleVersionView) RuleVersionResponse {
	return RuleVersionResponse{
		RuleVersionID: version.ID, RuleCode: version.RuleCode, RuleName: version.RuleName,
		Version: version.Version, RuleType: version.RuleType, TargetFieldCode: version.TargetFieldCode,
		RuleConfig: version.RuleConfig, SQLTemplate: version.SQLTemplate(),
		ErrorMessage: version.ErrorMessageTemplate, Severity: version.Severity,
		Category: version.Category, ScoreDeduction: version.ScoreDeduction,
		RemediationStrategy: version.RemediationStrategy, Status: version.Status,
		NeedsVerify: version.NeedsVerify, PublishedAt: version.PublishedAt,
		PublishedBy: version.PublishedBy, DeprecatedAt: version.DeprecatedAt,
		DeprecatedBy: version.DeprecatedBy, CreatedAt: version.CreatedAt,
		UpdatedAt: version.UpdatedAt, UpdatedBy: version.UpdatedBy,
		ParentGroupCode: version.ParentGroupCode, ParentGroupName: version.ParentGroupName,
		ParentTemplateCode: version.ParentTemplateCode, ParentTemplateName: version.ParentTemplateName,
		IsEnabled: version.IsEnabled,
	}
}

// NewRuleVersionResponses 批量转换规则版本。
func NewRuleVersionResponses(versions []repository.RuleVersionView) []RuleVersionResponse {
	items := make([]RuleVersionResponse, 0, len(versions))
	for _, version := range versions {
		items = append(items, NewRuleVersionResponse(version))
	}
	return items
}

// TemplateVersionResponse 是模板版本视图（含绑定规则数与资产）。
type TemplateVersionResponse struct {
	TemplateVersionID int64  `json:"template_version_id"`
	TemplateCode      string `json:"template_code"`
	TemplateName      string `json:"template_name"`
	Version           string `json:"version"`
	Category          string `json:"category,omitempty"`
	// Description 是模板说明；IsLocked 表示已锁定（000016 新增，锁定后不可编辑/增删成员）。
	Description  string     `json:"description,omitempty"`
	IsLocked     bool       `json:"is_locked"`
	Status       string     `json:"status"`
	RuleCount    int        `json:"rule_count"`
	AssetCodes   []string   `json:"asset_codes,omitempty"`
	NeedsVerify  bool       `json:"needs_verify"`
	PublishedAt  *time.Time `json:"published_at,omitempty"`
	PublishedBy  string     `json:"published_by,omitempty"`
	DeprecatedAt *time.Time `json:"deprecated_at,omitempty"`
	DeprecatedBy string     `json:"deprecated_by,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	// IsEnabled 运行期启用开关（000019；与 status 正交）。
	IsEnabled bool   `json:"is_enabled"`
	UpdatedBy string `json:"updated_by,omitempty"`
}

// NewTemplateVersionResponse 转换模板版本。
func NewTemplateVersionResponse(version repository.TemplateVersionView) TemplateVersionResponse {
	return TemplateVersionResponse{
		TemplateVersionID: version.ID, TemplateCode: version.TemplateCode,
		TemplateName: version.TemplateName, Version: version.Version, Description: version.Description, IsLocked: version.IsLocked, Category: version.Category,
		Status: version.Status, RuleCount: version.RuleCount, AssetCodes: version.AssetCodes,
		NeedsVerify: version.NeedsVerify, PublishedAt: version.PublishedAt,
		PublishedBy: version.PublishedBy, DeprecatedAt: version.DeprecatedAt,
		DeprecatedBy: version.DeprecatedBy, CreatedAt: version.CreatedAt,
		UpdatedAt: version.UpdatedAt, UpdatedBy: version.UpdatedBy,
		IsEnabled: version.IsEnabled,
	}
}

// NewTemplateVersionResponses 批量转换模板版本。
func NewTemplateVersionResponses(versions []repository.TemplateVersionView) []TemplateVersionResponse {
	items := make([]TemplateVersionResponse, 0, len(versions))
	for _, version := range versions {
		items = append(items, NewTemplateVersionResponse(version))
	}
	return items
}

// RuleDraftRequest 是 PUT /api/v1/qc/rules/{id}/draft 请求体（21 §四 DraftRequest 子集）。
type RuleDraftRequest struct {
	RuleName             string         `json:"rule_name" binding:"required,max=200"`
	RuleType             string         `json:"rule_type" binding:"required,max=50"`
	TargetFieldCode      string         `json:"target_field_code" binding:"max=100"`
	RuleConfig           map[string]any `json:"rule_config"`
	ErrorMessageTemplate string         `json:"error_message_template" binding:"max=500"`
	Severity             string         `json:"severity" binding:"required,max=20"`
	Category             string         `json:"category" binding:"max=50"`
	ScoreDeduction       float64        `json:"score_deduction"`
	RemediationStrategy  string         `json:"remediation_strategy" binding:"max=50"`
}

// PublishRuleRequest 是 POST /api/v1/qc/rules/{id}/publish 请求体。
type PublishRuleRequest struct {
	Reason string `json:"reason" binding:"max=500"`
}

// DeprecateRuleRequest 是 POST /api/v1/qc/rules/{id}/deprecate 请求体（原因必填）。
type DeprecateRuleRequest struct {
	Reason string `json:"reason" binding:"required,max=500"`
}

// PublishGateItemResponse 是发布闸口单项结果。
type PublishGateItemResponse struct {
	Check   string `json:"check"`
	Passed  bool   `json:"passed"`
	Message string `json:"message,omitempty"`
	Skipped bool   `json:"skipped,omitempty"`
}

// PublishRuleReportResponse 是规则发布结果（含闸口明细，21 §3.1 逐项错误清单）。
type PublishRuleReportResponse struct {
	Passed  bool                      `json:"passed"`
	Items   []PublishGateItemResponse `json:"items"`
	Version *RuleVersionResponse      `json:"version,omitempty"`
}

// NewPublishRuleReport 转换发布结果。
func NewPublishRuleReport(result service.PublishRuleResult) PublishRuleReportResponse {
	items := make([]PublishGateItemResponse, 0, len(result.Items))
	for _, item := range result.Items {
		items = append(items, PublishGateItemResponse{
			Check: item.Check, Passed: item.Passed, Message: item.Message, Skipped: item.Skipped,
		})
	}
	response := PublishRuleReportResponse{Passed: result.Passed, Items: items}
	if result.Version != nil {
		version := NewRuleVersionResponse(*result.Version)
		response.Version = &version
	}
	return response
}

// RuleGroupVersionResponse 是规则组版本视图（含成员数）。
type RuleGroupVersionResponse struct {
	RuleGroupVersionID int64  `json:"rule_group_version_id"`
	GroupCode          string `json:"group_code"`
	GroupName          string `json:"group_name"`
	Version            string `json:"version"`
	LogicOperator      string `json:"logic_operator,omitempty"`
	// TargetFieldCode 是字段级规则组的目标字段（000016 新增；为空表示跨字段组合规则）。
	TargetFieldCode string `json:"target_field_code,omitempty"`
	// ParentTemplateVersionID 是所属模板（000017 严格父子：规则组必属一个模板）。
	ParentTemplateVersionID int64 `json:"parent_template_version_id,omitempty"`
	// TargetAssetCode 是目标资产（"表"维度）。
	TargetAssetCode     string     `json:"target_asset_code,omitempty"`
	GroupScoreDeduction float64    `json:"group_score_deduction"`
	Status              string     `json:"status"`
	NeedsVerify         bool       `json:"needs_verify"`
	RuleCount           int        `json:"rule_count"`
	EnabledRuleCount    int        `json:"enabled_rule_count"`
	PublishedAt         *time.Time `json:"published_at,omitempty"`
	PublishedBy         string     `json:"published_by,omitempty"`
	DeprecatedAt        *time.Time `json:"deprecated_at,omitempty"`
	DeprecatedBy        string     `json:"deprecated_by,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	// IsEnabled 运行期启用开关（000019；与 status 正交）。
	IsEnabled bool   `json:"is_enabled"`
	UpdatedBy string `json:"updated_by,omitempty"`
}

// NewRuleGroupVersionResponse 转换规则组版本。
func NewRuleGroupVersionResponse(group repository.RuleGroupVersionView) RuleGroupVersionResponse {
	return RuleGroupVersionResponse{
		RuleGroupVersionID: group.ID, GroupCode: group.GroupCode, GroupName: group.GroupName,
		Version: group.Version, LogicOperator: group.LogicOperator,
		TargetFieldCode:         group.TargetFieldCode,
		TargetAssetCode:         group.TargetAssetCode,
		ParentTemplateVersionID: group.TemplateVersionID,
		GroupScoreDeduction:     group.GroupScoreDeduction, Status: group.Status,
		NeedsVerify: group.NeedsVerify, RuleCount: group.RuleCount,
		EnabledRuleCount: group.EnabledRuleCount, PublishedAt: group.PublishedAt,
		PublishedBy: group.PublishedBy, DeprecatedAt: group.DeprecatedAt,
		DeprecatedBy: group.DeprecatedBy, CreatedAt: group.CreatedAt,
		UpdatedAt: group.UpdatedAt, UpdatedBy: group.UpdatedBy,
		IsEnabled: group.IsEnabled,
	}
}

// NewRuleGroupVersionResponses 批量转换规则组版本。
func NewRuleGroupVersionResponses(groups []repository.RuleGroupVersionView) []RuleGroupVersionResponse {
	items := make([]RuleGroupVersionResponse, 0, len(groups))
	for _, group := range groups {
		items = append(items, NewRuleGroupVersionResponse(group))
	}
	return items
}

// QcTemplateCategoryRequest 是模板类别新建/更新请求（25 §三）。
type QcTemplateCategoryRequest struct {
	// Code 新建时可空（服务端生成 CAT###）；更新时忽略（编码不可改，保证引用稳定）。
	Code        string `json:"code" binding:"max=50"`
	Name        string `json:"name" binding:"required,max=100"`
	Description string `json:"description" binding:"max=500"`
	SortOrder   int    `json:"sort_order"`
	IsEnabled   *bool  `json:"is_enabled"`
}

// QcTemplateCategoryResponse 是模板类别响应。
type QcTemplateCategoryResponse struct {
	CategoryID  int64  `json:"category_id"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	SortOrder   int    `json:"sort_order"`
	IsEnabled   bool   `json:"is_enabled"`
	CreatedAt   string `json:"created_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// NewQcTemplateCategoryResponse 转换模板类别。
func NewQcTemplateCategoryResponse(item repository.QcTemplateCategory) QcTemplateCategoryResponse {
	return QcTemplateCategoryResponse{
		CategoryID: item.ID, Code: item.Code, Name: item.Name, Description: item.Description,
		SortOrder: item.SortOrder, IsEnabled: item.IsEnabled,
		CreatedAt: item.CreatedAt.Format(time.RFC3339), UpdatedAt: item.UpdatedAt.Format(time.RFC3339),
	}
}

// NewQcTemplateCategoryResponses 批量转换。
func NewQcTemplateCategoryResponses(items []repository.QcTemplateCategory) []QcTemplateCategoryResponse {
	out := make([]QcTemplateCategoryResponse, 0, len(items))
	for _, item := range items {
		out = append(out, NewQcTemplateCategoryResponse(item))
	}
	return out
}
