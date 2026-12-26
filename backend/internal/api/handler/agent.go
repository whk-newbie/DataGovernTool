// Package handler 的机器面接口（/agent/v1，16 §三、14 §4.3~§4.6）。
//
// 端点：
//
//	POST /agent/v1/register                        引导接口（enrollment_token，无凭证）
//	POST /agent/v1/certificate/renew               证书续期（当前客户端证书认证；提交新 CSR）
//	POST /agent/v1/credentials:acquire             取用目标系统凭证（默认关闭；同步写 credential.use 审计）
//	POST /agent/v1/tasks:claim                     领取任务（每次 1 条）
//	POST /agent/v1/capture-results                 提交结果（租约校验 + 幂等）
//	POST /agent/v1/runs/{run_id}/accept|reject     接受/拒绝 run
//	POST /agent/v1/runs/{run_id}/complete|failed   完成/失败回调
//	POST /agent/v1/runs/{run_id}/progress          进度上报（可选）
//	POST /agent/v1/heartbeat                       心跳
//
// 服务端全局约定（16 §3.2 S-3）：tenant_id/agent_id 一律取自凭证，忽略请求体自报字段。
package handler

import (
	"encoding/json"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// AgentHandler 处理机器面请求。
type AgentHandler struct {
	auth    *service.AgentAuthService
	tasks   *service.TaskService
	monitor *service.AgentMonitorService
	// scenes 处理 workflow 侧上报的场景菜单（25 §三）。
	scenes *service.SceneMenuService
	// workflows 处理工作流注册与契约上报（06 §十六；SetWorkflowService 注入，未注入时返回 503）。
	workflows *service.WorkflowService
	// credentials 处理 Agent 运行时目标凭证取用（20 §七；SetCredentialService 注入，未注入/开关关闭时返回 503）。
	credentials *service.AgentCredentialService
}

// NewAgentHandler 构造处理器。
func NewAgentHandler(auth *service.AgentAuthService, tasks *service.TaskService, monitor *service.AgentMonitorService,
	scenes *service.SceneMenuService) *AgentHandler {
	return &AgentHandler{auth: auth, tasks: tasks, monitor: monitor, scenes: scenes}
}

// SetWorkflowService 注入工作流注册服务（可选依赖；保持构造函数签名向后兼容）。
func (h *AgentHandler) SetWorkflowService(workflows *service.WorkflowService) {
	h.workflows = workflows
}

// SetCredentialService 注入目标凭证取用服务（可选依赖；保持构造函数签名向后兼容）。
func (h *AgentHandler) SetCredentialService(credentials *service.AgentCredentialService) {
	h.credentials = credentials
}

// Overview 处理 GET /api/v1/agents/monitor（09 §5.1：Agent 列表与当前告警）。
func (h *AgentHandler) Overview(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	overview, err := h.monitor.Overview(c.Request.Context(), scope.TenantID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": overview, "total": len(overview)})
}

// MetricsHistory 处理 GET /api/v1/agents/{agent_id}/metrics（09 §5.2：资源曲线）。
func (h *AgentHandler) MetricsHistory(c *gin.Context) {
	agentID, ok := parsePathID(c, "agent_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	points, err := h.monitor.MetricsHistory(c.Request.Context(), scope.TenantID, agentID,
		parseIntDefault(c.Query("hours"), 6))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"agent_id": agentID, "points": points, "total": len(points)})
}

