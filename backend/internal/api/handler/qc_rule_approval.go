// Package handler 的质控规则变更审批接口（000026；19 §二、21 §二/§三）。
//
// 路由（均在 qcGroup 下）：
//
//	GET  /api/v1/qc/rule-change-requests                  qc_rule:view     列表（状态/规则/关键字/版本/scope 筛选 + 分页）
//	GET  /api/v1/qc/rule-change-requests/latest           qc_rule:view     批量读取若干规则版本的最新申请状态
//	GET  /api/v1/qc/rule-change-requests/{request_id}     qc_rule:view     详情
//	POST /api/v1/qc/rule-change-requests                  qc_rule:edit     提交变更申请（原因必填）
//	POST /api/v1/qc/rule-change-requests/{id}/approve     qc_rule:publish  批准（意见必填；通过后自动发布）
//	POST /api/v1/qc/rule-change-requests/{id}/reject      qc_rule:publish  驳回（原因必填）
//	POST /api/v1/qc/rule-change-requests/{id}/withdraw    qc_rule:edit     撤回自己的待审申请
//
// 租户边界：统一用 middleware.ResolveTenant 解析目标租户（平台管理员需显式选择目标租户），
// 服务层与仓储再按 tenant_id 显式过滤，与 000026 的 RLS 形成双重约束。
package handler

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// ListRuleChangeRequests 处理 GET /api/v1/qc/rule-change-requests。
func (h *QcHandler) ListRuleChangeRequests(c *gin.Context) {
	tenantID, _, _, tenantErr := middleware.ResolveTenant(c)
	if tenantErr != nil {
		dto.Fail(c, tenantErr)
		return
	}
	page := normalizePage(parseIntDefault(c.Query("page"), 1))
	pageSize := normalizePageSize(parseIntDefault(c.Query("page_size"), 20))
	items, total, err := h.ruleApprovals.ListRuleChangeRequests(c.Request.Context(), service.ListRuleChangesInput{
		TenantID:      tenantID,
		Status:        c.Query("status"),
		RuleCode:      c.Query("rule_code"),
		Keyword:       c.Query("keyword"),
		RuleVersionID: int64(parseIntDefault(c.Query("rule_version_id"), 0)),
		Scope:         c.Query("scope"),
		Actor:         actorFrom(c),
		Page:          page,
		PageSize:      pageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.PageResult{
		Items: dto.NewRuleChangeRequestResponses(items), Total: total, Page: page, PageSize: pageSize,
	})
}

// LatestRuleChangeRequests 处理 GET /api/v1/qc/rule-change-requests/latest。
//
// 查询参数：rule_version_ids=1,2,3（逗号分隔正整数；兼容单个 rule_version_id）。
// 返回每个规则版本最新的一条申请（没有申请的版本不出现在 items 中）。
func (h *QcHandler) LatestRuleChangeRequests(c *gin.Context) {
	tenantID, _, _, tenantErr := middleware.ResolveTenant(c)
	if tenantErr != nil {
		dto.Fail(c, tenantErr)
		return
	}
	raw := strings.TrimSpace(c.Query("rule_version_ids"))
	if raw == "" {
		raw = strings.TrimSpace(c.Query("rule_version_id"))
	}
	if raw == "" {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "rule_version_ids 必填（逗号分隔的规则版本 id）")
		return
	}
	ids, err := parseIDList(raw)
	if err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "rule_version_ids 非法: "+err.Error())
		return
	}
	items, err := h.ruleApprovals.LatestRuleChangeRequests(c.Request.Context(), tenantID, ids)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"items": dto.NewRuleChangeRequestResponses(items)})
}

// GetRuleChangeRequest 处理 GET /api/v1/qc/rule-change-requests/{request_id}。
func (h *QcHandler) GetRuleChangeRequest(c *gin.Context) {
	tenantID, _, _, tenantErr := middleware.ResolveTenant(c)
	if tenantErr != nil {
		dto.Fail(c, tenantErr)
		return
	}
	requestID, ok := parsePathID(c, "request_id")
	if !ok {
		return
	}
	item, err := h.ruleApprovals.GetRuleChangeRequest(c.Request.Context(), tenantID, requestID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRuleChangeRequestResponse(*item))
}

