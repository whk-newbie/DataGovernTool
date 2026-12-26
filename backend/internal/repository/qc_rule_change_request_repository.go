// Package repository 的质控规则变更审批仓储（000026；19 §二、21 §二/§三）。
//
// 状态机：pending → approved（审批通过并已发布） | rejected | cancelled。
// 租户隔离：所有查询都显式带 tenant_id（与 000026 的 RLS 策略双重兜底），
// 避免平台管理员未选目标租户时跨租户读到申请单。
package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// RuleChangeRequest 是规则变更审批申请单（000026）。
type RuleChangeRequest struct {
	ID            int64      `json:"request_id"`
	TenantID      int64      `json:"tenant_id"`
	RuleVersionID int64      `json:"rule_version_id"`
	RuleCode      string     `json:"rule_code"`
	RuleName      string     `json:"rule_name,omitempty"`
	RuleVersion   string     `json:"rule_version,omitempty"`
	Status        string     `json:"status"`
	Reason        string     `json:"reason"`
	SubmittedBy   string     `json:"submitted_by"`
	SubmittedByID *int64     `json:"submitted_by_id,omitempty"`
	SubmittedAt   time.Time  `json:"submitted_at"`
	ReviewedBy    string     `json:"reviewed_by,omitempty"`
	ReviewedByID  *int64     `json:"reviewed_by_id,omitempty"`
	ReviewedAt    *time.Time `json:"reviewed_at,omitempty"`
	ReviewComment string     `json:"review_comment,omitempty"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// RuleChangeRequestFilter 是申请单列表过滤条件。
type RuleChangeRequestFilter struct {
	Status        string
	RuleCode      string
	Keyword       string
	RuleVersionID int64
	// SubmittedBy 非空时只返回该提交人的申请（"我的申请"）。
	SubmittedBy string
	Page        int
	PageSize    int
}

// QcRuleChangeRequestRepository 提供规则变更申请单读写。
type QcRuleChangeRequestRepository struct{}

// NewQcRuleChangeRequestRepository 构造仓储。
func NewQcRuleChangeRequestRepository() *QcRuleChangeRequestRepository {
	return &QcRuleChangeRequestRepository{}
}

const ruleChangeRequestColumns = `
	id, tenant_id, rule_version_id, rule_code, COALESCE(rule_name, ''), COALESCE(rule_version, ''),
	status, reason, submitted_by, submitted_by_id, submitted_at, COALESCE(reviewed_by, ''),
	reviewed_by_id, reviewed_at, COALESCE(review_comment, ''), published_at, created_at, updated_at`

// InsertRuleChangeRequest 新建待审申请（status=pending）。
//
// 同一规则版本已有待审申请时由部分唯一索引 uq_qc_rule_change_requests_pending 拦住，
// 返回 ErrConflict（并发重复提交不会产生两条 pending）。
func (r *QcRuleChangeRequestRepository) InsertRuleChangeRequest(ctx context.Context, tx pgx.Tx,
	item RuleChangeRequest) (*RuleChangeRequest, error) {
	const query = `
		INSERT INTO qc_rule_change_requests
			(tenant_id, rule_version_id, rule_code, rule_name, rule_version, status, reason,
			 submitted_by, submitted_by_id)
		VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), 'pending', $6, $7, $8)
		RETURNING ` + ruleChangeRequestColumns
	created, err := scanRuleChangeRequest(tx.QueryRow(ctx, query, item.TenantID, item.RuleVersionID,
		item.RuleCode, item.RuleName, item.RuleVersion, item.Reason, item.SubmittedBy, item.SubmittedByID))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("创建规则变更申请失败: %w", err)
	}
	return created, nil
}

// FindRuleChangeRequest 按 id 读取（严格租户过滤；不存在返回 ErrNotFound）。
func (r *QcRuleChangeRequestRepository) FindRuleChangeRequest(ctx context.Context, tx pgx.Tx,
	tenantID, requestID int64) (*RuleChangeRequest, error) {
	const query = `SELECT ` + ruleChangeRequestColumns + `
		FROM qc_rule_change_requests WHERE id = $1 AND tenant_id = $2`
	item, err := scanRuleChangeRequest(tx.QueryRow(ctx, query, requestID, tenantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询规则变更申请失败: %w", err)
	}
	return item, nil
}

// FindRuleChangeRequestForUpdate 读取并锁定申请单行（审批/驳回/撤回事务内使用）。
func (r *QcRuleChangeRequestRepository) FindRuleChangeRequestForUpdate(ctx context.Context, tx pgx.Tx,
	tenantID, requestID int64) (*RuleChangeRequest, error) {
	const query = `SELECT ` + ruleChangeRequestColumns + `
		FROM qc_rule_change_requests WHERE id = $1 AND tenant_id = $2 FOR UPDATE`
	item, err := scanRuleChangeRequest(tx.QueryRow(ctx, query, requestID, tenantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("锁定规则变更申请失败: %w", err)
	}
	return item, nil
}

// FindPendingRuleChangeRequest 读取某规则版本当前的待审申请（不存在返回 ErrNotFound）。
func (r *QcRuleChangeRequestRepository) FindPendingRuleChangeRequest(ctx context.Context, tx pgx.Tx,
	tenantID, ruleVersionID int64) (*RuleChangeRequest, error) {
	const query = `SELECT ` + ruleChangeRequestColumns + `
		FROM qc_rule_change_requests
		WHERE tenant_id = $1 AND rule_version_id = $2 AND status = 'pending'`
	item, err := scanRuleChangeRequest(tx.QueryRow(ctx, query, tenantID, ruleVersionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询待审规则变更申请失败: %w", err)
	}
	return item, nil
}

// ListRuleChangeRequests 分页查询申请单（pending 优先，其次按提交时间倒序）。
func (r *QcRuleChangeRequestRepository) ListRuleChangeRequests(ctx context.Context, tx pgx.Tx,
	tenantID int64, filter RuleChangeRequestFilter) ([]RuleChangeRequest, int64, error) {
	const condition = `
		WHERE tenant_id = $1
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR rule_code = $3)
		  AND ($4 = '' OR rule_code ILIKE '%' || $4 || '%' OR COALESCE(rule_name, '') ILIKE '%' || $4 || '%')
		  AND ($5 = 0 OR rule_version_id = $5)
		  AND ($6 = '' OR submitted_by = $6)`
	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM qc_rule_change_requests`+condition,
		tenantID, filter.Status, filter.RuleCode, filter.Keyword, filter.RuleVersionID,
		filter.SubmittedBy).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计规则变更申请失败: %w", err)
	}
	const query = `SELECT ` + ruleChangeRequestColumns + ` FROM qc_rule_change_requests` + condition + `
		ORDER BY CASE WHEN status = 'pending' THEN 0 ELSE 1 END, created_at DESC, id DESC
		LIMIT $7 OFFSET $8`
	rows, err := tx.Query(ctx, query, tenantID, filter.Status, filter.RuleCode, filter.Keyword,
		filter.RuleVersionID, filter.SubmittedBy, filter.PageSize, (filter.Page-1)*filter.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询规则变更申请失败: %w", err)
	}
	defer rows.Close()

	list := make([]RuleChangeRequest, 0, filter.PageSize)
	for rows.Next() {
		item, err := scanRuleChangeRequest(rows)
		if err != nil {
			return nil, 0, err
		}
		list = append(list, *item)
	}
	return list, total, rows.Err()
}

