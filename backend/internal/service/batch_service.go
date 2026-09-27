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

// BatchService 提供采集批次查询与封存/解封（18 §3.2；25 §3.2 批次页数据源）。
//
// 封存语义：批次内任务全部到达终态（无 pending/leased）才允许封存，封存后批次数据冻结，
// 可据此发起质控快照（18 §3.2 第 [3] 步）；解封用于补采/修正，需填原因并留审计。
type BatchService struct {
	pool    *pgxpool.Pool
	batches *repository.BatchRepository
	audit   *AuditService
	sse     *SseService
	log     *slog.Logger
}

// NewBatchService 构造服务（sse 可为 nil：无实时通道时跳过进度推送）。
func NewBatchService(pool *pgxpool.Pool, batches *repository.BatchRepository, audit *AuditService,
	sse *SseService, log *slog.Logger) *BatchService {
	return &BatchService{pool: pool, batches: batches, audit: audit, sse: sse, log: log}
}

// ListBatchesInput 是批次列表查询输入。
type ListBatchesInput struct {
	Scope    database.Scope
	Status   string
	Keyword  string
	Page     int
	PageSize int
}

// ListBatches 分页查询采集批次（按机构数据范围裁剪）。
func (s *BatchService) ListBatches(ctx context.Context, input ListBatchesInput) ([]repository.CaptureBatchView, int64, error) {
	normalizePaging(&input.Page, &input.PageSize)
	orgUnitIDs, err := s.resolveOrgUnits(ctx, input.Scope)
	if err != nil {
		return nil, 0, err
	}

	var (
		batches []repository.CaptureBatchView
		total   int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.Scope.TenantID), func(tx pgx.Tx) error {
		list, count, err := s.batches.ListCaptureBatches(ctx, tx, input.Scope.TenantID, repository.CaptureBatchFilter{
			Status: input.Status, Keyword: input.Keyword, OrgUnitIDs: orgUnitIDs,
			Page: input.Page, PageSize: input.PageSize,
		})
		if err != nil {
			return err
		}
		batches, total = list, count
		return nil
	}); err != nil {
		// 查询失败必须留明细日志：仅靠统一包络的 message 无法定位 SQL/绑定问题。
		s.log.Error("查询采集批次失败", slog.Int64("tenant_id", input.Scope.TenantID),
			slog.String("status", input.Status), slog.Any("error", err))
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询采集批次失败", err)
	}
	return batches, total, nil
}

// BatchDetail 是批次详情（批次 + 资产执行情况）。
type BatchDetail struct {
	Batch  repository.CaptureBatchView
	Assets []repository.BatchAssetView
}

// GetBatch 读取批次详情（含资产执行情况）。
func (s *BatchService) GetBatch(ctx context.Context, scope database.Scope, batchID int64) (*BatchDetail, error) {
	orgUnitIDs, err := s.resolveOrgUnits(ctx, scope)
	if err != nil {
		return nil, err
	}
	var detail *BatchDetail
	if err := database.WithTx(ctx, s.pool, database.TenantScope(scope.TenantID), func(tx pgx.Tx) error {
		batch, err := s.batches.FindCaptureBatch(ctx, tx, scope.TenantID, batchID, orgUnitIDs)
		if err != nil {
			return err
		}
		assets, err := s.batches.ListBatchAssets(ctx, tx, batchID)
		if err != nil {
			return err
		}
		detail = &BatchDetail{Batch: *batch, Assets: assets}
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "采集批次不存在或不在数据范围内")
		}
		return nil, err
	}
	return detail, nil
}

// SealBatch 封存批次（batch:seal）。
//
// 闸口（18 §3.2）：批次内不得存在 pending/leased 任务；未排空时返回 409 并附未完成任务数明细。
func (s *BatchService) SealBatch(ctx context.Context, scope database.Scope, batchID int64, actor Actor) (*repository.CaptureBatchView, error) {
	orgUnitIDs, err := s.resolveOrgUnits(ctx, scope)
	if err != nil {
		return nil, err
	}

	var sealed *repository.CaptureBatchView
	if err := database.WithTx(ctx, s.pool, database.TenantScope(scope.TenantID), func(tx pgx.Tx) error {
		batch, err := s.batches.FindCaptureBatch(ctx, tx, scope.TenantID, batchID, orgUnitIDs)
		if err != nil {
			return err
		}
		if outstanding := batch.OutstandingTasks(); outstanding > 0 {
			return apperr.Newf(apperr.CodeCommonConflict,
				"批次未排空（pending=%d, leased=%d），请等待任务收敛后再封存（18 §3.2）",
				batch.TaskStats["pending"], batch.TaskStats["leased"])
		}
		if err := s.batches.SealCaptureBatch(ctx, tx, batchID, actor.Username); err != nil {
			return err
		}
		after, err := s.batches.FindCaptureBatch(ctx, tx, scope.TenantID, batchID, orgUnitIDs)
		if err != nil {
			return err
		}
		sealed = after
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "采集批次不存在或不在数据范围内")
		}
		return nil, err
	}

	s.writeAudit(ctx, scope.TenantID, actor, "batch.seal", batchID, sealed.CaptureBatchNo,
		fmt.Sprintf("封存批次 %s", sealed.CaptureBatchNo))
	s.publishProgress(ctx, scope.TenantID, "sealed", sealed)
	return sealed, nil
}

