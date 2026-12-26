// Package handler 的质控接口（02 §5、05、21）。
//
// 路由：
//
//	POST /api/v1/qc/runs                          qc_run:execute
//	GET  /api/v1/qc/runs                          qc_run:view
//	GET  /api/v1/qc/runs/{run_id}                 qc_run:view
//	GET  /api/v1/qc/issues                        qc_issue:view
//	POST /api/v1/qc/templates/{id}/publish        qc_template:publish（21 号发布闸口）
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// QcHandler 处理质控请求。
type QcHandler struct {
	qc       *service.QcRunService
	config   *service.QcConfigService
	versions *service.QcVersionService
	// qcEdit 提供"可新增"写路径（规则/规则组/模板的增删改与成员、复制）。
	qcEdit *service.QcConfigEditService
	// scenes 提供场景菜单查询（workflow 上报 → 按租户+权限展示，25 §三）。
	scenes *service.SceneMenuService
	// ruleApprovals 提供规则变更审批（000026；approval.qc_rule_change.required）。
	ruleApprovals *service.QcRuleApprovalService
}

// SetSceneMenuService 注入场景菜单服务（避免改动既有构造函数签名）。
func (h *QcHandler) SetSceneMenuService(scenes *service.SceneMenuService) {
	h.scenes = scenes
}

// NewQcHandler 构造处理器。
func NewQcHandler(qc *service.QcRunService, config *service.QcConfigService,
	versions *service.QcVersionService) *QcHandler {
	return &QcHandler{qc: qc, config: config, versions: versions}
}

// SetQcEdit 注入质控配置写路径服务（装配顺序解耦：其构造依赖 config 服务）。
func (h *QcHandler) SetQcEdit(edit *service.QcConfigEditService) { h.qcEdit = edit }

// SetRuleApprovals 注入规则变更审批服务（000026；装配顺序解耦）。
func (h *QcHandler) SetRuleApprovals(approvals *service.QcRuleApprovalService) {
	h.ruleApprovals = approvals
}

// SetSettings 注入平台配置服务（规则变更审批策略的读取入口：QcVersionService.PublishRule 据此拦截直接发布）。
func (h *QcHandler) SetSettings(settings *service.SettingService) {
	if h.versions != nil {
		h.versions.SetSettings(settings)
	}
}

// RunQc 处理 POST /api/v1/qc/runs（正式运行或沙盒试跑）。
func (h *QcHandler) RunQc(c *gin.Context) {
	var req dto.QcRunRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}

	result, err := h.qc.RunQc(c.Request.Context(), service.RunQcInput{
		TemplateVersionID: req.TemplateVersionID,
		CaptureBatchID:    req.CaptureBatchID,
		AllowedOrgUnitIDs: scope.OrgUnitIDs,
		MaxIssues:         req.MaxIssues,
		TimeoutSeconds:    req.TimeoutSeconds,
		Mode:              req.Mode,
		Actor:             actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}

	ruleResults := make([]dto.QcRuleResultResponse, 0, len(result.RuleResults))
	for _, item := range result.RuleResults {
		ruleResults = append(ruleResults, dto.QcRuleResultResponse{
			RuleVersionID: item.RuleVersionID, RuleCode: item.RuleCode, Status: item.Status,
			IssueCount: item.IssueCount, TotalChecked: item.TotalChecked, PassRate: item.PassRate,
			ExecutionMs: item.ExecutionMs, Error: item.Error,
		})
	}
	dto.OK(c, dto.NewQcRunResponse(result.QcRunID, result.RunNo, result.Status,
		result.TotalIssues, result.DurationMs, ruleResults))
}

// ListRuns 处理 GET /api/v1/qc/runs。
func (h *QcHandler) ListRuns(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	runs, total, err := h.qc.ListRuns(c.Request.Context(), scope.TenantID, repository.QcRunFilter{
		Status:  c.Query("status"),
		Keyword: c.Query("keyword"),
	}, page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	items := make([]dto.QcRunBrief, 0, len(runs))
	for _, run := range runs {
		items = append(items, dto.NewQcRunBrief(run))
	}
	dto.OK(c, dto.PageResult{Items: items, Total: total, Page: page, PageSize: pageSize})
}

// GetRun 处理 GET /api/v1/qc/runs/{run_id}（含规则汇总）。
func (h *QcHandler) GetRun(c *gin.Context) {
	runID, ok := parsePathID(c, "run_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	run, summaries, err := h.qc.GetRun(c.Request.Context(), scope.TenantID, runID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"run": dto.NewQcRunBrief(*run), "summaries": dto.NewQcSummaryBriefs(summaries)})
}

// ListIssues 处理 GET /api/v1/qc/issues（按运行/资产/状态/严重度过滤）。
func (h *QcHandler) ListIssues(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	runID := int64(parseIntDefault(c.Query("run_id"), 0))
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)

	issues, total, err := h.qc.ListIssues(c.Request.Context(), scope.TenantID, repository.QcIssueQuery{
		RunID:     runID,
		AssetCode: c.Query("asset_code"),
		Status:    c.Query("status"),
		Severity:  c.Query("severity"),
		Page:      page,
		PageSize:  pageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.PageResult{Items: dto.NewQcIssueBriefs(issues), Total: total, Page: page, PageSize: pageSize})
}

// PublishTemplate 处理 POST /api/v1/qc/templates/{template_version_id}/publish（21 §三 闸口）。
func (h *QcHandler) PublishTemplate(c *gin.Context) {
	templateVersionID, ok := parsePathID(c, "template_version_id")
	if !ok {
		return
	}
	report, err := h.qc.PublishTemplate(c.Request.Context(), templateVersionID, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	if report != nil && !report.Passed {
		// 闸口未通过：返回 409 + 逐对象错误清单（21 §三.1）。
		c.JSON(apperr.HTTPStatus(apperr.CodeCommonConflict), gin.H{
			"code":    "QC_PUBLISH_GATE_BLOCKED",
			"message": "发布闸口未通过，请先修复下列对象",
			"details": report.Errors,
		})
		return
	}
	dto.OK(c, gin.H{"status": "published", "template_version_id": templateVersionID})
}

// parsePathID 解析路径参数中的正整数 id。
func parsePathID(c *gin.Context, name string) (int64, bool) {
	value, err := parseInt64(c.Param(name))
	if err != nil || value <= 0 {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "路径参数 "+name+" 非正整数")
		return 0, false
	}
	return value, true
}

// 编译期断言：确保 middleware 包被引用（鉴权在路由层注入）。
var _ = middleware.RequirePermission
