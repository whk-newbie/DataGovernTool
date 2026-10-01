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
	// IsEnabled 运行期启用开关（000019；停用后该规则不参与执行）。
	IsEnabled   bool
	PublishedAt *time.Time
	UpdatedBy   string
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
	// IsEnabled 运行期启用开关（000019；停用后组内规则整体不参与执行）。
	IsEnabled bool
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

// BackgroundJob 是后台作业（03 §7.1）。
type BackgroundJob struct {
	ID             int64
	TenantID       int64
	JobType        string
	JobName        string
	Status         string
	RetryCount     int
	MaxRetries     int
	Payload        map[string]any
	LeaseToken     *string
	LeaseExpiresAt *time.Time
	ErrorMessage   string
	StartedAt      *time.Time
	CompletedAt    *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// 作业状态（03 §7.1：queued, running, succeeded, retry_wait, failed, cancelled, timed_out）。
const (
	JobQueued    = "queued"
	JobRunning   = "running"
	JobSucceeded = "succeeded"
	JobRetryWait = "retry_wait"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
	JobTimedOut  = "timed_out"
)

// jobPoolByType 是作业类型到线程池名的映射（03 §7.1 pool_name NOT NULL）。
var jobPoolByType = map[string]string{
	"qc_config_import": "importPool",
	"qc_config_export": "exportPool",
	"import":           "importPool",
	"qc_run":           "qcPool",
	"recheck":          "qcPool",
	"fill_import":      "fillPool",
	"fill_export":      "fillPool",
	"archive":          "fillPool",
}

// JobPoolName 返回作业类型对应的线程池名（未登记类型归入 importPool 之外的默认池）。
func JobPoolName(jobType string) string {
	if pool, ok := jobPoolByType[jobType]; ok {
		return pool
	}
	return "defaultPool"
}
