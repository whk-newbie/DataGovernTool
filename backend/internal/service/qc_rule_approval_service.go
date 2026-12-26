// Package service 的质控规则变更审批服务（000026；19 §二 setting:manage、21 §二/§三）。
//
// 定位：补齐 approval.qc_rule_change.required 的完整链路——
//   - 开关关闭（默认）：QcVersionService.PublishRule 行为保持不变（直接发布）；
//   - 开关开启：直接发布被明确拒绝（QC_RULE_APPROVAL_REQUIRED），规则发布必须走
//     "提交变更申请 → 审批/驳回 → 获批后自动发布"。
//
// 职责分离（19 §3.2）：
//   - 具备 qc_rule:edit 的用户可提交申请、撤回自己的待审申请（路由层校验权限）；
//   - 具备 qc_rule:publish 的用户可批准/驳回（路由层校验权限）；
//   - **禁止提交人审批自己的申请**（含驳回）：即使同时持有 qc_rule:publish 或 tenant_admin
//     也不行，必须由另一位具备权限的用户审批；驳回同样需要填写原因。
//
// 审批通过的原子性（关键）：
//   - 在**同一事务**内复用 QcVersionService 的发布闸口与状态迁移（21 §三），
//     闸口通过后才把申请落为 approved + published_at；闸口失败时申请保持 pending，
//     返回逐项闸口明细，绝不"误标已通过"。
//
// 审计（11 §4）：提交/审批通过/驳回/撤回/闸口失败分别写 audit_logs，只记申请单标识、
// 规则编码与结果状态，不记录规则配置、SQL 等敏感内容。
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// 规则变更申请状态（000026 状态机）。
const (
	RuleChangePending   = "pending"
	RuleChangeApproved  = "approved"
	RuleChangeRejected  = "rejected"
	RuleChangeCancelled = "cancelled"
)

// 规则变更审批的审计动作（11 §4.1 风格：域_对象.动作；与 object_change_logs 的 qc_rule.publish 区分）。
const (
	auditActionRuleApprovalSubmit      = "qc_rule.approval.submit"
	auditActionRuleApprovalApprove     = "qc_rule.approval.approve"
	auditActionRuleApprovalReject      = "qc_rule.approval.reject"
	auditActionRuleApprovalWithdraw    = "qc_rule.approval.withdraw"
	auditActionRuleApprovalGateFailed  = "qc_rule.approval.gate_failed"
	ruleApprovalAuditResourceType      = "qc_rule_change_request"
	ruleChangeReasonMaxLen             = 500
	ruleChangeReviewCommentMaxLen      = 500
	ruleChangeLatestLookupMaxVersionID = 200
)

// ruleChangeRequestStore 是申请单持久化接口（*repository.QcRuleChangeRequestRepository 实现；
// 单测用内存假实现替换，避免依赖 PostgreSQL）。
type ruleChangeRequestStore interface {
	InsertRuleChangeRequest(ctx context.Context, tx pgx.Tx, item repository.RuleChangeRequest) (*repository.RuleChangeRequest, error)
	FindRuleChangeRequest(ctx context.Context, tx pgx.Tx, tenantID, requestID int64) (*repository.RuleChangeRequest, error)
	FindRuleChangeRequestForUpdate(ctx context.Context, tx pgx.Tx, tenantID, requestID int64) (*repository.RuleChangeRequest, error)
	FindPendingRuleChangeRequest(ctx context.Context, tx pgx.Tx, tenantID, ruleVersionID int64) (*repository.RuleChangeRequest, error)
	ListRuleChangeRequests(ctx context.Context, tx pgx.Tx, tenantID int64, filter repository.RuleChangeRequestFilter) ([]repository.RuleChangeRequest, int64, error)
	LatestRuleChangeRequestsByVersions(ctx context.Context, tx pgx.Tx, tenantID int64, versionIDs []int64) ([]repository.RuleChangeRequest, error)
	DecideRuleChangeRequest(ctx context.Context, tx pgx.Tx, tenantID, requestID int64, status, reviewer string, reviewerID *int64, comment string) (*repository.RuleChangeRequest, error)
	CancelRuleChangeRequest(ctx context.Context, tx pgx.Tx, tenantID, requestID int64) (*repository.RuleChangeRequest, error)
}

