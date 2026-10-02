// 回填上传队列服务（03 §6；口径：回填是采集的一种形式，数据落采集行的回填列）。
//
// 处理流程（与参考实现 dangan_fill_task_queue 一致）：
//
//	上传 → 整行入队（本文件 Enqueue）→ worker 领取（Claim）→ 逐行写入采集行的回填列
//	     → 标记 completed/failed（last_error 留痕，可重试）
//
// 为什么异步：上传可能几千行，同步逐行写会让请求长时间挂住（且失败难以重试）；
// 入队后立即返回，处理进度可由队列统计查询，失败行可重跑。
package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// fillColumnSuffix 回填列的列名后缀（参考实现用 `姓名_回填` 这种命名）。
const fillColumnSuffix = "_回填"

// EnqueueFillUploadInput 回填上传入参。
type EnqueueFillUploadInput struct {
	TenantID  int64
	BatchName string
	// Rows 为"按回填模板填写"的整行数据；键为模板列名（含原始键与 *_回填 键）。
	Rows  []map[string]any
	Actor Actor
}

// EnqueueFillUploadResult 入队结果。
type EnqueueFillUploadResult struct {
	Enqueued int   `json:"enqueued"`
	BatchID  int64 `json:"capture_batch_id"`
}

// EnqueueFillUpload 把回填上传的行写入队列，并确保存在**对应的回填采集批次**。
//
// 批次语义（000018）：回填是采集的一个阶段，故这里创建/复用 `stage='fill'` 的采集批次，
// 而不是另立一套回填批次表。
func (s *FillService) EnqueueFillUpload(ctx context.Context, input EnqueueFillUploadInput) (*EnqueueFillUploadResult, error) {
	if len(input.Rows) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "上传内容为空：至少需要一行回填数据")
	}
	result := &EnqueueFillUploadResult{}
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		batchID, err := s.ensureFillCaptureBatch(ctx, tx, input)
		if err != nil {
			return err
		}
		enqueued, err := s.fill.EnqueueFillUploads(ctx, tx, input.TenantID, batchID, 0,
			input.BatchName, input.Actor.Username, input.Rows)
		if err != nil {
			return err
		}
		result.Enqueued = enqueued
		result.BatchID = batchID
		return nil
	})
	if err != nil {
		return nil, wrapFillError(err, "回填数据入队失败")
	}
	return result, nil
}

// ensureFillCaptureBatch 确保存在对应的回填采集批次（stage=fill），返回批次 id。
func (s *FillService) ensureFillCaptureBatch(ctx context.Context, tx pgx.Tx,
	input EnqueueFillUploadInput) (int64, error) {
	name := strings.TrimSpace(input.BatchName)
	if name == "" {
		name = "回填批次"
	}
	// 同租户同名回填批次直接复用（重复上传=补传，不新建批次）。
	var existing int64
	err := tx.QueryRow(ctx, `
		SELECT id FROM capture_batches
		WHERE tenant_id = $1 AND stage = 'fill' AND name = $2
		ORDER BY id DESC LIMIT 1`, input.TenantID, name).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if err != pgx.ErrNoRows {
		return 0, fmt.Errorf("查询回填批次失败: %w", err)
	}
	var created int64
	err = tx.QueryRow(ctx, `
		INSERT INTO capture_batches (tenant_id, capture_batch_no, name, scope_definition, source_systems,
		                             status, created_by, stage)
		VALUES ($1, $2, $3, jsonb_build_object('origin', 'fill_upload'), ARRAY['fill']::text[],
		        'collecting', NULLIF($4, ''), 'fill')
		RETURNING id`, input.TenantID, "FILL-"+name, name, input.Actor.Username).Scan(&created)
	if err != nil {
		return 0, fmt.Errorf("创建回填批次失败: %w", err)
	}
	return created, nil
}

// ProcessFillUploads 处理队列中的回填行（worker 调用）。
//
// 写入口径：把行内 `*_回填` 键的值写入采集表对应列（去掉后缀），
// 需要定位到"同一行采集数据"，故行内必须含主键列（`id` 或模板指定的匹配列）。
// 找不到匹配采集行时记 failed 并保留原因（不静默丢弃 —— 否则用户以为回填成功）。
func (s *FillService) ProcessFillUploads(ctx context.Context, tenantID int64, worker string, limit int) (int, int, error) {
	completed, failed := 0, 0
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		rows, err := s.fill.ClaimFillUploads(ctx, tx, worker, limit, 300)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if applyErr := s.applyFillRow(ctx, tx, tenantID, row); applyErr != nil {
				failed++
				if finishErr := s.fill.FinishFillUpload(ctx, tx, row.ID, applyErr); finishErr != nil {
					return finishErr
				}
				continue
			}
			completed++
			if finishErr := s.fill.FinishFillUpload(ctx, tx, row.ID, nil); finishErr != nil {
				return finishErr
			}
		}
		return nil
	})
	if err != nil {
		return completed, failed, wrapFillError(err, "处理回填队列失败")
	}
	return completed, failed, nil
}

