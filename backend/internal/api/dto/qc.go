// Package dto 的质控传输对象（02 §5、05 §六、21 §四）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/qc/lifecycle"
)

// QcRunRequest 是 POST /api/v1/qc/runs 请求体。
type QcRunRequest struct {
	TemplateVersionID int64 `json:"template_version_id" binding:"required"`
	CaptureBatchID    int64 `json:"capture_batch_id" binding:"required"`
	MaxIssues         int   `json:"max_issues"`
	TimeoutSeconds    int   `json:"timeout_seconds"`
	// Mode：async（正式运行，落库）| sandbox（试跑，仅返回样本统计）。
	Mode string `json:"mode"`
}

// QcRuleResultResponse 是单规则执行结果。
type QcRuleResultResponse struct {
	RuleVersionID int64   `json:"rule_version_id"`
	RuleCode      string  `json:"rule_code"`
	Status        string  `json:"status"`
	IssueCount    int     `json:"issue_count"`
	TotalChecked  int     `json:"total_checked"`
	PassRate      float64 `json:"pass_rate"`
	ExecutionMs   int     `json:"execution_ms"`
	Error         string  `json:"error,omitempty"`
}

// QcRunResponse 是质控运行响应。
type QcRunResponse struct {
	QcRunID     int64                  `json:"qc_run_id"`
	RunNo       string                 `json:"run_no"`
	Status      string                 `json:"status"`
	TotalIssues int                    `json:"total_issues"`
	DurationMs  int                    `json:"duration_ms"`
	RuleResults []QcRuleResultResponse `json:"rule_results"`
}

