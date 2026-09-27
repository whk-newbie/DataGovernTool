//go:build integration

// Package integration 的导出审批用例（20 §4.2）。
//
// 覆盖：提交 → 待审列表（我的/全部）→ 批准（必填意见）→ 重复决策冲突 →
// 驳回 → 撤回 → 越权（他人申请不可见/不可撤回）→ 超期惰性过期。
package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// newExportApprovalEnv 装配导出审批服务。
func newExportApprovalEnv(t *testing.T) (*service.ExportApprovalService, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, envOr("DGP_TEST_DSN", "postgres://app:app@localhost:5432/rpa_governance?sslmode=disable"))
	if err != nil {
		t.Fatalf("连接 PostgreSQL 失败: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("PostgreSQL 不可用（请先 make dev-up && make migrate-up）: %v", err)
	}
	t.Cleanup(pool.Close)

	audit := service.NewAuditService(pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)

	svc := service.NewExportApprovalService(pool, repository.NewExportApprovalRepository(), audit, testLogger())
	return svc, pool
}

// TestExportApprovalLifecycle 覆盖审批状态机与合规留痕约束。
func TestExportApprovalLifecycle(t *testing.T) {
	svc, _ := newExportApprovalEnv(t)
	ctx := context.Background()
	requester := service.Actor{UserID: 2, Username: "admin", TenantID: 1, RequestIP: "10.0.0.1", UserAgent: "integration-test"}
	approver := service.Actor{UserID: 3, Username: "qc_owner", TenantID: 1, RequestIP: "10.0.0.2", UserAgent: "integration-test"}

	submitted, err := svc.SubmitExportApproval(ctx, service.SubmitExportApprovalInput{
		TenantID:        1,
		ResourceType:    "qc_run",
		ResourceName:    "质控结果导出",
		Scope:           map[string]any{"qc_run_id": 1, "fields": []string{"person_name"}},
		SensitiveLevels: []string{"confidential"},
		MaskPolicy:      "mask_confidential",
		Reason:          "监管报送需要",
		Actor:           requester,
	})
	if err != nil {
		t.Fatalf("提交申请失败: %v", err)
	}
	if submitted.Status != service.ExportApprovalPending {
		t.Fatalf("初始状态应为 pending，实际 %s", submitted.Status)
	}
	if submitted.ExpiresAt.Before(time.Now().Add(71 * time.Hour)) {
		t.Fatalf("审批时限应≈72h，实际 %s", submitted.ExpiresAt)
	}
	if submitted.Scope["qc_run_id"] != float64(1) {
		t.Fatalf("范围未正确回读: %+v", submitted.Scope)
	}

	// 缺少敏感级别声明必须被拒（无声明就无法判断是否需要审批，20 §4.2）。
	if _, err := svc.SubmitExportApproval(ctx, service.SubmitExportApprovalInput{
		TenantID: 1, ResourceType: "task_log", Actor: requester,
	}); err == nil || !strings.Contains(err.Error(), "sensitive_levels") {
		t.Fatalf("缺少敏感级别应被拒，实际: %v", err)
	}

	// 我的申请列表（mineOnly）与全部列表（审批人视角）。
	mine, mineTotal, err := svc.ListExportApprovals(ctx, 1, "", requester, true, 1, 50)
	if err != nil || mineTotal == 0 || len(mine) == 0 {
		t.Fatalf("我的申请列表失败: total=%d len=%d err=%v", mineTotal, len(mine), err)
	}
	for _, item := range mine {
		if item.Requester != requester.Username {
			t.Fatalf("我的申请列表混入他人申请: %+v", item)
		}
	}
	all, allTotal, err := svc.ListExportApprovals(ctx, 1, service.ExportApprovalPending, approver, false, 1, 50)
	if err != nil || allTotal == 0 {
		t.Fatalf("待审列表失败: total=%d err=%v", allTotal, err)
	}
	if len(all) == 0 || all[0].Status != service.ExportApprovalPending {
		t.Fatalf("待审列表应只含 pending：%+v", all)
	}

	// 非审批人读取他人申请 → 拒绝。
	other := service.Actor{UserID: 9, Username: "org_user", TenantID: 1}
	if _, err := svc.GetExportApproval(ctx, 1, submitted.ID, other, false); apperr.CodeOf(err) != apperr.CodePermissionDenied {
		t.Fatalf("非审批人读取他人申请应被拒，实际: %v", err)
	}
	// 非审批人撤回他人申请 → 冲突（不是自己的待审申请）。
	if _, err := svc.CancelExportApproval(ctx, 1, submitted.ID, other); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("撤回他人申请应被拒，实际: %v", err)
	}

	// 批准必须填意见。
	if _, err := svc.DecideExportApproval(ctx, service.DecideExportApprovalInput{
		TenantID: 1, ApprovalID: submitted.ID, Approve: true, Comment: "  ", Actor: approver,
	}); err == nil || !strings.Contains(err.Error(), "审批意见") {
		t.Fatalf("批准必须填意见，实际: %v", err)
	}

	approved, err := svc.DecideExportApproval(ctx, service.DecideExportApprovalInput{
		TenantID: 1, ApprovalID: submitted.ID, Approve: true, Comment: "范围合规，同意导出", Actor: approver,
	})
	if err != nil {
		t.Fatalf("批准失败: %v", err)
	}
	if approved.Status != service.ExportApprovalApproved || approved.Approver != approver.Username {
		t.Fatalf("批准结果不正确: %+v", approved)
	}
	if approved.DecidedAt == nil {
		t.Fatal("批准应记录决策时间")
	}
	// 产物：对象存储未接入 → artifact_id 为空（前端据此提示不可下载，20 §4.3 缺口已在文档登记）。
	if approved.ArtifactID != nil {
		t.Fatalf("对象存储未接入时不应有 artifact_id，实际 %v", *approved.ArtifactID)
	}

	// 重复决策 → 冲突且提示"已被审批或已过期"。
	if _, err := svc.DecideExportApproval(ctx, service.DecideExportApprovalInput{
		TenantID: 1, ApprovalID: submitted.ID, Approve: false, Comment: "再驳一次", Actor: approver,
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("重复决策应冲突，实际: %v", err)
	}

	// 撤回路径：新申请（本人 pending）可撤回；已批准的老申请不可撤回。
	second, err := svc.SubmitExportApproval(ctx, service.SubmitExportApprovalInput{
		TenantID: 1, ResourceType: "task_log", SensitiveLevels: []string{"public"}, Actor: requester,
	})
	if err != nil {
		t.Fatalf("二次提交失败: %v", err)
	}
	cancelled, err := svc.CancelExportApproval(ctx, 1, second.ID, requester)
	if err != nil || cancelled.Status != service.ExportApprovalCancelled {
		t.Fatalf("撤回失败: %+v err=%v", cancelled, err)
	}
	if _, err := svc.CancelExportApproval(ctx, 1, submitted.ID, requester); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("已批准申请不可撤回，实际: %v", err)
	}

	// 驳回路径：新申请 → 驳回（必填原因）。
	third, err := svc.SubmitExportApproval(ctx, service.SubmitExportApprovalInput{
		TenantID: 1, ResourceType: "artifact", SensitiveLevels: []string{"secret"}, Actor: requester,
	})
	if err != nil {
		t.Fatalf("三次提交失败: %v", err)
	}
	if _, err := svc.DecideExportApproval(ctx, service.DecideExportApprovalInput{
		TenantID: 1, ApprovalID: third.ID, Approve: false, Comment: "", Actor: approver,
	}); err == nil || !strings.Contains(err.Error(), "驳回原因") {
		t.Fatalf("驳回必须填原因，实际: %v", err)
	}
	rejected, err := svc.DecideExportApproval(ctx, service.DecideExportApprovalInput{
		TenantID: 1, ApprovalID: third.ID, Approve: false, Comment: "绝密字段不得整表导出", Actor: approver,
	})
	if err != nil || rejected.Status != service.ExportApprovalRejected {
		t.Fatalf("驳回失败: %+v err=%v", rejected, err)
	}
}

