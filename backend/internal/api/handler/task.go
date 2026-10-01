// Package handler 的用户面任务接口（14 §4.1、19 §二权限点）。
//
// 路由：
//
//	POST /api/v1/tasks/dispatch           task:dispatch
//	GET  /api/v1/runs                     task:view
//	GET  /api/v1/runs/{run_id}            task:view
//	POST /api/v1/runs/{run_id}/cancel     task:cancel
//	POST /api/v1/agents/enrollment              agent:register
//	POST /api/v1/agents/{agent_id}/revoke       agent:revoke
package handler

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/task"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// TaskHandler 处理用户面任务与 Agent 管理请求。
type TaskHandler struct {
	tasks *service.TaskService
	auth  *service.AgentAuthService
}

// NewTaskHandler 构造处理器。
func NewTaskHandler(tasks *service.TaskService, auth *service.AgentAuthService) *TaskHandler {
	return &TaskHandler{tasks: tasks, auth: auth}
}

// Dispatch 处理 POST /api/v1/tasks/dispatch。
func (h *TaskHandler) Dispatch(c *gin.Context) {
	var req dto.DispatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	result, err := h.tasks.Dispatch(c.Request.Context(), service.DispatchInput{
		IdempotencyKey:    req.IdempotencyKey,
		WorkflowCode:      req.WorkflowCode,
		WorkflowVersion:   req.WorkflowVersion,
		AgentID:           req.AgentID,
		BusinessBatchName: req.BusinessBatchName,
		CaptureBatchName:  req.CaptureBatchName,
		AgentExecutionConfig: task.AgentExecutionConfig{
			ProcessCount:       req.AgentExecutionConfig.ProcessCount,
			TaskTimeoutSeconds: req.AgentExecutionConfig.TaskTimeoutSeconds,
			MaxRetries:         req.AgentExecutionConfig.MaxRetries,
		},
		WorkflowRuntimeConfig: req.WorkflowRuntimeConfig,
		DataSource: service.DataSource{
			Type:         req.DataSource.Type,
			FileID:       req.DataSource.FileID,
			QueryParams:  req.DataSource.QueryParams,
			SourceSystem: req.DataSource.SourceSystem,
			Items:        toServiceTaskSpecs(req.DataSource.Items),
		},
		Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{
		"task_run_id":        result.TaskRunID,
		"run_no":             result.RunNo,
		"execution_batch_id": result.ExecutionBatchID,
		"capture_batch_id":   result.CaptureBatchID,
		"total_tasks":        result.TotalTasks,
		"estimated_time":     result.EstimatedTime,
		"idempotency_key":    result.IdempotencyKey,
		"reused":             result.Reused,
	})
}

// ListRuns 处理 GET /api/v1/runs。
func (h *TaskHandler) ListRuns(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	if scope.PlatformAdmin {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "平台管理员请指定 tenant_id 查询（M3 暂不开放跨租户列表）")
		return
	}
	runs, total, err := h.tasks.ListRuns(c.Request.Context(), scope, c.Query("status"), page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	items := make([]dto.RunResponse, 0, len(runs))
	for _, run := range runs {
		items = append(items, dto.NewRunResponse(run))
	}
	dto.OK(c, dto.PageResult{Items: items, Total: total, Page: page, PageSize: pageSize})
}

// GetRun 处理 GET /api/v1/runs/{run_id}。
func (h *TaskHandler) GetRun(c *gin.Context) {
	runID, ok := h.pathID(c, "run_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	run, err := h.tasks.GetRun(c.Request.Context(), scope.TenantID, runID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRunResponse(*run))
}

// CancelRun 处理 POST /api/v1/runs/{run_id}/cancel（14 §4.3 命令面）。
func (h *TaskHandler) CancelRun(c *gin.Context) {
	runID, ok := h.pathID(c, "run_id")
	if !ok {
		return
	}
	var req dto.ContractCommentRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
			return
		}
	}
	reason := req.Reason
	if reason == "" {
		reason = req.Comment
	}
	run, err := h.tasks.CancelRun(c.Request.Context(), runID, reason, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRunResponse(*run))
}