// SubmitRuleChangeRequest 处理 POST /api/v1/qc/rule-change-requests（需 qc_rule:edit）。
func (h *QcHandler) SubmitRuleChangeRequest(c *gin.Context) {
	tenantID, _, _, tenantErr := middleware.ResolveTenant(c)
	if tenantErr != nil {
		dto.Fail(c, tenantErr)
		return
	}
	var req dto.RuleChangeSubmitRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法（rule_version_id 与 reason 必填）: "+err.Error())
		return
	}
	item, err := h.ruleApprovals.SubmitRuleChangeRequest(c.Request.Context(), service.SubmitRuleChangeInput{
		TenantID: tenantID, RuleVersionID: req.RuleVersionID, Reason: req.Reason, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, dto.NewRuleChangeRequestResponse(*item))
}

// ApproveRuleChangeRequest 处理 POST /api/v1/qc/rule-change-requests/{request_id}/approve
// （需 qc_rule:publish；意见必填；通过后复用发布闸口自动发布）。
func (h *QcHandler) ApproveRuleChangeRequest(c *gin.Context) {
	tenantID, _, _, tenantErr := middleware.ResolveTenant(c)
	if tenantErr != nil {
		dto.Fail(c, tenantErr)
		return
	}
	requestID, ok := parsePathID(c, "request_id")
	if !ok {
		return
	}
	var req dto.RuleChangeDecisionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法（comment 必填）: "+err.Error())
		return
	}
	result, err := h.ruleApprovals.ApproveRuleChangeRequest(c.Request.Context(), service.ApproveRuleChangeInput{
		TenantID: tenantID, RequestID: requestID, Comment: req.Comment, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	// 发布闸口未通过：返回 409 + 逐项明细，申请保持待审（不得误标为已通过）。
	if result.Gate != nil && !result.Gate.Passed {
		report := dto.NewPublishRuleReport(*result.Gate)
		dto.FailWithDetails(c, apperr.CodeCommonConflict,
			"发布闸口未通过，申请保持待审：请驳回并按意见修改规则后重新提交审批（待审期间草稿不可编辑）", report)
		return
	}
	dto.OK(c, dto.NewRuleChangeRequestResponse(*result.Request))
}

// RejectRuleChangeRequest 处理 POST /api/v1/qc/rule-change-requests/{request_id}/reject
// （需 qc_rule:publish；驳回原因必填；不发布规则）。
func (h *QcHandler) RejectRuleChangeRequest(c *gin.Context) {
	tenantID, _, _, tenantErr := middleware.ResolveTenant(c)
	if tenantErr != nil {
		dto.Fail(c, tenantErr)
		return
	}
	requestID, ok := parsePathID(c, "request_id")
	if !ok {
		return
	}
	var req dto.RuleChangeDecisionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法（comment 必填）: "+err.Error())
		return
	}
	item, err := h.ruleApprovals.RejectRuleChangeRequest(c.Request.Context(), service.RejectRuleChangeInput{
		TenantID: tenantID, RequestID: requestID, Comment: req.Comment, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRuleChangeRequestResponse(*item))
}

// WithdrawRuleChangeRequest 处理 POST /api/v1/qc/rule-change-requests/{request_id}/withdraw
// （需 qc_rule:edit；仅提交人可撤回自己的待审申请）。
func (h *QcHandler) WithdrawRuleChangeRequest(c *gin.Context) {
	tenantID, _, _, tenantErr := middleware.ResolveTenant(c)
	if tenantErr != nil {
		dto.Fail(c, tenantErr)
		return
	}
	requestID, ok := parsePathID(c, "request_id")
	if !ok {
		return
	}
	item, err := h.ruleApprovals.WithdrawRuleChangeRequest(c.Request.Context(), service.WithdrawRuleChangeInput{
		TenantID: tenantID, RequestID: requestID, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewRuleChangeRequestResponse(*item))
}

// parseIDList 解析逗号分隔的正整数 id 列表（忽略空白项）。
func parseIDList(raw string) ([]int64, error) {
	parts := strings.Split(raw, ",")
	ids := make([]int64, 0, len(parts))
	for _, part := range parts {
		piece := strings.TrimSpace(part)
		if piece == "" {
			continue
		}
		value, err := strconv.ParseInt(piece, 10, 64)
		if err != nil || value <= 0 {
			return nil, fmt.Errorf("%q 不是正整数", piece)
		}
		ids = append(ids, value)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("至少提供一个规则版本 id")
	}
	return ids, nil
}