// ruleChangeAuditor 是审计写入接口（*AuditService 实现；单测用假实现捕获审计条目）。
type ruleChangeAuditor interface {
	RecordAsync(ctx context.Context, entry repository.AuditEntry)
}

// QcRuleApprovalService 提供规则变更申请的提交、查询、审批、驳回与撤回。
type QcRuleApprovalService struct {
	pool     *pgxpool.Pool
	requests ruleChangeRequestStore
	versions *QcVersionService
	rules    *repository.QcConfigRepository
	audit    ruleChangeAuditor
	log      *slog.Logger

	// 以下为装配/单测注入点：生产由构造函数填默认值，单测可替换为内存实现。
	runTx       func(ctx context.Context, tenantID int64, fn func(tx pgx.Tx) error) error
	loadRule    func(ctx context.Context, tx pgx.Tx, tenantID, versionID int64) (*repository.RuleVersionView, error)
	publishRule func(ctx context.Context, tx pgx.Tx, tenantID, versionID int64, reason string, actor Actor) (*PublishRuleResult, error)
}

// NewQcRuleApprovalService 构造规则变更审批服务。
func NewQcRuleApprovalService(pool *pgxpool.Pool, requests *repository.QcRuleChangeRequestRepository,
	versions *QcVersionService, rules *repository.QcConfigRepository, audit *AuditService,
	log *slog.Logger) *QcRuleApprovalService {
	svc := &QcRuleApprovalService{
		pool: pool, requests: requests, versions: versions, rules: rules, log: log,
	}
	if audit != nil {
		svc.audit = audit
	}
	svc.runTx = func(ctx context.Context, tenantID int64, fn func(tx pgx.Tx) error) error {
		return database.WithTx(ctx, pool, database.TenantScope(tenantID), fn)
	}
	svc.loadRule = func(ctx context.Context, tx pgx.Tx, tenantID, versionID int64) (*repository.RuleVersionView, error) {
		if rules == nil {
			return nil, fmt.Errorf("规则仓储未初始化")
		}
		return rules.FindRuleVersion(ctx, tx, tenantID, versionID)
	}
	svc.publishRule = func(ctx context.Context, tx pgx.Tx, tenantID, versionID int64, reason string,
		actor Actor) (*PublishRuleResult, error) {
		if versions == nil {
			return nil, fmt.Errorf("规则发布服务未初始化")
		}
		return versions.publishRuleInTx(ctx, tx, tenantID, versionID, reason, actor)
	}
	return svc
}

// SubmitRuleChangeInput 是提交规则变更申请入参。
type SubmitRuleChangeInput struct {
	TenantID      int64
	RuleVersionID int64
	Reason        string
	Actor         Actor
}

