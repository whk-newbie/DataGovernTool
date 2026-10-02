// Package handler 的系统管理接口（19 §五/§六；25 §3.6）。
//
// 路由：
//
//	GET   /api/v1/system/users                       system:user.manage  用户列表（平台管理员跨租户）
//	PATCH /api/v1/system/users/{user_id}/status      system:user.manage  启停用户
//	GET   /api/v1/system/roles                       system:role.manage  角色列表（含权限点）
//	PUT   /api/v1/system/roles/{role_id}/permissions system:role.manage  替换角色权限
//	GET   /api/v1/system/permissions                 system:role.manage  权限点目录
//	GET   /api/v1/system/tenants                     system:tenant.manage 租户列表（平台级）
//	GET   /api/v1/system/orgs                        org:view            组织单元
//	GET   /api/v1/system/dicts                       dictionary:view     字典列表
//	GET   /api/v1/system/dicts/{dict_id}/entries     dictionary:view     字典条目
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// SystemHandler 处理系统管理请求。
type SystemHandler struct {
	system *service.SystemService
}

// NewSystemHandler 构造处理器。
func NewSystemHandler(system *service.SystemService) *SystemHandler {
	return &SystemHandler{system: system}
}

// ListUsers 处理 GET /api/v1/system/users。
func (h *SystemHandler) ListUsers(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	var isActive *bool
	if raw := c.Query("is_active"); raw == "true" || raw == "false" {
		value := raw == "true"
		isActive = &value
	}
	users, total, err := h.system.ListUsers(c.Request.Context(), service.ListUsersInput{
		Scope: scope, Keyword: c.Query("keyword"), IsActive: isActive, Page: page, PageSize: pageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.PageResult{
		Items: dto.NewUserResponses(users), Total: total, Page: page, PageSize: pageSize,
	})
}

// UpdateUserStatus 处理 PATCH /api/v1/system/users/{user_id}/status。
func (h *SystemHandler) UpdateUserStatus(c *gin.Context) {
	userID, ok := parsePathID(c, "user_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	var req dto.UpdateUserStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.IsActive == nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法：is_active 必填")
		return
	}
	if err := h.system.UpdateUserStatus(c.Request.Context(), scope, actorFrom(c), userID, *req.IsActive); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"user_id": userID, "is_active": *req.IsActive})
}

// ListRoles 处理 GET /api/v1/system/roles。
func (h *SystemHandler) ListRoles(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	platformOnly := c.Query("platform_only") == "true"
	roles, err := h.system.ListRoles(c.Request.Context(), scope, platformOnly)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": dto.NewRoleResponses(roles), "total": len(roles)})
}

// ListPermissions 处理 GET /api/v1/system/permissions。
func (h *SystemHandler) ListPermissions(c *gin.Context) {
	permissions, err := h.system.ListPermissions(c.Request.Context())
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": dto.NewPermissionResponses(permissions), "total": len(permissions)})
}

// UpdateRolePermissions 处理 PUT /api/v1/system/roles/{role_id}/permissions。
func (h *SystemHandler) UpdateRolePermissions(c *gin.Context) {
	roleID, ok := parsePathID(c, "role_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	var req dto.UpdateRolePermissionsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	written, err := h.system.UpdateRolePermissions(c.Request.Context(), scope, actorFrom(c), roleID, req.Permissions)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"role_id": roleID, "permission_count": written})
}

// ListTenants 处理 GET /api/v1/system/tenants（平台级）。
func (h *SystemHandler) ListTenants(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	tenants, err := h.system.ListTenants(c.Request.Context(), scope)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": dto.NewTenantResponses(tenants), "total": len(tenants)})
}

// ListOrgUnits 处理 GET /api/v1/system/orgs。
func (h *SystemHandler) ListOrgUnits(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	units, err := h.system.ListOrgUnits(c.Request.Context(), scope)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": dto.NewOrgUnitResponses(units), "total": len(units)})
}

// ListDictionaries 处理 GET /api/v1/system/dicts。
func (h *SystemHandler) ListDictionaries(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	dicts, err := h.system.ListDictionaries(c.Request.Context(), scope, c.Query("keyword"))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": dto.NewDictionaryResponses(dicts), "total": len(dicts)})
}

// ListDictionaryEntries 处理 GET /api/v1/system/dicts/{dict_id}/entries。
func (h *SystemHandler) ListDictionaryEntries(c *gin.Context) {
	dictID, ok := parsePathID(c, "dict_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	entries, err := h.system.ListDictionaryEntries(c.Request.Context(), scope, dictID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": dto.NewDictionaryEntryResponses(entries), "total": len(entries)})
}

// CreateRole 处理 POST /api/v1/system/roles（新建自定义角色并可选授权）。
func (h *SystemHandler) CreateRole(c *gin.Context) {
	var req struct {
		Code            string   `json:"code" binding:"required,max=50"`
		Name            string   `json:"name" binding:"required,max=100"`
		Description     string   `json:"description" binding:"max=500"`
		PermissionCodes []string `json:"permission_codes"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	scope, ok := mustScope(c)
	if !ok {
		return
	}
	created, err := h.system.CreateRole(c.Request.Context(), scope, actorFrom(c), service.CreateRoleInput{
		Code: req.Code, Name: req.Name, Description: req.Description,
		PermissionCodes: req.PermissionCodes,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRoleResponse(*created))
}

// UpdateRole 处理 PUT /api/v1/system/roles/{role_id}（改名/说明；编码不可改）。
func (h *SystemHandler) UpdateRole(c *gin.Context) {
	roleID, ok := parsePathID(c, "role_id")
	if !ok {
		return
	}
	var req struct {
		Name        string `json:"name" binding:"required,max=100"`
		Description string `json:"description" binding:"max=500"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	scope, ok := mustScope(c)
	if !ok {
		return
	}
	updated, err := h.system.UpdateRole(c.Request.Context(), scope, actorFrom(c), roleID,
		req.Name, req.Description)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRoleResponse(*updated))
}

// DeleteRole 处理 DELETE /api/v1/system/roles/{role_id}（系统角色/被引用角色会被拒绝）。
func (h *SystemHandler) DeleteRole(c *gin.Context) {
	roleID, ok := parsePathID(c, "role_id")
	if !ok {
		return
	}
	scope, ok := mustScope(c)
	if !ok {
		return
	}
	if err := h.system.DeleteRole(c.Request.Context(), scope, actorFrom(c), roleID); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"deleted": true})
}

// ListRolePermissions 处理 GET /api/v1/system/roles/{role_id}/permissions（回显勾选状态）。
func (h *SystemHandler) ListRolePermissions(c *gin.Context) {
	roleID, ok := parsePathID(c, "role_id")
	if !ok {
		return
	}
	codes, err := h.system.ListRolePermissions(c.Request.Context(), roleID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"permission_codes": codes})
}

// mustScope 取会话范围；失败时已写响应（返回零值与 false，调用方直接 return）。
func mustScope(c *gin.Context) (database.Scope, bool) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
	}
	return scope, ok
}
