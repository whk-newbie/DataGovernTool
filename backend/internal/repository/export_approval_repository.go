// Package repository 的导出审批仓储（20 §4.2）。
//
// 状态机：pending → approved | rejected | expired | cancelled。
// 租户隔离由 RLS 保证（000014 迁移对 export_approvals 调用 app_apply_tenant_rls）。
package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ExportApproval 是导出审批记录（20 §4.2：提交人/审批人/范围/级别清单/原因/状态/时间）。
type ExportApproval struct {
	ID              int64          `json:"approval_id"`
	TenantID        int64          `json:"tenant_id"`
	Requester       string         `json:"requester"`
	ResourceType    string         `json:"resource_type"`
	ResourceID      *int64         `json:"resource_id,omitempty"`
	ResourceName    string         `json:"resource_name,omitempty"`
	Scope           map[string]any `json:"scope"`
	SensitiveLevels []string       `json:"sensitive_levels"`
	MaskPolicy      string         `json:"mask_policy"`
	Reason          string         `json:"reason,omitempty"`
	Status          string         `json:"status"`
	Approver        string         `json:"approver,omitempty"`
	DecisionComment string         `json:"decision_comment,omitempty"`
	ArtifactID      *int64         `json:"artifact_id,omitempty"`
	ExpiresAt       time.Time      `json:"expires_at"`
	DecidedAt       *time.Time     `json:"decided_at,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

// ExportApprovalRepository 提供导出审批读写。
type ExportApprovalRepository struct{}

// NewExportApprovalRepository 构造仓储。
func NewExportApprovalRepository() *ExportApprovalRepository { return &ExportApprovalRepository{} }

const exportApprovalColumns = `
	id, tenant_id, requester, resource_type, resource_id, COALESCE(resource_name, ''),
	COALESCE(scope, '{}'::jsonb), COALESCE(sensitive_levels, '{}'), mask_policy, COALESCE(reason, ''),
	status, COALESCE(approver, ''), COALESCE(decision_comment, ''), artifact_id, expires_at, decided_at,
	created_at, updated_at`

// InsertExportApproval 新建审批申请（初始 pending）。
func (r *ExportApprovalRepository) InsertExportApproval(ctx context.Context, tx pgx.Tx, item ExportApproval) (*ExportApproval, error) {
	scopeJSON, err := json.Marshal(item.Scope)
	if err != nil {
		return nil, fmt.Errorf("序列化导出范围失败: %w", err)
	}
	const query = `
		INSERT INTO export_approvals
			(tenant_id, requester, resource_type, resource_id, resource_name, scope, sensitive_levels,
			 mask_policy, reason, status, expires_at)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6::jsonb, $7, $8, NULLIF($9, ''), 'pending', $10)
		RETURNING ` + exportApprovalColumns
	created, err := scanExportApproval(tx.QueryRow(ctx, query, item.TenantID, item.Requester, item.ResourceType,
		item.ResourceID, item.ResourceName, string(scopeJSON), item.SensitiveLevels, item.MaskPolicy,
		item.Reason, item.ExpiresAt))
	if err != nil {
		return nil, fmt.Errorf("创建导出审批失败: %w", err)
	}
	return created, nil
}

// FindExportApproval 按 id 读取（不存在返回 ErrNotFound）。
func (r *ExportApprovalRepository) FindExportApproval(ctx context.Context, tx pgx.Tx, approvalID int64) (*ExportApproval, error) {
	const query = `SELECT ` + exportApprovalColumns + ` FROM export_approvals WHERE id = $1`
	item, err := scanExportApproval(tx.QueryRow(ctx, query, approvalID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return item, nil
}

// ListExportApprovals 查询审批列表。
//
// requester 非空时只返回该提交人的申请（"我的申请"）；为空表示全部（调用方须具备审批权限）。
func (r *ExportApprovalRepository) ListExportApprovals(ctx context.Context, tx pgx.Tx, status, requester string,
	page, pageSize int) ([]ExportApproval, int64, error) {
	const condition = `
		WHERE ($1 = '' OR status = $1)
		  AND ($2 = '' OR requester = $2)`
	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM export_approvals`+condition, status, requester).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计导出审批失败: %w", err)
	}
	const query = `SELECT ` + exportApprovalColumns + ` FROM export_approvals` + condition + `
		ORDER BY CASE WHEN status = 'pending' THEN 0 ELSE 1 END, created_at DESC, id DESC
		LIMIT $3 OFFSET $4`
	rows, err := tx.Query(ctx, query, status, requester, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询导出审批失败: %w", err)
	}
	defer rows.Close()

	list := make([]ExportApproval, 0, pageSize)
	for rows.Next() {
		item, err := scanExportApproval(rows)
		if err != nil {
			return nil, 0, err
		}
		list = append(list, *item)
	}
	return list, total, rows.Err()
}

