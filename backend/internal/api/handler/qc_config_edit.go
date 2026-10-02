// Package handler 的质控配置"可新增"处理器（21 §二/§三；参考实现经验）。
//
// 路由（写路径统一要求对应 edit 权限，19 §二）：
//
//	POST   /api/v1/qc/rules                                  qc_rule:create
//	PUT    /api/v1/qc/rules/{rule_version_id}                qc_rule:edit
//	DELETE /api/v1/qc/rules/{rule_version_id}                qc_rule:edit
//	POST   /api/v1/qc/rule-groups                            qc_rule_group:edit
//	PUT    /api/v1/qc/rule-groups/{group_version_id}         qc_rule_group:edit
//	DELETE /api/v1/qc/rule-groups/{group_version_id}         qc_rule_group:edit
//	POST   /api/v1/qc/rule-groups/{group_version_id}/rules   qc_rule_group:edit
//	DELETE /api/v1/qc/rule-groups/{group_version_id}/rules/{rule_version_id}  qc_rule_group:edit
//	POST   /api/v1/qc/templates                              qc_template:edit
//	PUT    /api/v1/qc/templates/{template_version_id}        qc_template:edit
//	DELETE /api/v1/qc/templates/{template_version_id}        qc_template:edit
//	POST   /api/v1/qc/templates/{template_version_id}/lock   qc_template:edit
//	POST   /api/v1/qc/templates/{template_version_id}/duplicate  qc_template:edit
//	POST   /api/v1/qc/templates/{template_version_id}/members    qc_template:edit
//	DELETE /api/v1/qc/templates/{template_version_id}/members/{member_id}  qc_template:edit
package handler

import (
	"github.com/gin-gonic/gin"
	"strings"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// CreateRule 处理 POST /api/v1/qc/rules。
func (h *QcHandler) CreateRule(c *gin.Context) {
	scope, req, ok := bindScoped[dto.CreateRuleRequest](c)
	if !ok {
		return
	}
	created, err := h.qcEdit.CreateRule(c.Request.Context(), service.CreateRuleInput{
		TenantID: scope.TenantID, RuleCode: req.RuleCode, RuleName: req.RuleName, RuleType: req.RuleType,
		RuleGroupVersionID: req.RuleGroupVersionID, TargetAssetCode: req.TargetAssetCode,
		TargetFieldCode: req.TargetFieldCode, RuleConfig: req.RuleConfig,
		ErrorMessageTemplate: req.ErrorMessageTemplate, Severity: req.Severity, Category: req.Category,
		ScoreDeduction: req.ScoreDeduction, RemediationStrategy: req.RemediationStrategy, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, dto.NewRuleVersionResponse(*created))
}

// UpdateRuleDraft 处理 PUT /api/v1/qc/rules/{rule_version_id}。
func (h *QcHandler) UpdateRuleDraft(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	versionID, ok := parsePathID(c, "rule_version_id")
	if !ok {
		return
	}
	var req dto.CreateRuleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	updated, err := h.qcEdit.UpdateRule(c.Request.Context(), service.UpdateRuleInput{
		TenantID: scope.TenantID, RuleVersionID: versionID, RuleName: req.RuleName, RuleType: req.RuleType,
		TargetFieldCode: req.TargetFieldCode, RuleConfig: req.RuleConfig,
		ErrorMessageTemplate: req.ErrorMessageTemplate, Severity: req.Severity, Category: req.Category,
		ScoreDeduction: req.ScoreDeduction, RemediationStrategy: req.RemediationStrategy, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRuleVersionResponse(*updated))
}

// DeleteRule 处理 DELETE /api/v1/qc/rules/{rule_version_id}（仅草稿）。
func (h *QcHandler) DeleteRule(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	versionID, ok := parsePathID(c, "rule_version_id")
	if !ok {
		return
	}
	if err := h.qcEdit.DeleteRule(c.Request.Context(), scope.TenantID, versionID, actorFrom(c)); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"rule_version_id": versionID, "deleted": true})
}

// CreateRuleGroup 处理 POST /api/v1/qc/rule-groups。
func (h *QcHandler) CreateRuleGroup(c *gin.Context) {
	scope, req, ok := bindScoped[dto.CreateRuleGroupRequest](c)
	if !ok {
		return
	}
	created, err := h.qcEdit.CreateRuleGroup(c.Request.Context(), service.CreateRuleGroupInput{
		TenantID: scope.TenantID, GroupCode: req.GroupCode, GroupName: req.GroupName,
		TemplateVersionID: req.TemplateVersionID, TargetAssetCode: req.TargetAssetCode,
		LogicOperator: req.LogicOperator, TargetFieldCode: req.TargetFieldCode,
		GroupScoreDeduction: req.GroupScoreDeduction, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, dto.NewRuleGroupVersionResponse(*created))
}

// UpdateRuleGroup 处理 PUT /api/v1/qc/rule-groups/{group_version_id}。
func (h *QcHandler) UpdateRuleGroup(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	groupID, ok := parsePathID(c, "group_version_id")
	if !ok {
		return
	}
	var req dto.CreateRuleGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	updated, err := h.qcEdit.UpdateRuleGroup(c.Request.Context(), service.UpdateRuleGroupInput{
		TenantID: scope.TenantID, GroupVersionID: groupID, GroupName: req.GroupName,
		LogicOperator: req.LogicOperator, TargetFieldCode: req.TargetFieldCode,
		GroupScoreDeduction: req.GroupScoreDeduction, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRuleGroupVersionResponse(*updated))
}

// DeleteRuleGroup 处理 DELETE /api/v1/qc/rule-groups/{group_version_id}（仅草稿）。
func (h *QcHandler) DeleteRuleGroup(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	groupID, ok := parsePathID(c, "group_version_id")
	if !ok {
		return
	}
	if err := h.qcEdit.DeleteRuleGroup(c.Request.Context(), scope.TenantID, groupID, actorFrom(c)); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"group_version_id": groupID, "deleted": true})
}

// AddRuleGroupMember 处理 POST /api/v1/qc/rule-groups/{group_version_id}/rules。
func (h *QcHandler) AddRuleGroupMember(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	groupID, ok := parsePathID(c, "group_version_id")
	if !ok {
		return
	}
	var req dto.QcMemberRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	if err := h.qcEdit.AddRuleGroupMember(c.Request.Context(), scope.TenantID, groupID,
		req.RuleVersionID, req.RuleOrder, actorFrom(c)); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, gin.H{"group_version_id": groupID, "rule_version_id": req.RuleVersionID})
}

