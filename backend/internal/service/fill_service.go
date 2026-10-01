package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/fill"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// FillService 实现回填（补救）闭环（03 §6）：批次 → 校验 → 执行 → 复检。
type FillService struct {
	pool   *pgxpool.Pool
	fill   *repository.FillRepository
	assets *repository.AssetRepository
	qc     *repository.QcRepository
	audit  *AuditService
	log    *slog.Logger
}

// NewFillService 构造回填服务。
func NewFillService(
	pool *pgxpool.Pool,
	fillRepo *repository.FillRepository,
	assets *repository.AssetRepository,
	qc *repository.QcRepository,
	audit *AuditService,
	log *slog.Logger,
) *FillService {
	return &FillService{pool: pool, fill: fillRepo, assets: assets, qc: qc, audit: audit, log: log}
}

// CreateBatchInput 是补救批次创建输入。
type CreateBatchInput struct {
	QcRunID int64
	Name    string
	// MaxItems 单批补救项上限（防超大批次拖垮回填）。
	MaxItems int
	Actor    Actor
}

// CreateBatchResult 是批次创建结果。
type CreateBatchResult struct {
	BatchID        int64  `json:"remediation_batch_id"`
	BatchNo        string `json:"batch_no"`
	ItemCount      int    `json:"item_count"`
	Status         string `json:"status"`
	CaptureBatchID int64  `json:"capture_batch_id"`
}

// CreateBatch 由 QC 运行的未处理问题生成补救批次与补救项（03 §6.2/§6.3）。
//
// 每个问题生成一个补救项，并快照当前采集行的 original_values 与 source_version，
// 供后续 stale 检测与导出比对（03 §6.3 source_version 的用途）。
func (s *FillService) CreateBatch(ctx context.Context, input CreateBatchInput) (*CreateBatchResult, error) {
	if input.QcRunID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "qc_run_id 必填")
	}
	if input.Actor.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	maxItems := input.MaxItems
	if maxItems <= 0 {
		maxItems = 1000
	}

	result := &CreateBatchResult{}
	batchNo := fmt.Sprintf("RB%s-%s", time.Now().Format("20060102150405"), uuid.NewString()[:6])
	result.BatchNo = batchNo

	err := database.WithTx(ctx, s.pool, database.TenantScope(input.Actor.TenantID), func(tx pgx.Tx) error {
		run, err := s.qc.FindQcRun(ctx, tx, input.QcRunID)
		if err != nil {
			return err
		}
		if run.TenantID != input.Actor.TenantID {
			return apperr.New(apperr.CodePermissionDenied, "质控运行不属于当前租户")
		}
		if run.Status != "completed" && run.Status != "failed" {
			return apperr.Newf(apperr.CodeCommonConflict, "质控运行尚未结束（status=%s），不能生成补救批次", run.Status)
		}

		_, captureBatchID, err := s.fill.FindQcRunTemplateVersion(ctx, tx, input.QcRunID)
		if err != nil {
			return err
		}
		result.CaptureBatchID = captureBatchID

		issues, err := s.fill.ListOpenIssuesForRemediation(ctx, tx, input.Actor.TenantID, input.QcRunID, maxItems)
		if err != nil {
			return err
		}
		if len(issues) == 0 {
			return apperr.New(apperr.CodeCommonNotFound, "该质控运行没有待补救的未处理问题")
		}

		batchID, err := s.fill.InsertRemediationBatch(ctx, tx, input.Actor.TenantID, nil, input.QcRunID, batchNo, input.Name, input.Actor.Username)
		if err != nil {
			if errors.Is(err, repository.ErrConflict) {
				return apperr.New(apperr.CodeCommonConflict, "补救批次号冲突，请重试")
			}
			return err
		}
		result.BatchID = batchID

		for _, issue := range issues {
			// 问题行缺少资产编码时无法定位采集表（历史数据/异常写入），
			// 直接给出数据异常提示，而不是拿空编码拼出一个不存在的表名。
			if strings.TrimSpace(issue.AssetCode) == "" {
				return apperr.Newf(apperr.CodeCommonConflict,
					"质控问题 #%d 缺少资产编码，无法定位采集表（数据异常，请联系管理员核对该问题记录）",
					issue.IssueID)
			}
			table := contract.CaptureTableName(strings.ToLower(issue.AssetCode))
			snapshot, snapErr := s.fill.FindCaptureRow(ctx, tx, table, issue.RecordID)
			if snapErr != nil && !errors.Is(snapErr, repository.ErrNotFound) {
				// 实现期补正：这里原写作 `return err`，把真实错误吞掉（`err` 此刻为 nil），
				// 结果是事务在半途提交/回滚语义不清、接口报"内部错误"却查不到原因。
				// 采集表不存在（42P01）是常见情况（资产还没采集过数据），给出可操作提示。
				if isUndefinedTable(snapErr) {
					return apperr.Newf(apperr.CodeCommonConflict,
						"资产 %s 的采集表 %s 尚不存在（该资产还没有采集数据），无法生成补救项",
						issue.AssetCode, table)
				}
				return apperr.Wrap(apperr.CodeCommonInternal, "读取采集行快照失败", snapErr)
			}

			item := repository.RemediationItemRow{
				TenantID: input.Actor.TenantID, BatchID: batchID, QcIssueID: issue.IssueID,
				AssetCode: issue.AssetCode, SourceRecordID: fmt.Sprintf("%d", issue.RecordID),
				NaturalKey: issue.NaturalKey,
			}
			if snapshot != nil {
				item.SourceVersion = snapshot.ContractVersion
				item.OriginalValues = snapshot.Values
			}
			if _, err := s.fill.InsertRemediationItem(ctx, tx, item); err != nil {
				return err
			}
			result.ItemCount++
		}

		if err := s.fill.UpdateRemediationBatchStatus(ctx, tx, batchID, fill.BatchExported); err != nil {
			return err
		}
		result.Status = fill.BatchExported
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "质控运行不存在")
		}
		return nil, err
	}

	s.writeAudit(ctx, input.Actor, "fill.batch.create", result.BatchID, batchNo, "success", "")
	s.log.Info("已生成补救批次",
		slog.Int64("batch_id", result.BatchID),
		slog.String("batch_no", batchNo),
		slog.Int("items", result.ItemCount),
	)
	return result, nil
}