// DecideExportApproval 审批（仅 pending 可决策；并发重复决策时返回 ErrConflict）。
func (r *ExportApprovalRepository) DecideExportApproval(ctx context.Context, tx pgx.Tx, approvalID int64,
	status, approver, comment string, artifactID *int64) (*ExportApproval, error) {
	const query = `
		UPDATE export_approvals
		SET status = $2, approver = NULLIF($3, ''), decision_comment = NULLIF($4, ''),
		    artifact_id = COALESCE($5, artifact_id), decided_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND status = 'pending'
		RETURNING ` + exportApprovalColumns
	updated, err := scanExportApproval(tx.QueryRow(ctx, query, approvalID, status, approver, comment, artifactID))
	if errors.Is(err, pgx.ErrNoRows) {
		// 区分"不存在"与"状态不允许"：先查一次给出准确原因。
		if _, findErr := r.FindExportApproval(ctx, tx, approvalID); findErr == nil {
			return nil, ErrConflict
		}
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("更新导出审批失败: %w", err)
	}
	return updated, nil
}

// CancelExportApproval 提交人撤回自己的待审申请（仅 pending 且本人）。
func (r *ExportApprovalRepository) CancelExportApproval(ctx context.Context, tx pgx.Tx, approvalID int64,
	requester string) (*ExportApproval, error) {
	const query = `
		UPDATE export_approvals
		SET status = 'cancelled', decided_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND status = 'pending' AND requester = $2
		RETURNING ` + exportApprovalColumns
	updated, err := scanExportApproval(tx.QueryRow(ctx, query, approvalID, requester))
	if errors.Is(err, pgx.ErrNoRows) {
		if _, findErr := r.FindExportApproval(ctx, tx, approvalID); findErr == nil {
			return nil, ErrConflict
		}
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("撤回导出审批失败: %w", err)
	}
	return updated, nil
}

// ExpireExportApprovals 把超期未审的申请批量置为 expired（20 §4.2：72h 未审批自动拒绝）。
//
// 实现说明：采用**惰性过期**（列表/详情读取前调用），不引入额外定时任务；
// 因此不存在"到点未跑任务导致状态滞后"的风险，代价是首次读取时才会落库。
func (r *ExportApprovalRepository) ExpireExportApprovals(ctx context.Context, tx pgx.Tx) (int64, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE export_approvals
		SET status = 'expired', decided_at = NOW(), updated_at = NOW()
		WHERE status = 'pending' AND expires_at < NOW()`)
	if err != nil {
		return 0, fmt.Errorf("过期导出审批失败: %w", err)
	}
	return tag.RowsAffected(), nil
}

// scanExportApproval 扫描一行审批记录。
func scanExportApproval(row pgx.Row) (*ExportApproval, error) {
	var (
		item      ExportApproval
		scopeRaw  []byte
		levels    []string
		expiresAt time.Time
		decidedAt *time.Time
		createdAt time.Time
		updatedAt time.Time
	)
	if err := row.Scan(&item.ID, &item.TenantID, &item.Requester, &item.ResourceType, &item.ResourceID,
		&item.ResourceName, &scopeRaw, &levels, &item.MaskPolicy, &item.Reason, &item.Status,
		&item.Approver, &item.DecisionComment, &item.ArtifactID, &expiresAt, &decidedAt,
		&createdAt, &updatedAt); err != nil {
		return nil, err
	}
	item.ExpiresAt = expiresAt
	item.DecidedAt = decidedAt
	item.CreatedAt = createdAt
	item.UpdatedAt = updatedAt
	item.SensitiveLevels = levels
	if item.SensitiveLevels == nil {
		item.SensitiveLevels = []string{}
	}
	if len(scopeRaw) > 0 {
		if err := json.Unmarshal(scopeRaw, &item.Scope); err != nil {
			return nil, fmt.Errorf("解析导出范围失败: %w", err)
		}
	}
	if item.Scope == nil {
		item.Scope = map[string]any{}
	}
	return &item, nil
}
