// 场景菜单仓储（25 §三；迁移 000023）。
//
// 场景菜单由 workflow（docker 侧）上报，平台按租户 + 权限动态展示。
package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SceneMenu 是场景菜单项。
type SceneMenu struct {
	ID             int64
	TenantID       int64
	SceneCode      string
	Title          string
	GroupTitle     string
	Icon           string
	TargetKind     string
	Target         string
	PermissionCode string
	SortOrder      int
	IsEnabled      bool
	Source         string
	// OrgUnitScopeIDs 可见机构范围：空=全租户可见（迁移 000024）。
	OrgUnitScopeIDs []int64
	ReportedAt      time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// UpsertSceneMenu 幂等写入场景菜单（同租户同 scene_code 覆盖）。
//
// 幂等的原因：workflow 可能在部署时上报一次、变更时再报一次；
// 用 upsert 保证不会出现重复菜单，也让"重报"成为安全的运维动作。
func (r *QcConfigRepository) UpsertSceneMenu(ctx context.Context, tx pgx.Tx, menu SceneMenu) (*SceneMenu, error) {
	const query = `
		INSERT INTO scene_menus (tenant_id, scene_code, title, group_title, icon, target_kind,
		                         target, permission_code, sort_order, is_enabled, source, reported_at,
		                         org_unit_scope_ids)
		VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), $6, $7, NULLIF($8, ''), $9, $10,
		        NULLIF($11, ''), NOW(), NULLIF($12, ARRAY[]::bigint[]))
		ON CONFLICT (tenant_id, scene_code) DO UPDATE SET
		    title = EXCLUDED.title, group_title = EXCLUDED.group_title, icon = EXCLUDED.icon,
		    target_kind = EXCLUDED.target_kind, target = EXCLUDED.target,
		    permission_code = EXCLUDED.permission_code, sort_order = EXCLUDED.sort_order,
		    is_enabled = EXCLUDED.is_enabled, source = EXCLUDED.source,
		    org_unit_scope_ids = EXCLUDED.org_unit_scope_ids,
		    reported_at = NOW(), updated_at = NOW()
		RETURNING id, tenant_id, scene_code, title, COALESCE(group_title, ''), COALESCE(icon, ''),
		          target_kind, target, COALESCE(permission_code, ''), sort_order, is_enabled,
		          COALESCE(source, ''), COALESCE(org_unit_scope_ids, ARRAY[]::bigint[]),
		          reported_at, created_at, updated_at`
	var saved SceneMenu
	err := tx.QueryRow(ctx, query, menu.TenantID, menu.SceneCode, menu.Title, menu.GroupTitle,
		menu.Icon, menu.TargetKind, menu.Target, menu.PermissionCode, menu.SortOrder,
		menu.IsEnabled, menu.Source, menu.OrgUnitScopeIDs).Scan(&saved.ID, &saved.TenantID,
		&saved.SceneCode, &saved.Title, &saved.GroupTitle, &saved.Icon, &saved.TargetKind,
		&saved.Target, &saved.PermissionCode, &saved.SortOrder, &saved.IsEnabled, &saved.Source,
		&saved.OrgUnitScopeIDs, &saved.ReportedAt, &saved.CreatedAt, &saved.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("写入场景菜单失败: %w", err)
	}
	return &saved, nil
}

// ListSceneMenus 列出场景菜单（enabledOnly=true 供前端渲染使用）。
func (r *QcConfigRepository) ListSceneMenus(ctx context.Context, tx pgx.Tx, tenantID int64,
	enabledOnly bool) ([]SceneMenu, error) {
	const query = `
		SELECT id, tenant_id, scene_code, title, COALESCE(group_title, ''), COALESCE(icon, ''),
		       target_kind, target, COALESCE(permission_code, ''), sort_order, is_enabled,
		       COALESCE(source, ''), COALESCE(org_unit_scope_ids, ARRAY[]::bigint[]),
		       reported_at, created_at, updated_at
		FROM scene_menus
		WHERE tenant_id = $1 AND ($2 = FALSE OR is_enabled)
		ORDER BY COALESCE(group_title, ''), sort_order, id`
	rows, err := tx.Query(ctx, query, tenantID, enabledOnly)
	if err != nil {
		return nil, fmt.Errorf("查询场景菜单失败: %w", err)
	}
	defer rows.Close()

	items := make([]SceneMenu, 0, 16)
	for rows.Next() {
		var item SceneMenu
		if err := rows.Scan(&item.ID, &item.TenantID, &item.SceneCode, &item.Title, &item.GroupTitle,
			&item.Icon, &item.TargetKind, &item.Target, &item.PermissionCode, &item.SortOrder,
			&item.IsEnabled, &item.Source, &item.OrgUnitScopeIDs, &item.ReportedAt,
			&item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, fmt.Errorf("扫描场景菜单失败: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// DeleteSceneMenu 删除场景菜单（平台侧清理 workflow 已下线的场景）。
func (r *QcConfigRepository) DeleteSceneMenu(ctx context.Context, tx pgx.Tx, tenantID, id int64) error {
	tag, err := tx.Exec(ctx, `DELETE FROM scene_menus WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	if err != nil {
		return fmt.Errorf("删除场景菜单失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
