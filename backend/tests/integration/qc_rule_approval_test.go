//go:build integration

// Package integration 的质控规则变更审批用例（000026；19 §二、21 §二/§三）。
//
// 覆盖：开关关闭时直接发布行为不变 → 开启后直接发布被明确拒绝 →
// 提交申请（原因必填/重复待审拒绝）→ 禁止自审 → 发布闸口失败申请保持待审（不误标通过）→
// 清位后批准并自动发布（状态迁移 + 变更历史 + 审计）→ 驳回 → 撤回 → 租户边界与列表筛选。
package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// ruleApprovalEnv 聚合规则变更审批被测依赖。
type ruleApprovalEnv struct {
	base      *versionEnv
	versions  *service.QcVersionService
	config    *service.QcConfigService
	approvals *service.QcRuleApprovalService
	settings  *service.SettingService
	audit     *service.AuditService
	pool      *pgxpool.Pool
}

// newRuleApprovalEnv 装配版本服务 + 平台配置 + 规则变更审批服务（共享同一 QcVersionService）。
func newRuleApprovalEnv(t *testing.T) *ruleApprovalEnv {
	t.Helper()
	base := newVersionEnv(t)
	audit := service.NewAuditService(base.pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)
	settings := service.NewSettingService(base.pool, repository.NewSettingRepository(), audit, testLogger())
	base.versions.SetSettings(settings)
	approvals := service.NewQcRuleApprovalService(base.pool, repository.NewQcRuleChangeRequestRepository(),
		base.versions, repository.NewQcConfigRepository(), audit, testLogger())
	return &ruleApprovalEnv{
		base: base, versions: base.versions, config: base.config, approvals: approvals,
		settings: settings, audit: audit, pool: base.pool,
	}
}

// draftRule 造一条带所属资产与模板引用的草稿规则，返回 rule_version_id 与规则编码。
func (e *ruleApprovalEnv) draftRule(t *testing.T) (int64, string) {
	t.Helper()
	ctx := context.Background()
	assetCode := uniqueAssetCode(t, "approval_asset")
	if _, err := e.base.assets.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "规则审批用例资产",
		Fields: []contract.Field{
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}
	return e.base.draftRuleID(t, assetCode)
}

// waitForAuditAction 等待异步审计落库（AuditService 为异步队列写入）。
func waitForAuditAction(t *testing.T, pool *pgxpool.Pool, action string, resourceID int64) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var count int
		if err := pool.QueryRow(context.Background(), `
			SELECT COUNT(*) FROM audit_logs WHERE action = $1 AND resource_id = $2`,
			action, resourceID).Scan(&count); err != nil {
			t.Fatalf("查询审计失败（%s）: %v", action, err)
		}
		if count > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待审计落库超时: action=%s resource_id=%d", action, resourceID)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestRuleChangeApprovalLifecycle 覆盖开关兼容、提交、职责分离、闸口失败保持待审、批准发布、驳回与撤回。
