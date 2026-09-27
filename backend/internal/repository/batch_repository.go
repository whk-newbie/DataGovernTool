package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
)

// BatchRepository 访问采集批次及其资产/任务统计（18 §3.2、25 §3.2）。
//
// 语义说明：批次状态机为 draft → capturing → capture_completed → sealing → sealed（+ failed），
// 封存（seal）表示"该批次数据已排空并冻结"，之后方可发起质控快照（18 §3.2 第 [3] 步）。
type BatchRepository struct{}

// NewBatchRepository 构造仓储。
func NewBatchRepository() *BatchRepository { return &BatchRepository{} }

// CaptureBatchView 是采集批次读取视图（含资产数与任务统计）。
type CaptureBatchView struct {
	ID                 int64
	TenantID           int64
	OrgUnitID          *int64
	BusinessBatchID    *int64
	CaptureBatchNo     string
	Name               string
	ScopeDefinition    map[string]any
	SourceSystems      []string
	Status             string
	StartedAt          *time.Time
	CaptureCompletedAt *time.Time
	SealedAt           *time.Time
	SealedBy           string
	CreatedBy          string
	CreatedAt          time.Time
	UpdatedAt          time.Time
	// AssetCount 为批次绑定的资产数（capture_batch_assets）。
	AssetCount int
	// TaskStats 为按状态分组的任务数（task_queue）。
	TaskStats map[string]int
	// QcRunCount 为该批次已发起的质控运行数（qc_runs）。
	QcRunCount int
}

// OutstandingTasks 返回未达终态（pending/leased）的任务数——封存闸口依据（18 §3.2）。
func (v CaptureBatchView) OutstandingTasks() int {
	return v.TaskStats["pending"] + v.TaskStats["leased"]
}

// CaptureBatchFilter 是批次列表过滤条件。
type CaptureBatchFilter struct {
	Status  string
	Keyword string
	// OrgUnitIDs 为机构数据范围（19 §4.2：nil=全租户，空切片=无范围）。
	OrgUnitIDs []int64
	Page       int
	PageSize   int
}

// captureBatchColumns 是批次查询列（列表/详情共用，保证口径一致）。
//
// 可空列一律 COALESCE 后扫描：真实数据里 created_by 等列可能为 NULL（实测缺陷：
// 容器库存在 NULL created_by 的行，扫描进 *string 直接 500；集成测试的种子数据都带值，
// 因此只有在真实数据上才暴露），避免"有没有值"影响接口可用性。
//
// 统计用子查询一次取回，避免逐行 N+1：
//   - asset_count：批次绑定资产数；
//   - task_stats：任务状态聚合（jsonb_object_agg 生成 {status: count}）；
//   - qc_run_count：该批次已发起的质控运行数。
const captureBatchColumns = `
	b.id, b.tenant_id, b.org_unit_id, b.business_batch_id, b.capture_batch_no, b.name,
	b.scope_definition, b.source_systems, b.status, b.started_at, b.capture_completed_at,
	b.sealed_at, COALESCE(b.created_by, ''), b.created_at, b.updated_at,
	(SELECT COUNT(*) FROM capture_batch_assets cba WHERE cba.capture_batch_id = b.id),
	COALESCE((
	    SELECT jsonb_object_agg(t.status, t.count) FROM (
	        SELECT status, COUNT(*) AS count FROM task_queue
	        WHERE capture_batch_id = b.id GROUP BY status
	    ) t
	), '{}'::jsonb),
	-- 质控运行经快照关联到批次（qc_runs 无 capture_batch_id，02 §5.7/5.9）。
	(SELECT COUNT(*) FROM qc_runs r
	   JOIN qc_snapshots s ON s.id = r.qc_snapshot_id
	  WHERE s.capture_batch_id = b.id)`

// scanCaptureBatch 扫描批次行（列表与详情共用）。
func scanCaptureBatch(row pgx.Row) (CaptureBatchView, error) {
	var batch CaptureBatchView
	var taskStats map[string]int
	err := row.Scan(&batch.ID, &batch.TenantID, &batch.OrgUnitID, &batch.BusinessBatchID,
		&batch.CaptureBatchNo, &batch.Name, &batch.ScopeDefinition, &batch.SourceSystems,
		&batch.Status, &batch.StartedAt, &batch.CaptureCompletedAt, &batch.SealedAt,
		&batch.CreatedBy, &batch.CreatedAt, &batch.UpdatedAt, &batch.AssetCount, &taskStats,
		&batch.QcRunCount)
	if err == pgx.ErrNoRows {
		return CaptureBatchView{}, ErrNotFound
	}
	if err != nil {
		return CaptureBatchView{}, fmt.Errorf("查询采集批次失败: %w", err)
	}
	batch.TaskStats = taskStats
	if batch.TaskStats == nil {
		batch.TaskStats = map[string]int{}
	}
	return batch, nil
}

