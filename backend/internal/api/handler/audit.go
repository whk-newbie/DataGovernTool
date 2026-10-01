// Package handler 的审计查询接口（11 §4.5）。
//
// 路由：
//
//	GET /api/v1/audit/logs      请求级审计检索（action/username/resource_type/时间范围）
//	GET /api/v1/audit/objects   对象变更历史检索（obj_type/obj_code/action）
//
// 权限：audit:view（19 §二）。数据范围：RLS + 令牌声明的 org scope 双重约束（19 §4.2）。
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// AuditHandler 处理审计检索请求。
type AuditHandler struct {
	audit *service.AuditService
}

// NewAuditHandler 构造处理器。
func NewAuditHandler(audit *service.AuditService) *AuditHandler {
	return &AuditHandler{audit: audit}
}

// ListLogs 处理 GET /api/v1/audit/logs。
func (h *AuditHandler) ListLogs(c *gin.Context) {
	var query dto.AuditLogQuery
	if err := c.ShouldBindQuery(&query); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "查询参数非法: "+err.Error())
		return
	}
	timeFrom, err := dto.ParseTime(query.TimeFrom)
	if err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "time_from 需为 RFC3339 格式")
		return
	}
	timeTo, err := dto.ParseTime(query.TimeTo)
	if err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "time_to 需为 RFC3339 格式")
		return
	}

	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}

	records, total, err := h.audit.SearchAuditLogs(c.Request.Context(), scope, repository.AuditQuery{
		Action:       query.Action,
		Username:     query.Username,
		ResourceType: query.ResourceType,
		ActionResult: query.ActionResult,
		TraceID:      query.TraceID,
		TimeFrom:     timeFrom,
		TimeTo:       timeTo,
		Page:         query.Page,
		PageSize:     query.PageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewAuditPage(records, total, normalizePage(query.Page), normalizePageSize(query.PageSize)))
}

// ListObjectChanges 处理 GET /api/v1/audit/objects：对象变更历史（时间倒序）。
func (h *AuditHandler) ListObjectChanges(c *gin.Context) {
	var query dto.AuditObjectQuery
	if err := c.ShouldBindQuery(&query); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "查询参数非法: "+err.Error())
		return
	}
	timeFrom, err := dto.ParseTime(query.TimeFrom)
	if err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "time_from 需为 RFC3339 格式")
		return
	}
	timeTo, err := dto.ParseTime(query.TimeTo)
	if err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "time_to 需为 RFC3339 格式")
		return
	}

	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}

	records, total, err := h.audit.SearchObjectChanges(c.Request.Context(), scope, repository.ObjectChangeQuery{
		ObjType:  query.ObjType,
		ObjCode:  query.ObjCode,
		Action:   query.Action,
		Username: query.Username,
		TimeFrom: timeFrom,
		TimeTo:   timeTo,
		Page:     query.Page,
		PageSize: query.PageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewObjectChangePage(records, total, normalizePage(query.Page), normalizePageSize(query.PageSize)))
}

// scopeFromContext 依据令牌声明构造数据库 RLS 范围（19 §4.2）。
//
// 规则：
//   - 平台管理员：平台范围（可见全部租户）；
//   - 普通用户：本租户 + 令牌中的机构范围（nil 表示全租户，空数组表示无机构权限）。
func scopeFromContext(c *gin.Context) (database.Scope, bool) {
	claims := middleware.ClaimsFrom(c)
	if claims == nil {
		return database.Scope{}, false
	}
	if claims.IsPlatformAdmin {
		// 平台管理员选择目标租户后按该租户操作（19 §4.4）：这样**所有**租户级入口
		// （读与写、含用显式 scopeFromContext 样板的那批）都自动落到目标租户，
		// 不需要逐个 handler 改——逐个改正是上一轮失败的原因（样板不一致、容易漏）。
		// 未选择目标租户时保持原有平台范围语义（跨租户只读浏览）。
		if tenantID, _, _, err := middleware.ResolveTenant(c); err == nil && tenantID > 0 {
			return database.TenantScope(tenantID, claims.OrgUnitScopes...), true
		}
		return database.PlatformScope(), true
	}
	return database.Scope{TenantID: claims.TenantID, OrgUnitIDs: claims.OrgUnitScopes}, true
}

// normalizePage 归一化页码（与 service 层保持一致，避免响应回显 0）。
func normalizePage(page int) int {
	if page <= 0 {
		return 1
	}
	return page
}

// normalizePageSize 归一化每页条数。
func normalizePageSize(pageSize int) int {
	switch {
	case pageSize <= 0:
		return 20
	case pageSize > 200:
		return 200
	default:
		return pageSize
	}
}
