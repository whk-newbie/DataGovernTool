// Package service 的导出审批服务（20 §4.2）。
//
// 定位：把"含明文列 / 超机构范围"的导出纳入审批留痕——申请 → 审批（approver）→ 批准后生成产物与短时签名 URL。
//
// 安全要点：
//   - **审批不产生导出权限**：申请与审批都不放宽数据范围，实际导出仍走各自的导出接口与权限；
//   - 决策必须留意见/原因（合规证据）；重复决策返回冲突（区分"已决策"与"不存在"）；
//   - 72 小时未审自动过期（惰性判定，见 repository.ExpireExportApprovals）；
//   - 产物：批准时写入 artifact_id（当前对象存储未接入，故为空并在响应里显式说明下载前置条件）。
package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// 审批状态（20 §4.2 状态机）。
const (
	ExportApprovalPending   = "pending"
	ExportApprovalApproved  = "approved"
	ExportApprovalRejected  = "rejected"
	ExportApprovalExpired   = "expired"
	ExportApprovalCancelled = "cancelled"
)

// exportApprovalTTL 是审批时限（20 §4.2：未审批超 72h 自动拒绝）。
const exportApprovalTTL = 72 * time.Hour

// ExportApprovalService 提供导出审批。
type ExportApprovalService struct {
	pool     *pgxpool.Pool
	repo     *repository.ExportApprovalRepository
	audit    *AuditService
	settings *SettingService
	log      *slog.Logger
}

// NewExportApprovalService 构造服务。
func NewExportApprovalService(pool *pgxpool.Pool, repo *repository.ExportApprovalRepository,
	audit *AuditService, log *slog.Logger) *ExportApprovalService {
	return &ExportApprovalService{pool: pool, repo: repo, audit: audit, log: log}
}

// SetSettings 注入平台配置服务（装配顺序解耦；未注入时按默认策略"需要审批"处理）。
func (s *ExportApprovalService) SetSettings(settings *SettingService) { s.settings = settings }

// policies 读取当前策略（配置服务缺失时返回默认值，fail-safe 到"需要审批 + 允许脱敏"）。
func (s *ExportApprovalService) policies(ctx context.Context, tenantID int64) Policies {
	if s.settings == nil {
		return defaultPolicies()
	}
	return s.settings.Policies(ctx, tenantID)
}

// SubmitExportApprovalInput 是提交导出申请入参。
type SubmitExportApprovalInput struct {
	TenantID        int64
	ResourceType    string
	ResourceID      *int64
	ResourceName    string
	Scope           map[string]any
	SensitiveLevels []string
	MaskPolicy      string
	Reason          string
	Actor           Actor
}

