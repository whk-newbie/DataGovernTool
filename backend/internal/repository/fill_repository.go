package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/fill"
)

// FillRepository 访问回填（补救）相关表（03 §6）。
type FillRepository struct{}

// NewFillRepository 构造仓储。
func NewFillRepository() *FillRepository { return &FillRepository{} }

// RemediationIssue 是待补救的 QC 问题（含记录定位信息）。
type RemediationIssue struct {
	IssueID         int64
	AssetCode       string
	RecordID        int64
	NaturalKey      string
	RuleVersionID   int64
	FieldCode       string
	FieldValue      string
	Severity        string
	ErrorMessage    string
	RemediationRule string
}

// ListOpenIssuesForRemediation 取指定 QC 运行下可补救的未处理问题。
//
// 口径：status='open' 且 remediation_strategy ∈ (manual_review, fill_candidate, auto_fix)。
func (r *FillRepository) ListOpenIssuesForRemediation(ctx context.Context, tx pgx.Tx, tenantID, qcRunID int64, limit int) ([]RemediationIssue, error) {
	const query = `
		SELECT id, asset_code, record_id, COALESCE(natural_key_value, ''), COALESCE(rule_version_id, 0),
		       COALESCE(field_code, ''), COALESCE(field_value, ''), COALESCE(severity, ''),
		       COALESCE(error_message, ''), COALESCE(remediation_strategy, '')
		FROM qc_issues
		WHERE tenant_id = $1 AND qc_run_id = $2 AND status = 'open'
		  AND COALESCE(remediation_strategy, 'manual_review') IN ('manual_review', 'fill_candidate', 'auto_fix')
		ORDER BY id
		LIMIT $3`
	rows, err := tx.Query(ctx, query, tenantID, qcRunID, limit)
	if err != nil {
		return nil, fmt.Errorf("查询待补救问题失败: %w", err)
	}
	defer rows.Close()

	issues := make([]RemediationIssue, 0, limit)
	for rows.Next() {
		var issue RemediationIssue
		if err := rows.Scan(&issue.IssueID, &issue.AssetCode, &issue.RecordID, &issue.NaturalKey,
			&issue.RuleVersionID, &issue.FieldCode, &issue.FieldValue, &issue.Severity,
			&issue.ErrorMessage, &issue.RemediationRule); err != nil {
			return nil, fmt.Errorf("扫描待补救问题失败: %w", err)
		}
		issues = append(issues, issue)
	}
	return issues, rows.Err()
}

// FindQcRunTemplateVersion 返回 QC 运行对应的模板版本（复检复用同一模板）。
func (r *FillRepository) FindQcRunTemplateVersion(ctx context.Context, tx pgx.Tx, qcRunID int64) (int64, int64, error) {
	const query = `
		SELECT s.template_version_id, s.capture_batch_id
		FROM qc_runs r JOIN qc_snapshots s ON s.id = r.qc_snapshot_id
		WHERE r.id = $1`
	var templateVersionID, captureBatchID int64
	err := tx.QueryRow(ctx, query, qcRunID).Scan(&templateVersionID, &captureBatchID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, ErrNotFound
	}
	if err != nil {
		return 0, 0, fmt.Errorf("查询 QC 运行快照失败: %w", err)
	}
	return templateVersionID, captureBatchID, nil
}

// InsertRemediationBatch 创建补救批次。
func (r *FillRepository) InsertRemediationBatch(ctx context.Context, tx pgx.Tx, tenantID int64, orgUnitID *int64, qcRunID int64, batchNo, name, actor string) (int64, error) {
	const query = `
		INSERT INTO remediation_batches (tenant_id, org_unit_id, qc_run_id, batch_no, name, status, created_by)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), 'draft', NULLIF($6, ''))
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, orgUnitID, qcRunID, batchNo, name, actor).Scan(&id); err != nil {
		if isUniqueViolation(err) {
			return 0, ErrConflict
		}
		return 0, fmt.Errorf("创建补救批次失败: %w", err)
	}
	return id, nil
}

// InsertRemediationItem 创建补救项。
func (r *FillRepository) InsertRemediationItem(ctx context.Context, tx pgx.Tx, item RemediationItemRow) (int64, error) {
	const query = `
		INSERT INTO remediation_items (tenant_id, remediation_batch_id, qc_issue_id, asset_code,
		    source_record_id, source_version, natural_key_value, original_values, status)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''), $8, 'pending')
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, item.TenantID, item.BatchID, item.QcIssueID, item.AssetCode,
		item.SourceRecordID, item.SourceVersion, item.NaturalKey, item.OriginalValues).Scan(&id); err != nil {
		return 0, fmt.Errorf("创建补救项失败: %w", err)
	}
	return id, nil
}

