// Package handler 的导出审批接口（20 §4.2）。
//
// 路由：
//
//	GET    /api/v1/export-approvals                 登录    我的申请（?scope=all 且具备 export:approve 时为待审中心）
//	POST   /api/v1/export-approvals                 登录    提交导出申请
//	GET    /api/v1/export-approvals/{approval_id}   登录    详情（非审批人仅限本人申请）
//	POST   /api/v1/export-approvals/{id}/approve    export:approve  批准
//	POST   /api/v1/export-approvals/{id}/reject     export:approve  驳回
//	POST   /api/v1/export-approvals/{id}/cancel     登录    撤回自己的待审申请
//
// 说明：提交/撤回只要求登录——审批**不授予**导出权限，实际导出仍走各域导出接口与权限；
// 决策（批准/驳回）需要 `export:approve`（20 §4.2 approver）。
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// ExportApprovalHandler 处理导出审批请求。
type ExportApprovalHandler struct {
	approvals *service.ExportApprovalService
}

// NewExportApprovalHandler 构造处理器。
func NewExportApprovalHandler(approvals *service.ExportApprovalService) *ExportApprovalHandler {
	return &ExportApprovalHandler{approvals: approvals}
}

// List 处理 GET /api/v1/export-approvals。
func (h *ExportApprovalHandler) List(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	canApprove := h.canApprove(c)
	mineOnly := c.Query("scope") != "all"
	if !mineOnly && !canApprove {
		dto.FailWithCode(c, apperr.CodePermissionDenied, "查看全部导出申请需要 export:approve 权限")
		return
	}
	items, total, err := h.approvals.ListExportApprovals(c.Request.Context(), scope.TenantID,
		c.Query("status"), actorFrom(c), mineOnly, page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	list := make([]dto.ExportApprovalResponse, 0, len(items))
	for _, item := range items {
		list = append(list, dto.NewExportApprovalResponse(item, h.downloadReady(item)))
	}
	dto.OK(c, dto.PageResult{Items: list, Total: total, Page: page, PageSize: pageSize})
}

// Get 处理 GET /api/v1/export-approvals/{approval_id}。
func (h *ExportApprovalHandler) Get(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	approvalID, ok := parsePathID(c, "approval_id")
	if !ok {
		return
	}
	item, err := h.approvals.GetExportApproval(c.Request.Context(), scope.TenantID, approvalID, actorFrom(c), h.canApprove(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewExportApprovalResponse(*item, h.downloadReady(*item)))
}

// Submit 处理 POST /api/v1/export-approvals。
func (h *ExportApprovalHandler) Submit(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	var req dto.ExportApprovalRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	item, err := h.approvals.SubmitExportApproval(c.Request.Context(), service.SubmitExportApprovalInput{
		TenantID:        scope.TenantID,
		ResourceType:    req.ResourceType,
		ResourceID:      req.ResourceID,
		ResourceName:    req.ResourceName,
		Scope:           req.Scope,
		SensitiveLevels: req.SensitiveLevels,
		MaskPolicy:      req.MaskPolicy,
		Reason:          req.Reason,
		Actor:           actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, dto.NewExportApprovalResponse(*item, h.downloadReady(*item)))
}

// Approve 处理 POST /api/v1/export-approvals/{approval_id}/approve。
func (h *ExportApprovalHandler) Approve(c *gin.Context) {
	h.decide(c, true)
}

// Reject 处理 POST /api/v1/export-approvals/{approval_id}/reject。
func (h *ExportApprovalHandler) Reject(c *gin.Context) {
	h.decide(c, false)
}

// Cancel 处理 POST /api/v1/export-approvals/{approval_id}/cancel。
func (h *ExportApprovalHandler) Cancel(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	approvalID, ok := parsePathID(c, "approval_id")
	if !ok {
		return
	}
	item, err := h.approvals.CancelExportApproval(c.Request.Context(), scope.TenantID, approvalID, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewExportApprovalResponse(*item, h.downloadReady(*item)))
}

// decide 复用批准/驳回流程。
func (h *ExportApprovalHandler) decide(c *gin.Context, approve bool) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	approvalID, ok := parsePathID(c, "approval_id")
	if !ok {
		return
	}
	var req dto.ExportApprovalDecisionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	item, err := h.approvals.DecideExportApproval(c.Request.Context(), service.DecideExportApprovalInput{
		TenantID:   scope.TenantID,
		ApprovalID: approvalID,
		Approve:    approve,
		Comment:    req.Comment,
		Actor:      actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewExportApprovalResponse(*item, h.downloadReady(*item)))
}

// canApprove 判断当前会话是否具备导出审批权限（平台管理员默认放行）。
func (h *ExportApprovalHandler) canApprove(c *gin.Context) bool {
	return middleware.HasPermission(middleware.ClaimsFrom(c), "export:approve")
}

// downloadReady 判断产物是否可下载（对象存储未接入时批准也拿不到文件，界面据此提示）。
func (h *ExportApprovalHandler) downloadReady(item repository.ExportApproval) bool {
	return item.Status == service.ExportApprovalApproved && item.ArtifactID != nil
}