// SubmitExportApproval 提交导出申请（20 §4.2 第一步）。
func (s *ExportApprovalService) SubmitExportApproval(ctx context.Context, input SubmitExportApprovalInput) (*repository.ExportApproval, error) {
	if input.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	resourceType := strings.TrimSpace(input.ResourceType)
	if resourceType == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "resource_type 必填（qc_run/task_log/rule_package/artifact/other）")
	}
	// 合规策略来自平台配置（19 §二 setting:manage，20 §4.2/§4.3）：
	//   - 脱敏总开关关闭 → 一律不脱敏（mask_policy=none），忽略提交方的选择；
	//   - 导出免审批 → 提交即默认通过（approver 记为 policy:auto），审批记录仍完整留痕。
	policies := s.policies(ctx, input.TenantID)
	maskPolicy := strings.TrimSpace(input.MaskPolicy)
	if !policies.MaskingExportEnabled {
		maskPolicy = MaskPolicyNone
	} else if maskPolicy == "" {
		maskPolicy = policies.MaskingExportDefaultPolicy
	}
	autoApprove := !policies.ApprovalExportRequired
	if len(input.SensitiveLevels) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument,
			"sensitive_levels 必填：请声明本次导出涉及的敏感级别（20 §4.1），无敏感列时填 public")
	}

	var created *repository.ExportApproval
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		item, err := s.repo.InsertExportApproval(ctx, tx, repository.ExportApproval{
			TenantID:        input.TenantID,
			Requester:       input.Actor.Username,
			ResourceType:    resourceType,
			ResourceID:      input.ResourceID,
			ResourceName:    strings.TrimSpace(input.ResourceName),
			Scope:           input.Scope,
			SensitiveLevels: input.SensitiveLevels,
			MaskPolicy:      maskPolicy,
			Reason:          strings.TrimSpace(input.Reason),
			ExpiresAt:       time.Now().Add(exportApprovalTTL),
		})
		if err != nil {
			return err
		}
		created = item
		return nil
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "提交导出申请失败", err)
	}
	s.writeApprovalAudit(ctx, input.TenantID, input.Actor, "export.approval.submit", created)

	if autoApprove {
		// 免审批策略：走与"人工批准"**完全相同**的决策路径（同状态机、同审计、同校验），
		// 只把审批人记为策略来源，避免"免审"成为一条绕过状态机的旁路。
		decided, decideErr := s.decideWithActor(ctx, DecideExportApprovalInput{
			TenantID:   input.TenantID,
			ApprovalID: created.ID,
			Approve:    true,
			Comment:    "策略免审批：系统管理员已将「数据导出是否需要审批」配置为关闭（19 §二 setting:manage）",
			Actor:      Actor{Username: autoApproverName, UserID: input.Actor.UserID, TenantID: input.TenantID},
		}, autoApproverName)
		if decideErr != nil {
			// 免审失败不回滚申请：宁可留一条待审记录（人工可批），也不能让提交方拿到"提交失败"的错觉。
			s.log.Error("免审批直通失败，申请保留为待审", slog.Int64("approval_id", created.ID),
				slog.Any("error", decideErr))
			return created, nil
		}
		s.log.Info("导出申请按策略免审批直通", slog.Int64("approval_id", decided.ID))
		return decided, nil
	}
	return created, nil
}

// autoApproverName 是策略免审批的审批人标识（审计与界面都据此区分"人工批准"与"策略通过"）。
const autoApproverName = "policy:auto"

// decideWithActor 以指定审批人执行决策（人工路径用当前用户，免审路径用策略标识）。
func (s *ExportApprovalService) decideWithActor(ctx context.Context, input DecideExportApprovalInput,
	approver string) (*repository.ExportApproval, error) {
	comment := strings.TrimSpace(input.Comment)
	status := ExportApprovalRejected
	if input.Approve {
		status = ExportApprovalApproved
	}
	var decided *repository.ExportApproval
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		if _, err := s.repo.ExpireExportApprovals(ctx, tx); err != nil {
			return err
		}
		updated, err := s.repo.DecideExportApproval(ctx, tx, input.ApprovalID, status, approver, comment, nil)
		if err != nil {
			return err
		}
		decided = updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	action := "export.approval.reject"
	if input.Approve {
		action = "export.approval.approve"
	}
	if approver == autoApproverName {
		action = "export.approval.auto_approved"
	}
	auditActor := input.Actor
	auditActor.Username = approver
	s.writeApprovalAudit(ctx, input.TenantID, auditActor, action, decided)
	return decided, nil
}

// ListExportApprovals 查询审批列表。
//
// mineOnly=true 时只返回当前用户的申请（非审批人视角）；否则返回全部（调用方须具备 export:approve）。
// 读取前先做惰性过期（超 72h 的 pending 落为 expired）。
func (s *ExportApprovalService) ListExportApprovals(ctx context.Context, tenantID int64, status string,
	actor Actor, mineOnly bool, page, pageSize int) ([]repository.ExportApproval, int64, error) {
	if tenantID <= 0 {
		return nil, 0, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	normalizePaging(&page, &pageSize)
	requester := ""
	if mineOnly {
		requester = actor.Username
	}
	var (
		list  []repository.ExportApproval
		total int64
	)
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		if _, err := s.repo.ExpireExportApprovals(ctx, tx); err != nil {
			return err
		}
		items, count, err := s.repo.ListExportApprovals(ctx, tx, strings.TrimSpace(status), requester, page, pageSize)
		if err != nil {
			return err
		}
		list, total = items, count
		return nil
	})
	if err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询导出审批失败", err)
	}
	return list, total, nil
}