// CreateEnrollment 处理 POST /api/v1/agents/enrollment（生成一次性注册码）。
//
// 注册码绑定 tenant_id + agent_name：此时 Agent 尚未注册（16 §3.1 第 1 步），
// 故接口不带 agent_id 路径参数。
func (h *TaskHandler) CreateEnrollment(c *gin.Context) {
	var req dto.EnrollmentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	ttl := time.Duration(req.TTLMinutes) * time.Minute
	result, err := h.auth.CreateEnrollmentToken(c.Request.Context(), service.CreateEnrollmentInput{
		TenantID:  req.TenantID,
		AgentName: req.AgentName,
		AuthType:  req.AuthType,
		TTL:       ttl,
		Actor:     actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, result)
}

// RevokeAgent 处理 POST /api/v1/agents/{agent_id}/revoke（16 §3.3）。
func (h *TaskHandler) RevokeAgent(c *gin.Context) {
	agentID, ok := h.pathID(c, "agent_id")
	if !ok {
		return
	}
	var req dto.RevokeAgentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	if err := h.auth.Revoke(c.Request.Context(), service.RevokeInput{
		AgentID:  agentID,
		TenantID: req.TenantID,
		Reason:   req.Reason,
		Actor:    actorFrom(c),
	}); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"status": "revoked", "agent_id": agentID})
}

// RotateAgentCredential 处理 POST /api/v1/agents/{agent_id}/rotate（16 §四 凭证轮换）。
//
// 返回的 api_key **仅此一次**下发（库里只存哈希）；旧 Key 在本次调用后立即失效，
// Agent 侧需重启并注入新的 DGP_API_KEY。
func (h *TaskHandler) RotateAgentCredential(c *gin.Context) {
	agentID, ok := h.pathID(c, "agent_id")
	if !ok {
		return
	}
	var req dto.RotateCredentialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	result, err := h.auth.RotateCredential(c.Request.Context(), service.RotateCredentialInput{
		AgentID:  agentID,
		TenantID: req.TenantID,
		Actor:    actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, result)
}

// BindAgentCertificate 处理 POST /api/v1/agents/{agent_id}/certificate（16 §4.1）。
//
// 用途：把 Agent 的客户端证书指纹绑定到身份，使其可用 mTLS 认证（主方案）；
// 轮换即覆盖（旧指纹立即失效）；同一证书不得绑定多个 Agent（服务端校验）。
func (h *TaskHandler) BindAgentCertificate(c *gin.Context) {
	agentID, ok := h.pathID(c, "agent_id")
	if !ok {
		return
	}
	var req dto.BindAgentCertRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	agent, err := h.auth.BindAgentCertificate(c.Request.Context(), service.BindAgentCertificateInput{
		TenantID:    req.TenantID,
		AgentID:     agentID,
		Fingerprint: req.Fingerprint,
		Serial:      req.Serial,
		NotAfter:    req.NotAfter,
		Actor:       actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{
		"agent_id":         agent.ID,
		"agent_name":       agent.AgentName,
		"cert_fingerprint": agent.CertFingerprint,
		"cert_serial":      agent.CertSerial,
		"cert_not_after":   agent.CertNotAfter,
		"auth_type":        agent.AuthType,
	})
}

// pathID 解析路径参数中的正整数 id（与 AssetHandler 同款语义）。
func (h *TaskHandler) pathID(c *gin.Context, name string) (int64, bool) {
	raw := c.Param(name)
	value, err := parseInt64(raw)
	if err != nil || value <= 0 {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "路径参数 "+name+" 非正整数")
		return 0, false
	}
	return value, true
}

// toServiceTaskSpecs 把 DTO 任务规格转换为服务层输入（避免 dto 依赖 service 类型）。
func toServiceTaskSpecs(requests []dto.TaskSpecRequest) []service.TaskSpec {
	specs := make([]service.TaskSpec, 0, len(requests))
	for _, item := range requests {
		specs = append(specs, service.TaskSpec{TaskName: item.TaskName, Payload: item.Payload})
	}
	return specs
}

// ListWorkflows 处理 GET /api/v1/workflows（需 workflow:view）。
//
// 用途：下发前选择「已发布的工作流版本」；Agent 侧自检也可据此确认编码是否可用
// （此前无读取入口，只能靠约定写死编码，M8 冒烟实测因此 404）。
func (h *TaskHandler) ListWorkflows(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	versions, total, err := h.tasks.ListWorkflows(c.Request.Context(), scope,
		c.Query("status"), c.Query("keyword"), page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	items := make([]dto.WorkflowVersionResponse, 0, len(versions))
	for _, version := range versions {
		items = append(items, dto.WorkflowVersionResponse{
			WorkflowCode: version.WorkflowCode, WorkflowName: version.WorkflowName,
			Version: version.Version, Status: version.Status,
			ExecutionMode: version.ExecutionMode, PublishedAt: version.PublishedAt,
		})
	}
	dto.OK(c, dto.PageResult{Items: items, Total: total, Page: page, PageSize: pageSize})
}
