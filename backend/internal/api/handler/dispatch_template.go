// Package handler 的下发模板管理接口（08 §六）。
//
// 路由（均需 task:dispatch 权限；模板是下发配置的复用件）：
//
//	GET    /api/v1/dispatch-templates         列表
//	POST   /api/v1/dispatch-templates         新建
//	GET    /api/v1/dispatch-templates/{id}    详情
//	PUT    /api/v1/dispatch-templates/{id}    更新
//	DELETE /api/v1/dispatch-templates/{id}    删除
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// DispatchTemplateHandler 处理下发模板请求。
type DispatchTemplateHandler struct {
	templates *service.DispatchTemplateService
}

// NewDispatchTemplateHandler 构造处理器。
func NewDispatchTemplateHandler(templates *service.DispatchTemplateService) *DispatchTemplateHandler {
	return &DispatchTemplateHandler{templates: templates}
}

// List 处理 GET /api/v1/dispatch-templates。
func (h *DispatchTemplateHandler) List(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	items, total, err := h.templates.ListDispatchTemplates(c.Request.Context(), scope.TenantID, page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	list := make([]dto.DispatchTemplateResponse, 0, len(items))
	for _, item := range items {
		list = append(list, dto.NewDispatchTemplateResponse(item))
	}
	dto.OK(c, dto.PageResult{Items: list, Total: total, Page: page, PageSize: pageSize})
}

// Get 处理 GET /api/v1/dispatch-templates/{template_id}。
func (h *DispatchTemplateHandler) Get(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	templateID, ok := parsePathID(c, "template_id")
	if !ok {
		return
	}
	item, err := h.templates.GetDispatchTemplate(c.Request.Context(), scope.TenantID, templateID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewDispatchTemplateResponse(*item))
}

// Create 处理 POST /api/v1/dispatch-templates。
func (h *DispatchTemplateHandler) Create(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	var req dto.DispatchTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	item, err := h.templates.CreateDispatchTemplate(c.Request.Context(), dispatchTemplateInput(scope.TenantID, 0, req, actorFrom(c)))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, dto.NewDispatchTemplateResponse(*item))
}

// Update 处理 PUT /api/v1/dispatch-templates/{template_id}。
func (h *DispatchTemplateHandler) Update(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	templateID, ok := parsePathID(c, "template_id")
	if !ok {
		return
	}
	var req dto.DispatchTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	item, err := h.templates.UpdateDispatchTemplate(c.Request.Context(), dispatchTemplateInput(scope.TenantID, templateID, req, actorFrom(c)))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewDispatchTemplateResponse(*item))
}

// Delete 处理 DELETE /api/v1/dispatch-templates/{template_id}。
func (h *DispatchTemplateHandler) Delete(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	templateID, ok := parsePathID(c, "template_id")
	if !ok {
		return
	}
	if err := h.templates.DeleteDispatchTemplate(c.Request.Context(), scope.TenantID, templateID, actorFrom(c)); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"template_id": templateID, "deleted": true})
}

// dispatchTemplateInput 把请求体转为服务入参。
func dispatchTemplateInput(tenantID, templateID int64, req dto.DispatchTemplateRequest, actor service.Actor) service.DispatchTemplateInput {
	return service.DispatchTemplateInput{
		TenantID:     tenantID,
		TemplateID:   templateID,
		TemplateName: req.TemplateName,
		WorkflowCode: req.WorkflowCode,
		AgentExecutionConfig: map[string]any{
			"process_count":        req.AgentExecutionConfig.ProcessCount,
			"task_timeout_seconds": req.AgentExecutionConfig.TaskTimeoutSeconds,
			"max_retries":          req.AgentExecutionConfig.MaxRetries,
		},
		WorkflowRuntimeConfig: req.WorkflowRuntimeConfig,
		DataSourceType:        req.DataSourceType,
		Actor:                 actor,
	}
}