// RemoveRuleGroupMember 处理 DELETE /api/v1/qc/rule-groups/{group_version_id}/rules/{rule_version_id}。
func (h *QcHandler) RemoveRuleGroupMember(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	groupID, ok := parsePathID(c, "group_version_id")
	if !ok {
		return
	}
	ruleID, ok := parsePathID(c, "rule_version_id")
	if !ok {
		return
	}
	if err := h.qcEdit.RemoveRuleGroupMember(c.Request.Context(), scope.TenantID, groupID, ruleID,
		actorFrom(c)); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"group_version_id": groupID, "rule_version_id": ruleID, "removed": true})
}

// CreateTemplate 处理 POST /api/v1/qc/templates。
func (h *QcHandler) CreateTemplate(c *gin.Context) {
	scope, req, ok := bindScoped[dto.CreateTemplateRequest](c)
	if !ok {
		return
	}
	created, err := h.qcEdit.CreateTemplate(c.Request.Context(), service.CreateTemplateInput{
		TenantID: scope.TenantID, TemplateCode: req.TemplateCode, TemplateName: req.TemplateName,
		Category: req.Category, Description: req.Description, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, dto.NewTemplateVersionResponse(*created))
}

// UpdateTemplate 处理 PUT /api/v1/qc/templates/{template_version_id}。
func (h *QcHandler) UpdateTemplate(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	templateID, ok := parsePathID(c, "template_version_id")
	if !ok {
		return
	}
	var req dto.CreateTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	updated, err := h.qcEdit.UpdateTemplate(c.Request.Context(), service.UpdateTemplateInput{
		TenantID: scope.TenantID, TemplateVersionID: templateID, TemplateName: req.TemplateName,
		Category: req.Category, Description: req.Description, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewTemplateVersionResponse(*updated))
}

// DeleteTemplate 处理 DELETE /api/v1/qc/templates/{template_version_id}（仅草稿且未锁定）。
func (h *QcHandler) DeleteTemplate(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	templateID, ok := parsePathID(c, "template_version_id")
	if !ok {
		return
	}
	if err := h.qcEdit.DeleteTemplate(c.Request.Context(), scope.TenantID, templateID, actorFrom(c)); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"template_version_id": templateID, "deleted": true})
}

