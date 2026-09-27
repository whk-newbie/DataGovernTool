// Package handler 的 QC 配置读取接口（21 §二；25 §3.4）。
//
// 路由（均在 qcGroup 下）：
//
//	GET /api/v1/qc/rules                      qc_rule:view     规则版本列表（含状态统计）
//	GET /api/v1/qc/rules/{rule_version_id}    qc_rule:view     规则版本详情
//	GET /api/v1/qc/rules/{rule_code}/versions qc_rule:view     同一规则编码的版本历史
//	GET /api/v1/qc/templates                  qc_template:view 模板版本列表
//
// 变更历史（字段级 diff 时间线）复用审计接口 `GET /api/v1/audit/objects?obj_type=qc_rule&obj_code=`（11 §4.5）。
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// ListRules 处理 GET /api/v1/qc/rules。
func (h *QcHandler) ListRules(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	versions, total, stats, err := h.config.ListRules(c.Request.Context(), service.ListRulesInput{
		TenantID: scope.TenantID, Status: c.Query("status"), Severity: c.Query("severity"),
		Category: c.Query("category"), RuleType: c.Query("rule_type"),
		RuleCode: c.Query("rule_code"), Keyword: c.Query("keyword"),
		Page: page, PageSize: pageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{
		"items": dto.NewRuleVersionResponses(versions),
		"total": total, "page": page, "page_size": pageSize,
		"status_stats": stats,
	})
}

// GetRule 处理 GET /api/v1/qc/rules/{rule_version_id}。
func (h *QcHandler) GetRule(c *gin.Context) {
	versionID, ok := parsePathID(c, "rule_version_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	version, err := h.config.GetRule(c.Request.Context(), scope.TenantID, versionID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRuleVersionResponse(*version))
}

// ListRuleVersions 处理 GET /api/v1/qc/rules/{rule_code}/versions。
func (h *QcHandler) ListRuleVersions(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	versions, err := h.config.ListRuleVersionsByCode(c.Request.Context(), scope.TenantID, c.Param("rule_code"))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": dto.NewRuleVersionResponses(versions), "total": len(versions)})
}

// ListTemplates 处理 GET /api/v1/qc/templates。
func (h *QcHandler) ListTemplates(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	versions, total, err := h.config.ListTemplates(c.Request.Context(), service.ListTemplatesInput{
		TenantID: scope.TenantID, Status: c.Query("status"), Category: c.Query("category"),
		Keyword: c.Query("keyword"), Page: page, PageSize: pageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.PageResult{
		Items: dto.NewTemplateVersionResponses(versions), Total: total, Page: page, PageSize: pageSize,
	})
}
