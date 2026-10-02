// 回填上传队列仓储（03 §6；迁移 000020）。
//
// 队列模型照参考实现 `dangan_fill_task_queue`：整行 JSONB 入队 → worker 按状态领取 →
// 成功后写采集行的回填列，失败记录 last_error 并可重试。
package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// FillUploadRow 是队列中的一行上传数据。
type FillUploadRow struct {
	ID        int64
	TenantID  int64
	BatchID   int64
	QcRunID   int64
	BatchName string
	RowNo     int
	RowData   map[string]any
	Status    string
	LockedBy  string
	LastError string
}

// EnqueueFillUploads 批量入队（上传接口只负责入队，**不阻塞在逐行写入上**）。
//
// 返回入队行数；同一批次重复上传不做去重（回填允许补传/重传，
// 由 worker 按行覆盖写入，重复行不会产生重复数据）。
func (r *FillRepository) EnqueueFillUploads(ctx context.Context, tx pgx.Tx, tenantID, batchID, qcRunID int64,
	batchName, createdBy string, rows []map[string]any) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	inserted := 0
	for index, row := range rows {
		tag, err := tx.Exec(ctx, `
			INSERT INTO fill_upload_queue
				(tenant_id, capture_batch_id, qc_run_id, batch_name, row_data, row_no, status, created_by)
			VALUES ($1, NULLIF($2, 0), NULLIF($3, 0), NULLIF($4, ''), $5::jsonb, $6, 'pending', NULLIF($7, ''))`,
			tenantID, batchID, qcRunID, batchName, row, index+1, createdBy)
		if err != nil {
			return inserted, fmt.Errorf("回填数据入队失败（第 %d 行）: %w", index+1, err)
		}
		inserted += int(tag.RowsAffected())
	}
	return inserted, nil
}

// ClaimFillUploads 领取待处理行（worker 并发安全：FOR UPDATE SKIP LOCKED）。
//
// staleSeconds 用于**超时重领**：processing 超过该时长仍未被标记完成，
// 视为 worker 异常退出，重新交回队列（否则这些行会永远卡在 processing）。
func (r *FillRepository) ClaimFillUploads(ctx context.Context, tx pgx.Tx, worker string,
	limit, staleSeconds int) ([]FillUploadRow, error) {
	if limit <= 0 {
		limit = 100
	}
	const query = `
		UPDATE fill_upload_queue SET status = 'processing', locked_by = $1, locked_at = NOW(),
		       updated_at = NOW()
		WHERE id IN (
		    SELECT id FROM fill_upload_queue
		    WHERE status = 'pending'
		       OR (status = 'processing' AND locked_at < NOW() - make_interval(secs => $2))
		    ORDER BY id
		    LIMIT $3
		    FOR UPDATE SKIP LOCKED
		)
		RETURNING id, tenant_id, COALESCE(capture_batch_id, 0), COALESCE(qc_run_id, 0),
		          COALESCE(batch_name, ''), row_no, row_data, status, COALESCE(locked_by, ''),
		          COALESCE(last_error, '')`
	rows, err := tx.Query(ctx, query, worker, staleSeconds, limit)
	if err != nil {
		return nil, fmt.Errorf("领取回填队列失败: %w", err)
	}
	defer rows.Close()

	items := make([]FillUploadRow, 0, limit)
	for rows.Next() {
		var item FillUploadRow
		if err := rows.Scan(&item.ID, &item.TenantID, &item.BatchID, &item.QcRunID, &item.BatchName,
			&item.RowNo, &item.RowData, &item.Status, &item.LockedBy, &item.LastError); err != nil {
			return nil, fmt.Errorf("扫描回填队列失败: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// FinishFillUpload 标记队列行处理结果（成功/失败都落库，失败带原因）。
func (r *FillRepository) FinishFillUpload(ctx context.Context, tx pgx.Tx, id int64, err error) error {
	status := "completed"
	message := ""
	if err != nil {
		status = "failed"
		message = err.Error()
		if len(message) > 1000 {
			message = message[:1000]
		}
	}
	tag, execErr := tx.Exec(ctx, `
		UPDATE fill_upload_queue SET status = $2, last_error = NULLIF($3, ''), finished_at = NOW(),
		       updated_at = NOW()
		WHERE id = $1`, id, status, message)
	if execErr != nil {
		return fmt.Errorf("更新回填队列状态失败: %w", execErr)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// FillQueueStats 是队列统计（运维与界面展示"还剩多少行没处理"）。
type FillQueueStats struct {
	Pending    int64
	Processing int64
	Completed  int64
	Failed     int64
}

// CountFillQueue 统计队列状态分布。
func (r *FillRepository) CountFillQueue(ctx context.Context, tx pgx.Tx, tenantID, batchID int64) (FillQueueStats, error) {
	var stats FillQueueStats
	const query = `
		SELECT
		    COUNT(*) FILTER (WHERE status = 'pending'),
		    COUNT(*) FILTER (WHERE status = 'processing'),
		    COUNT(*) FILTER (WHERE status = 'completed'),
		    COUNT(*) FILTER (WHERE status = 'failed')
		FROM fill_upload_queue
		WHERE tenant_id = $1 AND ($2 = 0 OR capture_batch_id = $2)`
	err := tx.QueryRow(ctx, query, tenantID, batchID).Scan(&stats.Pending, &stats.Processing,
		&stats.Completed, &stats.Failed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return FillQueueStats{}, fmt.Errorf("统计回填队列失败: %w", err)
	}
	return stats, nil
}
