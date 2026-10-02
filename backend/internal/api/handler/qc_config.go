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
	"strings"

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
		Enabled:            parseBoolFilter(c.Query("enabled")),
		RuleGroupVersionID: int64(parseIntDefault(c.Query("rule_group_version_id"), 0)),
		TargetAssetCode:    c.Query("target_asset_code"),
		Page:               page, PageSize: pageSize,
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
		Keyword:   c.Query("keyword"),
		Enabled:   parseBoolFilter(c.Query("enabled")),
		Locked:    parseBoolFilter(c.Query("locked")),
		AssetCode: c.Query("asset_code"),
		Page:      page, PageSize: pageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.PageResult{
		Items: dto.NewTemplateVersionResponses(versions), Total: total, Page: page, PageSize: pageSize,
	})
}

// SaveRuleDraft 处理 PUT /api/v1/qc/rules/{rule_version_id}/draft（需 qc_rule:edit）。
func (h *QcHandler) SaveRuleDraft(c *gin.Context) {
	versionID, ok := parsePathID(c, "rule_version_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	var req dto.RuleDraftRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	version, err := h.versions.SaveRuleDraft(c.Request.Context(), service.RuleDraftInput{
		TenantID: scope.TenantID, RuleVersionID: versionID,
		RuleName: req.RuleName, RuleType: req.RuleType, TargetFieldCode: req.TargetFieldCode,
		RuleConfig: req.RuleConfig, ErrorMessageTemplate: req.ErrorMessageTemplate,
		Severity: req.Severity, Category: req.Category, ScoreDeduction: req.ScoreDeduction,
		RemediationStrategy: req.RemediationStrategy, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRuleVersionResponse(*version))
}

// PublishRule 处理 POST /api/v1/qc/rules/{rule_version_id}/publish（需 qc_rule:publish）。
func (h *QcHandler) PublishRule(c *gin.Context) {
	versionID, ok := parsePathID(c, "rule_version_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	var req dto.PublishRuleRequest
	// 允许空请求体（原因可选）。
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
			return
		}
	}
	result, err := h.versions.PublishRule(c.Request.Context(), service.PublishRuleInput{
		TenantID: scope.TenantID, RuleVersionID: versionID, Reason: req.Reason, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	// 闸口未通过：返回 409（状态冲突语义）并带逐项明细，前端据此渲染失败清单（21 §3.1）。
	//
	// 注意：这里**只能写一次响应**——早期实现先 FailWithCode 再 OK，导致响应体双写
	// （gin 记录 headers already written，客户端拿到的是第一个响应）。
	if !result.Passed {
		report := dto.NewPublishRuleReport(*result)
		dto.FailWithDetails(c, apperr.CodeCommonConflict, "发布闸口未通过", report)
		return
	}
	dto.OK(c, dto.NewPublishRuleReport(*result))
}

// DeprecateRule 处理 POST /api/v1/qc/rules/{rule_version_id}/deprecate（需 qc_rule:deprecate）。
func (h *QcHandler) DeprecateRule(c *gin.Context) {
	versionID, ok := parsePathID(c, "rule_version_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	var req dto.DeprecateRuleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法（reason 必填）: "+err.Error())
		return
	}
	version, err := h.versions.DeprecateRule(c.Request.Context(), service.DeprecateRuleInput{
		TenantID: scope.TenantID, RuleVersionID: versionID, Reason: req.Reason, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRuleVersionResponse(*version))
}

// ListRuleGroups 处理 GET /api/v1/qc/rule-groups（需 qc_rule_group:view）。
func (h *QcHandler) ListRuleGroups(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	groups, total, err := h.config.ListRuleGroups(c.Request.Context(), service.ListRuleGroupsInput{
		TenantID: scope.TenantID, Status: c.Query("status"), Keyword: c.Query("keyword"),
		Enabled:           parseBoolFilter(c.Query("enabled")),
		TemplateVersionID: int64(parseIntDefault(c.Query("template_version_id"), 0)),
		TargetAssetCode:   c.Query("target_asset_code"),
		LogicOperator:     c.Query("logic_operator"),
		Page:              page, PageSize: pageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.PageResult{
		Items: dto.NewRuleGroupVersionResponses(groups), Total: total, Page: page, PageSize: pageSize,
	})
}

// ListRuleGroupMembers 处理 GET /api/v1/qc/rule-groups/{group_version_id}/rules（需 qc_rule_group:view）。
func (h *QcHandler) ListRuleGroupMembers(c *gin.Context) {
	groupID, ok := parsePathID(c, "group_version_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	members, err := h.config.ListRuleGroupMembers(c.Request.Context(), scope.TenantID, groupID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": dto.NewRuleVersionResponses(members), "total": len(members)})
}

// parseBoolFilter 解析"启用状态"筛选：空串=不限（返回 nil），仅接受 true/false/1/0，
// 其他输入按"不限"处理（避免拼错参数导致静默返回全量却看起来像筛选生效）。
func parseBoolFilter(raw string) *bool {
	value := strings.ToLower(strings.TrimSpace(raw))
	switch value {
	case "true", "1":
		enabled := true
		return &enabled
	case "false", "0":
		disabled := false
		return &disabled
	default:
		return nil
	}
}
