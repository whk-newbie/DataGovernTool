// Package dto 的机器面（/agent/v1）与任务面传输对象（14 §4）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// AgentRegisterRequest 是 POST /agent/v1/register 请求体（16 §3.1）。
type AgentRegisterRequest struct {
	EnrollmentToken string `json:"enrollment_token" binding:"required"`
	AgentName       string `json:"agent_name" binding:"max=100"`
	DisplayName     string `json:"display_name" binding:"max=200"`
	ImageVersion    string `json:"image_version" binding:"max=50"`
	// TenantID 可选：仅用于与注册码绑定租户比对（错误租户明确拒绝）；归属始终以注册码为准。
	TenantID int64 `json:"tenant_id"`
	// CSRPEM 是 auth_type=mtls 注册码必需的客户端证书请求（16 §3.1 第 2 步）；
	// CSR 中的 Subject/SAN 不采信，证书 CN 固定为注册码绑定的 agent_name。
	CSRPEM string `json:"csr_pem" binding:"max=32768"`
}

// AgentRegisterResponse 是注册结果：
//   - token 注册码：返回 api_key（仅此一次）与 expires_at；
//   - mtls 注册码：返回签发证书材料（certificate_pem/ca_certificate_pem/cert_serial/
//     cert_fingerprint/cert_not_after），**不返回 api_key**。
type AgentRegisterResponse struct {
	AgentID   int64  `json:"agent_id"`
	TenantID  int64  `json:"tenant_id"`
	AgentName string `json:"agent_name"`
	AuthType  string `json:"auth_type"`

	APIKey    string     `json:"api_key,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`

	CertificatePEM   string     `json:"certificate_pem,omitempty"`
	CACertificatePEM string     `json:"ca_certificate_pem,omitempty"`
	CertSerial       string     `json:"cert_serial,omitempty"`
	CertFingerprint  string     `json:"cert_fingerprint,omitempty"`
	CertNotAfter     *time.Time `json:"cert_not_after,omitempty"`
}

// AgentRenewCertificateRequest 是 POST /agent/v1/certificate/renew 请求体（16 §4.1 证书续期）。
type AgentRenewCertificateRequest struct {
	CSRPEM string `json:"csr_pem" binding:"required,max=32768"`
}

// AgentRenewCertificateResponse 是证书续期响应（新证书材料；旧证书指纹立即失效）。
type AgentRenewCertificateResponse struct {
	AgentID          int64     `json:"agent_id"`
	TenantID         int64     `json:"tenant_id"`
	AgentName        string    `json:"agent_name"`
	AuthType         string    `json:"auth_type"`
	CertificatePEM   string    `json:"certificate_pem"`
	CACertificatePEM string    `json:"ca_certificate_pem"`
	CertSerial       string    `json:"cert_serial"`
	CertFingerprint  string    `json:"cert_fingerprint"`
	CertNotAfter     time.Time `json:"cert_not_after"`
}

// AgentCredentialAcquireRequest 是 POST /agent/v1/credentials:acquire 请求体（20 §七）。
//
// 安全约定：
//   - 不含 agent_id/tenant_id：身份与租户一律取自机器面凭证解析结果（16 §3.2 S-3），
//     请求体自报的 agent_id/tenant_id 会被忽略；
//   - 请求只携带凭证名（引用标签），不携带也不回显任何明文值；
//   - 字段校验在服务层完成（错误信息不回显用户输入），这里不加绑定标签，
//     避免底层 JSON 错误消息回显请求内容。
type AgentCredentialAcquireRequest struct {
	RunID        int64    `json:"run_id"`
	WorkflowCode string   `json:"workflow_code"`
	Purpose      string   `json:"purpose"`
	Names        []string `json:"names"`
}

// AgentCredentialAcquireItem 是单个成功取用的凭证。
//
// 注意：Value 是解析后的明文，**只允许出现在本次 HTTP 响应中**，
// 绝不写入日志、审计、错误消息或数据库。
type AgentCredentialAcquireItem struct {
	Name         string `json:"name"`
	CredentialID int64  `json:"credential_id"`
	TargetSystem string `json:"target_system"`
	Version      int    `json:"version"`
	Value        string `json:"value"`
}

