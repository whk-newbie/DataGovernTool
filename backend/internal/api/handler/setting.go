// Package handler 的平台配置接口（19 §二 setting:manage）。
//
// 路由：
//
//	GET /api/v1/settings          setting:manage  全部配置项（含元数据，管理页渲染用）
//	PUT /api/v1/settings          setting:manage  批量更新（写审计 setting.update）
//	GET /api/v1/settings/policies 登录           业务策略快照（前端据此决定是否显示送审/脱敏选项）
//
// 说明：`policies` 单独开放给登录用户——导出页/规则页需要知道"现在要不要审批、能不能脱敏"，
// 但不应因此暴露全部配置项（管理页才有 setting:manage）。
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// SettingHandler 处理平台配置请求。
type SettingHandler struct {
	settings *service.SettingService
}

// NewSettingHandler 构造处理器。
func NewSettingHandler(settings *service.SettingService) *SettingHandler {
	return &SettingHandler{settings: settings}
}

// List 处理 GET /api/v1/settings。
func (h *SettingHandler) List(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	items, err := h.settings.ListSettings(c.Request.Context(), scope.TenantID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": items, "total": len(items)})
}

// Update 处理 PUT /api/v1/settings。
func (h *SettingHandler) Update(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	var req dto.UpdateSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	items, err := h.settings.UpdateSettings(c.Request.Context(), service.UpdateInput{
		TenantID: scope.TenantID,
		Values:   req.Values,
		Actor:    actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": items, "total": len(items)})
}

// Policies 处理 GET /api/v1/settings/policies（登录可读的业务策略快照）。
func (h *SettingHandler) Policies(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	dto.OK(c, h.settings.Policies(c.Request.Context(), scope.TenantID))
}