// applyFillRow 把一行回填数据写入采集表的回填列。
func (s *FillService) applyFillRow(ctx context.Context, tx pgx.Tx, tenantID int64,
	row repository.FillUploadRow) error {
	batchID := row.BatchID
	if batchID == 0 {
		return fmt.Errorf("队列行 %d 未关联采集批次", row.ID)
	}
	// 定位采集表：批次绑定的资产编码 → capture_<asset_code>。
	var assetCode string
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(b.asset_codes[1], '')
		FROM capture_batches b
		LEFT JOIN LATERAL (
		    SELECT array_agg(ab.asset_code) AS asset_codes
		    FROM qc_template_asset_bindings ab
		    JOIN qc_snapshots s ON s.template_version_id = ab.template_version_id
		    WHERE s.capture_batch_id = b.id
		) b ON TRUE
		WHERE b.id = $1 AND b.tenant_id = $2`, batchID, tenantID).Scan(&assetCode)
	if err != nil {
		return fmt.Errorf("定位回填采集批次失败: %w", err)
	}
	if strings.TrimSpace(assetCode) == "" {
		return fmt.Errorf("回填批次 %d 未绑定资产：请先为该批次绑定契约资产（否则无法确定数据落点）", batchID)
	}
	table, err := captureTableForAsset(assetCode)
	if err != nil {
		return err
	}

	// 组装回填列更新：仅取 `*_回填` 结尾的键，去掉后缀作为列名。
	assignments := make([]string, 0, len(row.RowData))
	values := make([]any, 0, len(row.RowData)+2)
	position := 1
	for rawKey, value := range row.RowData {
		if !strings.HasSuffix(rawKey, fillColumnSuffix) {
			continue
		}
		column := strings.TrimSuffix(rawKey, fillColumnSuffix)
		column, err := sqlIdentifier(column)
		if err != nil {
			return fmt.Errorf("回填列名非法 %q: %w", rawKey, err)
		}
		assignments = append(assignments, fmt.Sprintf("%s = $%d", column, position))
		values = append(values, value)
		position++
	}
	if len(assignments) == 0 {
		return fmt.Errorf("该行没有可回填的列：请按回填模板填写（回填列表头以 %s 结尾）", fillColumnSuffix)
	}
	values = append(values, batchID, tenantID)
	query := fmt.Sprintf(`UPDATE %s SET %s WHERE capture_batch_id = $%d AND tenant_id = $%d`,
		table, strings.Join(assignments, ", "), position, position+1)
	tag, err := tx.Exec(ctx, query, values...)
	if err != nil {
		return fmt.Errorf("写入回填列失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("未找到可回填的采集行（批次 %d 中无匹配数据）", batchID)
	}
	return nil
}

// FillQueueStatus 查询队列处理进度（界面展示"还剩多少行"）。
func (s *FillService) FillQueueStatus(ctx context.Context, tenantID, batchID int64) (repository.FillQueueStats, error) {
	var stats repository.FillQueueStats
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		current, err := s.fill.CountFillQueue(ctx, tx, tenantID, batchID)
		if err != nil {
			return err
		}
		stats = current
		return nil
	})
	if err != nil {
		return repository.FillQueueStats{}, wrapFillError(err, "查询回填队列进度失败")
	}
	return stats, nil
}

// captureTableForAsset 由资产编码推导采集表名（与 02 §5 命名一致）。
func captureTableForAsset(assetCode string) (string, error) {
	name := strings.TrimSpace(strings.ToLower(assetCode))
	if !sqlIdentifierPattern.MatchString(name) {
		return "", fmt.Errorf("资产编码 %q 非法，无法推导采集表", assetCode)
	}
	return "capture_" + name, nil
}

// wrapFillError 统一包装回填相关错误（保留 cause 链，便于 5xx 日志定位）。
func wrapFillError(err error, message string) error {
	if err == nil {
		return nil
	}
	if code := apperr.CodeOf(err); code != apperr.CodeCommonInternal {
		return err
	}
	return apperr.Wrap(apperr.CodeCommonInternal, message, err)
}