// AgentCredentialAcquireResponse 是目标凭证取用响应（顺序与请求 names 一致）。
type AgentCredentialAcquireResponse struct {
	Credentials []AgentCredentialAcquireItem `json:"credentials"`
}

// ClaimTaskRequest 是 POST /agent/v1/tasks:claim 请求体（14 §4.4）。
//
// 注意：不含 agent_id —— 身份以凭证为准（16 §3.2 S-3）。
type ClaimTaskRequest struct {
	RunID          int64  `json:"run_id" binding:"required"`
	CaptureBatchID int64  `json:"capture_batch_id" binding:"required"`
	WorkflowCode   string `json:"workflow_code" binding:"required,max=100"`
}

// ClaimTaskResponse 是领取结果（空队列返回 task=null）。
type ClaimTaskResponse struct {
	Task *TaskItemResponse `json:"task"`
}

// TaskItemResponse 是任务条目（14 §4.4 TaskItem）。
type TaskItemResponse struct {
	ID             int64          `json:"id"`
	AttemptNo      int            `json:"attempt_no"`
	Payload        map[string]any `json:"payload"`
	LeaseToken     string         `json:"lease_token"`
	LeaseExpiresAt time.Time      `json:"lease_expires_at"`
	TaskName       string         `json:"task_name,omitempty"`
}

// NewTaskItemResponse 转换任务条目。
func NewTaskItemResponse(item entity.TaskQueueItem) TaskItemResponse {
	response := TaskItemResponse{
		ID:        item.ID,
		AttemptNo: item.AttemptCount,
		Payload:   item.Payload,
		TaskName:  item.TaskName,
	}
	if item.LeaseToken != nil {
		response.LeaseToken = *item.LeaseToken
	}
	if item.LeaseExpiresAt != nil {
		response.LeaseExpiresAt = *item.LeaseExpiresAt
	}
	return response
}

// SubmitResultRequest 是 POST /agent/v1/capture-results 请求体（14 §4.5）。
type SubmitResultRequest struct {
	QueueItemID     int64          `json:"queue_item_id" binding:"required"`
	AttemptNo       int            `json:"attempt_no" binding:"required"`
	LeaseToken      string         `json:"lease_token" binding:"required"`
	Outcome         string         `json:"outcome" binding:"required"`
	SourceData      map[string]any `json:"source_data"`
	SourceSystem    string         `json:"source_system" binding:"max=100"`
	SourceRecordID  string         `json:"source_record_id" binding:"max=200"`
	ErrorMessage    string         `json:"error_message"`
	ExecutionTimeMs int            `json:"execution_time_ms"`
}

// SubmitResultResponse 是结果提交响应（14 §4.5）。
type SubmitResultResponse struct {
	TaskResultID int64  `json:"task_result_id"`
	Accepted     bool   `json:"accepted"`
	IsFinal      bool   `json:"is_final"`
	Reason       string `json:"reason,omitempty"`
}

// HeartbeatRequest 是 POST /agent/v1/heartbeat 请求体（14 §4.6）。
type HeartbeatRequest struct {
	Status              string              `json:"status"`
	CurrentRunID        *int64              `json:"current_run_id"`
	ProcessCount        int                 `json:"process_count"`
	WorkflowCode        string              `json:"workflow_code" binding:"max=100"`
	CPUUsagePercent     *float64            `json:"cpu_usage_percent"`
	MemoryUsageMB       *int64              `json:"memory_usage_mb"`
	MemoryTotalMB       *int64              `json:"memory_total_mb"`
	DiskUsagePercent    *float64            `json:"disk_usage_percent"`
	BrowserProcessCount int                 `json:"browser_process_count"`
	Workers             []WorkerStatRequest `json:"workers"`
}