// TestExportApprovalLazyExpiry 覆盖 72h 未审的惰性过期（20 §4.2）。
func TestExportApprovalLazyExpiry(t *testing.T) {
	svc, pool := newExportApprovalEnv(t)
	ctx := context.Background()
	requester := service.Actor{UserID: 2, Username: "admin", TenantID: 1}

	submitted, err := svc.SubmitExportApproval(ctx, service.SubmitExportApprovalInput{
		TenantID: 1, ResourceType: "qc_run", SensitiveLevels: []string{"confidential"}, Actor: requester,
	})
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	// 把时限改到过去，模拟"超过 72h 未审批"。
	if _, err := pool.Exec(ctx, `UPDATE export_approvals SET expires_at = NOW() - INTERVAL '1 hour' WHERE id = $1`,
		submitted.ID); err != nil {
		t.Fatalf("构造超期数据失败: %v", err)
	}

	// 任一读取触发惰性过期。
	item, err := svc.GetExportApproval(ctx, 1, submitted.ID, requester, true)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if item.Status != service.ExportApprovalExpired {
		t.Fatalf("超期未审应为 expired，实际 %s", item.Status)
	}
	// 过期后不可再决策。
	if _, err := svc.DecideExportApproval(ctx, service.DecideExportApprovalInput{
		TenantID: 1, ApprovalID: submitted.ID, Approve: true, Comment: "补批", Actor: requester,
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("过期后不可决策，实际: %v", err)
	}
}
