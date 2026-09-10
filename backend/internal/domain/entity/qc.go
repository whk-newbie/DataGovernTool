// Package entity 的质控实体（02 §5、21 §二）。
package entity

import "time"

// QcRuleVersion 是规则版本（02 §5.1 qc_rule_versions）。
type QcRuleVersion struct {
	ID                   int64
	TenantID             int64
	RuleCode             string
	RuleName             string
	Version              string
	RuleType             string
	TargetFieldCode      string
	RuleConfig           map[string]any
	ErrorMessageTemplate string
	Severity             string
	Category             string
	ScoreDeduction       float64
	RemediationStrategy  string
	Status               string
	NeedsVerify          bool
	PublishedAt          *time.Time
	UpdatedBy            string
}

// SQLTemplate 从 rule_config 中取 SQL 模板（custom_sql 规则）。
func (r QcRuleVersion) SQLTemplate() string {
	if r.RuleConfig == nil {
		return ""
	}
	if value, ok := r.RuleConfig["sql_template"]; ok {
		if text, ok := value.(string); ok {
			return text
		}
	}
	return ""
}

// QcRuleGroupVersion 是规则组版本（02 §5.2）。
type QcRuleGroupVersion struct {
	ID          int64
	TenantID    int64
	GroupCode   string
	GroupName   string
	Version     string
	Status      string
	NeedsVerify bool
}

// QcTemplateVersion 是质控模板版本（02 §5.4）。
type QcTemplateVersion struct {
	ID           int64
	TenantID     int64
	TemplateCode string
	TemplateName string
	Version      string
	Category     string
	Status       string
	NeedsVerify  bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// TemplateAssetBinding 是模板-资产绑定（02 §5.5）。
type TemplateAssetBinding struct {
	AssetCode      string
	AssetAlias     string
	RequiredForRun bool
}

// QcRun 是质控运行（02 §5.9 qc_runs）。
type QcRun struct {
	ID             int64
	TenantID       int64
	QcSnapshotID   int64
	RunNo          string
	Status         string
	ExecutionMode  string
	StartedAt      *time.Time
	CompletedAt    *time.Time
	TimeoutSeconds int
	MaxIssues      int
	CreatedBy      string
	CreatedAt      time.Time
}

// QcSummary 是单规则质控汇总（02 §5.10 qc_summaries）。
type QcSummary struct {
	ID             int64
	TenantID       int64
	QcRunID        int64
	RuleVersionID  int64
	RuleCode       string
	RuleName       string
	Severity       string
	TotalChecked   int
	IssueCount     int
	PassCount      int
	PassRate       float64
	ScoreDeduction float64
	ExecutionMs    int
}

// QcIssue 是质控问题（02 §5.11 qc_issues）。
type QcIssue struct {
	ID             int64
	TenantID       int64
	QcRunID        int64
	IssueNo        string
	AssetCode      string
	RecordID       int64
	NaturalKey     string
	RuleVersionID  int64
	FieldCode      string
	FieldValue     string
	ErrorMessage   string
	Severity       string
	Category       string
	ScoreDeduction float64
	Status         string
	CreatedAt      time.Time
}