// SubmitRuleChangeRequest 提交规则变更申请（待审；同一规则版本同时只允许一条 pending）。
//
// 仅草稿状态的规则可提交：已发布/已停用版本无可发布的目标状态，提交申请没有意义。
func (s *QcRuleApprovalService) SubmitRuleChangeRequest(ctx context.Context,
	input SubmitRuleChangeInput) (*repository.RuleChangeRequest, error) {
	if input.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	if input.RuleVersionID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "rule_version_id 必填")
	}
	if strings.TrimSpace(input.Actor.Username) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少提交人信息")
	}
	reason := strings.TrimSpace(input.Reason)
	if reason == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "变更原因必填（说明本次修改/发布的原因）")
	}
	if len([]rune(reason)) > ruleChangeReasonMaxLen {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "变更原因不能超过 %d 字", ruleChangeReasonMaxLen)
	}

	var created *repository.RuleChangeRequest
	err := s.runTx(ctx, input.TenantID, func(tx pgx.Tx) error {
		rule, err := s.loadRuleFor(ctx, tx, input.TenantID, input.RuleVersionID)
		if err != nil {
			return err
		}
		if rule.Status != "draft" {
			return apperr.Newf(apperr.CodeCommonConflict,
				"仅草稿状态的规则可提交变更审批（当前状态 %s）", rule.Status)
		}
		existing, err := s.requests.FindPendingRuleChangeRequest(ctx, tx, input.TenantID, input.RuleVersionID)
		if err == nil && existing != nil {
			return apperr.Newf(apperr.CodeCommonConflict,
				"该规则版本已有待审申请（#%d），请先撤回或等待审批", existing.ID)
		}
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return err
		}
		item, err := s.requests.InsertRuleChangeRequest(ctx, tx, repository.RuleChangeRequest{
			TenantID: input.TenantID, RuleVersionID: rule.ID, RuleCode: rule.RuleCode,
			RuleName: rule.RuleName, RuleVersion: rule.Version, Reason: reason,
			SubmittedBy: input.Actor.Username, SubmittedByID: userIDPointer(input.Actor.UserID),
		})
		if err != nil {
			if errors.Is(err, repository.ErrConflict) {
				return apperr.New(apperr.CodeCommonConflict, "该规则版本已有待审申请，不能重复提交")
			}
			return err
		}
		created = item
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "规则版本不存在")
		}
		if apperr.CodeOf(err) != apperr.CodeCommonInternal {
			return nil, err
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "提交规则变更申请失败", err)
	}
	s.writeAudit(ctx, input.TenantID, input.Actor, auditActionRuleApprovalSubmit, created.Status, "", created)
	s.log.Info("规则变更申请已提交", slog.Int64("request_id", created.ID),
		slog.String("rule_code", created.RuleCode), slog.String("by", input.Actor.Username))
	return created, nil
}

// ListRuleChangesInput 是申请单列表查询条件。
type ListRuleChangesInput struct {
	TenantID      int64
	Status        string
	RuleCode      string
	Keyword       string
	RuleVersionID int64
	// Scope：all（默认，租户内全部申请）/ mine（仅当前用户提交的申请）。
	Scope          string
	Actor          Actor
	Page, PageSize int
}

// ListRuleChangeRequests 分页查询规则变更申请（状态/规则编码/关键字/版本/我的申请筛选）。
func (s *QcRuleApprovalService) ListRuleChangeRequests(ctx context.Context,
	input ListRuleChangesInput) ([]repository.RuleChangeRequest, int64, error) {
	if input.TenantID <= 0 {
		return nil, 0, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	status := strings.TrimSpace(input.Status)
	switch status {
	case "", RuleChangePending, RuleChangeApproved, RuleChangeRejected, RuleChangeCancelled:
	default:
		return nil, 0, apperr.Newf(apperr.CodeCommonInvalidArgument, "状态筛选非法：%s", status)
	}
	scope := strings.TrimSpace(input.Scope)
	if scope == "" {
		scope = "all"
	}
	filter := repository.RuleChangeRequestFilter{
		Status:        status,
		RuleCode:      strings.TrimSpace(input.RuleCode),
		Keyword:       strings.TrimSpace(input.Keyword),
		RuleVersionID: input.RuleVersionID,
		Page:          input.Page,
		PageSize:      input.PageSize,
	}
	switch scope {
	case "all":
	case "mine":
		if strings.TrimSpace(input.Actor.Username) == "" {
			return nil, 0, apperr.New(apperr.CodeCommonInvalidArgument, "缺少当前用户信息")
		}
		filter.SubmittedBy = input.Actor.Username
	default:
		return nil, 0, apperr.Newf(apperr.CodeCommonInvalidArgument, "scope 非法：%s（可选 mine/all）", scope)
	}
	normalizePaging(&filter.Page, &filter.PageSize)

	var (
		list  []repository.RuleChangeRequest
		total int64
	)
	err := s.runTx(ctx, input.TenantID, func(tx pgx.Tx) error {
		items, count, err := s.requests.ListRuleChangeRequests(ctx, tx, input.TenantID, filter)
		if err != nil {
			return err
		}
		list, total = items, count
		return nil
	})
	if err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询规则变更申请失败", err)
	}
	if list == nil {
		list = []repository.RuleChangeRequest{}
	}
	return list, total, nil
}