// SetRuleEnabled 处理 PATCH /api/v1/qc/rules/{rule_version_id}/enabled（body: {"enabled":bool}）。
//
// 启用/停用是**运行期开关**（与 status 正交，000019）：停用不改版本状态，可随时恢复。
func (h *QcHandler) SetRuleEnabled(c *gin.Context) {
	tenantID, _, ok := resolveScopedTenant(c)
	if !ok {
		return
	}
	ruleID, ok := parsePathID(c, "rule_version_id")
	if !ok {
		return
	}
	enabled, ok := bindEnabledFlag(c)
	if !ok {
		return
	}
	updated, err := h.qcEdit.SetRuleEnabled(c.Request.Context(), tenantID, ruleID, enabled, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRuleVersionResponse(*updated))
}

// SetRuleGroupEnabled 处理 PATCH /api/v1/qc/rule-groups/{group_version_id}/enabled。
func (h *QcHandler) SetRuleGroupEnabled(c *gin.Context) {
	tenantID, _, ok := resolveScopedTenant(c)
	if !ok {
		return
	}
	groupID, ok := parsePathID(c, "group_version_id")
	if !ok {
		return
	}
	enabled, ok := bindEnabledFlag(c)
	if !ok {
		return
	}
	updated, err := h.qcEdit.SetRuleGroupEnabled(c.Request.Context(), tenantID, groupID, enabled, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRuleGroupVersionResponse(*updated))
}

// SetTemplateEnabled 处理 PATCH /api/v1/qc/templates/{template_version_id}/enabled。
func (h *QcHandler) SetTemplateEnabled(c *gin.Context) {
	tenantID, _, ok := resolveScopedTenant(c)
	if !ok {
		return
	}
	templateID, ok := parsePathID(c, "template_version_id")
	if !ok {
		return
	}
	enabled, ok := bindEnabledFlag(c)
	if !ok {
		return
	}
	updated, err := h.qcEdit.SetTemplateEnabled(c.Request.Context(), tenantID, templateID, enabled, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewTemplateVersionResponse(*updated))
}

// resolveScopedTenant 解析目标租户并写入响应（失败时返回 ok=false）。
func resolveScopedTenant(c *gin.Context) (int64, *int64, bool) {
	tenantID, target, _, err := middleware.ResolveTenant(c)
	if err != nil {
		dto.Fail(c, err)
		return 0, nil, false
	}
	return tenantID, target, true
}

// bindEnabledFlag 解析 {"enabled":bool}（缺字段明确报错，避免"默认关掉"这种误操作）。
func bindEnabledFlag(c *gin.Context) (bool, bool) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return false, false
	}
	if req.Enabled == nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "缺少 enabled 字段")
		return false, false
	}
	return *req.Enabled, true
}