// WorkerStatRequest 是 worker 级心跳（14 §4.8）。
type WorkerStatRequest struct {
	WorkerID            int        `json:"worker_id" binding:"required"`
	Status              string     `json:"status"`
	CPUPercent          *float64   `json:"cpu_percent"`
	MemoryMB            *int64     `json:"memory_mb"`
	BrowserProcessCount int        `json:"browser_process_count"`
	TasksExecuted       int        `json:"tasks_executed"`
	TasksSucceeded      int        `json:"tasks_succeeded"`
	TasksFailed         int        `json:"tasks_failed"`
	StartedAt           *time.Time `json:"started_at"`
	CompletedAt         *time.Time `json:"completed_at"`
}

// ToWorkerStats 转换 worker 统计（agent_id/run_id 由服务端填充）。
func ToWorkerStats(requests []WorkerStatRequest) []entity.WorkerStat {
	workers := make([]entity.WorkerStat, 0, len(requests))
	for _, item := range requests {
		workers = append(workers, entity.WorkerStat{
			WorkerID:            item.WorkerID,
			Status:              item.Status,
			CPUPercent:          item.CPUPercent,
			MemoryMB:            item.MemoryMB,
			BrowserProcessCount: item.BrowserProcessCount,
			TasksExecuted:       item.TasksExecuted,
			TasksSucceeded:      item.TasksSucceeded,
			TasksFailed:         item.TasksFailed,
			StartedAt:           item.StartedAt,
			CompletedAt:         item.CompletedAt,
		})
	}
	return workers
}

// RunLifecycleRequest 是 run 生命周期回调请求体（14 §4.3）。
type RunLifecycleRequest struct {
	AgentID        int64  `json:"agent_id"` // 冗余展示，服务端以凭证为准
	Reason         string `json:"reason"`
	CompletedCount int    `json:"completed_count"`
	FailedCount    int    `json:"failed_count"`
}

// DispatchRequest 是 POST /api/v1/tasks/dispatch 请求体（14 §4.1）。
type DispatchRequest struct {
	IdempotencyKey    string `json:"idempotency_key" binding:"required,max=100"`
	WorkflowCode      string `json:"workflow_code" binding:"required,max=100"`
	WorkflowVersion   string `json:"workflow_version" binding:"required,max=50"`
	AgentID           int64  `json:"agent_id" binding:"required"`
	BusinessBatchName string `json:"business_batch_name" binding:"required,max=200"`
	CaptureBatchName  string `json:"capture_batch_name" binding:"required,max=200"`

	AgentExecutionConfig  AgentExecutionConfigRequest `json:"agent_execution_config" binding:"required"`
	WorkflowRuntimeConfig map[string]any              `json:"workflow_runtime_config"`
	DataSource            DataSourceRequest           `json:"data_source" binding:"required"`
}

// AgentExecutionConfigRequest 是统一执行配置（14 §4.1 R-4）。
type AgentExecutionConfigRequest struct {
	ProcessCount       int `json:"process_count" binding:"required,min=1,max=32"`
	TaskTimeoutSeconds int `json:"task_timeout_seconds" binding:"required,min=30"`
	MaxRetries         int `json:"max_retries" binding:"max=10"`
}

// DataSourceRequest 是下发数据源（14 §4.1；items 由文件解析/查询结果填充）。
type DataSourceRequest struct {
	Type         string            `json:"type" binding:"required"`
	FileID       int64             `json:"file_id"`
	QueryParams  map[string]any    `json:"query_params"`
	SourceSystem string            `json:"source_system" binding:"max=100"`
	Items        []TaskSpecRequest `json:"items" binding:"required,min=1,dive"`
}

// TaskSpecRequest 是单条任务规格。
type TaskSpecRequest struct {
	TaskName string         `json:"task_name" binding:"max=200"`
	Payload  map[string]any `json:"payload" binding:"required"`
}