// LatestRuleChangeRequests 批量读取若干规则版本各自最新的一条申请（规则页展示审批状态）。
func (s *QcRuleApprovalService) LatestRuleChangeRequests(ctx context.Context, tenantID int64,
	versionIDs []int64) ([]repository.RuleChangeRequest, error) {
	if tenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	cleaned := make([]int64, 0, len(versionIDs))
	seen := make(map[int64]struct{}, len(versionIDs))
	for _, id := range versionIDs {
		if id <= 0 {
			return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "rule_version_ids 含非法值：%d", id)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		cleaned = append(cleaned, id)
	}
	if len(cleaned) == 0 {
		return []repository.RuleChangeRequest{}, nil
	}
	if len(cleaned) > ruleChangeLatestLookupMaxVersionID {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"一次最多查询 %d 个规则版本的审批状态", ruleChangeLatestLookupMaxVersionID)
	}
	var list []repository.RuleChangeRequest
	err := s.runTx(ctx, tenantID, func(tx pgx.Tx) error {
		items, err := s.requests.LatestRuleChangeRequestsByVersions(ctx, tx, tenantID, cleaned)
		if err != nil {
			return err
		}
		list = items
		return nil
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询规则审批状态失败", err)
	}
	if list == nil {
		list = []repository.RuleChangeRequest{}
	}
	return list, nil
}

// GetRuleChangeRequest 读取申请详情（严格租户边界：非本租户申请返回不存在）。
func (s *QcRuleApprovalService) GetRuleChangeRequest(ctx context.Context, tenantID, requestID int64) (*repository.RuleChangeRequest, error) {
	if tenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	if requestID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "request_id 必填")
	}
	var found *repository.RuleChangeRequest
	err := s.runTx(ctx, tenantID, func(tx pgx.Tx) error {
		item, err := s.requests.FindRuleChangeRequest(ctx, tx, tenantID, requestID)
		if err != nil {
			return err
		}
		found = item
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "规则变更申请不存在")
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询规则变更申请失败", err)
	}
	return found, nil
}

// ApproveRuleChangeInput 是批准申请入参（comment 必填，写入审计与申请单）。
type ApproveRuleChangeInput struct {
	TenantID  int64
	RequestID int64
	Comment   string
	Actor     Actor
}

// RuleChangeDecisionResult 是批准申请的结果。
//
// Gate 为发布闸口报告：Gate.Passed=false 时 Request 仍为 pending（申请未被误标通过），
// 调用方应把 Gate 以 409 + details 返回给审批人查看逐项失败原因。
type RuleChangeDecisionResult struct {
	Request *repository.RuleChangeRequest
	Gate    *PublishRuleResult
}