func TestRuleChangeApprovalLifecycle(t *testing.T) {
	env := newRuleApprovalEnv(t)
	ctx := context.Background()
	editor := service.Actor{UserID: 3, Username: "qc_owner", TenantID: 1, RequestIP: "10.0.0.3", UserAgent: "integration-test"}
	reviewer := testActor() // admin（与提交人不同，具备 qc_rule:publish 的替身）

	// ---------- 1) 开关关闭（默认）：直接发布行为不变 ----------
	// 显式置 false，避免其它用例残留状态影响"默认关闭"的验证；收尾统一恢复 false。
	setSetting(t, env.settings, service.SettingApprovalQCRuleChangeRequired, false)
	beforeRuleID, _ := env.draftRule(t)
	report, err := env.versions.PublishRule(ctx, service.PublishRuleInput{
		TenantID: 1, RuleVersionID: beforeRuleID, Reason: "开关关闭时直接发布", Actor: testActor(),
	})
	if err != nil || report == nil || !report.Passed || report.Version == nil ||
		report.Version.Status != "published" {
		t.Fatalf("开关关闭时直接发布应保持既有行为: report=%+v err=%v", report, err)
	}

	// ---------- 2) 开启审批开关：直接发布被明确拒绝 ----------
	setSetting(t, env.settings, service.SettingApprovalQCRuleChangeRequired, true)
	t.Cleanup(func() {
		restoreSetting(t, env.settings, service.SettingApprovalQCRuleChangeRequired, false)
	})
	ruleID, ruleCode := env.draftRule(t)
	_, err = env.versions.PublishRule(ctx, service.PublishRuleInput{
		TenantID: 1, RuleVersionID: ruleID, Actor: testActor(),
	})
	if apperr.CodeOf(err) != apperr.CodeQCRuleApprovalRequired {
		t.Fatalf("开关开启时直接发布应被明确拒绝（QC_RULE_APPROVAL_REQUIRED），实际: %v", err)
	}
	if !strings.Contains(err.Error(), "提交") || !strings.Contains(err.Error(), "审批") {
		t.Fatalf("拒绝提示应引导提交审批，实际: %s", err.Error())
	}
	unchanged, err := env.config.GetRule(ctx, 1, ruleID)
	if err != nil || unchanged.Status != "draft" {
		t.Fatalf("直接发布被拒后规则应保持草稿: %+v err=%v", unchanged, err)
	}

	// ---------- 3) 提交申请校验 ----------
	if _, err := env.approvals.SubmitRuleChangeRequest(ctx, service.SubmitRuleChangeInput{
		TenantID: 1, RuleVersionID: ruleID, Reason: "  ", Actor: editor,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("空变更原因应被拒绝，实际: %v", err)
	}
	submitted, err := env.approvals.SubmitRuleChangeRequest(ctx, service.SubmitRuleChangeInput{
		TenantID: 1, RuleVersionID: ruleID, Reason: "修订触发条件，准备发布", Actor: editor,
	})
	if err != nil {
		t.Fatalf("提交规则变更申请失败: %v", err)
	}
	if submitted.Status != service.RuleChangePending || submitted.RuleCode != ruleCode ||
		submitted.SubmittedBy != editor.Username || submitted.SubmittedByID == nil ||
		*submitted.SubmittedByID != editor.UserID {
		t.Fatalf("申请单字段不符: %+v", submitted)
	}
	if _, err := env.approvals.SubmitRuleChangeRequest(ctx, service.SubmitRuleChangeInput{
		TenantID: 1, RuleVersionID: ruleID, Reason: "重复提交", Actor: editor,
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("同一规则版本重复待审应被拒绝，实际: %v", err)
	}
	waitForAuditAction(t, env.pool, "qc_rule.approval.submit", submitted.ID)

	// ---------- 4) 禁止提交人审批自己的申请 ----------
	if _, err := env.approvals.ApproveRuleChangeRequest(ctx, service.ApproveRuleChangeInput{
		TenantID: 1, RequestID: submitted.ID, Comment: "自己批自己", Actor: editor,
	}); apperr.CodeOf(err) != apperr.CodePermissionDenied {
		t.Fatalf("提交人批准自己的申请应被拒绝，实际: %v", err)
	}
	if _, err := env.approvals.RejectRuleChangeRequest(ctx, service.RejectRuleChangeInput{
		TenantID: 1, RequestID: submitted.ID, Comment: "自己驳自己", Actor: editor,
	}); apperr.CodeOf(err) != apperr.CodePermissionDenied {
		t.Fatalf("提交人驳回自己的申请应被拒绝，实际: %v", err)
	}
	stillPending, err := env.approvals.GetRuleChangeRequest(ctx, 1, submitted.ID)
	if err != nil || stillPending.Status != service.RuleChangePending {
		t.Fatalf("自审被拒后申请应保持待审: %+v err=%v", stillPending, err)
	}

	// ---------- 5) 闸口失败：申请保持待审，不误标通过 ----------
	if _, err := env.pool.Exec(ctx,
		`UPDATE qc_rule_versions SET needs_verify = TRUE WHERE id = $1`, ruleID); err != nil {
		t.Fatalf("设置 needs_verify 失败: %v", err)
	}
	gateFailed, err := env.approvals.ApproveRuleChangeRequest(ctx, service.ApproveRuleChangeInput{
		TenantID: 1, RequestID: submitted.ID, Comment: "同意（但字段核验未清位）", Actor: reviewer,
	})
	if err != nil {
		t.Fatalf("闸口失败应返回结果而非服务错误: %v", err)
	}
	if gateFailed.Gate == nil || gateFailed.Gate.Passed {
		t.Fatalf("应返回未通过的闸口明细: %+v", gateFailed.Gate)
	}
	if gateFailed.Request.Status != service.RuleChangePending {
		t.Fatalf("闸口失败时申请应保持待审（不得误标通过），实际: %s", gateFailed.Request.Status)
	}
	afterGateFail, err := env.approvals.GetRuleChangeRequest(ctx, 1, submitted.ID)
	if err != nil || afterGateFail.Status != service.RuleChangePending ||
		afterGateFail.PublishedAt != nil || afterGateFail.ReviewedBy != "" {
		t.Fatalf("库中申请不应被标记审批通过: %+v err=%v", afterGateFail, err)
	}
	ruleAfterGateFail, err := env.config.GetRule(ctx, 1, ruleID)
	if err != nil || ruleAfterGateFail.Status != "draft" {
		t.Fatalf("闸口失败时规则不应被发布: %+v err=%v", ruleAfterGateFail, err)
	}
	waitForAuditAction(t, env.pool, "qc_rule.approval.gate_failed", submitted.ID)

	// ---------- 6) 按治理流程处理：驳回 → 复核清位 → 重新提交 → 批准自动发布 ----------
	// 待审期间草稿不可编辑，闸口失败后由审批人驳回并说明意见，提交人处理/修改后重新提交审批。
	if _, err := env.approvals.RejectRuleChangeRequest(ctx, service.RejectRuleChangeInput{
		TenantID: 1, RequestID: submitted.ID, Comment: "字段核验未清位，请先完成复核后重新提交",
		Actor: reviewer,
	}); err != nil {
		t.Fatalf("闸口失败后应可由审批人驳回: %v", err)
	}
	// 模拟提交人完成字段复核（recheck 清位，不改规则内容）。
	if _, err := env.pool.Exec(ctx,
		`UPDATE qc_rule_versions SET needs_verify = FALSE WHERE id = $1`, ruleID); err != nil {
		t.Fatalf("清除 needs_verify 失败: %v", err)
	}
	resubmitted, err := env.approvals.SubmitRuleChangeRequest(ctx, service.SubmitRuleChangeInput{
		TenantID: 1, RuleVersionID: ruleID, Reason: "字段核验已清位，重新提交发布", Actor: editor,
	})
	if err != nil {
		t.Fatalf("驳回后重新提交失败: %v", err)
	}
	if _, err := env.approvals.ApproveRuleChangeRequest(ctx, service.ApproveRuleChangeInput{
		TenantID: 1, RequestID: resubmitted.ID, Comment: "", Actor: reviewer,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("空审批意见应被拒绝，实际: %v", err)
	}
	approved, err := env.approvals.ApproveRuleChangeRequest(ctx, service.ApproveRuleChangeInput{
		TenantID: 1, RequestID: resubmitted.ID, Comment: "复核已清位，批准发布", Actor: reviewer,
	})
	if err != nil {
		t.Fatalf("批准失败: %v", err)
	}
	if approved.Gate == nil || !approved.Gate.Passed ||
		approved.Request.Status != service.RuleChangeApproved ||
		approved.Request.PublishedAt == nil ||
		approved.Request.ReviewedBy != reviewer.Username ||
		approved.Request.ReviewComment != "复核已清位，批准发布" {
		t.Fatalf("批准结果不正确: %+v", approved)
	}
	published, err := env.config.GetRule(ctx, 1, ruleID)
	if err != nil || published.Status != "published" || published.PublishedBy != reviewer.Username ||
		published.PublishedAt == nil {
		t.Fatalf("批准后规则应已发布: %+v err=%v", published, err)
	}
	var publishLogs int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM object_change_logs
		WHERE obj_type = 'qc_rule' AND obj_code = $1 AND action = 'qc_rule.publish'`, ruleCode).
		Scan(&publishLogs); err != nil {
		t.Fatalf("查询发布变更历史失败: %v", err)
	}
	if publishLogs == 0 {
		t.Fatal("审批通过后自动发布应写 qc_rule.publish 变更历史（21 §3.3）")
	}
	waitForAuditAction(t, env.pool, "qc_rule.approval.approve", resubmitted.ID)
	if _, err := env.approvals.ApproveRuleChangeRequest(ctx, service.ApproveRuleChangeInput{
		TenantID: 1, RequestID: resubmitted.ID, Comment: "重复审批", Actor: reviewer,
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("重复审批应返回冲突，实际: %v", err)
	}

	// ---------- 7) 驳回与撤回 ----------
	rejectRuleID, _ := env.draftRule(t)
	toReject, err := env.approvals.SubmitRuleChangeRequest(ctx, service.SubmitRuleChangeInput{
		TenantID: 1, RuleVersionID: rejectRuleID, Reason: "准备修改后发布", Actor: editor,
	})
	if err != nil {
		t.Fatalf("提交待驳回申请失败: %v", err)
	}
	if _, err := env.approvals.RejectRuleChangeRequest(ctx, service.RejectRuleChangeInput{
		TenantID: 1, RequestID: toReject.ID, Comment: "", Actor: reviewer,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("空驳回原因应被拒绝，实际: %v", err)
	}
	rejected, err := env.approvals.RejectRuleChangeRequest(ctx, service.RejectRuleChangeInput{
		TenantID: 1, RequestID: toReject.ID, Comment: "变更理由不充分", Actor: reviewer,
	})
	if err != nil || rejected.Status != service.RuleChangeRejected || rejected.PublishedAt != nil {
		t.Fatalf("驳回失败: %+v err=%v", rejected, err)
	}
	waitForAuditAction(t, env.pool, "qc_rule.approval.reject", toReject.ID)
	ruleAfterReject, err := env.config.GetRule(ctx, 1, rejectRuleID)
	if err != nil || ruleAfterReject.Status != "draft" {
		t.Fatalf("驳回后规则应保持草稿: %+v err=%v", ruleAfterReject, err)
	}

	toWithdraw, err := env.approvals.SubmitRuleChangeRequest(ctx, service.SubmitRuleChangeInput{
		TenantID: 1, RuleVersionID: rejectRuleID, Reason: "重新提交后撤回", Actor: editor,
	})
	if err != nil {
		t.Fatalf("提交待撤回申请失败: %v", err)
	}
	if _, err := env.approvals.WithdrawRuleChangeRequest(ctx, service.WithdrawRuleChangeInput{
		TenantID: 1, RequestID: toWithdraw.ID, Actor: reviewer,
	}); apperr.CodeOf(err) != apperr.CodePermissionDenied {
		t.Fatalf("非提交人撤回应被拒绝，实际: %v", err)
	}
	cancelled, err := env.approvals.WithdrawRuleChangeRequest(ctx, service.WithdrawRuleChangeInput{
		TenantID: 1, RequestID: toWithdraw.ID, Actor: editor,
	})
	if err != nil || cancelled.Status != service.RuleChangeCancelled {
		t.Fatalf("撤回失败: %+v err=%v", cancelled, err)
	}
	waitForAuditAction(t, env.pool, "qc_rule.approval.withdraw", toWithdraw.ID)
	if _, err := env.approvals.ApproveRuleChangeRequest(ctx, service.ApproveRuleChangeInput{
		TenantID: 1, RequestID: toWithdraw.ID, Comment: "尝试批准已撤回申请", Actor: reviewer,
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("已撤回申请不可再批准，实际: %v", err)
	}

	// ---------- 8) 列表筛选、分页与租户边界 ----------
	mine, mineTotal, err := env.approvals.ListRuleChangeRequests(ctx, service.ListRuleChangesInput{
		TenantID: 1, Scope: "mine", Actor: editor, Page: 1, PageSize: 20,
	})
	if err != nil || mineTotal == 0 {
		t.Fatalf("我的申请列表失败: total=%d err=%v", mineTotal, err)
	}
	for _, item := range mine {
		if item.TenantID != 1 || item.SubmittedBy != editor.Username {
			t.Fatalf("我的申请列表混入他人/他租户申请: %+v", item)
		}
	}
	pendingList, pendingTotal, err := env.approvals.ListRuleChangeRequests(ctx, service.ListRuleChangesInput{
		TenantID: 1, Status: service.RuleChangePending, RuleCode: ruleCode, Page: 1, PageSize: 5,
	})
	if err != nil {
		t.Fatalf("按状态/规则筛选失败: %v", err)
	}
	if pendingTotal != 0 || len(pendingList) != 0 {
		t.Fatalf("已批准规则不应再有待审申请: total=%d items=%+v", pendingTotal, pendingList)
	}
	// 跨租户读取按不存在处理（严格租户边界）。
	if _, err := env.approvals.GetRuleChangeRequest(ctx, 2, submitted.ID); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户读取申请应返回不存在，实际: %v", err)
	}
	latest, err := env.approvals.LatestRuleChangeRequests(ctx, 1, []int64{ruleID, rejectRuleID, 999999})
	if err != nil {
		t.Fatalf("查询最新申请状态失败: %v", err)
	}
	if len(latest) != 2 {
		t.Fatalf("应为 2 个有申请的规则版本返回最新状态，实际 %+v", latest)
	}
	byVersion := map[int64]repository.RuleChangeRequest{}
	for _, item := range latest {
		byVersion[item.RuleVersionID] = item
	}
	if byVersion[ruleID].Status != service.RuleChangeApproved ||
		byVersion[rejectRuleID].Status != service.RuleChangeCancelled {
		t.Fatalf("最新申请状态不符: %+v", byVersion)
	}
}

// TestRuleChangeApprovalLocksDraftWhilePending 覆盖待审期间禁止编辑/删除草稿（治理漏洞修复）。
//
// 约束目的：审批人审的版本必须与最终发布的版本一致——存在 pending 申请时，
// 规则页编辑（UpdateRule）、草稿保存（SaveRuleDraft）、删除草稿（DeleteRule）都必须被拒绝，
// 并明确提示先撤回申请（或由审批人驳回后处理）；撤回/驳回后解锁。
func TestRuleChangeApprovalLocksDraftWhilePending(t *testing.T) {
	env := newRuleApprovalEnv(t)
	ctx := context.Background()
	editor := service.Actor{UserID: 3, Username: "qc_owner", TenantID: 1, RequestIP: "10.0.0.3", UserAgent: "integration-test"}
	reviewer := testActor()
	edit := service.NewQcConfigEditService(env.pool, repository.NewQcConfigRepository(), env.config, testLogger())

	setSetting(t, env.settings, service.SettingApprovalQCRuleChangeRequired, true)
	t.Cleanup(func() {
		restoreSetting(t, env.settings, service.SettingApprovalQCRuleChangeRequired, false)
	})

	ruleID, _ := env.draftRule(t)
	submitted, err := env.approvals.SubmitRuleChangeRequest(ctx, service.SubmitRuleChangeInput{
		TenantID: 1, RuleVersionID: ruleID, Reason: "待审期间锁定草稿", Actor: editor,
	})
	if err != nil {
		t.Fatalf("提交申请失败: %v", err)
	}
	current, err := env.config.GetRule(ctx, 1, ruleID)
	if err != nil {
		t.Fatalf("读取草稿失败: %v", err)
	}

	assertLocked := func(step string, err error) {
		t.Helper()
		if apperr.CodeOf(err) != apperr.CodeCommonConflict {
			t.Fatalf("%s：待审期间应返回 409 冲突，实际: %v", step, err)
		}
		if !strings.Contains(err.Error(), "待审") || !strings.Contains(err.Error(), "撤回") {
			t.Fatalf("%s：错误提示应说明待审并引导先撤回，实际: %s", step, err.Error())
		}
	}
	updateInput := func(name string) service.UpdateRuleInput {
		return service.UpdateRuleInput{
			TenantID: 1, RuleVersionID: ruleID, RuleName: name, RuleType: current.RuleType,
			TargetFieldCode: current.TargetFieldCode, RuleConfig: current.RuleConfig,
			ErrorMessageTemplate: current.ErrorMessageTemplate, Severity: current.Severity,
			Category: current.Category, ScoreDeduction: current.ScoreDeduction,
			RemediationStrategy: current.RemediationStrategy, Actor: editor,
		}
	}

	// 1) 编辑规则（PUT /qc/rules/{id}）被拒，内容不变。
	_, err = edit.UpdateRule(ctx, updateInput("待审期间改名"))
	assertLocked("编辑规则", err)
	afterEdit, err := env.config.GetRule(ctx, 1, ruleID)
	if err != nil || afterEdit.RuleName != current.RuleName {
		t.Fatalf("待审期间编辑被拒后规则名不应变化: %q -> %q err=%v", current.RuleName, afterEdit.RuleName, err)
	}

	// 2) 保存草稿（PUT /qc/rules/{id}/draft）被拒，内容不变。
	_, err = env.versions.SaveRuleDraft(ctx, service.RuleDraftInput{
		TenantID: 1, RuleVersionID: ruleID, RuleName: "待审期间保存草稿",
		RuleType: current.RuleType, TargetFieldCode: current.TargetFieldCode,
		RuleConfig: current.RuleConfig, ErrorMessageTemplate: current.ErrorMessageTemplate,
		Severity: current.Severity, Category: current.Category,
		ScoreDeduction: current.ScoreDeduction, RemediationStrategy: current.RemediationStrategy,
		Actor: editor,
	})
	assertLocked("保存草稿", err)
	afterSave, err := env.config.GetRule(ctx, 1, ruleID)
	if err != nil || afterSave.RuleName != current.RuleName {
		t.Fatalf("待审期间保存草稿被拒后规则名不应变化: %q -> %q err=%v", current.RuleName, afterSave.RuleName, err)
	}

	// 3) 删除草稿被拒，规则仍存在。
	assertLocked("删除草稿", edit.DeleteRule(ctx, 1, ruleID, editor))
	stillThere, err := env.config.GetRule(ctx, 1, ruleID)
	if err != nil || stillThere.ID != ruleID {
		t.Fatalf("待审期间删除被拒后规则应仍存在: %+v err=%v", stillThere, err)
	}

	// 4) 撤回后解锁：可以编辑。
	if _, err := env.approvals.WithdrawRuleChangeRequest(ctx, service.WithdrawRuleChangeInput{
		TenantID: 1, RequestID: submitted.ID, Actor: editor,
	}); err != nil {
		t.Fatalf("撤回申请失败: %v", err)
	}
	updated, err := edit.UpdateRule(ctx, updateInput("撤回后改名"))
	if err != nil || updated.RuleName != "撤回后改名" {
		t.Fatalf("撤回后应可编辑: %+v err=%v", updated, err)
	}

	// 5) 重新提交后再次锁定；审批人驳回后解锁并可删除。
	resubmitted, err := env.approvals.SubmitRuleChangeRequest(ctx, service.SubmitRuleChangeInput{
		TenantID: 1, RuleVersionID: ruleID, Reason: "重新提交后待删除", Actor: editor,
	})
	if err != nil {
		t.Fatalf("重新提交失败: %v", err)
	}
	assertLocked("重新提交后删除草稿", edit.DeleteRule(ctx, 1, ruleID, editor))
	if _, err := env.approvals.RejectRuleChangeRequest(ctx, service.RejectRuleChangeInput{
		TenantID: 1, RequestID: resubmitted.ID, Comment: "不发布该规则", Actor: reviewer,
	}); err != nil {
		t.Fatalf("驳回失败: %v", err)
	}
	if err := edit.DeleteRule(ctx, 1, ruleID, editor); err != nil {
		t.Fatalf("驳回后应可删除草稿: %v", err)
	}
	if _, err := env.config.GetRule(ctx, 1, ruleID); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("删除后规则应不存在，实际: %v", err)
	}
}

// TestRuleChangeApprovalValidation 覆盖无数据库依赖的入口校验（租户/原因/审批意见等）。
func TestRuleChangeApprovalValidation(t *testing.T) {
	env := newRuleApprovalEnv(t)
	ctx := context.Background()
	actor := service.Actor{UserID: 2, Username: "admin", TenantID: 1}

	if _, err := env.approvals.SubmitRuleChangeRequest(ctx, service.SubmitRuleChangeInput{
		TenantID: 0, RuleVersionID: 1, Reason: "x", Actor: actor,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("缺少租户上下文应被拒绝，实际: %v", err)
	}
	if _, _, err := env.approvals.ListRuleChangeRequests(ctx, service.ListRuleChangesInput{
		TenantID: 1, Status: "unknown", Actor: actor,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("非法状态筛选应被拒绝，实际: %v", err)
	}
	if _, err := env.approvals.LatestRuleChangeRequests(ctx, 1, []int64{}); err != nil {
		// 空集合是合法请求（返回空列表）；这里只确认不 panic 且不越权。
		t.Fatalf("空版本列表不应报错，实际: %v", err)
	}
}
