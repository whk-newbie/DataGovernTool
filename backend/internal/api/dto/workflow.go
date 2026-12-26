// Package dto 的工作流注册传输对象（06 §2.2-2.3/§十六、16 §3.3）。
package dto

// WorkflowRegisterRequest 是 POST /agent/v1/workflows/register 请求体。
//
// 安全约定（16 §3.2 S-3）：不含 agent_id/tenant_id —— 身份一律取自机器面凭证；
// 请求体即使自报同名段也会被 JSON 解码忽略。
type WorkflowRegisterRequest struct {
	WorkflowCode    string `json:"workflow_code" binding:"required,max=100"`
	WorkflowVersion string `json:"workflow_version" binding:"required,max=50"`

	Name        string `json:"name" binding:"max=200"`
	Description string `json:"description"`
	Category    string `json:"category" binding:"max=50"`

	// TaskKind 本轮仅接受 capture（缺省 capture；fill 明确 400）。
	TaskKind string `json:"task_kind" binding:"max=20"`
	// ExecutionMode 缺省 api；允许 api|browser。BrowserEngine 缺省 none；允许 none|playwright|selenium。
	ExecutionMode string `json:"execution_mode" binding:"max=20"`
	BrowserEngine string `json:"browser_engine" binding:"max=20"`
	// SessionScope 缺省 task；允许 task|run。
	SessionScope string `json:"session_scope" binding:"max=20"`

	InputSchema     map[string]any `json:"input_schema"`
	AgentCapability map[string]any `json:"agent_capability"`
	RetryPolicy     map[string]any `json:"retry_policy"`
	TimeoutPolicy   map[string]any `json:"timeout_policy"`

	// OutputSchema 必填：结构复用 ContractSubmitRequest（asset_code/asset_name/.../fields）。
	OutputSchema *ContractSubmitRequest `json:"output_schema" binding:"required"`
}

// WorkflowRegisterResponse 是注册结果。
//
// HTTP 200 表示注册被受理（draft 也 200）；requires_review=true 表示契约尚在
// submitted/draft/review，待契约发布后 Agent 重注册即可把工作流版本升为 published。
type WorkflowRegisterResponse struct {
	WorkflowCode          string `json:"workflow_code"`
	WorkflowName          string `json:"workflow_name"`
	WorkflowDefinitionID  int64  `json:"workflow_definition_id"`
	WorkflowVersionID     int64  `json:"workflow_version_id"`
	WorkflowVersion       string `json:"workflow_version"`
	WorkflowVersionStatus string `json:"workflow_version_status"`
	ExecutionMode         string `json:"execution_mode"`
	BrowserEngine         string `json:"browser_engine"`

	AssetID   int64  `json:"asset_id"`
	AssetCode string `json:"asset_code"`

	ContractVersionID int64  `json:"contract_version_id"`
	ContractVersion   string `json:"contract_version"`
	ContractStatus    string `json:"contract_status"`

	AutoPublished  bool `json:"auto_published"`
	RequiresReview bool `json:"requires_review"`

	BindingID   int64  `json:"binding_id"`
	BindingType string `json:"binding_type"`
	IsRequired  bool   `json:"is_required"`
}
