// 规则变更审批服务单测（000026；19 §二、21 §二/§三、11 §4）。
//
// 不依赖 PostgreSQL：用内存假仓储 / 假审计 / 假发布闸口替换持久化与发布路径，
// 覆盖：
//   - 审批策略关闭时 PublishRule 不被拦截（保持既有行为），开启时明确拒绝；
//   - 提交校验（原因必填、仅草稿、重复待审）；
//   - 禁止提交人审批/驳回自己的申请（按 user id 与用户名双重判定）；
//   - 批准通过后的状态迁移与审计、驳回、撤回；
//   - 发布闸口失败时申请保持 pending（不误标 approved）并返回闸口明细；
//   - 列表/详情/最新状态的租户边界与筛选参数。
package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// fakeRuleChangeStore 是 ruleChangeRequestStore 的内存实现（只保留服务层语义）。
type fakeRuleChangeStore struct {
	items map[int64]repository.RuleChangeRequest
	next  int64

	insertCalls int
	decideCalls int
	cancelCalls int

	lastListTenant int64
	lastListFilter repository.RuleChangeRequestFilter
	lastLatestIDs  []int64
}

func newFakeRuleChangeStore(items ...repository.RuleChangeRequest) *fakeRuleChangeStore {
	store := &fakeRuleChangeStore{items: map[int64]repository.RuleChangeRequest{}}
	for _, item := range items {
		store.items[item.ID] = cloneRuleChange(item)
		if item.ID > store.next {
			store.next = item.ID
		}
	}
	return store
}

func cloneRuleChange(item repository.RuleChangeRequest) repository.RuleChangeRequest {
	copied := item
	if item.SubmittedByID != nil {
		id := *item.SubmittedByID
		copied.SubmittedByID = &id
	}
	if item.ReviewedByID != nil {
		id := *item.ReviewedByID
		copied.ReviewedByID = &id
	}
	if item.ReviewedAt != nil {
		at := *item.ReviewedAt
		copied.ReviewedAt = &at
	}
	if item.PublishedAt != nil {
		at := *item.PublishedAt
		copied.PublishedAt = &at
	}
	return copied
}

func (s *fakeRuleChangeStore) InsertRuleChangeRequest(_ context.Context, _ pgx.Tx,
	item repository.RuleChangeRequest) (*repository.RuleChangeRequest, error) {
	s.insertCalls++
	for _, existing := range s.items {
		if existing.TenantID == item.TenantID && existing.RuleVersionID == item.RuleVersionID &&
			existing.Status == RuleChangePending {
			return nil, repository.ErrConflict
		}
	}
	s.next++
	now := time.Now()
	item.ID = s.next
	item.Status = RuleChangePending
	item.SubmittedAt = now
	item.CreatedAt = now
	item.UpdatedAt = now
	s.items[item.ID] = cloneRuleChange(item)
	created := cloneRuleChange(item)
	return &created, nil
}

func (s *fakeRuleChangeStore) FindRuleChangeRequest(_ context.Context, _ pgx.Tx,
	tenantID, requestID int64) (*repository.RuleChangeRequest, error) {
	item, ok := s.items[requestID]
	if !ok || item.TenantID != tenantID {
		return nil, repository.ErrNotFound
	}
	copied := cloneRuleChange(item)
	return &copied, nil
}

func (s *fakeRuleChangeStore) FindRuleChangeRequestForUpdate(ctx context.Context, tx pgx.Tx,
	tenantID, requestID int64) (*repository.RuleChangeRequest, error) {
	return s.FindRuleChangeRequest(ctx, tx, tenantID, requestID)
}