// RemediationItemRow 是补救项写入参数。
type RemediationItemRow struct {
	TenantID       int64
	BatchID        int64
	QcIssueID      int64
	AssetCode      string
	SourceRecordID string
	SourceVersion  string
	NaturalKey     string
	OriginalValues map[string]any
}

// RemediationItem 是补救项读取视图。
type RemediationItem struct {
	ID               int64
	TenantID         int64
	BatchID          int64
	QcIssueID        int64
	AssetCode        string
	SourceRecordID   string
	SourceVersion    string
	NaturalKey       string
	OriginalValues   map[string]any
	FillValues       map[string]any
	ValidationErrors []map[string]any
	Status           string
	FilledAt         *time.Time
}

// ListRemediationItems 返回批次下的补救项（可按状态过滤）。
func (r *FillRepository) ListRemediationItems(ctx context.Context, tx pgx.Tx, batchID int64, status string) ([]RemediationItem, error) {
	const query = `
		SELECT id, tenant_id, remediation_batch_id, qc_issue_id, asset_code, source_record_id,
		       COALESCE(source_version, ''), COALESCE(natural_key_value, ''), original_values,
		       fill_values, validation_errors, status, filled_at
		FROM remediation_items
		WHERE remediation_batch_id = $1 AND ($2 = '' OR status = $2)
		ORDER BY id`
	rows, err := tx.Query(ctx, query, batchID, status)
	if err != nil {
		return nil, fmt.Errorf("查询补救项失败: %w", err)
	}
	defer rows.Close()

	items := make([]RemediationItem, 0, 16)
	for rows.Next() {
		var item RemediationItem
		if err := rows.Scan(&item.ID, &item.TenantID, &item.BatchID, &item.QcIssueID, &item.AssetCode,
			&item.SourceRecordID, &item.SourceVersion, &item.NaturalKey, &item.OriginalValues,
			&item.FillValues, &item.ValidationErrors, &item.Status, &item.FilledAt); err != nil {
			return nil, fmt.Errorf("扫描补救项失败: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// FindRemediationItem 按主键读取补救项。
func (r *FillRepository) FindRemediationItem(ctx context.Context, tx pgx.Tx, itemID int64) (*RemediationItem, error) {
	const query = `
		SELECT id, tenant_id, remediation_batch_id, qc_issue_id, asset_code, source_record_id,
		       COALESCE(source_version, ''), COALESCE(natural_key_value, ''), original_values,
		       fill_values, validation_errors, status, filled_at
		FROM remediation_items WHERE id = $1`
	var item RemediationItem
	err := tx.QueryRow(ctx, query, itemID).Scan(&item.ID, &item.TenantID, &item.BatchID, &item.QcIssueID,
		&item.AssetCode, &item.SourceRecordID, &item.SourceVersion, &item.NaturalKey,
		&item.OriginalValues, &item.FillValues, &item.ValidationErrors, &item.Status, &item.FilledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询补救项失败: %w", err)
	}
	return &item, nil
}

// UpdateRemediationItem 更新补救项的回填值、校验错误与状态。
func (r *FillRepository) UpdateRemediationItem(ctx context.Context, tx pgx.Tx, itemID int64, fillValues any, validationErrors any, status string) error {
	const query = `
		UPDATE remediation_items
		SET fill_values = $2, validation_errors = $3, status = $4::varchar,
		    filled_at = CASE WHEN $4::text = 'succeeded' THEN NOW() ELSE filled_at END,
		    updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, itemID, fillValues, validationErrors, status); err != nil {
		return fmt.Errorf("更新补救项失败: %w", err)
	}
	return nil
}

// UpdateRemediationBatchStatus 更新补救批次状态。
func (r *FillRepository) UpdateRemediationBatchStatus(ctx context.Context, tx pgx.Tx, batchID int64, status string) error {
	const query = `
		UPDATE remediation_batches
		SET status = $2::varchar,
		    exported_at = CASE WHEN $2::text = 'exported' THEN NOW() ELSE exported_at END,
		    uploaded_at = CASE WHEN $2::text = 'uploaded' THEN NOW() ELSE uploaded_at END,
		    updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, batchID, status); err != nil {
		return fmt.Errorf("更新补救批次状态失败: %w", err)
	}
	return nil
}

// FindRemediationBatch 读取补救批次。
func (r *FillRepository) FindRemediationBatch(ctx context.Context, tx pgx.Tx, batchID int64) (*RemediationBatch, error) {
	const query = `
		SELECT id, tenant_id, qc_run_id, batch_no, COALESCE(name, ''), status,
		       COALESCE(created_by, ''), created_at, updated_at
		FROM remediation_batches WHERE id = $1`
	var batch RemediationBatch
	err := tx.QueryRow(ctx, query, batchID).Scan(&batch.ID, &batch.TenantID, &batch.QcRunID,
		&batch.BatchNo, &batch.Name, &batch.Status, &batch.CreatedBy, &batch.CreatedAt, &batch.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询补救批次失败: %w", err)
	}
	return &batch, nil
}

// RemediationBatch 是补救批次读取视图。
type RemediationBatch struct {
	ID        int64
	TenantID  int64
	QcRunID   int64
	BatchNo   string
	Name      string
	Status    string
	CreatedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ListRemediationBatches 列出补救批次。
func (r *FillRepository) ListRemediationBatches(ctx context.Context, tx pgx.Tx, tenantID int64, keyword string, page, pageSize int) ([]RemediationBatch, int64, error) {
	// keyword 支持批次名 / 批次号 / QC 运行 ID 模糊匹配。
	// 说明：界面此前是"只过滤当前页"的前端筛选，跨页检索会漏结果（看起来能用、实际不完整），
	// 故改为服务端筛选：条件进 SQL，分页与总数一致。
	const filter = `
		WHERE tenant_id = $1
		  AND ($2 = '' OR COALESCE(name, '') ILIKE '%' || $2 || '%'
		       OR batch_no ILIKE '%' || $2 || '%'
		       OR qc_run_id::text LIKE '%' || $2 || '%')`
	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM remediation_batches`+filter, tenantID, keyword).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计补救批次失败: %w", err)
	}

	const query = `
		SELECT id, tenant_id, qc_run_id, batch_no, COALESCE(name, ''), status,
		       COALESCE(created_by, ''), created_at, updated_at
		FROM remediation_batches` + filter + `
		ORDER BY id DESC LIMIT $3 OFFSET $4`
	rows, err := tx.Query(ctx, query, tenantID, keyword, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询补救批次失败: %w", err)
	}
	defer rows.Close()

	batches := make([]RemediationBatch, 0, pageSize)
	for rows.Next() {
		var batch RemediationBatch
		if err := rows.Scan(&batch.ID, &batch.TenantID, &batch.QcRunID, &batch.BatchNo, &batch.Name,
			&batch.Status, &batch.CreatedBy, &batch.CreatedAt, &batch.UpdatedAt); err != nil {
			return nil, 0, fmt.Errorf("扫描补救批次失败: %w", err)
		}
		batches = append(batches, batch)
	}
	return batches, total, rows.Err()
}

// InsertFillExecutionLog 写回填执行日志（03 §6.5）。
func (r *FillRepository) InsertFillExecutionLog(ctx context.Context, tx pgx.Tx, tenantID, itemID int64, executionNo, status, errorMessage string) error {
	const query = `
		INSERT INTO fill_execution_logs (tenant_id, remediation_item_id, execution_no, status, error_message, executed_at)
		VALUES ($1, $2, NULLIF($3, ''), $4, NULLIF($5, ''), NOW())`
	if _, err := tx.Exec(ctx, query, tenantID, itemID, executionNo, status, errorMessage); err != nil {
		return fmt.Errorf("写入回填执行日志失败: %w", err)
	}
	return nil
}

// InsertRecheckRun 创建复检运行（03 §6.4）。
func (r *FillRepository) InsertRecheckRun(ctx context.Context, tx pgx.Tx, tenantID, batchID, snapshotID int64, runNo string, scope any, actor string) (int64, error) {
	const query = `
		INSERT INTO recheck_runs (tenant_id, remediation_batch_id, qc_snapshot_id, run_no, scope_definition, status, started_at, created_by)
		VALUES ($1, $2, $3, $4, $5, 'running', NOW(), NULLIF($6, ''))
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, batchID, snapshotID, runNo, scope, actor).Scan(&id); err != nil {
		return 0, fmt.Errorf("创建复检运行失败: %w", err)
	}
	return id, nil
}

// CompleteRecheckRun 结算复检结果。
func (r *FillRepository) CompleteRecheckRun(ctx context.Context, tx pgx.Tx, recheckID int64, status string, resolved, remaining int) error {
	const query = `
		UPDATE recheck_runs
		SET status = $2::varchar, completed_at = NOW(),
		    resolved_issue_count = $3, remaining_issue_count = $4, updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, recheckID, status, resolved, remaining); err != nil {
		return fmt.Errorf("结算复检运行失败: %w", err)
	}
	return nil
}

// MarkIssuesResolved 把已修复的问题标记为 resolved（03 §6.4）。
func (r *FillRepository) MarkIssuesResolved(ctx context.Context, tx pgx.Tx, issueIDs []int64, actor string) (int, error) {
	if len(issueIDs) == 0 {
		return 0, nil
	}
	const query = `
		UPDATE qc_issues
		SET status = 'resolved', resolved_at = NOW(), resolved_by = NULLIF($2, ''), updated_at = NOW()
		WHERE id = ANY($1) AND status = 'open'`
	tag, err := tx.Exec(ctx, query, issueIDs, actor)
	if err != nil {
		return 0, fmt.Errorf("标记问题已解决失败: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// CaptureRowSnapshot 是采集行的最小快照（原始值 + 版本 + 内容哈希）。
type CaptureRowSnapshot struct {
	RecordID        int64
	ContractVersion string
	ContentHash     string
	Values          map[string]any
}

// FindCaptureRow 读取采集行快照（stale 检测与 original_values 用）。
func (r *FillRepository) FindCaptureRow(ctx context.Context, tx pgx.Tx, table string, recordID int64) (*CaptureRowSnapshot, error) {
	query := fmt.Sprintf(`SELECT to_jsonb(t) FROM %s t WHERE id = $1`, pgx.Identifier{table}.Sanitize())
	var raw map[string]any
	err := tx.QueryRow(ctx, query, recordID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("读取采集行失败: %w", err)
	}

	snapshot := &CaptureRowSnapshot{RecordID: recordID, Values: raw}
	snapshot.ContractVersion = fmt.Sprintf("%v", raw["data_contract_version"])
	if hash, ok := raw["content_hash"]; ok && hash != nil {
		snapshot.ContentHash = fmt.Sprintf("%v", hash)
	}
	return snapshot, nil
}

// ApplyFillValues 把回填值写入采集表（仅更新契约字段，列名由调用方校验）。
func (r *FillRepository) ApplyFillValues(ctx context.Context, tx pgx.Tx, table string, recordID int64, assignments map[string]any) (int, error) {
	if len(assignments) == 0 {
		return 0, nil
	}
	columns := make([]string, 0, len(assignments))
	values := make([]any, 0, len(assignments)+1)
	index := 1
	for column, value := range assignments {
		if err := validateColumnName(column); err != nil {
			return 0, err
		}
		columns = append(columns, fmt.Sprintf(`"%s" = $%d`, column, index))
		values = append(values, value)
		index++
	}
	values = append(values, recordID)

	query := fmt.Sprintf(`UPDATE %s SET %s, updated_at = NOW() WHERE id = $%d`,
		pgx.Identifier{table}.Sanitize(), joinStrings(columns, ", "), index)
	tag, err := tx.Exec(ctx, query, values...)
	if err != nil {
		return 0, fmt.Errorf("回填写入失败: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// ListIssueRefs 返回指定运行的问题身份引用（复检结算用）。
func (r *FillRepository) ListIssueRefs(ctx context.Context, tx pgx.Tx, qcRunID int64) ([]fill.IssueRef, error) {
	const query = `
		SELECT id, COALESCE(rule_version_id, 0), asset_code, record_id
		FROM qc_issues WHERE qc_run_id = $1 AND status = 'open'`
	rows, err := tx.Query(ctx, query, qcRunID)
	if err != nil {
		return nil, fmt.Errorf("查询问题身份失败: %w", err)
	}
	defer rows.Close()

	refs := make([]fill.IssueRef, 0, 16)
	for rows.Next() {
		var ref fill.IssueRef
		if err := rows.Scan(&ref.IssueID, &ref.RuleVersionID, &ref.AssetCode, &ref.RecordID); err != nil {
			return nil, fmt.Errorf("扫描问题身份失败: %w", err)
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// joinStrings 简单拼接（避免引入 strings 的额外导入噪音）。
func joinStrings(values []string, sep string) string {
	result := ""
	for index, value := range values {
		if index > 0 {
			result += sep
		}
		result += value
	}
	return result
}

// validateColumnName 校验列名（防注入；列名来自已发布契约，此处为防御纵深）。
func validateColumnName(column string) error {
	if column == "" || len(column) > 63 {
		return fmt.Errorf("列名非法: %q", column)
	}
	for index, ch := range column {
		isLower := ch >= 'a' && ch <= 'z'
		isUpper := ch >= 'A' && ch <= 'Z'
		isDigit := ch >= '0' && ch <= '9'
		if isLower || ch == '_' || (index > 0 && (isUpper || isDigit)) {
			continue
		}
		return fmt.Errorf("列名含非法字符: %q", column)
	}
	return nil
}