// SubmitItemInput 是单条补救项回填值提交。
type SubmitItemInput struct {
	ItemID     int64
	FillValues map[string]any
}

// SubmitValuesResult 是提交与校验结果。
type SubmitValuesResult struct {
	ItemID           int64                  `json:"remediation_item_id"`
	Status           string                 `json:"status"`
	ValidationErrors []fill.ValidationIssue `json:"validation_errors,omitempty"`
}

// SubmitValues 提交回填值并做契约校验（03 §6.3 validation_errors）。
//
// 校验通过 → validated（可执行回填）；失败 → pending + validation_errors（不可执行）。
func (s *FillService) SubmitValues(ctx context.Context, batchID int64, submissions []SubmitItemInput, actor Actor) ([]SubmitValuesResult, error) {
	if len(submissions) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "submissions 不能为空")
	}
	results := make([]SubmitValuesResult, 0, len(submissions))

	err := database.WithTx(ctx, s.pool, database.TenantScope(actor.TenantID), func(tx pgx.Tx) error {
		batch, err := s.fill.FindRemediationBatch(ctx, tx, batchID)
		if err != nil {
			return err
		}
		if batch.TenantID != actor.TenantID {
			return apperr.New(apperr.CodePermissionDenied, "补救批次不属于当前租户")
		}
		if batch.Status == fill.BatchCompleted {
			return apperr.New(apperr.CodeCommonConflict, "补救批次已完成，不能继续提交")
		}

		for _, submission := range submissions {
			item, err := s.fill.FindRemediationItem(ctx, tx, submission.ItemID)
			if err != nil {
				return err
			}
			if item.BatchID != batchID {
				return apperr.Newf(apperr.CodeCommonInvalidArgument, "补救项 %d 不属于批次 %d", submission.ItemID, batchID)
			}
			if fill.IsTerminalItemStatus(item.Status) {
				results = append(results, SubmitValuesResult{ItemID: item.ID, Status: item.Status})
				continue
			}

			fields, err := s.contractFieldsForAsset(ctx, tx, actor.TenantID, item.AssetCode)
			if err != nil {
				return err
			}
			issues := fill.ValidateFillValues(fields, nil, submission.FillValues)
			if len(issues) > 0 {
				if err := s.fill.UpdateRemediationItem(ctx, tx, item.ID, submission.FillValues, toJSON(issues), fill.StatusPending); err != nil {
					return err
				}
				results = append(results, SubmitValuesResult{ItemID: item.ID, Status: fill.StatusPending, ValidationErrors: issues})
				continue
			}
			if err := s.fill.UpdateRemediationItem(ctx, tx, item.ID, submission.FillValues, nil, fill.StatusValidated); err != nil {
				return err
			}
			results = append(results, SubmitValuesResult{ItemID: item.ID, Status: fill.StatusValidated})
		}

		// 提交即视为已上传，推进批次状态（03 §6.2 uploaded → validating）。
		return s.fill.UpdateRemediationBatchStatus(ctx, tx, batchID, fill.BatchUploaded)
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "补救批次或补救项不存在")
		}
		return nil, err
	}
	return results, nil
}