// LockTemplate 处理 POST /api/v1/qc/templates/{template_version_id}/lock（body: {"locked":bool}）。
func (h *QcHandler) LockTemplate(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	templateID, ok := parsePathID(c, "template_version_id")
	if !ok {
		return
	}
	var req struct {
		Locked *bool `json:"locked"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	locked := true
	if req.Locked != nil {
		locked = *req.Locked
	}
	updated, err := h.qcEdit.SetTemplateLock(c.Request.Context(), scope.TenantID, templateID, locked, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewTemplateVersionResponse(*updated))
}

// DuplicateTemplate 处理 POST /api/v1/qc/templates/{template_version_id}/duplicate。
func (h *QcHandler) DuplicateTemplate(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	templateID, ok := parsePathID(c, "template_version_id")
	if !ok {
		return
	}
	var req dto.DuplicateTemplateRequest
	_ = c.ShouldBindJSON(&req) // body 可空：默认"原名（副本）"
	created, err := h.qcEdit.DuplicateTemplate(c.Request.Context(), scope.TenantID, templateID,
		req.TemplateName, req.Version, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, dto.NewTemplateVersionResponse(*created))
}

// AddTemplateMember 处理 POST /api/v1/qc/templates/{template_version_id}/members。
func (h *QcHandler) AddTemplateMember(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	templateID, ok := parsePathID(c, "template_version_id")
	if !ok {
		return
	}
	var req dto.QcMemberRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	var ruleID, groupID *int64
	if req.RuleVersionID > 0 {
		ruleID = &req.RuleVersionID
	}
	if req.RuleGroupVersionID > 0 {
		groupID = &req.RuleGroupVersionID
	}
	if err := h.qcEdit.AddTemplateMember(c.Request.Context(), scope.TenantID, templateID, ruleID, groupID,
		req.RuleOrder, actorFrom(c)); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, gin.H{"template_version_id": templateID})
}

// RemoveTemplateMember 处理 DELETE /api/v1/qc/templates/{template_version_id}/members/{member_id}。
func (h *QcHandler) RemoveTemplateMember(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	templateID, ok := parsePathID(c, "template_version_id")
	if !ok {
		return
	}
	memberID, ok := parsePathID(c, "member_id")
	if !ok {
		return
	}
	if err := h.qcEdit.RemoveTemplateMember(c.Request.Context(), scope.TenantID, templateID, memberID,
		actorFrom(c)); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"template_version_id": templateID, "member_id": memberID, "removed": true})
}

// bindScoped 是"取租户上下文 + 解析请求体"的公共前置（避免每个创建接口重复 8 行样板）。
func bindScoped[T any](c *gin.Context) (database.Scope, T, bool) {
	var zero T
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return database.Scope{}, zero, false
	}
	var req T
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return database.Scope{}, zero, false
	}
	// 目标租户解析（19 §4.4）收口在此：平台管理员用请求头 X-Dgp-Tenant 指定目标租户，
	// 租户账号锁自身租户（显式指定他人租户 → 403）。
	// 放在统一入口而不是每个 handler 里：写接口最容易漏，漏掉就是"平台管理员点了 500"。
	tenantID, _, _, tenantErr := middleware.ResolveTenant(c)
	if tenantErr != nil {
		dto.Fail(c, tenantErr)
		return database.Scope{}, zero, false
	}
	scope = database.TenantScope(tenantID, scope.OrgUnitIDs...)
	return scope, req, true
}

// ListTemplateCategories 处理 GET /api/v1/qc/template-categories（25 §三）。
//
// enabled_only=true 时只返回启用项（新建/编辑模板的下拉用）；默认返回全部（管理页用）。
func (h *QcHandler) ListTemplateCategories(c *gin.Context) {
	tenantID, _, ok := resolveScopedTenant(c)
	if !ok {
		return
	}
	enabledOnly := strings.EqualFold(c.Query("enabled_only"), "true")
	items, err := h.config.ListQcTemplateCategories(c.Request.Context(), tenantID, enabledOnly)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": dto.NewQcTemplateCategoryResponses(items)})
}

// SaveTemplateCategory 处理 POST /api/v1/qc/template-categories 与
// PUT /api/v1/qc/template-categories/{category_id}。
func (h *QcHandler) SaveTemplateCategory(c *gin.Context) {
	tenantID, _, ok := resolveScopedTenant(c)
	if !ok {
		return
	}
	categoryID := int64(0)
	if raw := c.Param("category_id"); raw != "" {
		parsed, ok := parsePathID(c, "category_id")
		if !ok {
			return
		}
		categoryID = parsed
	}
	var req dto.QcTemplateCategoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	enabled := true
	if req.IsEnabled != nil {
		enabled = *req.IsEnabled
	}
	saved, err := h.config.SaveQcTemplateCategory(c.Request.Context(), service.SaveQcTemplateCategoryInput{
		TenantID: tenantID, ID: categoryID, Code: req.Code, Name: req.Name,
		Description: req.Description, SortOrder: req.SortOrder, IsEnabled: enabled,
		Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewQcTemplateCategoryResponse(*saved))
}

// DeleteTemplateCategory 处理 DELETE /api/v1/qc/template-categories/{category_id}。
func (h *QcHandler) DeleteTemplateCategory(c *gin.Context) {
	tenantID, _, ok := resolveScopedTenant(c)
	if !ok {
		return
	}
	categoryID, ok := parsePathID(c, "category_id")
	if !ok {
		return
	}
	if err := h.config.DeleteQcTemplateCategory(c.Request.Context(), tenantID, categoryID, actorFrom(c)); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"deleted": true})
}

// GetDashboardSummary 处理 GET /api/v1/dashboard/summary（25 §三 总览页）。
//
// 登录即可访问（各块内容按权限裁剪）：工作台是"每个人看自己该看的"，
// 若整体要求某个权限，普通用户会打不开首页。
func (h *QcHandler) GetDashboardSummary(c *gin.Context) {
	tenantID, _, ok := resolveScopedTenant(c)
	if !ok {
		return
	}
	rangeDays := parseIntDefault(c.Query("range_days"), 7)
	summary, err := h.config.DashboardSummary(c.Request.Context(), tenantID, rangeDays,
		func(code string) bool { return middleware.HasPermission(middleware.ClaimsFrom(c), code) })
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, summary)
}