// RunResponse 是 run 视图。
type RunResponse struct {
	RunID            int64      `json:"run_id"`
	RunNo            string     `json:"run_no"`
	TenantID         int64      `json:"tenant_id"`
	AgentID          int64      `json:"agent_id"`
	ExecutionBatchID int64      `json:"execution_batch_id"`
	Status           string     `json:"status"`
	SourceSystem     string     `json:"source_system,omitempty"`
	CompletedCount   int        `json:"completed_count"`
	FailedCount      int        `json:"failed_count"`
	ErrorMessage     string     `json:"error_message,omitempty"`
	AcceptedAt       *time.Time `json:"accepted_at,omitempty"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	CompletedAt      *time.Time `json:"completed_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
}

// NewRunResponse 转换 run。
func NewRunResponse(run entity.TaskRun) RunResponse {
	return RunResponse{
		RunID:            run.ID,
		RunNo:            run.RunNo,
		TenantID:         run.TenantID,
		AgentID:          run.AgentID,
		ExecutionBatchID: run.ExecutionBatchID,
		Status:           run.Status,
		SourceSystem:     run.SourceSystem,
		CompletedCount:   run.CompletedCount,
		FailedCount:      run.FailedCount,
		ErrorMessage:     run.ErrorMessage,
		AcceptedAt:       run.AcceptedAt,
		StartedAt:        run.StartedAt,
		CompletedAt:      run.CompletedAt,
		CreatedAt:        run.CreatedAt,
	}
}

// EnrollmentRequest 是 POST /api/v1/agents/{agent_id}/enrollment 请求体。
type EnrollmentRequest struct {
	TenantID   int64  `json:"tenant_id" binding:"required"`
	AgentName  string `json:"agent_name" binding:"required,max=100"`
	AuthType   string `json:"auth_type" binding:"max=20"`
	TTLMinutes int    `json:"ttl_minutes"`
}

// BindAgentCertRequest 是 POST /api/v1/agents/{agent_id}/certificate 请求体（16 §4.1）。
//
// 指纹口径：SHA-256 十六进制（允许带冒号/大写，服务端归一化）；
// `not_after` 可选：填了就在 mTLS 认证时额外校验有效期（TLS 层已校验，双保险）。
type BindAgentCertRequest struct {
	TenantID    int64      `json:"tenant_id" binding:"required"`
	Fingerprint string     `json:"fingerprint" binding:"required,max=200"`
	Serial      string     `json:"serial" binding:"max=100"`
	NotAfter    *time.Time `json:"not_after"`
}

// RevokeAgentRequest 是 POST /api/v1/agents/{agent_id}/revoke 请求体。
type RevokeAgentRequest struct {
	TenantID int64  `json:"tenant_id" binding:"required"`
	Reason   string `json:"reason" binding:"max=500"`
}

// RotateCredentialRequest 是 POST /api/v1/agents/{agent_id}/rotate 请求体（16 §四）。
//
// tenant_id 必填：管理端可能跨租户查看（平台管理员），显式传入避免误轮换其它租户的 Agent。
type RotateCredentialRequest struct {
	TenantID int64  `json:"tenant_id" binding:"required"`
	Reason   string `json:"reason" binding:"max=500"`
}

// DispatchTemplateRequest 是下发模板创建/更新请求体（08 §六）。
//
// 字段与 `task_dispatch_templates` 一一对应；执行配置沿用 14 §4.1 R-4 的统一执行配置。
type DispatchTemplateRequest struct {
	TemplateName          string                      `json:"template_name" binding:"required,max=200"`
	WorkflowCode          string                      `json:"workflow_code" binding:"required,max=100"`
	AgentExecutionConfig  AgentExecutionConfigRequest `json:"agent_execution_config" binding:"required"`
	WorkflowRuntimeConfig map[string]any              `json:"workflow_runtime_config"`
	DataSourceType        string                      `json:"data_source_type" binding:"max=50"`
}