// ExecuteResult 是回填执行结果。
type ExecuteResult struct {
	BatchID   int64  `json:"remediation_batch_id"`
	Succeeded int    `json:"succeeded"`
	Failed    int    `json:"failed"`
	Stale     int    `json:"stale"`
	Status    string `json:"status"`
}

// ExecuteFill 执行回填：stale 检测 → 写入 capture_* → 记录执行日志（03 §6.3/§6.5）。
//
// 安全与一致性：
//   - 仅处理 validated 状态项；
//   - 写入列必须是该租户**已发布契约**中的物理列（防越权写列）；
//   - stale（源版本变化/记录缺失）不写库，标记 stale 并保留证据。
func (s *FillService) ExecuteFill(ctx context.Context, batchID int64, actor Actor) (*ExecuteResult, error) {
	result := &ExecuteResult{BatchID: batchID}
	err := database.WithTx(ctx, s.pool, database.TenantScope(actor.TenantID), func(tx pgx.Tx) error {
		batch, err := s.fill.FindRemediationBatch(ctx, tx, batchID)
		if err != nil {
			return err
		}
		if batch.TenantID != actor.TenantID {
			return apperr.New(apperr.CodePermissionDenied, "补救批次不属于当前租户")
		}

		items, err := s.fill.ListRemediationItems(ctx, tx, batchID, fill.StatusValidated)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return apperr.New(apperr.CodeCommonInvalidArgument, "批次内没有已验证的补救项，请先提交并校验回填值")
		}
		if err := s.fill.UpdateRemediationBatchStatus(ctx, tx, batchID, fill.BatchFilling); err != nil {
			return err
		}

		for _, item := range items {
			table := contract.CaptureTableName(strings.ToLower(item.AssetCode))
			recordID, convErr := strconv.ParseInt(item.SourceRecordID, 10, 64)
			if convErr != nil {
				return apperr.Newf(apperr.CodeCommonInternal, "补救项 %d 的来源记录 id 非法: %q", item.ID, item.SourceRecordID)
			}
			snapshot, snapErr := s.fill.FindCaptureRow(ctx, tx, table, recordID)
			exists := snapErr == nil
			if snapErr != nil && !errors.Is(snapErr, repository.ErrNotFound) {
				return snapErr
			}
			currentVersion := ""
			if snapshot != nil {
				currentVersion = snapshot.ContractVersion
			}

			if reason := fill.DetectStale(item.SourceVersion, currentVersion, exists); reason != fill.StaleNone {
				if err := s.fill.UpdateRemediationItem(ctx, tx, item.ID, item.FillValues, toJSON(map[string]any{"stale": string(reason)}), fill.StatusStale); err != nil {
					return err
				}
				if err := s.fill.InsertFillExecutionLog(ctx, tx, item.TenantID, item.ID, "", "stale", string(reason)); err != nil {
					return err
				}
				result.Stale++
				continue
			}

			assignments, mapErr := s.buildAssignments(ctx, tx, actor.TenantID, item)
			if mapErr != nil {
				if err := s.fill.UpdateRemediationItem(ctx, tx, item.ID, item.FillValues, toJSON(map[string]any{"error": mapErr.Error()}), fill.StatusFailed); err != nil {
					return err
				}
				_ = s.fill.InsertFillExecutionLog(ctx, tx, item.TenantID, item.ID, "", "failed", mapErr.Error())
				result.Failed++
				continue
			}

			affected, execErr := s.fill.ApplyFillValues(ctx, tx, table, recordID, assignments)
			if execErr != nil {
				_ = s.fill.InsertFillExecutionLog(ctx, tx, item.TenantID, item.ID, "", "failed", execErr.Error())
				if err := s.fill.UpdateRemediationItem(ctx, tx, item.ID, item.FillValues, toJSON(map[string]any{"error": execErr.Error()}), fill.StatusFailed); err != nil {
					return err
				}
				result.Failed++
				continue
			}
			if affected == 0 {
				_ = s.fill.InsertFillExecutionLog(ctx, tx, item.TenantID, item.ID, "", "failed", "记录不存在或未变更")
				if err := s.fill.UpdateRemediationItem(ctx, tx, item.ID, item.FillValues, toJSON(map[string]any{"error": "记录不存在"}), fill.StatusFailed); err != nil {
					return err
				}
				result.Failed++
				continue
			}

			if err := s.fill.UpdateRemediationItem(ctx, tx, item.ID, item.FillValues, nil, fill.StatusSucceeded); err != nil {
				return err
			}
			if err := s.fill.InsertFillExecutionLog(ctx, tx, item.TenantID, item.ID, "", "succeeded", ""); err != nil {
				return err
			}
			result.Succeeded++
		}

		result.Status = fill.BatchCompleted
		return s.fill.UpdateRemediationBatchStatus(ctx, tx, batchID, fill.BatchCompleted)
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "补救批次不存在")
		}
		return nil, err
	}

	s.writeAudit(ctx, actor, "fill.execute", batchID, "", "success",
		fmt.Sprintf("succeeded=%d failed=%d stale=%d", result.Succeeded, result.Failed, result.Stale))
	s.log.Info("回填执行完成", slog.Int64("batch_id", batchID),
		slog.Int("succeeded", result.Succeeded), slog.Int("failed", result.Failed), slog.Int("stale", result.Stale))
	return result, nil
}