// Register 处理 POST /agent/v1/register（16 §3.1 引导接口）。
func (h *AgentHandler) Register(c *gin.Context) {
	var req dto.AgentRegisterRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	result, err := h.auth.Register(c.Request.Context(), service.RegisterInput{
		EnrollmentToken: req.EnrollmentToken,
		TenantID:        req.TenantID,
		AgentName:       req.AgentName,
		DisplayName:     req.DisplayName,
		ImageVersion:    req.ImageVersion,
		CSRPEM:          req.CSRPEM,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, dto.AgentRegisterResponse{
		AgentID:          result.AgentID,
		TenantID:         result.TenantID,
		AgentName:        result.AgentName,
		AuthType:         result.AuthType,
		APIKey:           result.APIKey,
		ExpiresAt:        result.ExpiresAt,
		CertificatePEM:   result.CertificatePEM,
		CACertificatePEM: result.CACertificatePEM,
		CertSerial:       result.CertSerial,
		CertFingerprint:  result.CertFingerprint,
		CertNotAfter:     result.CertNotAfter,
	})
}

// RenewCertificate 处理 POST /agent/v1/certificate/renew（16 §4.1 证书续期）。
//
// 安全约束：
//   - 必须使用**当前客户端证书**认证（token 认证不可续期，防止 token 持有人换取长期证书）；
//   - 身份取自 mTLS 解析出的 Agent（不接受请求体自报身份），证书 CN 固定为 Agent 名称；
//   - 已吊销 Agent 不可续期；旧证书指纹在续期成功后立即失效；
//   - 响应含新证书材料，不得写入日志/审计（只记录截断指纹与序列号）。
func (h *AgentHandler) RenewCertificate(c *gin.Context) {
	agent := middleware.AgentFrom(c)
	if agent == nil {
		dto.FailWithCode(c, apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
		return
	}
	if middleware.AgentAuthMethodFrom(c) != middleware.AgentAuthMethodMTLS {
		dto.FailWithCode(c, apperr.CodePermissionDenied,
			"证书续期要求使用当前客户端证书认证；token 认证不可续期，请先用证书认证后再提交 CSR")
		return
	}
	var req dto.AgentRenewCertificateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	result, err := h.auth.RenewCertificate(c.Request.Context(), service.RenewCertificateInput{
		Agent:  agent,
		CSRPEM: req.CSRPEM,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.AgentRenewCertificateResponse{
		AgentID:          result.AgentID,
		TenantID:         result.TenantID,
		AgentName:        result.AgentName,
		AuthType:         result.AuthType,
		CertificatePEM:   result.CertificatePEM,
		CACertificatePEM: result.CACertificatePEM,
		CertSerial:       result.CertSerial,
		CertFingerprint:  result.CertFingerprint,
		CertNotAfter:     result.CertNotAfter,
	})
}

// invalidAgentCredentialBody 是取用请求体绑定失败的统一提示。
//
// 不拼接底层 JSON 错误，避免任何请求片段（哪怕只是字段名/类型）被回显到响应或日志。
const invalidAgentCredentialBody = "请求体非法：请检查 run_id/workflow_code/purpose/names 字段类型"

// AcquireCredentials 处理 POST /agent/v1/credentials:acquire（20 §七、task-12）。
//
// 安全约束：
//   - 位于 active Agent 路由组（已注册、非吊销、非 offline）；
//   - Agent 身份与租户只取 ctx，忽略请求体自报 agent_id/tenant_id；
//   - 开关关闭（或服务未装配）时直接 503，不读取/校验 body、不解析任何凭证；
//   - 成功响应中的 value 是解析后的明文，只出现在本次响应 data 中，绝不写日志/审计/错误；
//   - run 归属/租户/终态、凭证状态、解析器与同步 credential.use 审计全部由服务层校验；
//     任一失败都不返回任何 value。
func (h *AgentHandler) AcquireCredentials(c *gin.Context) {
	agent := middleware.AgentFrom(c)
	if agent == nil {
		dto.FailWithCode(c, apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
		return
	}
	if h.credentials == nil || !h.credentials.Enabled() {
		dto.FailWithCode(c, apperr.CodeCommonUnavailable,
			"目标凭证获取未启用：需由平台管理员开启 auth.agent.allow_credential_acquisition（生产环境应使用 mTLS）")
		return
	}
	var req dto.AgentCredentialAcquireRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, invalidAgentCredentialBody)
		return
	}
	values, err := h.credentials.Acquire(c.Request.Context(), service.AgentCredentialAcquireInput{
		Agent:        agent,
		RunID:        req.RunID,
		WorkflowCode: req.WorkflowCode,
		Purpose:      req.Purpose,
		Names:        req.Names,
		RequestIP:    c.ClientIP(),
		UserAgent:    c.GetHeader("User-Agent"),
		TraceID:      logger.TraceID(c.Request.Context()),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	items := make([]dto.AgentCredentialAcquireItem, 0, len(values))
	for _, item := range values {
		items = append(items, dto.AgentCredentialAcquireItem{
			Name: item.Name, CredentialID: item.CredentialID, TargetSystem: item.TargetSystem,
			Version: item.Version, Value: item.Value,
		})
	}
	dto.OK(c, dto.AgentCredentialAcquireResponse{Credentials: items})
}

// Claim 处理 POST /agent/v1/tasks:claim。
func (h *AgentHandler) Claim(c *gin.Context) {
	var req dto.ClaimTaskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	item, err := h.tasks.Claim(c.Request.Context(), service.ClaimInput{
		Agent:          middleware.AgentFrom(c),
		RunID:          req.RunID,
		CaptureBatchID: req.CaptureBatchID,
		WorkflowCode:   req.WorkflowCode,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	// 空队列是正常语义：200 + {"task": null}（14 §4.4 错误语义表）。
	if item == nil {
		dto.OK(c, dto.ClaimTaskResponse{Task: nil})
		return
	}
	response := dto.NewTaskItemResponse(*item)
	dto.OK(c, dto.ClaimTaskResponse{Task: &response})
}

// SubmitResult 处理 POST /agent/v1/capture-results。
func (h *AgentHandler) SubmitResult(c *gin.Context) {
	var req dto.SubmitResultRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	result, err := h.tasks.SubmitResult(c.Request.Context(), service.SubmitResultInput{
		Agent:           middleware.AgentFrom(c),
		QueueItemID:     req.QueueItemID,
		AttemptNo:       req.AttemptNo,
		LeaseToken:      req.LeaseToken,
		Outcome:         req.Outcome,
		SourceData:      req.SourceData,
		SourceSystem:    req.SourceSystem,
		SourceRecordID:  req.SourceRecordID,
		ErrorMessage:    req.ErrorMessage,
		ExecutionTimeMS: req.ExecutionTimeMs,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.SubmitResultResponse{
		TaskResultID: result.TaskResultID,
		Accepted:     result.Accepted,
		IsFinal:      result.IsFinal,
		Reason:       result.Reason,
	})
}

// HandleRunLifecycle 处理 run 生命周期回调（accept/reject/complete/failed）。
func (h *AgentHandler) HandleRunLifecycle(action service.RunLifecycleAction) gin.HandlerFunc {
	return func(c *gin.Context) {
		runID, ok := middleware.PathRunID(c)
		if !ok {
			return
		}
		var req dto.RunLifecycleRequest
		// 生命周期回调允许空请求体（如 complete 不带计数）。
		if c.Request.ContentLength > 0 {
			if err := c.ShouldBindJSON(&req); err != nil {
				dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
				return
			}
		}
		run, err := h.tasks.HandleRunLifecycle(c.Request.Context(), service.RunLifecycleInput{
			Agent:          middleware.AgentFrom(c),
			RunID:          runID,
			Action:         action,
			Reason:         req.Reason,
			CompletedCount: req.CompletedCount,
			FailedCount:    req.FailedCount,
		})
		if err != nil {
			dto.Fail(c, err)
			return
		}
		dto.OK(c, dto.NewRunResponse(*run))
	}
}

// Heartbeat 处理 POST /agent/v1/heartbeat（吊销后仍可用，用于排空状态机 16 §3.3）。
func (h *AgentHandler) Heartbeat(c *gin.Context) {
	var req dto.HeartbeatRequest
	raw := []byte(nil)
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
			return
		}
		if encoded, err := json.Marshal(req); err == nil {
			raw = encoded
		}
	}
	if err := h.auth.Heartbeat(c.Request.Context(), middleware.AgentFrom(c), service.HeartbeatInput{
		Status:              req.Status,
		CurrentRunID:        req.CurrentRunID,
		ProcessCount:        req.ProcessCount,
		WorkflowCode:        req.WorkflowCode,
		Workers:             dto.ToWorkerStats(req.Workers),
		RawPayload:          raw,
		CPUUsagePercent:     req.CPUUsagePercent,
		MemoryUsageMB:       req.MemoryUsageMB,
		MemoryTotalMB:       req.MemoryTotalMB,
		DiskUsagePercent:    req.DiskUsagePercent,
		BrowserProcessCount: req.BrowserProcessCount,
	}); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"status": "ok"})
}

// ReportSceneMenus 处理 PUT /api/v1/agent/v1/scene-menus（16 §三 机器面）。
//
// 由 workflow（docker 侧）上报它负责的**场景菜单**（如"儿童采集/儿童质控结果"），
// 平台按租户 + 权限动态展示给用户。
//
// 安全校验（缺一不可，否则菜单会成为攻击面）：
//   - 租户取自 **Agent 身份**（不接受请求体指定租户），避免越权往别的租户塞菜单；
//   - internal_route 必须在平台路由白名单内；
//   - external_url 必须 https 且域名在白名单内（配置项 scene_menu.allowed_domains）；
//   - permission_code 必须是平台已存在的权限点。
func (h *AgentHandler) ReportSceneMenus(c *gin.Context) {
	tenantID := middleware.AgentTenantID(c)
	if tenantID <= 0 {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "Agent 未绑定租户，无法上报场景菜单")
		return
	}
	var req dto.SceneMenuReportRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	menus := make([]service.SceneMenuInput, 0, len(req.Menus))
	for _, item := range req.Menus {
		menus = append(menus, service.SceneMenuInput{
			SceneCode: item.SceneCode, Title: item.Title, GroupTitle: item.GroupTitle,
			Icon: item.Icon, TargetKind: item.TargetKind, Target: item.Target,
			PermissionCode: item.PermissionCode, SortOrder: item.SortOrder,
			IsEnabled: item.IsEnabled, OrgUnitScopeIDs: item.OrgUnitScopeIDs,
		})
	}
	result, err := h.scenes.ReportSceneMenus(c.Request.Context(), service.SceneMenuReportInput{
		TenantID: tenantID,
		Source:   req.Source,
		Menus:    menus,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.SceneMenuReportResponse{Upserted: result.Upserted, SceneCodes: result.SceneCodes})
}

// RegisterWorkflow 处理 POST /agent/v1/workflows/register（06 §2.2-2.3/§十六、16 §3.3）。
//
// 安全约束：
//   - Agent 身份与租户一律取自 ctx（机器面凭证解析结果），忽略请求体自报 agent_id/tenant_id；
//   - 契约生命周期复用 AssetService（不直接 DDL），工作流版本/资产绑定与之同事务落库；
//   - 已发布工作流版本改 output_schema 在契约提交前预检并 409（无副作用）。
func (h *AgentHandler) RegisterWorkflow(c *gin.Context) {
	agent := middleware.AgentFrom(c)
	if agent == nil {
		dto.FailWithCode(c, apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
		return
	}
	var req dto.WorkflowRegisterRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	if h.workflows == nil {
		dto.FailWithCode(c, apperr.CodeCommonUnavailable, "工作流注册服务未启用")
		return
	}
	output := req.OutputSchema
	if output == nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "output_schema 不能为空")
		return
	}
	result, err := h.workflows.RegisterAgentWorkflow(c.Request.Context(), service.WorkflowRegisterInput{
		Agent:           agent,
		WorkflowCode:    req.WorkflowCode,
		WorkflowVersion: req.WorkflowVersion,
		Name:            req.Name,
		Description:     req.Description,
		Category:        req.Category,
		TaskKind:        req.TaskKind,
		ExecutionMode:   req.ExecutionMode,
		BrowserEngine:   req.BrowserEngine,
		SessionScope:    req.SessionScope,
		InputSchema:     req.InputSchema,
		AgentCapability: req.AgentCapability,
		RetryPolicy:     req.RetryPolicy,
		TimeoutPolicy:   req.TimeoutPolicy,
		OutputSchema: service.WorkflowOutputSchema{
			AssetCode:      output.AssetCode,
			AssetName:      output.AssetName,
			AssetCategory:  output.AssetCategory,
			BusinessDomain: output.BusinessDomain,
			ChangeSummary:  output.ChangeSummary,
			Fields:         dto.ToContractFields(output.Fields),
		},
		RequestIP: c.ClientIP(),
		UserAgent: c.GetHeader("User-Agent"),
		TraceID:   logger.TraceID(c.Request.Context()),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.WorkflowRegisterResponse{
		WorkflowCode:          result.WorkflowCode,
		WorkflowName:          result.WorkflowName,
		WorkflowDefinitionID:  result.WorkflowDefinitionID,
		WorkflowVersionID:     result.WorkflowVersionID,
		WorkflowVersion:       result.WorkflowVersion,
		WorkflowVersionStatus: result.WorkflowVersionStatus,
		ExecutionMode:         result.ExecutionMode,
		BrowserEngine:         result.BrowserEngine,
		AssetID:               result.AssetID,
		AssetCode:             result.AssetCode,
		ContractVersionID:     result.ContractVersionID,
		ContractVersion:       result.ContractVersion,
		ContractStatus:        result.ContractStatus,
		AutoPublished:         result.AutoPublished,
		RequiresReview:        result.RequiresReview,
		BindingID:             result.BindingID,
		BindingType:           result.BindingType,
		IsRequired:            result.IsRequired,
	})
}