// ApproveRuleChangeRequest 批准规则变更申请并自动发布（复用 21 §三 发布闸口）。
//
// 约束：
//   - 仅 pending 可批准；重复决策返回冲突；
//   - 禁止提交人审批自己的申请（职责分离，后端强制）；
//   - 批准意见必填（留痕）；
//   - 发布闸口未通过时**不改变申请状态**（保持 pending），返回逐项明细。
func (s *QcRuleApprovalService) ApproveRuleChangeRequest(ctx context.Context,
	input ApproveRuleChangeInput) (*RuleChangeDecisionResult, error) {
	if input.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	if input.RequestID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "request_id 必填")
	}
	if strings.TrimSpace(input.Actor.Username) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少审批人信息")
	}
	comment := strings.TrimSpace(input.Comment)
	if comment == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "批准时必须填写审批意见（职责分离留痕）")
	}
	if len([]rune(comment)) > ruleChangeReviewCommentMaxLen {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "审批意见不能超过 %d 字", ruleChangeReviewCommentMaxLen)
	}

	var outcome RuleChangeDecisionResult
	err := s.runTx(ctx, input.TenantID, func(tx pgx.Tx) error {
		req, err := s.requests.FindRuleChangeRequestForUpdate(ctx, tx, input.TenantID, input.RequestID)
		if err != nil {
			return err
		}
		if req.Status != RuleChangePending {
			return apperr.Newf(apperr.CodeCommonConflict,
				"该申请已处理（当前状态 %s），不能重复审批", req.Status)
		}
		if actorIsSubmitter(req, input.Actor) {
			return apperr.New(apperr.CodePermissionDenied,
				"职责分离：提交人不能审批自己的规则变更申请，请由其他具备 qc_rule:publish 权限的用户审批")
		}
		gate, err := s.runPublishRule(ctx, tx, input.TenantID, req.RuleVersionID,
			strings.TrimSpace(req.Reason), input.Actor)
		if err != nil {
			return err
		}
		outcome.Gate = gate
		if !gate.Passed {
			// 闸口未通过：不调用 Decide，申请保持待审。
			// 治理约定：待审期间草稿不可编辑，审批人应驳回并按意见要求提交人修改后重新提交；
			// 若失败项仅是复核清位等非内容前置条件（如 recheck 清位），满足后也可直接重新批准。
			outcome.Request = req
			return nil
		}
		updated, err := s.requests.DecideRuleChangeRequest(ctx, tx, input.TenantID, req.ID,
			RuleChangeApproved, input.Actor.Username, userIDPointer(input.Actor.UserID), comment)
		if err != nil {
			return err
		}
		outcome.Request = updated
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "规则版本不存在（可能已被删除）")
		}
		if errors.Is(err, repository.ErrConflict) {
			return nil, apperr.New(apperr.CodeCommonConflict, "该申请已被处理，不能重复审批")
		}
		if apperr.CodeOf(err) != apperr.CodeCommonInternal {
			return nil, err
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "审批规则变更申请失败", err)
	}

	if outcome.Gate != nil && !outcome.Gate.Passed {
		s.writeAudit(ctx, input.TenantID, input.Actor, auditActionRuleApprovalGateFailed, "gate_failed",
			"发布闸口未通过，申请保持待审", outcome.Request)
		s.log.Info("规则变更审批未通过发布闸口，申请保持待审",
			slog.Int64("request_id", outcome.Request.ID), slog.String("by", input.Actor.Username))
		return &outcome, nil
	}
	s.writeAudit(ctx, input.TenantID, input.Actor, auditActionRuleApprovalApprove, outcome.Request.Status, "", outcome.Request)
	s.log.Info("规则变更申请已批准并发布", slog.Int64("request_id", outcome.Request.ID),
		slog.String("rule_code", outcome.Request.RuleCode), slog.String("by", input.Actor.Username))
	return &outcome, nil
}

// RejectRuleChangeInput 是驳回申请入参（comment 必填）。
type RejectRuleChangeInput struct {
	TenantID  int64
	RequestID int64
	Comment   string
	Actor     Actor
}

