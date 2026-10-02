// 规则模板类别仓储（25 §三；迁移 000022）。
//
// 类别独立成表的原因：自由文本会产生"居民档案 / 居民健康档案"这类同义异写，
// 导致筛选与统计对不上；独立表还能维护说明、排序与启停。
package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// QcTemplateCategory 是模板类别。
type QcTemplateCategory struct {
	ID          int64
	TenantID    int64
	Code        string
	Name        string
	Description string
	SortOrder   int
	IsEnabled   bool
	CreatedBy   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// ListQcTemplateCategories 列出模板类别（按排序值、id）。
//
// enabledOnly=true 时只返回启用项（供新建/编辑模板的下拉使用）；
// 列表页需要看到停用项故传 false。
func (r *QcConfigRepository) ListQcTemplateCategories(ctx context.Context, tx pgx.Tx,
	tenantID int64, enabledOnly bool) ([]QcTemplateCategory, error) {
	const query = `
		SELECT id, tenant_id, code, name, COALESCE(description, ''), sort_order, is_enabled,
		       COALESCE(created_by, ''), created_at, updated_at
		FROM qc_template_categories
		WHERE tenant_id = $1 AND ($2 = FALSE OR is_enabled)
		ORDER BY sort_order, id`
	rows, err := tx.Query(ctx, query, tenantID, enabledOnly)
	if err != nil {
		return nil, fmt.Errorf("查询模板类别失败: %w", err)
	}
	defer rows.Close()

	items := make([]QcTemplateCategory, 0, 16)
	for rows.Next() {
		var item QcTemplateCategory
		if err := rows.Scan(&item.ID, &item.TenantID, &item.Code, &item.Name, &item.Description,
			&item.SortOrder, &item.IsEnabled, &item.CreatedBy, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, fmt.Errorf("扫描模板类别失败: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// CreateQcTemplateCategory 新建类别（编码冲突返回 ErrConflict）。
func (r *QcConfigRepository) CreateQcTemplateCategory(ctx context.Context, tx pgx.Tx,
	item QcTemplateCategory) (*QcTemplateCategory, error) {
	const query = `
		INSERT INTO qc_template_categories (tenant_id, code, name, description, sort_order, is_enabled, created_by)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, NULLIF($7, ''))
		RETURNING id, tenant_id, code, name, COALESCE(description, ''), sort_order, is_enabled,
		          COALESCE(created_by, ''), created_at, updated_at`
	var created QcTemplateCategory
	err := tx.QueryRow(ctx, query, item.TenantID, item.Code, item.Name, item.Description,
		item.SortOrder, item.IsEnabled, item.CreatedBy).Scan(&created.ID, &created.TenantID,
		&created.Code, &created.Name, &created.Description, &created.SortOrder, &created.IsEnabled,
		&created.CreatedBy, &created.CreatedAt, &created.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("新建模板类别失败: %w", err)
	}
	return &created, nil
}

// UpdateQcTemplateCategory 更新类别（名称/说明/排序/启停；编码不可改，保证引用稳定）。
func (r *QcConfigRepository) UpdateQcTemplateCategory(ctx context.Context, tx pgx.Tx,
	tenantID, id int64, name, description string, sortOrder int, enabled bool) (*QcTemplateCategory, error) {
	const query = `
		UPDATE qc_template_categories
		SET name = $3, description = NULLIF($4, ''), sort_order = $5, is_enabled = $6, updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2
		RETURNING id, tenant_id, code, name, COALESCE(description, ''), sort_order, is_enabled,
		          COALESCE(created_by, ''), created_at, updated_at`
	var updated QcTemplateCategory
	err := tx.QueryRow(ctx, query, id, tenantID, name, description, sortOrder, enabled).Scan(
		&updated.ID, &updated.TenantID, &updated.Code, &updated.Name, &updated.Description,
		&updated.SortOrder, &updated.IsEnabled, &updated.CreatedBy, &updated.CreatedAt, &updated.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("更新模板类别失败: %w", err)
	}
	return &updated, nil
}

// DeleteQcTemplateCategory 删除类别。
//
// 保护：仍被模板引用的类别不允许删除（否则模板上的类别会变成"孤儿文本"），
// 调用方据此提示"请先停用或改掉引用该类别模板的类别"。
func (r *QcConfigRepository) DeleteQcTemplateCategory(ctx context.Context, tx pgx.Tx,
	tenantID, id int64) error {
	var name string
	if err := tx.QueryRow(ctx,
		`SELECT name FROM qc_template_categories WHERE id = $1 AND tenant_id = $2`,
		id, tenantID).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("查询模板类别失败: %w", err)
	}
	var used int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM qc_template_versions WHERE tenant_id = $1 AND category = $2`,
		tenantID, name).Scan(&used); err != nil {
		return fmt.Errorf("统计类别引用失败: %w", err)
	}
	if used > 0 {
		return ErrConflict
	}
	tag, err := tx.Exec(ctx, `DELETE FROM qc_template_categories WHERE id = $1 AND tenant_id = $2`,
		id, tenantID)
	if err != nil {
		return fmt.Errorf("删除模板类别失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