// UnsealBatch 解封批次（batch:unseal）：用于补采/修正，原因必填并留审计。
func (s *BatchService) UnsealBatch(ctx context.Context, scope database.Scope, batchID int64, reason string, actor Actor) (*repository.CaptureBatchView, error) {
	if len(strings.TrimSpace(reason)) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "解封原因必填（用于审计追溯）")
	}
	orgUnitIDs, err := s.resolveOrgUnits(ctx, scope)
	if err != nil {
		return nil, err
	}

	var unsealed *repository.CaptureBatchView
	if err := database.WithTx(ctx, s.pool, database.TenantScope(scope.TenantID), func(tx pgx.Tx) error {
		if _, err := s.batches.FindCaptureBatch(ctx, tx, scope.TenantID, batchID, orgUnitIDs); err != nil {
			return err
		}
		if err := s.batches.UnsealCaptureBatch(ctx, tx, batchID, actor.Username); err != nil {
			return err
		}
		after, err := s.batches.FindCaptureBatch(ctx, tx, scope.TenantID, batchID, orgUnitIDs)
		if err != nil {
			return err
		}
		unsealed = after
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "采集批次不存在或不在数据范围内")
		}
		return nil, err
	}

	s.writeAudit(ctx, scope.TenantID, actor, "batch.unseal", batchID, unsealed.CaptureBatchNo,
		fmt.Sprintf("解封批次 %s：%s", unsealed.CaptureBatchNo, reason))
	s.publishProgress(ctx, scope.TenantID, "capture_completed", unsealed)
	return unsealed, nil
}

// resolveOrgUnits 解析机构数据范围（19 §4.2：nil=全租户 → 展开为显式机构列表；空切片=无范围）。
func (s *BatchService) resolveOrgUnits(ctx context.Context, scope database.Scope) ([]int64, error) {
	if scope.PlatformAdmin {
		return nil, nil
	}
	if scope.OrgUnitIDs != nil {
		// 显式空切片：无任何机构范围 → 用空数组让 SQL 返回空集（fail-closed）。
		return scope.OrgUnitIDs, nil
	}
	return s.expandTenantOrgUnits(ctx, scope.TenantID)
}

// expandTenantOrgUnits 把"全租户"会话展开为显式机构清单（19 §4.2）。
//
// 与 QcRunService 同款语义：保持下游 SQL 始终使用显式机构数组（可审计、可复现）；
// 租户无机构时返回空清单 → 缺省拒绝（不放大权限）。
func (s *BatchService) expandTenantOrgUnits(ctx context.Context, tenantID int64) ([]int64, error) {
	var ids []int64
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, err := repository.NewQcRepository().ListOrgUnitIDs(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		ids = list
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "展开租户机构范围失败", err)
	}
	return ids, nil
}

// writeAudit 写 HTTP 级审计（11 §4.2）。
func (s *BatchService) writeAudit(ctx context.Context, tenantID int64, actor Actor, action string,
	resourceID int64, resourceName, detail string) {
	if s.audit == nil {
		return
	}
	tenant := tenantID
	resourceIDValue := resourceID
	entry := repository.AuditEntry{
		TenantID: &tenant, Action: action, ResourceType: "capture_batch",
		ResourceID: &resourceIDValue, ResourceName: resourceName, ActionResult: "success",
		Username: actor.Username, RequestIP: actor.RequestIP, RequestUserAgent: actor.UserAgent,
		TraceID: actor.TraceID, RequestPayload: []byte(detail),
	}
	if actor.UserID > 0 {
		userID := actor.UserID
		entry.UserID = &userID
	}
	// 异步写入：审计不得拖垮业务（审计队列满时丢弃并告警）。
	s.audit.RecordAsync(ctx, entry)
}

// publishProgress 推送批次进度（SSE batch_progress 频道，24 §6.1）。
func (s *BatchService) publishProgress(ctx context.Context, tenantID int64, stage string,
	batch *repository.CaptureBatchView) {
	if s.sse == nil || batch == nil {
		return
	}
	s.sse.PublishEvent(ctx, tenantID, "batch_progress", map[string]any{
		"batch_id": batch.ID, "batch_no": batch.CaptureBatchNo, "stage": stage,
		"status": batch.Status, "asset_count": batch.AssetCount, "task_stats": batch.TaskStats,
	})
}