// RejectRuleChangeRequest 驳回待审申请（不发布规则，需填写驳回原因）。
func (s *QcRuleApprovalService) RejectRuleChangeRequest(ctx context.Context,
	input RejectRuleChangeInput) (*repository.RuleChangeRequest, error) {
	if input.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	if input.RequestID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "request_id 必填")
	}
	if strings.TrimSpace(input.Actor.Username) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少审批人信息")
	}
	comment := strings.TrimSpace(input.Comment)
	if comment == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "驳回时必须填写驳回原因")
	}
	if len([]rune(comment)) > ruleChangeReviewCommentMaxLen {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "驳回原因不能超过 %d 字", ruleChangeReviewCommentMaxLen)
	}

	var rejected *repository.RuleChangeRequest
	err := s.runTx(ctx, input.TenantID, func(tx pgx.Tx) error {
		req, err := s.requests.FindRuleChangeRequestForUpdate(ctx, tx, input.TenantID, input.RequestID)
		if err != nil {
			return err
		}
		if req.Status != RuleChangePending {
			return apperr.Newf(apperr.CodeCommonConflict,
				"该申请已处理（当前状态 %s），不能重复审批", req.Status)
		}
		if actorIsSubmitter(req, input.Actor) {
			return apperr.New(apperr.CodePermissionDenied,
				"职责分离：提交人不能审批（含驳回）自己的规则变更申请")
		}
		updated, err := s.requests.DecideRuleChangeRequest(ctx, tx, input.TenantID, req.ID,
			RuleChangeRejected, input.Actor.Username, userIDPointer(input.Actor.UserID), comment)
		if err != nil {
			return err
		}
		rejected = updated
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "规则变更申请不存在")
		}
		if errors.Is(err, repository.ErrConflict) {
			return nil, apperr.New(apperr.CodeCommonConflict, "该申请已被处理，不能重复审批")
		}
		if apperr.CodeOf(err) != apperr.CodeCommonInternal {
			return nil, err
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "驳回规则变更申请失败", err)
	}
	s.writeAudit(ctx, input.TenantID, input.Actor, auditActionRuleApprovalReject, rejected.Status, "", rejected)
	s.log.Info("规则变更申请已驳回", slog.Int64("request_id", rejected.ID),
		slog.String("rule_code", rejected.RuleCode), slog.String("by", input.Actor.Username))
	return rejected, nil
}

// WithdrawRuleChangeInput 是撤回申请入参。
type WithdrawRuleChangeInput struct {
	TenantID  int64
	RequestID int64
	Actor     Actor
}

// WithdrawRuleChangeRequest 提交人撤回自己的待审申请（仅 pending 且本人；不发布规则）。
func (s *QcRuleApprovalService) WithdrawRuleChangeRequest(ctx context.Context,
	input WithdrawRuleChangeInput) (*repository.RuleChangeRequest, error) {
	if input.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	if input.RequestID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "request_id 必填")
	}
	if strings.TrimSpace(input.Actor.Username) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少当前用户信息")
	}

	var cancelled *repository.RuleChangeRequest
	err := s.runTx(ctx, input.TenantID, func(tx pgx.Tx) error {
		req, err := s.requests.FindRuleChangeRequestForUpdate(ctx, tx, input.TenantID, input.RequestID)
		if err != nil {
			return err
		}
		if req.Status != RuleChangePending {
			return apperr.Newf(apperr.CodeCommonConflict,
				"只能撤回待审的申请（当前状态 %s）", req.Status)
		}
		if !actorIsSubmitter(req, input.Actor) {
			return apperr.New(apperr.CodePermissionDenied, "只能撤回自己提交的待审申请")
		}
		updated, err := s.requests.CancelRuleChangeRequest(ctx, tx, input.TenantID, req.ID)
		if err != nil {
			return err
		}
		cancelled = updated
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "规则变更申请不存在")
		}
		if errors.Is(err, repository.ErrConflict) {
			return nil, apperr.New(apperr.CodeCommonConflict, "只能撤回待审的申请")
		}
		if apperr.CodeOf(err) != apperr.CodeCommonInternal {
			return nil, err
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "撤回规则变更申请失败", err)
	}
	s.writeAudit(ctx, input.TenantID, input.Actor, auditActionRuleApprovalWithdraw, cancelled.Status, "", cancelled)
	s.log.Info("规则变更申请已撤回", slog.Int64("request_id", cancelled.ID),
		slog.String("rule_code", cancelled.RuleCode), slog.String("by", input.Actor.Username))
	return cancelled, nil
}

