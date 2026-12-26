// Package entity 的工作流定义、版本与资产绑定实体（01 §3.1/§3.2、02 §4.5、06 §十六）。
package entity

import "time"

// 工作流版本状态枚举（01 §3.2 workflow_versions.status）。
const (
	WorkflowVersionDraft      = "draft"
	WorkflowVersionPublished  = "published"
	WorkflowVersionDeprecated = "deprecated"
)

// 工作流任务类型（01 §3.1 workflow_definitions.task_kind）。
const (
	WorkflowTaskKindCapture = "capture"
	WorkflowTaskKindFill    = "fill"
)

// 工作流资产绑定类型（02 §4.5 workflow_asset_bindings.binding_type）。
const (
	WorkflowBindingProduce = "produce"
	WorkflowBindingConsume = "consume"
)

// WorkflowDefinition 是工作流定义（01 §3.1）。
type WorkflowDefinition struct {
	ID          int64
	Code        string
	Name        string
	Description string
	Category    string
	TaskKind    string
	IsSystem    bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// WorkflowVersion 是工作流版本（01 §3.2）。
//
// OutputSchema 即 Agent 上报的 output_schema（ContractSubmitRequest 形状）；
// 已发布版本的 OutputSchema 不可变，注册路径据此做 schema 一致性预检（06 §十六）。
type WorkflowVersion struct {
	ID                   int64
	WorkflowDefinitionID int64
	Version              string
	Status               string
	InputSchema          map[string]any
	QueuePayloadSchema   map[string]any
	OutputSchema         map[string]any
	ExecutionMode        string
	BrowserEngine        string
	SessionScope         string
	AgentCapability      map[string]any
	ImportMode           string
	RetryPolicy          map[string]any
	TimeoutPolicy        map[string]any
	PublishedAt          *time.Time
	PublishedBy          string
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// WorkflowAssetBinding 是工作流版本与资产契约版本的绑定（02 §4.5）。
type WorkflowAssetBinding struct {
	ID                int64
	WorkflowVersionID int64
	DataAssetID       int64
	ContractVersionID int64
	BindingType       string
	IsRequired        bool
	CreatedAt         time.Time
}