// ListCaptureBatches 分页查询采集批次（按机构数据范围裁剪，24 §七 fail-closed）。
func (r *BatchRepository) ListCaptureBatches(ctx context.Context, tx pgx.Tx, tenantID int64, filter CaptureBatchFilter) ([]CaptureBatchView, int64, error) {
	// 机构数据范围（19 §4.2，三态语义，务必与"全租户展开"配合使用）：
	//   - nil（平台管理员）：不过滤；
	//   - 空切片：显式无范围 → 拒绝全部（fail-closed，不放大权限）；
	//   - 非空：机构在范围内，**或**批次为租户级（org_unit_id IS NULL，不限机构）。
	// 最后一条很重要：租户级批次不隶属于任何机构，若按"机构等于列表值"过滤会把它整体藏起来
	//（实测缺陷：造出的租户级批次在租户管理员会话下查不到）。
	const where = `
		WHERE b.tenant_id = $1
		  AND ($2 = '' OR b.status = $2)
		  AND ($3 = '' OR b.capture_batch_no ILIKE '%' || $3 || '%' OR b.name ILIKE '%' || $3 || '%')
		  AND (
		      $4::bigint[] IS NULL
		      OR (cardinality($4) > 0 AND (b.org_unit_id IS NULL OR b.org_unit_id = ANY($4)))
		  )`

	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM capture_batches b`+where,
		tenantID, filter.Status, filter.Keyword, filter.OrgUnitIDs).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计采集批次失败: %w", err)
	}

	rows, err := tx.Query(ctx, `SELECT `+captureBatchColumns+` FROM capture_batches b`+where+`
		ORDER BY b.id DESC LIMIT $5 OFFSET $6`,
		tenantID, filter.Status, filter.Keyword, filter.OrgUnitIDs,
		filter.PageSize, (filter.Page-1)*filter.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询采集批次失败: %w", err)
	}
	defer rows.Close()

	batches := make([]CaptureBatchView, 0, filter.PageSize)
	for rows.Next() {
		batch, err := scanCaptureBatch(rows)
		if err != nil {
			return nil, 0, err
		}
		batches = append(batches, batch)
	}
	return batches, total, rows.Err()
}

// FindCaptureBatch 读取单个采集批次（含租户与机构范围校验）。
func (r *BatchRepository) FindCaptureBatch(ctx context.Context, tx pgx.Tx, tenantID, batchID int64, orgUnitIDs []int64) (*CaptureBatchView, error) {
	const where = `
		WHERE b.tenant_id = $1 AND b.id = $2
		  AND (
		      $3::bigint[] IS NULL
		      OR (cardinality($3) > 0 AND (b.org_unit_id IS NULL OR b.org_unit_id = ANY($3)))
		  )`
	batch, err := scanCaptureBatch(tx.QueryRow(ctx, `SELECT `+captureBatchColumns+` FROM capture_batches b`+where,
		tenantID, batchID, orgUnitIDs))
	if err != nil {
		return nil, err
	}
	return &batch, nil
}

// BatchAssetView 是批次资产执行情况（capture_batch_assets）。
type BatchAssetView struct {
	ID                  int64
	AssetID             int64
	AssetCode           string
	RequiredForQC       bool
	ExpectedTaskCount   int
	SucceededTaskCount  int
	FailedTaskCount     int
	CapturedRecordCount int
	Status              string
}

// ListBatchAssets 读取批次的资产业务执行情况（含资产编码）。
func (r *BatchRepository) ListBatchAssets(ctx context.Context, tx pgx.Tx, batchID int64) ([]BatchAssetView, error) {
	const query = `
		SELECT cba.id, cba.asset_id, COALESCE(da.code, ''), COALESCE(cba.required_for_qc, FALSE),
		       COALESCE(cba.expected_task_count, 0), COALESCE(cba.succeeded_task_count, 0),
		       COALESCE(cba.failed_task_count, 0), COALESCE(cba.captured_record_count, 0),
		       COALESCE(cba.status, '')
		FROM capture_batch_assets cba
		LEFT JOIN data_assets da ON da.id = cba.asset_id
		WHERE cba.capture_batch_id = $1
		ORDER BY da.code`
	rows, err := tx.Query(ctx, query, batchID)
	if err != nil {
		return nil, fmt.Errorf("查询批次资产失败: %w", err)
	}
	defer rows.Close()

	assets := make([]BatchAssetView, 0, 8)
	for rows.Next() {
		var asset BatchAssetView
		if err := rows.Scan(&asset.ID, &asset.AssetID, &asset.AssetCode, &asset.RequiredForQC,
			&asset.ExpectedTaskCount, &asset.SucceededTaskCount, &asset.FailedTaskCount,
			&asset.CapturedRecordCount, &asset.Status); err != nil {
			return nil, fmt.Errorf("扫描批次资产失败: %w", err)
		}
		assets = append(assets, asset)
	}
	return assets, rows.Err()
}

// SealCaptureBatch 封存批次（capture_completed → sealed，18 §3.2）。
//
// 仅允许从 capture_completed / sealing 迁移，并要求批次内任务全部到达终态（由 service 校验）。
func (r *BatchRepository) SealCaptureBatch(ctx context.Context, tx pgx.Tx, batchID int64, actor string) error {
	const query = `
		UPDATE capture_batches
		SET status = 'sealed', sealed_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND status IN ('capture_completed', 'sealing')`
	tag, err := tx.Exec(ctx, query, batchID)
	if err != nil {
		return fmt.Errorf("封存批次失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(apperr.CodeCommonConflict, "批次状态不允许封存（需为 capture_completed）")
	}
	return nil
}

// UnsealCaptureBatch 解封批次（sealed → capture_completed，18 反向操作，用于补采/修正）。
func (r *BatchRepository) UnsealCaptureBatch(ctx context.Context, tx pgx.Tx, batchID int64, actor string) error {
	const query = `
		UPDATE capture_batches
		SET status = 'capture_completed', sealed_at = NULL, updated_at = NOW()
		WHERE id = $1 AND status = 'sealed'`
	tag, err := tx.Exec(ctx, query, batchID)
	if err != nil {
		return fmt.Errorf("解封批次失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(apperr.CodeCommonConflict, "批次状态不允许解封（需为 sealed）")
	}
	return nil
}