// loadRuleFor 读取规则版本（生产走 QcConfigRepository，单测可注入）。
func (s *QcRuleApprovalService) loadRuleFor(ctx context.Context, tx pgx.Tx, tenantID,
	versionID int64) (*repository.RuleVersionView, error) {
	if s.loadRule != nil {
		return s.loadRule(ctx, tx, tenantID, versionID)
	}
	if s.rules == nil {
		return nil, fmt.Errorf("规则仓储未初始化")
	}
	return s.rules.FindRuleVersion(ctx, tx, tenantID, versionID)
}

// runPublishRule 复用 QcVersionService 的发布闸口与状态迁移（审批通过后自动发布）。
func (s *QcRuleApprovalService) runPublishRule(ctx context.Context, tx pgx.Tx, tenantID,
	versionID int64, reason string, actor Actor) (*PublishRuleResult, error) {
	if s.publishRule != nil {
		return s.publishRule(ctx, tx, tenantID, versionID, reason, actor)
	}
	if s.versions == nil {
		return nil, fmt.Errorf("规则发布服务未初始化")
	}
	return s.versions.publishRuleInTx(ctx, tx, tenantID, versionID, reason, actor)
}

// writeAudit 写规则变更审批审计（仅申请单标识/规则编码/结果状态，不记原因正文与规则配置）。
func (s *QcRuleApprovalService) writeAudit(ctx context.Context, tenantID int64, actor Actor,
	action, actionResult, errorMessage string, item *repository.RuleChangeRequest) {
	if s.audit == nil || item == nil {
		return
	}
	userID := actor.UserID
	resourceID := item.ID
	s.audit.RecordAsync(ctx, repository.AuditEntry{
		TenantID: &tenantID, UserID: &userID, Username: actor.Username, Action: action,
		ResourceType: ruleApprovalAuditResourceType, ResourceID: &resourceID,
		ResourceName: item.RuleCode, ActionResult: actionResult, ErrorMessage: errorMessage,
		RequestIP: actor.RequestIP, RequestUserAgent: actor.UserAgent, TraceID: actor.TraceID,
	})
}

// actorIsSubmitter 判断当前操作者是否为申请提交人（按 user id 优先，其次按用户名；
// 任一命中即视为提交人——既用于禁止自审，也用于撤回的归属校验）。
func actorIsSubmitter(req *repository.RuleChangeRequest, actor Actor) bool {
	if req == nil {
		return false
	}
	if req.SubmittedByID != nil && actor.UserID > 0 && *req.SubmittedByID == actor.UserID {
		return true
	}
	if req.SubmittedBy != "" && actor.Username != "" && req.SubmittedBy == actor.Username {
		return true
	}
	return false
}

// pendingRuleChangeLookup 查询规则版本当前的待审申请（*repository.QcRuleChangeRequestRepository 实现）。
type pendingRuleChangeLookup interface {
	FindPendingRuleChangeRequest(ctx context.Context, tx pgx.Tx, tenantID, ruleVersionID int64) (*repository.RuleChangeRequest, error)
}

// ensureNoPendingRuleChange 校验规则版本没有待审的变更申请。
//
// 治理约束（审查发现的漏洞修复）：待审期间禁止编辑/删除该规则版本，
// 保证"审批人审的版本"与"最终发布的版本"是同一份内容；需要修改时先撤回申请
// （或由审批人驳回），再编辑并重新提交审批。
func ensureNoPendingRuleChange(ctx context.Context, tx pgx.Tx, lookup pendingRuleChangeLookup,
	tenantID, ruleVersionID int64) error {
	if lookup == nil {
		return nil
	}
	pending, err := lookup.FindPendingRuleChangeRequest(ctx, tx, tenantID, ruleVersionID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil
		}
		return err
	}
	if pending == nil {
		return nil
	}
	return apperr.Newf(apperr.CodeCommonConflict,
		"该规则版本存在待审的变更申请（#%d）：待审期间不可编辑/删除，请先撤回申请（或等待审批人处理）后再操作", pending.ID)
}

// userIDPointer 把 user id 转为可空指针（<=0 视为未提供，避免把 0 写进库）。
func userIDPointer(id int64) *int64 {
	if id <= 0 {
		return nil
	}
	return &id
}