// RecheckResult 是复检结果（03 §6.4）。
type RecheckResult struct {
	RecheckRunID   int64  `json:"recheck_run_id"`
	RunNo          string `json:"run_no"`
	Status         string `json:"status"`
	ResolvedCount  int    `json:"resolved_issue_count"`
	RemainingCount int    `json:"remaining_issue_count"`
	RecheckQcRunID int64  `json:"recheck_qc_run_id"`
}

// isUndefinedTable 判断是否为"表不存在"（PG SQLSTATE 42P01）。
//
// 用途：补救批次生成时若资产尚未产生采集数据，其采集表可能还不存在——
// 这属于业务前置条件不满足，应给出可操作提示而不是笼统的"内部错误"。
func isUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "42P01"
	}
	return false
}

// Recheck 复检：重跑原模板质控 → 对比问题身份 → 结算已解决/剩余（03 §6.4）。
//
// 入参 recheckFn 由调用方注入（复用 QcRunService.RunQc），避免 FillService 依赖 QC 执行细节。
func (s *FillService) Recheck(
	ctx context.Context,
	batchID int64,
	actor Actor,
	recheckFn func(ctx context.Context, templateVersionID, captureBatchID int64, orgUnitIDs []int64, actor Actor) (int64, error),
) (*RecheckResult, error) {
	result := &RecheckResult{}
	runNo := fmt.Sprintf("RC%s-%s", time.Now().Format("20060102150405"), uuid.NewString()[:6])
	result.RunNo = runNo

	// 1) 读取原始问题集合与批次上下文。
	var (
		templateVersionID int64
		captureBatchID    int64
		originalRefs      []fill.IssueRef
		qcRunID           int64
		snapshotID        int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(actor.TenantID), func(tx pgx.Tx) error {
		batch, err := s.fill.FindRemediationBatch(ctx, tx, batchID)
		if err != nil {
			return err
		}
		if batch.TenantID != actor.TenantID {
			return apperr.New(apperr.CodePermissionDenied, "补救批次不属于当前租户")
		}
		qcRunID = batch.QcRunID

		templateID, captureID, err := s.fill.FindQcRunTemplateVersion(ctx, tx, qcRunID)
		if err != nil {
			return err
		}
		templateVersionID, captureBatchID = templateID, captureID

		run, err := s.qc.FindQcRun(ctx, tx, qcRunID)
		if err != nil {
			return err
		}
		snapshotID = run.QcSnapshotID

		refs, err := s.fill.ListIssueRefs(ctx, tx, qcRunID)
		if err != nil {
			return err
		}
		originalRefs = refs
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "补救批次或原质控运行不存在")
		}
		return nil, err
	}

	// 2) 创建复检运行记录（running）。
	if err := database.WithTx(ctx, s.pool, database.TenantScope(actor.TenantID), func(tx pgx.Tx) error {
		created, err := s.fill.InsertRecheckRun(ctx, tx, actor.TenantID, batchID, snapshotID, runNo,
			toJSON(map[string]any{"records": len(originalRefs)}), actor.Username)
		if err != nil {
			return err
		}
		result.RecheckRunID = created
		return nil
	}); err != nil {
		return nil, err
	}

	// 3) 重跑质控（复用 QC 执行链路）。
	recheckQcRunID, err := recheckFn(ctx, templateVersionID, captureBatchID, actor.OrgUnitIDs, actor)
	if err != nil {
		_ = database.WithTx(ctx, s.pool, database.TenantScope(actor.TenantID), func(tx pgx.Tx) error {
			return s.fill.CompleteRecheckRun(ctx, tx, result.RecheckRunID, "failed", 0, len(originalRefs))
		})
		return nil, err
	}
	result.RecheckQcRunID = recheckQcRunID

	// 4) 结算：复检后不再出现的问题身份视为已解决。
	if err := database.WithTx(ctx, s.pool, database.TenantScope(actor.TenantID), func(tx pgx.Tx) error {
		recheckRefs, err := s.fill.ListIssueRefs(ctx, tx, recheckQcRunID)
		if err != nil {
			return err
		}
		outcome := fill.SettleRecheck(originalRefs, recheckRefs)
		if _, err := s.fill.MarkIssuesResolved(ctx, tx, outcome.Resolved, actor.Username); err != nil {
			return err
		}
		result.ResolvedCount = len(outcome.Resolved)
		result.RemainingCount = len(outcome.Remaining)
		result.Status = "completed"
		return s.fill.CompleteRecheckRun(ctx, tx, result.RecheckRunID, "completed",
			result.ResolvedCount, result.RemainingCount)
	}); err != nil {
		return nil, err
	}

	s.writeAudit(ctx, actor, "fill.recheck", batchID, runNo, "success",
		fmt.Sprintf("resolved=%d remaining=%d", result.ResolvedCount, result.RemainingCount))
	s.log.Info("复检结算完成", slog.Int64("batch_id", batchID),
		slog.Int("resolved", result.ResolvedCount), slog.Int("remaining", result.RemainingCount))
	return result, nil
}