// GetExportApproval 读取审批详情（非审批人只能读自己的申请）。
func (s *ExportApprovalService) GetExportApproval(ctx context.Context, tenantID, approvalID int64,
	actor Actor, canApprove bool) (*repository.ExportApproval, error) {
	var found *repository.ExportApproval
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		if _, err := s.repo.ExpireExportApprovals(ctx, tx); err != nil {
			return err
		}
		item, err := s.repo.FindExportApproval(ctx, tx, approvalID)
		if err != nil {
			return err
		}
		if !canApprove && item.Requester != actor.Username {
			return apperr.New(apperr.CodePermissionDenied, "只能查看自己的导出申请")
		}
		found = item
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrNotFound):
			return nil, apperr.New(apperr.CodeCommonNotFound, "导出申请不存在")
		case apperr.CodeOf(err) == apperr.CodePermissionDenied:
			return nil, err
		default:
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询导出申请失败", err)
		}
	}
	return found, nil
}

// DecideExportApprovalInput 是审批入参。
type DecideExportApprovalInput struct {
	TenantID   int64
	ApprovalID int64
	Approve    bool
	Comment    string
	Actor      Actor
}

// DecideExportApproval 批准或驳回导出申请（20 §4.2；必须留意见）。
//
// 批准后按设计应生成"服务端掩码强制"的产物与 5 分钟签名 URL（20 §4.3）：
// 当前对象存储（S3/MinIO）未接入，故 artifact_id 留空，由 `DownloadReady=false` 明确告知前端不可下载。
func (s *ExportApprovalService) DecideExportApproval(ctx context.Context, input DecideExportApprovalInput) (*repository.ExportApproval, error) {
	comment := strings.TrimSpace(input.Comment)
	if comment == "" {
		if input.Approve {
			return nil, apperr.New(apperr.CodeCommonInvalidArgument, "批准时必须填写审批意见（合规留痕，20 §4.2）")
		}
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "驳回时必须填写驳回原因（合规留痕，20 §4.2）")
	}
	decided, err := s.decideWithActor(ctx, DecideExportApprovalInput{
		TenantID: input.TenantID, ApprovalID: input.ApprovalID, Approve: input.Approve,
		Comment: comment, Actor: input.Actor,
	}, input.Actor.Username)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrNotFound):
			return nil, apperr.New(apperr.CodeCommonNotFound, "导出申请不存在")
		case errors.Is(err, repository.ErrConflict):
			return nil, apperr.New(apperr.CodeCommonConflict, "该申请已被审批或已过期，不能重复决策")
		default:
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "审批导出申请失败", err)
		}
	}
	s.log.Info("导出审批完成", slog.Int64("approval_id", decided.ID), slog.String("status", decided.Status),
		slog.String("by", input.Actor.Username))
	return decided, nil
}

// CancelExportApproval 提交人撤回自己的待审申请。
func (s *ExportApprovalService) CancelExportApproval(ctx context.Context, tenantID, approvalID int64, actor Actor) (*repository.ExportApproval, error) {
	var cancelled *repository.ExportApproval
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		updated, err := s.repo.CancelExportApproval(ctx, tx, approvalID, actor.Username)
		if err != nil {
			return err
		}
		cancelled = updated
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrNotFound):
			return nil, apperr.New(apperr.CodeCommonNotFound, "导出申请不存在")
		case errors.Is(err, repository.ErrConflict):
			return nil, apperr.New(apperr.CodeCommonConflict, "只能撤回自己尚未审批的申请")
		default:
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "撤回导出申请失败", err)
		}
	}
	s.writeApprovalAudit(ctx, tenantID, actor, "export.approval.cancel", cancelled)
	return cancelled, nil
}

// writeApprovalAudit 写审批审计（11 §4.4；只记范围与状态，不记导出内容）。
func (s *ExportApprovalService) writeApprovalAudit(ctx context.Context, tenantID int64, actor Actor, action string,
	item *repository.ExportApproval) {
	if s.audit == nil || item == nil {
		return
	}
	userID := actor.UserID
	resourceID := item.ID
	s.audit.RecordAsync(ctx, repository.AuditEntry{
		TenantID: &tenantID, UserID: &userID, Username: actor.Username, Action: action,
		ResourceType: "export_approval", ResourceID: &resourceID, ResourceName: item.ResourceType,
		ActionResult: item.Status, RequestIP: actor.RequestIP, RequestUserAgent: actor.UserAgent,
		TraceID: actor.TraceID,
	})
}