func (s *fakeRuleChangeStore) FindPendingRuleChangeRequest(_ context.Context, _ pgx.Tx,
	tenantID, ruleVersionID int64) (*repository.RuleChangeRequest, error) {
	for _, item := range s.items {
		if item.TenantID == tenantID && item.RuleVersionID == ruleVersionID &&
			item.Status == RuleChangePending {
			copied := cloneRuleChange(item)
			return &copied, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (s *fakeRuleChangeStore) ListRuleChangeRequests(_ context.Context, _ pgx.Tx,
	tenantID int64, filter repository.RuleChangeRequestFilter) ([]repository.RuleChangeRequest, int64, error) {
	s.lastListTenant = tenantID
	s.lastListFilter = filter
	matched := make([]repository.RuleChangeRequest, 0, len(s.items))
	for _, item := range s.items {
		if item.TenantID != tenantID {
			continue
		}
		if filter.Status != "" && item.Status != filter.Status {
			continue
		}
		if filter.RuleCode != "" && item.RuleCode != filter.RuleCode {
			continue
		}
		if filter.RuleVersionID != 0 && item.RuleVersionID != filter.RuleVersionID {
			continue
		}
		if filter.SubmittedBy != "" && item.SubmittedBy != filter.SubmittedBy {
			continue
		}
		matched = append(matched, cloneRuleChange(item))
	}
	sort.Slice(matched, func(i, j int) bool {
		if (matched[i].Status == RuleChangePending) != (matched[j].Status == RuleChangePending) {
			return matched[i].Status == RuleChangePending
		}
		if !matched[i].CreatedAt.Equal(matched[j].CreatedAt) {
			return matched[i].CreatedAt.After(matched[j].CreatedAt)
		}
		return matched[i].ID > matched[j].ID
	})
	total := int64(len(matched))
	start := (filter.Page - 1) * filter.PageSize
	if start > len(matched) {
		start = len(matched)
	}
	end := start + filter.PageSize
	if end > len(matched) {
		end = len(matched)
	}
	return matched[start:end], total, nil
}

func (s *fakeRuleChangeStore) LatestRuleChangeRequestsByVersions(_ context.Context, _ pgx.Tx,
	tenantID int64, versionIDs []int64) ([]repository.RuleChangeRequest, error) {
	s.lastLatestIDs = append([]int64(nil), versionIDs...)
	wanted := make(map[int64]struct{}, len(versionIDs))
	for _, id := range versionIDs {
		wanted[id] = struct{}{}
	}
	latest := map[int64]repository.RuleChangeRequest{}
	for _, item := range s.items {
		if item.TenantID != tenantID {
			continue
		}
		if _, ok := wanted[item.RuleVersionID]; !ok {
			continue
		}
		current, ok := latest[item.RuleVersionID]
		if !ok || item.CreatedAt.After(current.CreatedAt) ||
			(item.CreatedAt.Equal(current.CreatedAt) && item.ID > current.ID) {
			latest[item.RuleVersionID] = item
		}
	}
	out := make([]repository.RuleChangeRequest, 0, len(latest))
	for _, item := range latest {
		out = append(out, cloneRuleChange(item))
	}
	return out, nil
}

func (s *fakeRuleChangeStore) DecideRuleChangeRequest(_ context.Context, _ pgx.Tx,
	tenantID, requestID int64, status, reviewer string, reviewerID *int64,
	comment string) (*repository.RuleChangeRequest, error) {
	s.decideCalls++
	item, ok := s.items[requestID]
	if !ok || item.TenantID != tenantID {
		return nil, repository.ErrNotFound
	}
	if item.Status != RuleChangePending {
		return nil, repository.ErrConflict
	}
	now := time.Now()
	item.Status = status
	item.ReviewedBy = reviewer
	item.ReviewedByID = reviewerID
	item.ReviewComment = comment
	item.ReviewedAt = &now
	if status == RuleChangeApproved {
		item.PublishedAt = &now
	} else {
		item.PublishedAt = nil
	}
	item.UpdatedAt = now
	s.items[requestID] = item
	updated := cloneRuleChange(item)
	return &updated, nil
}

func (s *fakeRuleChangeStore) CancelRuleChangeRequest(_ context.Context, _ pgx.Tx,
	tenantID, requestID int64) (*repository.RuleChangeRequest, error) {
	s.cancelCalls++
	item, ok := s.items[requestID]
	if !ok || item.TenantID != tenantID {
		return nil, repository.ErrNotFound
	}
	if item.Status != RuleChangePending {
		return nil, repository.ErrConflict
	}
	item.Status = RuleChangeCancelled
	item.UpdatedAt = time.Now()
	s.items[requestID] = item
	cancelled := cloneRuleChange(item)
	return &cancelled, nil
}

// fakeRuleChangeAuditor 捕获审计条目（断言动作与结果，不落库）。
type fakeRuleChangeAuditor struct {
	entries []repository.AuditEntry
}

func (f *fakeRuleChangeAuditor) RecordAsync(_ context.Context, entry repository.AuditEntry) {
	f.entries = append(f.entries, entry)
}

// ruleChangeTestEnv 聚合单测依赖（假仓储 + 假审计 + 可注入的规则/发布桩）。
type ruleChangeTestEnv struct {
	svc     *QcRuleApprovalService
	store   *fakeRuleChangeStore
	auditor *fakeRuleChangeAuditor
	rule    *repository.RuleVersionView

	publishCalls []publishRuleCall
	publish      func(ctx context.Context, tx pgx.Tx, tenantID, versionID int64, reason string, actor Actor) (*PublishRuleResult, error)
}

type publishRuleCall struct {
	tenantID  int64
	versionID int64
	reason    string
	actor     Actor
}

const testRuleVersionID = int64(11)

func newRuleChangeTestEnv(t *testing.T, rule *repository.RuleVersionView,
	items ...repository.RuleChangeRequest) *ruleChangeTestEnv {
	t.Helper()
	store := newFakeRuleChangeStore(items...)
	auditor := &fakeRuleChangeAuditor{}
	env := &ruleChangeTestEnv{store: store, auditor: auditor, rule: rule}
	env.publish = func(_ context.Context, _ pgx.Tx, _ int64, _ int64, _ string,
		_ Actor) (*PublishRuleResult, error) {
		return &PublishRuleResult{Passed: true, Items: []PublishGateItem{}}, nil
	}
	env.svc = &QcRuleApprovalService{
		requests: store,
		audit:    auditor,
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	env.svc.runTx = func(ctx context.Context, _ int64, fn func(tx pgx.Tx) error) error {
		return fn(nil)
	}
	env.svc.loadRule = func(_ context.Context, _ pgx.Tx, tenantID, versionID int64) (*repository.RuleVersionView, error) {
		if rule == nil || rule.ID != versionID || rule.TenantID != tenantID {
			return nil, repository.ErrNotFound
		}
		copied := *rule
		return &copied, nil
	}
	env.svc.publishRule = func(ctx context.Context, tx pgx.Tx, tenantID, versionID int64, reason string,
		actor Actor) (*PublishRuleResult, error) {
		env.publishCalls = append(env.publishCalls, publishRuleCall{
			tenantID: tenantID, versionID: versionID, reason: reason, actor: actor,
		})
		return env.publish(ctx, tx, tenantID, versionID, reason, actor)
	}
	return env
}

func draftRuleForTest() *repository.RuleVersionView {
	return &repository.RuleVersionView{
		ID: testRuleVersionID, TenantID: 1, RuleCode: "R0001", RuleName: "姓名非空",
		Version: "v1", RuleType: "not_null", Severity: "error", Status: "draft",
	}
}

func int64Ptr(value int64) *int64 { return &value }

func pendingRequestForTest(id int64, submitter string, submitterID int64) repository.RuleChangeRequest {
	now := time.Now().Add(-time.Hour)
	return repository.RuleChangeRequest{
		ID: id, TenantID: 1, RuleVersionID: testRuleVersionID, RuleCode: "R0001",
		RuleName: "姓名非空", RuleVersion: "v1", Status: RuleChangePending,
		Reason: "修订触发条件", SubmittedBy: submitter, SubmittedByID: int64Ptr(submitterID),
		SubmittedAt: now, CreatedAt: now, UpdatedAt: now,
	}
}

func lastAudit(t *testing.T, entries []repository.AuditEntry) repository.AuditEntry {
	t.Helper()
	if len(entries) == 0 {
		t.Fatal("未写入审计")
	}
	return entries[len(entries)-1]
}

func TestRuleChangeApprovalPolicyGate(t *testing.T) {
	ctx := context.Background()

	// 默认策略 = 规则变更免审批（000015 预置），不得被审批策略拦截。
	if err := directPublishApprovalError(defaultPolicies()); err != nil {
		t.Fatalf("默认策略下不应要求审批: %v", err)
	}

	// 开关关闭：PublishRule 不返回审批拦截错误（继续走既有发布路径；此处无数据库故在事务入口失败）。
	off := &QcVersionService{policiesFn: func(context.Context, int64) Policies {
		return Policies{ApprovalQCRuleChangeRequired: false}
	}}
	_, err := off.PublishRule(ctx, PublishRuleInput{TenantID: 1, RuleVersionID: testRuleVersionID,
		Actor: Actor{Username: "alice"}})
	if err == nil || apperr.CodeOf(err) == apperr.CodeQCRuleApprovalRequired {
		t.Fatalf("开关关闭时 PublishRule 不应被审批策略拦截: %v", err)
	}

	// 开关开启：直接发布被明确拒绝并提示提交审批。
	on := &QcVersionService{policiesFn: func(context.Context, int64) Policies {
		return Policies{ApprovalQCRuleChangeRequired: true}
	}}
	_, err = on.PublishRule(ctx, PublishRuleInput{TenantID: 1, RuleVersionID: testRuleVersionID,
		Actor: Actor{Username: "alice"}})
	if apperr.CodeOf(err) != apperr.CodeQCRuleApprovalRequired {
		t.Fatalf("开关开启时应返回 QC_RULE_APPROVAL_REQUIRED，实际: %v", err)
	}
	if apperr.HTTPStatus(apperr.CodeOf(err)) != 409 {
		t.Fatalf("审批拦截应映射为 409，实际 HTTPStatus=%d", apperr.HTTPStatus(apperr.CodeOf(err)))
	}
	if !strings.Contains(err.Error(), "提交") || !strings.Contains(err.Error(), "审批") {
		t.Fatalf("拦截提示应引导提交审批，实际: %s", err.Error())
	}
}

func TestRuleChangeApprovalSubmit(t *testing.T) {
	ctx := context.Background()
	alice := Actor{UserID: 7, Username: "alice", TenantID: 1}

	t.Run("原因必填", func(t *testing.T) {
		env := newRuleChangeTestEnv(t, draftRuleForTest())
		if _, err := env.svc.SubmitRuleChangeRequest(ctx, SubmitRuleChangeInput{
			TenantID: 1, RuleVersionID: testRuleVersionID, Reason: "  ", Actor: alice,
		}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
			t.Fatalf("空原因应被拒绝，实际: %v", err)
		}
		if env.store.insertCalls != 0 {
			t.Fatalf("校验失败不应写入申请，insertCalls=%d", env.store.insertCalls)
		}
	})

	t.Run("仅草稿可提交", func(t *testing.T) {
		rule := draftRuleForTest()
		rule.Status = "published"
		env := newRuleChangeTestEnv(t, rule)
		if _, err := env.svc.SubmitRuleChangeRequest(ctx, SubmitRuleChangeInput{
			TenantID: 1, RuleVersionID: testRuleVersionID, Reason: "修订", Actor: alice,
		}); apperr.CodeOf(err) != apperr.CodeCommonConflict ||
			!strings.Contains(err.Error(), "草稿") {
			t.Fatalf("非草稿应返回冲突，实际: %v", err)
		}
	})

	t.Run("规则不存在", func(t *testing.T) {
		env := newRuleChangeTestEnv(t, draftRuleForTest())
		if _, err := env.svc.SubmitRuleChangeRequest(ctx, SubmitRuleChangeInput{
			TenantID: 1, RuleVersionID: 999, Reason: "修订", Actor: alice,
		}); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
			t.Fatalf("不存在的规则应返回不存在，实际: %v", err)
		}
	})

	t.Run("重复待审被拒绝", func(t *testing.T) {
		env := newRuleChangeTestEnv(t, draftRuleForTest(), pendingRequestForTest(1, "alice", 7))
		if _, err := env.svc.SubmitRuleChangeRequest(ctx, SubmitRuleChangeInput{
			TenantID: 1, RuleVersionID: testRuleVersionID, Reason: "再次提交", Actor: alice,
		}); apperr.CodeOf(err) != apperr.CodeCommonConflict || !strings.Contains(err.Error(), "待审") {
			t.Fatalf("已有待审申请时应返回冲突，实际: %v", err)
		}
	})

	t.Run("提交成功并写审计", func(t *testing.T) {
		env := newRuleChangeTestEnv(t, draftRuleForTest())
		created, err := env.svc.SubmitRuleChangeRequest(ctx, SubmitRuleChangeInput{
			TenantID: 1, RuleVersionID: testRuleVersionID, Reason: "  修订触发条件  ", Actor: alice,
		})
		if err != nil {
			t.Fatalf("提交失败: %v", err)
		}
		if created.Status != RuleChangePending || created.Reason != "修订触发条件" {
			t.Fatalf("申请单字段不符: %+v", created)
		}
		if created.RuleCode != "R0001" || created.RuleName != "姓名非空" || created.RuleVersion != "v1" {
			t.Fatalf("申请单未记录规则快照: %+v", created)
		}
		if created.SubmittedBy != "alice" || created.SubmittedByID == nil || *created.SubmittedByID != 7 {
			t.Fatalf("提交人记录不符: %+v", created)
		}
		entry := lastAudit(t, env.auditor.entries)
		if entry.Action != auditActionRuleApprovalSubmit || entry.ActionResult != RuleChangePending {
			t.Fatalf("提交审计不符: %+v", entry)
		}
		if entry.ResourceType != ruleApprovalAuditResourceType || entry.ResourceName != "R0001" {
			t.Fatalf("审计对象标识不符: %+v", entry)
		}
		if len(entry.RequestPayload) != 0 {
			t.Fatalf("审批审计不应记录请求正文/敏感内容: %s", string(entry.RequestPayload))
		}
	})
}

func TestRuleChangeApprovalSelfReviewForbidden(t *testing.T) {
	ctx := context.Background()
	alice := Actor{UserID: 7, Username: "alice", TenantID: 1}
	bob := Actor{UserID: 8, Username: "bob", TenantID: 1}

	t.Run("提交人批准自己的申请被拒绝（按 user id）", func(t *testing.T) {
		env := newRuleChangeTestEnv(t, draftRuleForTest(), pendingRequestForTest(1, "alice", 7))
		// 用户名改过但 user id 相同，仍应识别为提交人（不能靠改名绕过职责分离）。
		renamed := Actor{UserID: 7, Username: "alice_renamed", TenantID: 1}
		_, err := env.svc.ApproveRuleChangeRequest(ctx, ApproveRuleChangeInput{
			TenantID: 1, RequestID: 1, Comment: "同意", Actor: renamed,
		})
		if apperr.CodeOf(err) != apperr.CodePermissionDenied || !strings.Contains(err.Error(), "职责分离") {
			t.Fatalf("自审应被拒绝，实际: %v", err)
		}
		if len(env.publishCalls) != 0 {
			t.Fatalf("自审被拒时不应触发发布闸口，calls=%d", len(env.publishCalls))
		}
		if got := env.store.items[1]; got.Status != RuleChangePending {
			t.Fatalf("自审被拒后申请应保持待审，实际: %s", got.Status)
		}
		if len(env.auditor.entries) != 0 {
			t.Fatalf("被拒的自审不应写审批通过审计: %+v", env.auditor.entries)
		}
	})

	t.Run("提交人驳回自己的申请同样被拒绝", func(t *testing.T) {
		env := newRuleChangeTestEnv(t, draftRuleForTest(), pendingRequestForTest(1, "alice", 7))
		_, err := env.svc.RejectRuleChangeRequest(ctx, RejectRuleChangeInput{
			TenantID: 1, RequestID: 1, Comment: "不同意", Actor: alice,
		})
		if apperr.CodeOf(err) != apperr.CodePermissionDenied {
			t.Fatalf("自审（驳回）应被拒绝，实际: %v", err)
		}
		if env.store.decideCalls != 0 {
			t.Fatalf("被拒的驳回不应落库，decideCalls=%d", env.store.decideCalls)
		}
	})

	t.Run("其他具备权限的用户可批准并自动发布", func(t *testing.T) {
		env := newRuleChangeTestEnv(t, draftRuleForTest(), pendingRequestForTest(1, "alice", 7))
		// 批准意见必填。
		if _, err := env.svc.ApproveRuleChangeRequest(ctx, ApproveRuleChangeInput{
			TenantID: 1, RequestID: 1, Comment: "  ", Actor: bob,
		}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
			t.Fatalf("空审批意见应被拒绝，实际: %v", err)
		}
		result, err := env.svc.ApproveRuleChangeRequest(ctx, ApproveRuleChangeInput{
			TenantID: 1, RequestID: 1, Comment: "符合变更规范，同意", Actor: bob,
		})
		if err != nil {
			t.Fatalf("批准失败: %v", err)
		}
		if result.Gate == nil || !result.Gate.Passed {
			t.Fatalf("闸口应通过: %+v", result.Gate)
		}
		if result.Request.Status != RuleChangeApproved || result.Request.PublishedAt == nil {
			t.Fatalf("批准后申请应为 approved 且落 published_at: %+v", result.Request)
		}
		if result.Request.ReviewedBy != "bob" || result.Request.ReviewComment != "符合变更规范，同意" {
			t.Fatalf("审批人与意见未落库: %+v", result.Request)
		}
		if len(env.publishCalls) != 1 {
			t.Fatalf("应调用一次发布闸口，实际 %d", len(env.publishCalls))
		}
		call := env.publishCalls[0]
		if call.versionID != testRuleVersionID || call.actor.Username != "bob" ||
			call.reason != "修订触发条件" {
			t.Fatalf("发布闸口调用参数不符: %+v", call)
		}
		entry := lastAudit(t, env.auditor.entries)
		if entry.Action != auditActionRuleApprovalApprove || entry.ActionResult != RuleChangeApproved {
			t.Fatalf("审批通过审计不符: %+v", entry)
		}
		// 重复审批返回冲突，且不再次触发发布。
		if _, err := env.svc.ApproveRuleChangeRequest(ctx, ApproveRuleChangeInput{
			TenantID: 1, RequestID: 1, Comment: "再次同意", Actor: bob,
		}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
			t.Fatalf("重复审批应返回冲突，实际: %v", err)
		}
		if len(env.publishCalls) != 1 {
			t.Fatalf("重复审批不应再次发布，calls=%d", len(env.publishCalls))
		}
	})
}

func TestRuleChangeApprovalGateFailureKeepsPending(t *testing.T) {
	ctx := context.Background()
	bob := Actor{UserID: 8, Username: "bob", TenantID: 1}

	env := newRuleChangeTestEnv(t, draftRuleForTest(), pendingRequestForTest(1, "alice", 7))
	env.publish = func(context.Context, pgx.Tx, int64, int64, string,
		Actor) (*PublishRuleResult, error) {
		return &PublishRuleResult{
			Passed: false,
			Items: []PublishGateItem{
				{Check: "字段核验已清位（needs_verify=false）", Passed: false, Message: "该版本仍待复核"},
			},
		}, nil
	}

	result, err := env.svc.ApproveRuleChangeRequest(ctx, ApproveRuleChangeInput{
		TenantID: 1, RequestID: 1, Comment: "同意", Actor: bob,
	})
	if err != nil {
		t.Fatalf("闸口失败应返回结果而不是服务错误: %v", err)
	}
	if result.Gate == nil || result.Gate.Passed {
		t.Fatalf("应返回未通过的闸口明细: %+v", result.Gate)
	}
	if len(result.Gate.Items) != 1 || result.Gate.Items[0].Passed {
		t.Fatalf("闸口明细不应丢失: %+v", result.Gate.Items)
	}
	if result.Request.Status != RuleChangePending {
		t.Fatalf("闸口失败时申请应保持待审（不得误标通过），实际: %s", result.Request.Status)
	}
	if env.store.decideCalls != 0 {
		t.Fatalf("闸口失败不应写批准决策，decideCalls=%d", env.store.decideCalls)
	}
	if stored := env.store.items[1]; stored.Status != RuleChangePending || stored.PublishedAt != nil {
		t.Fatalf("库中申请应仍为待审且无发布时间: %+v", stored)
	}
	entry := lastAudit(t, env.auditor.entries)
	if entry.Action != auditActionRuleApprovalGateFailed || entry.ActionResult != "gate_failed" {
		t.Fatalf("闸口失败应写 gate_failed 审计: %+v", entry)
	}

	// 非内容前置条件满足后（例如 recheck 清位）可重新批准：同一申请可再次审批并成功发布。
	env.publish = func(context.Context, pgx.Tx, int64, int64, string,
		Actor) (*PublishRuleResult, error) {
		return &PublishRuleResult{Passed: true, Items: []PublishGateItem{}}, nil
	}
	retried, err := env.svc.ApproveRuleChangeRequest(ctx, ApproveRuleChangeInput{
		TenantID: 1, RequestID: 1, Comment: "复核已清位，同意", Actor: bob,
	})
	if err != nil {
		t.Fatalf("前置条件满足后重新批准失败: %v", err)
	}
	if retried.Request.Status != RuleChangeApproved || retried.Request.PublishedAt == nil {
		t.Fatalf("重新批准后应落 approved 与 published_at: %+v", retried.Request)
	}
	if len(env.publishCalls) != 2 {
		t.Fatalf("应分别触发两次闸口（失败后重试），实际 %d", len(env.publishCalls))
	}
}

func TestRuleChangeApprovalRejectAndWithdraw(t *testing.T) {
	ctx := context.Background()
	alice := Actor{UserID: 7, Username: "alice", TenantID: 1}
	bob := Actor{UserID: 8, Username: "bob", TenantID: 1}

	t.Run("驳回需原因且禁止自审", func(t *testing.T) {
		env := newRuleChangeTestEnv(t, draftRuleForTest(), pendingRequestForTest(1, "alice", 7))
		if _, err := env.svc.RejectRuleChangeRequest(ctx, RejectRuleChangeInput{
			TenantID: 1, RequestID: 1, Comment: "", Actor: bob,
		}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
			t.Fatalf("空驳回原因应被拒绝，实际: %v", err)
		}
		if _, err := env.svc.RejectRuleChangeRequest(ctx, RejectRuleChangeInput{
			TenantID: 1, RequestID: 1, Comment: "不合规", Actor: alice,
		}); apperr.CodeOf(err) != apperr.CodePermissionDenied {
			t.Fatalf("提交人驳回自己的申请应被拒绝，实际: %v", err)
		}
		rejected, err := env.svc.RejectRuleChangeRequest(ctx, RejectRuleChangeInput{
			TenantID: 1, RequestID: 1, Comment: "变更理由不充分", Actor: bob,
		})
		if err != nil {
			t.Fatalf("驳回失败: %v", err)
		}
		if rejected.Status != RuleChangeRejected || rejected.PublishedAt != nil {
			t.Fatalf("驳回后状态应为 rejected 且无发布时间: %+v", rejected)
		}
		if rejected.ReviewedBy != "bob" || rejected.ReviewComment != "变更理由不充分" {
			t.Fatalf("驳回人/原因未落库: %+v", rejected)
		}
		if len(env.publishCalls) != 0 {
			t.Fatalf("驳回不应触发发布闸口，calls=%d", len(env.publishCalls))
		}
		if entry := lastAudit(t, env.auditor.entries); entry.Action != auditActionRuleApprovalReject ||
			entry.ActionResult != RuleChangeRejected {
			t.Fatalf("驳回审计不符: %+v", entry)
		}
		// 已驳回的申请不能再次批准/驳回。
		if _, err := env.svc.ApproveRuleChangeRequest(ctx, ApproveRuleChangeInput{
			TenantID: 1, RequestID: 1, Comment: "改主意", Actor: bob,
		}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
			t.Fatalf("已驳回申请再次批准应返回冲突，实际: %v", err)
		}
	})

	t.Run("撤回仅限本人的待审申请", func(t *testing.T) {
		env := newRuleChangeTestEnv(t, draftRuleForTest(), pendingRequestForTest(1, "alice", 7))
		if _, err := env.svc.WithdrawRuleChangeRequest(ctx, WithdrawRuleChangeInput{
			TenantID: 1, RequestID: 1, Actor: bob,
		}); apperr.CodeOf(err) != apperr.CodePermissionDenied {
			t.Fatalf("撤回他人申请应被拒绝，实际: %v", err)
		}
		cancelled, err := env.svc.WithdrawRuleChangeRequest(ctx, WithdrawRuleChangeInput{
			TenantID: 1, RequestID: 1, Actor: alice,
		})
		if err != nil {
			t.Fatalf("撤回失败: %v", err)
		}
		if cancelled.Status != RuleChangeCancelled {
			t.Fatalf("撤回后状态应为 cancelled: %+v", cancelled)
		}
		if len(env.publishCalls) != 0 {
			t.Fatalf("撤回不应触发发布闸口，calls=%d", len(env.publishCalls))
		}
		if entry := lastAudit(t, env.auditor.entries); entry.Action != auditActionRuleApprovalWithdraw ||
			entry.ActionResult != RuleChangeCancelled {
			t.Fatalf("撤回审计不符: %+v", entry)
		}
		// 已撤回不可再撤回，也不可批准。
		if _, err := env.svc.WithdrawRuleChangeRequest(ctx, WithdrawRuleChangeInput{
			TenantID: 1, RequestID: 1, Actor: alice,
		}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
			t.Fatalf("重复撤回应返回冲突，实际: %v", err)
		}
		if _, err := env.svc.ApproveRuleChangeRequest(ctx, ApproveRuleChangeInput{
			TenantID: 1, RequestID: 1, Comment: "同意", Actor: bob,
		}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
			t.Fatalf("已撤回申请不应可批准，实际: %v", err)
		}
	})
}

func TestRuleChangeApprovalListLatestAndTenantBoundary(t *testing.T) {
	ctx := context.Background()
	alice := Actor{UserID: 7, Username: "alice", TenantID: 1}

	first := pendingRequestForTest(1, "alice", 7)
	second := pendingRequestForTest(2, "bob", 8)
	second.RuleVersionID = 12
	second.RuleCode = "R0002"
	second.Status = RuleChangeRejected
	second.ReviewedBy = "bob"
	// 另一租户的申请（规则版本 id 与租户 1 的申请相同，验证不会被串读）。
	foreign := pendingRequestForTest(3, "carol", 9)
	foreign.TenantID = 2
	foreign.RuleVersionID = 13

	env := newRuleChangeTestEnv(t, draftRuleForTest(), first, second, foreign)

	items, total, err := env.svc.ListRuleChangeRequests(ctx, ListRuleChangesInput{
		TenantID: 1, Actor: alice, Page: 1, PageSize: 20,
	})
	if err != nil {
		t.Fatalf("列表查询失败: %v", err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("租户 1 应只看到 2 条申请，实际 total=%d len=%d", total, len(items))
	}
	if env.store.lastListTenant != 1 {
		t.Fatalf("列表查询未按租户过滤: %d", env.store.lastListTenant)
	}
	for _, item := range items {
		if item.TenantID != 1 {
			t.Fatalf("列表混入其他租户申请: %+v", item)
		}
	}

	// 状态筛选 + 我的申请筛选（仅传递给仓储并在假仓储生效）。
	items, total, err = env.svc.ListRuleChangeRequests(ctx, ListRuleChangesInput{
		TenantID: 1, Status: RuleChangePending, Scope: "mine", Actor: alice, Page: 1, PageSize: 20,
	})
	if err != nil || total != 1 || len(items) != 1 || items[0].SubmittedBy != "alice" {
		t.Fatalf("我的待审申请筛选不符: total=%d items=%+v err=%v", total, items, err)
	}
	if env.store.lastListFilter.SubmittedBy != "alice" || env.store.lastListFilter.Status != RuleChangePending {
		t.Fatalf("筛选条件未传给仓储: %+v", env.store.lastListFilter)
	}

	// 非法状态/scope 明确拒绝，避免静默返回错误结果。
	if _, _, err := env.svc.ListRuleChangeRequests(ctx, ListRuleChangesInput{
		TenantID: 1, Status: "unknown", Actor: alice,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("非法状态应被拒绝，实际: %v", err)
	}
	if _, _, err := env.svc.ListRuleChangeRequests(ctx, ListRuleChangesInput{
		TenantID: 1, Scope: "other", Actor: alice,
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("非法 scope 应被拒绝，实际: %v", err)
	}

	// 详情：跨租户按不存在处理；本租户可读。
	if _, err := env.svc.GetRuleChangeRequest(ctx, 1, 3); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户读取应返回不存在，实际: %v", err)
	}
	found, err := env.svc.GetRuleChangeRequest(ctx, 1, 1)
	if err != nil || found.RuleCode != "R0001" {
		t.Fatalf("本租户详情读取失败: %+v err=%v", found, err)
	}

	// 最新状态：去重、仅本租户、忽略不存在的版本。
	latest, err := env.svc.LatestRuleChangeRequests(ctx, 1, []int64{11, 12, 13, 12, 999})
	if err != nil {
		t.Fatalf("最新状态查询失败: %v", err)
	}
	if len(env.store.lastLatestIDs) != 4 {
		t.Fatalf("版本 id 应去重后传入，实际 %v", env.store.lastLatestIDs)
	}
	if len(latest) != 2 {
		t.Fatalf("仅应返回租户 1 有申请的 2 个版本，实际 %+v", latest)
	}
	for _, item := range latest {
		if item.TenantID != 1 {
			t.Fatalf("最新状态混入其他租户: %+v", item)
		}
	}
	if _, err := env.svc.LatestRuleChangeRequests(ctx, 1, []int64{0}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("非法版本 id 应被拒绝，实际: %v", err)
	}
}

// failingPendingLookup 模拟待审查询失败的仓储（验证错误不会把校验失败误判为"无待审"）。
type failingPendingLookup struct{}

func (failingPendingLookup) FindPendingRuleChangeRequest(context.Context, pgx.Tx, int64,
	int64) (*repository.RuleChangeRequest, error) {
	return nil, errors.New("pending lookup failed")
}

// TestEnsureNoPendingRuleChange 覆盖待审期间禁止编辑/删除的校验（治理漏洞修复）。
func TestEnsureNoPendingRuleChange(t *testing.T) {
	ctx := context.Background()

	pending := pendingRequestForTest(5, "alice", 7)
	store := newFakeRuleChangeStore(pending)
	err := ensureNoPendingRuleChange(ctx, nil, store, 1, testRuleVersionID)
	if apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("存在待审申请时应返回冲突，实际: %v", err)
	}
	if !strings.Contains(err.Error(), "待审") || !strings.Contains(err.Error(), "撤回") {
		t.Fatalf("错误提示应说明待审并引导先撤回，实际: %s", err.Error())
	}

	// 无待审申请（不存在 / 其它租户 / 已驳回）不拦截。
	if err := ensureNoPendingRuleChange(ctx, nil, store, 1, 999); err != nil {
		t.Fatalf("规则版本没有待审申请时不应拦截: %v", err)
	}
	if err := ensureNoPendingRuleChange(ctx, nil, store, 2, testRuleVersionID); err != nil {
		t.Fatalf("其它租户的待审申请不应拦截本租户规则: %v", err)
	}
	rejected := pendingRequestForTest(6, "alice", 7)
	rejected.Status = RuleChangeRejected
	rejectedStore := newFakeRuleChangeStore(rejected)
	if err := ensureNoPendingRuleChange(ctx, nil, rejectedStore, 1, testRuleVersionID); err != nil {
		t.Fatalf("已驳回的申请不应阻止编辑/删除: %v", err)
	}
	// 未注入仓储时不拦截（兼容旧装配/单测）。
	if err := ensureNoPendingRuleChange(ctx, nil, nil, 1, testRuleVersionID); err != nil {
		t.Fatalf("lookup 为空时不应拦截: %v", err)
	}
	// 查询失败必须向上返回，不能静默放行（否则数据库故障时会绕过治理约束）。
	if err := ensureNoPendingRuleChange(ctx, nil, failingPendingLookup{}, 1, testRuleVersionID); err == nil {
		t.Fatal("待审查询失败应返回错误而不是放行")
	}
}