// QcRunBrief 是运行详情视图。
type QcRunBrief struct {
	QcRunID        int64      `json:"qc_run_id"`
	TenantID       int64      `json:"tenant_id"`
	QcSnapshotID   int64      `json:"qc_snapshot_id"`
	RunNo          string     `json:"run_no"`
	Status         string     `json:"status"`
	ExecutionMode  string     `json:"execution_mode"`
	TimeoutSeconds int        `json:"timeout_seconds"`
	MaxIssues      int        `json:"max_issues"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	CompletedAt    *time.Time `json:"completed_at,omitempty"`
	CreatedBy      string     `json:"created_by,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

// QcSummaryBrief 是规则汇总视图。
type QcSummaryBrief struct {
	SummaryID      int64   `json:"summary_id"`
	RuleVersionID  int64   `json:"rule_version_id"`
	RuleCode       string  `json:"rule_code,omitempty"`
	RuleName       string  `json:"rule_name,omitempty"`
	Severity       string  `json:"severity,omitempty"`
	TotalChecked   int     `json:"total_checked"`
	IssueCount     int     `json:"issue_count"`
	PassCount      int     `json:"pass_count"`
	PassRate       float64 `json:"pass_rate"`
	ScoreDeduction float64 `json:"total_score_deduction"`
	ExecutionMs    int     `json:"execution_time_ms"`
}

// QcIssueBrief 是质控问题视图（02 §5.11）。
type QcIssueBrief struct {
	IssueID        int64     `json:"issue_id"`
	IssueNo        string    `json:"issue_no"`
	QcRunID        int64     `json:"qc_run_id"`
	AssetCode      string    `json:"asset_code"`
	RecordID       int64     `json:"record_id"`
	NaturalKey     string    `json:"natural_key_value,omitempty"`
	RuleVersionID  int64     `json:"rule_version_id"`
	FieldCode      string    `json:"field_code,omitempty"`
	FieldValue     string    `json:"field_value,omitempty"`
	ErrorMessage   string    `json:"error_message,omitempty"`
	Severity       string    `json:"severity,omitempty"`
	Category       string    `json:"category,omitempty"`
	ScoreDeduction float64   `json:"score_deduction"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
}

// PublishReportResponse 是发布闸口报告视图（21 §三：逐对象错误清单）。
type PublishReportResponse struct {
	Passed bool                  `json:"passed"`
	Errors []lifecycle.GateError `json:"errors"`
}

// NewQcRunResponse 转换运行结果。
func NewQcRunResponse(resultID int64, runNo, status string, totalIssues, durationMs int, rules []QcRuleResultResponse) QcRunResponse {
	if rules == nil {
		rules = []QcRuleResultResponse{}
	}
	return QcRunResponse{
		QcRunID: resultID, RunNo: runNo, Status: status,
		TotalIssues: totalIssues, DurationMs: durationMs, RuleResults: rules,
	}
}

// NewQcRunBrief 转换运行详情。
func NewQcRunBrief(run entity.QcRun) QcRunBrief {
	return QcRunBrief{
		QcRunID: run.ID, TenantID: run.TenantID, QcSnapshotID: run.QcSnapshotID, RunNo: run.RunNo,
		Status: run.Status, ExecutionMode: run.ExecutionMode, TimeoutSeconds: run.TimeoutSeconds,
		MaxIssues: run.MaxIssues, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt,
		CreatedBy: run.CreatedBy, CreatedAt: run.CreatedAt,
	}
}

// NewQcSummaryBriefs 转换规则汇总列表。
func NewQcSummaryBriefs(summaries []entity.QcSummary) []QcSummaryBrief {
	result := make([]QcSummaryBrief, 0, len(summaries))
	for _, summary := range summaries {
		result = append(result, QcSummaryBrief{
			SummaryID: summary.ID, RuleVersionID: summary.RuleVersionID, RuleCode: summary.RuleCode,
			RuleName: summary.RuleName, Severity: summary.Severity, TotalChecked: summary.TotalChecked,
			IssueCount: summary.IssueCount, PassCount: summary.PassCount, PassRate: summary.PassRate,
			ScoreDeduction: summary.ScoreDeduction, ExecutionMs: summary.ExecutionMs,
		})
	}
	return result
}

// NewQcIssueBriefs 转换问题列表。
func NewQcIssueBriefs(issues []entity.QcIssue) []QcIssueBrief {
	result := make([]QcIssueBrief, 0, len(issues))
	for _, issue := range issues {
		result = append(result, QcIssueBrief{
			IssueID: issue.ID, IssueNo: issue.IssueNo, QcRunID: issue.QcRunID, AssetCode: issue.AssetCode,
			RecordID: issue.RecordID, NaturalKey: issue.NaturalKey, RuleVersionID: issue.RuleVersionID,
			FieldCode: issue.FieldCode, FieldValue: issue.FieldValue, ErrorMessage: issue.ErrorMessage,
			Severity: issue.Severity, Category: issue.Category, ScoreDeduction: issue.ScoreDeduction,
			Status: issue.Status, CreatedAt: issue.CreatedAt,
		})
	}
	return result
}

// CreateRuleRequest 是 POST /api/v1/qc/rules 与 PUT /api/v1/qc/rules/{id} 请求体。
//
// rule_code 可空：为空时由服务端生成 `R0001` 形式编号（参考实现经验：编号不该让人手填）。
type CreateRuleRequest struct {
	RuleCode string `json:"rule_code" binding:"max=100"`
	RuleName string `json:"rule_name" binding:"required,max=200"`
	// RuleType 用业务叫法（required/regex/range/enum/not_in/eq/ne/…），服务端翻译为规范类型。
	RuleType string `json:"rule_type" binding:"required,max=50"`
	// RuleGroupVersionID 是所属规则组（业务方口径：必选，模板←规则组←规则）。
	RuleGroupVersionID   int64          `json:"rule_group_version_id" binding:"required"`
	TargetAssetCode      string         `json:"target_asset_code" binding:"max=100"`
	TargetFieldCode      string         `json:"target_field_code" binding:"max=100"`
	RuleConfig           map[string]any `json:"rule_config" binding:"required"`
	ErrorMessageTemplate string         `json:"error_message_template" binding:"max=500"`
	Severity             string         `json:"severity" binding:"max=20"`
	Category             string         `json:"category" binding:"max=50"`
	ScoreDeduction       float64        `json:"score_deduction"`
	RemediationStrategy  string         `json:"remediation_strategy" binding:"max=50"`
}

// CreateRuleGroupRequest 是规则组新建/编辑请求体。
type CreateRuleGroupRequest struct {
	GroupCode string `json:"group_code" binding:"max=100"`
	GroupName string `json:"group_name" binding:"required,max=200"`
	// TemplateVersionID 是所属模板（业务方口径：必选，模板←规则组←规则）。
	TemplateVersionID   int64   `json:"template_version_id" binding:"required"`
	LogicOperator       string  `json:"logic_operator" binding:"max=10"`
	TargetAssetCode     string  `json:"target_asset_code" binding:"max=100"`
	TargetFieldCode     string  `json:"target_field_code" binding:"max=100"`
	GroupScoreDeduction float64 `json:"group_score_deduction"`
}

// CreateTemplateRequest 是模板新建/编辑请求体。
type CreateTemplateRequest struct {
	TemplateCode string `json:"template_code" binding:"max=100"`
	TemplateName string `json:"template_name" binding:"required,max=200"`
	Category     string `json:"category" binding:"max=50"`
	Description  string `json:"description" binding:"max=2000"`
}

// DuplicateTemplateRequest 是复制模板请求体（可空：默认"原名（副本）"+ 1.0）。
type DuplicateTemplateRequest struct {
	TemplateName string `json:"template_name" binding:"max=200"`
	Version      string `json:"version" binding:"max=50"`
}

// QcMemberRequest 是成员操作请求体（模板成员二选一；规则组成员只用 rule_version_id）。
type QcMemberRequest struct {
	RuleVersionID      int64 `json:"rule_version_id"`
	RuleGroupVersionID int64 `json:"rule_group_version_id"`
	RuleOrder          int   `json:"rule_order"`
}