// ListBatches 列出补救批次。
func (s *FillService) ListBatches(ctx context.Context, tenantID int64, keyword string, page, pageSize int) ([]repository.RemediationBatch, int64, error) {
	normalizePaging(&page, &pageSize)
	var (
		batches []repository.RemediationBatch
		total   int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, count, err := s.fill.ListRemediationBatches(ctx, tx, tenantID, keyword, page, pageSize)
		if err != nil {
			return err
		}
		batches, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询补救批次失败", err)
	}
	return batches, total, nil
}

// GetBatch 返回批次与其补救项。
func (s *FillService) GetBatch(ctx context.Context, tenantID, batchID int64) (*repository.RemediationBatch, []repository.RemediationItem, error) {
	var (
		batch *repository.RemediationBatch
		items []repository.RemediationItem
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		found, err := s.fill.FindRemediationBatch(ctx, tx, batchID)
		if err != nil {
			return err
		}
		if found.TenantID != tenantID {
			return apperr.New(apperr.CodePermissionDenied, "补救批次不属于当前租户")
		}
		batch = found
		list, err := s.fill.ListRemediationItems(ctx, tx, batchID, "")
		if err != nil {
			return err
		}
		items = list
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, nil, apperr.New(apperr.CodeCommonNotFound, "补救批次不存在")
		}
		return nil, nil, err
	}
	return batch, items, nil
}

