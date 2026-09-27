// Package dto 的 QC 配置读取传输对象（21 §二/§四；25 §3.4 配置页）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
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
	UpdatedBy           string         `json:"updated_by,omitempty"`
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
	TemplateVersionID int64      `json:"template_version_id"`
	TemplateCode      string     `json:"template_code"`
	TemplateName      string     `json:"template_name"`
	Version           string     `json:"version"`
	Category          string     `json:"category,omitempty"`
	Status            string     `json:"status"`
	RuleCount         int        `json:"rule_count"`
	AssetCodes        []string   `json:"asset_codes,omitempty"`
	NeedsVerify       bool       `json:"needs_verify"`
	PublishedAt       *time.Time `json:"published_at,omitempty"`
	PublishedBy       string     `json:"published_by,omitempty"`
	DeprecatedAt      *time.Time `json:"deprecated_at,omitempty"`
	DeprecatedBy      string     `json:"deprecated_by,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	UpdatedBy         string     `json:"updated_by,omitempty"`
}

// NewTemplateVersionResponse 转换模板版本。
func NewTemplateVersionResponse(version repository.TemplateVersionView) TemplateVersionResponse {
	return TemplateVersionResponse{
		TemplateVersionID: version.ID, TemplateCode: version.TemplateCode,
		TemplateName: version.TemplateName, Version: version.Version, Category: version.Category,
		Status: version.Status, RuleCount: version.RuleCount, AssetCodes: version.AssetCodes,
		NeedsVerify: version.NeedsVerify, PublishedAt: version.PublishedAt,
		PublishedBy: version.PublishedBy, DeprecatedAt: version.DeprecatedAt,
		DeprecatedBy: version.DeprecatedBy, CreatedAt: version.CreatedAt,
		UpdatedAt: version.UpdatedAt, UpdatedBy: version.UpdatedBy,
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