// LatestRuleChangeRequestsByVersions 返回每个规则版本最新的一条申请（规则页批量展示审批状态）。
func (r *QcRuleChangeRequestRepository) LatestRuleChangeRequestsByVersions(ctx context.Context, tx pgx.Tx,
	tenantID int64, versionIDs []int64) ([]RuleChangeRequest, error) {
	const query = `
		SELECT DISTINCT ON (rule_version_id) ` + ruleChangeRequestColumns + `
		FROM qc_rule_change_requests
		WHERE tenant_id = $1 AND rule_version_id = ANY($2)
		ORDER BY rule_version_id, created_at DESC, id DESC`
	rows, err := tx.Query(ctx, query, tenantID, versionIDs)
	if err != nil {
		return nil, fmt.Errorf("查询规则变更申请状态失败: %w", err)
	}
	defer rows.Close()

	list := make([]RuleChangeRequest, 0, len(versionIDs))
	for rows.Next() {
		item, err := scanRuleChangeRequest(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *item)
	}
	return list, rows.Err()
}

// DecideRuleChangeRequest 审批决策（仅 pending 可决策；重复决策返回 ErrConflict）。
//
// status 只允许 approved / rejected；approved 时同时落 published_at（发布闸口已通过）。
func (r *QcRuleChangeRequestRepository) DecideRuleChangeRequest(ctx context.Context, tx pgx.Tx,
	tenantID, requestID int64, status, reviewer string, reviewerID *int64,
	comment string) (*RuleChangeRequest, error) {
	const query = `
		UPDATE qc_rule_change_requests
		SET status = $3::varchar(20), reviewed_by = NULLIF($4, ''), reviewed_by_id = $5,
		    review_comment = NULLIF($6, ''), reviewed_at = NOW(),
		    published_at = CASE WHEN $3::varchar(20) = 'approved' THEN NOW() ELSE NULL END,
		    updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2 AND status = 'pending'
		RETURNING ` + ruleChangeRequestColumns
	updated, err := scanRuleChangeRequest(tx.QueryRow(ctx, query, requestID, tenantID, status,
		reviewer, reviewerID, comment))
	if errors.Is(err, pgx.ErrNoRows) {
		if _, findErr := r.FindRuleChangeRequest(ctx, tx, tenantID, requestID); findErr == nil {
			return nil, ErrConflict
		}
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("更新规则变更申请失败: %w", err)
	}
	return updated, nil
}

// CancelRuleChangeRequest 撤回待审申请（仅 pending；归属校验在 service 层完成）。
func (r *QcRuleChangeRequestRepository) CancelRuleChangeRequest(ctx context.Context, tx pgx.Tx,
	tenantID, requestID int64) (*RuleChangeRequest, error) {
	const query = `
		UPDATE qc_rule_change_requests
		SET status = 'cancelled', updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2 AND status = 'pending'
		RETURNING ` + ruleChangeRequestColumns
	updated, err := scanRuleChangeRequest(tx.QueryRow(ctx, query, requestID, tenantID))
	if errors.Is(err, pgx.ErrNoRows) {
		if _, findErr := r.FindRuleChangeRequest(ctx, tx, tenantID, requestID); findErr == nil {
			return nil, ErrConflict
		}
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("撤回规则变更申请失败: %w", err)
	}
	return updated, nil
}

// scanRuleChangeRequest 扫描一行申请单。
func scanRuleChangeRequest(row pgx.Row) (*RuleChangeRequest, error) {
	var item RuleChangeRequest
	if err := row.Scan(&item.ID, &item.TenantID, &item.RuleVersionID, &item.RuleCode, &item.RuleName,
		&item.RuleVersion, &item.Status, &item.Reason, &item.SubmittedBy, &item.SubmittedByID,
		&item.SubmittedAt, &item.ReviewedBy, &item.ReviewedByID, &item.ReviewedAt,
		&item.ReviewComment, &item.PublishedAt, &item.CreatedAt, &item.UpdatedAt); err != nil {
		return nil, err
	}
	return &item, nil
}