// contractFieldsForAsset 返回租户绑定契约的字段集（回填列白名单来源）。
func (s *FillService) contractFieldsForAsset(ctx context.Context, tx pgx.Tx, tenantID int64, assetCode string) ([]contract.Field, error) {
	asset, err := s.assets.FindAssetByCode(ctx, tx, assetCode)
	if err != nil {
		return nil, err
	}
	bound, err := s.assets.FindBoundContract(ctx, tx, tenantID, asset.ID)
	if err != nil {
		return nil, apperr.Newf(apperr.CodeCommonConflict, "资产 %s 没有可用的已发布契约（无法校验回填值）", assetCode)
	}
	return s.assets.ListContractFields(ctx, tx, bound.ID)
}

// buildAssignments 把回填值映射为「物理列名 → 值」（列名必须来自已发布契约）。
func (s *FillService) buildAssignments(ctx context.Context, tx pgx.Tx, tenantID int64, item repository.RemediationItem) (map[string]any, error) {
	fields, err := s.contractFieldsForAsset(ctx, tx, tenantID, item.AssetCode)
	if err != nil {
		return nil, err
	}
	byCode := make(map[string]contract.Field, len(fields))
	byColumn := make(map[string]contract.Field, len(fields))
	for _, field := range fields {
		byCode[field.FieldCode] = field
		byColumn[field.PhysicalColumnName] = field
	}

	assignments := make(map[string]any, len(item.FillValues))
	for key, value := range item.FillValues {
		field, ok := byCode[key]
		if !ok {
			field, ok = byColumn[key]
		}
		if !ok {
			return nil, fmt.Errorf("字段 %s 不在资产 %s 的已发布契约内", key, item.AssetCode)
		}
		assignments[field.PhysicalColumnName] = fmt.Sprintf("%v", value)
	}
	return assignments, nil
}

// writeAudit 写回填审计（复用 audit_logs，11 §4.4）。
func (s *FillService) writeAudit(ctx context.Context, actor Actor, action string, resourceID int64, resourceName, result, detail string) {
	if s.audit == nil {
		return
	}
	tenantID := actor.TenantID
	userID := actor.UserID
	payload := []byte(nil)
	if detail != "" {
		payload, _ = json.Marshal(map[string]string{"detail": detail})
	}
	s.audit.RecordAsync(ctx, repository.AuditEntry{
		TenantID: &tenantID, UserID: &userID, Username: actor.Username,
		Action: action, ResourceType: "remediation_batch", ResourceID: &resourceID,
		ResourceName: resourceName, ActionResult: result,
		RequestIP: actor.RequestIP, RequestUserAgent: actor.UserAgent,
		TraceID: actor.TraceID, RequestPayload: payload,
	})
}

// toJSON 把任意值序列化为可写入 JSONB 的形态（nil 安全）。
func toJSON(value any) any {
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return raw
}