// DispatchTemplateResponse 是下发模板视图。
type DispatchTemplateResponse struct {
	TemplateID            int64          `json:"template_id"`
	TemplateName          string         `json:"template_name"`
	WorkflowCode          string         `json:"workflow_code"`
	AgentExecutionConfig  map[string]any `json:"agent_execution_config"`
	WorkflowRuntimeConfig map[string]any `json:"workflow_runtime_config"`
	DataSourceType        string         `json:"data_source_type,omitempty"`
	CreatedBy             string         `json:"created_by,omitempty"`
	CreatedAt             time.Time      `json:"created_at"`
	UpdatedAt             time.Time      `json:"updated_at"`
}

// NewDispatchTemplateResponse 转换模板视图。
func NewDispatchTemplateResponse(item repository.DispatchTemplate) DispatchTemplateResponse {
	return DispatchTemplateResponse{
		TemplateID: item.ID, TemplateName: item.TemplateName, WorkflowCode: item.WorkflowCode,
		AgentExecutionConfig: item.AgentExecutionConfig, WorkflowRuntimeConfig: item.WorkflowRuntimeConfig,
		DataSourceType: item.DataSourceType, CreatedBy: item.CreatedBy,
		CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt,
	}
}

// TaskSpecView 是任务规格的 DTO 形态（与 service.TaskSpec 结构一致，由 handler 转换）。
type TaskSpecView struct {
	TaskName string         `json:"task_name"`
	Payload  map[string]any `json:"payload"`
}

// ToTaskSpecViews 转换任务规格。
func ToTaskSpecViews(requests []TaskSpecRequest) []TaskSpecView {
	specs := make([]TaskSpecView, 0, len(requests))
	for _, item := range requests {
		specs = append(specs, TaskSpecView{TaskName: item.TaskName, Payload: item.Payload})
	}
	return specs
}

// WorkflowVersionResponse 是工作流版本视图（GET /api/v1/workflows）。
type WorkflowVersionResponse struct {
	WorkflowCode  string     `json:"workflow_code"`
	WorkflowName  string     `json:"workflow_name,omitempty"`
	Version       string     `json:"version"`
	Status        string     `json:"status"`
	ExecutionMode string     `json:"execution_mode,omitempty"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
}

// SceneMenuReportRequest 是 workflow 侧上报场景菜单的请求（25 §三）。
type SceneMenuReportRequest struct {
	// Source 是上报方标识（如 workflow_code），用于追溯"这条菜单是谁报的"。
	Source string           `json:"source" binding:"max=100"`
	Menus  []SceneMenuInput `json:"menus" binding:"required,min=1,dive"`
}

// SceneMenuInput 是单条场景菜单。
type SceneMenuInput struct {
	SceneCode      string `json:"scene_code" binding:"required,max=100"`
	Title          string `json:"title" binding:"required,max=100"`
	GroupTitle     string `json:"group_title" binding:"max=100"`
	Icon           string `json:"icon" binding:"max=50"`
	TargetKind     string `json:"target_kind" binding:"max=20"`
	Target         string `json:"target" binding:"required,max=500"`
	PermissionCode string `json:"permission_code" binding:"max=100"`
	SortOrder      int    `json:"sort_order"`
	IsEnabled      *bool  `json:"is_enabled"`
	// OrgUnitScopeIDs 可见机构范围（可空=全租户可见，迁移 000024）。
	OrgUnitScopeIDs []int64 `json:"org_unit_scope_ids"`
}

// SceneMenuReportResponse 是上报结果。
type SceneMenuReportResponse struct {
	Upserted   int      `json:"upserted"`
	SceneCodes []string `json:"scene_codes"`
}

// SceneMenuResponse 是前端渲染菜单用的场景菜单项。
type SceneMenuResponse struct {
	SceneCode  string `json:"scene_code"`
	Title      string `json:"title"`
	GroupTitle string `json:"group_title,omitempty"`
	Icon       string `json:"icon,omitempty"`
	TargetKind string `json:"target_kind"`
	Target     string `json:"target"`
	SortOrder  int    `json:"sort_order"`
	Source     string `json:"source,omitempty"`
}
