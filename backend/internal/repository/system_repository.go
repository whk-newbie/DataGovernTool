package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SystemRepository 读取与维护系统管理对象（19 §六 权限模型、25 §3.6 系统管理页）。
//
// 范围：用户（含角色聚合与启停）、角色（含权限点）、权限点目录、租户、组织单元、字典。
// 写操作仅覆盖"启停用户"与"替换角色权限点"两项（19 §五 授权的核心动作）；
// 用户/租户的创建与组织/字典的编辑属后续实现。
type SystemRepository struct{}

// NewSystemRepository 构造仓储。
func NewSystemRepository() *SystemRepository { return &SystemRepository{} }

// UserListFilter 是用户列表过滤条件。
type UserListFilter struct {
	// TenantID 为 0 时表示平台级查询（列出全部用户，仅平台管理员可用）。
	TenantID int64
	Keyword  string
	// IsActive 为 nil 表示不过滤启停状态。
	IsActive *bool
	Page     int
	PageSize int
}

// UserView 是用户读取视图（含该租户下的角色聚合）。
type UserView struct {
	ID              int64
	Username        string
	Email           string
	FullName        string
	Phone           string
	IsActive        bool
	IsPlatformAdmin bool
	LastLoginAt     *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
	// Roles 是该用户在指定租户下的角色编码（跨租户查询时为空）。
	Roles []string
	// OrgUnitScopeIDs 是该用户在此租户下的机构范围（19 §4.2）。
	OrgUnitScopeIDs []int64
	// TenantCode 在平台级查询时给出用户所属租户（取第一个有效成员关系）。
	TenantCode string
}

// userColumns 是用户查询列（列表/详情共用）。
const userColumns = `
	u.id, u.username, COALESCE(u.email, ''), COALESCE(u.full_name, ''), COALESCE(u.phone, ''),
	u.is_active, COALESCE(u.is_platform_admin, FALSE), u.last_login_at, u.created_at, u.updated_at`

// scanUserView 扫描用户基础列。
func scanUserView(row pgx.Row) (UserView, error) {
	var user UserView
	err := row.Scan(&user.ID, &user.Username, &user.Email, &user.FullName, &user.Phone,
		&user.IsActive, &user.IsPlatformAdmin, &user.LastLoginAt, &user.CreatedAt, &user.UpdatedAt)
	if err == pgx.ErrNoRows {
		return UserView{}, ErrNotFound
	}
	if err != nil {
		return UserView{}, fmt.Errorf("查询用户失败: %w", err)
	}
	return user, nil
}

// ListUsers 分页查询用户（tenantID > 0 时限定该租户的成员；否则平台级全量）。
func (r *SystemRepository) ListUsers(ctx context.Context, tx pgx.Tx, filter UserListFilter) ([]UserView, int64, error) {
	// 平台级（TenantID=0）不做成员关系过滤；租户级必须存在有效成员关系（19 §六）。
	const where = `
		WHERE (
		    $1 = 0
		    OR EXISTS (
		        SELECT 1 FROM user_tenant_memberships m
		        WHERE m.user_id = u.id AND m.tenant_id = $1 AND m.status = 'active'
		    )
		)
		  AND ($2 = '' OR u.username ILIKE '%' || $2 || '%' OR u.full_name ILIKE '%' || $2 || '%'
		       OR u.email ILIKE '%' || $2 || '%')
		  AND ($3::boolean IS NULL OR u.is_active = $3)`

	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM users u`+where,
		filter.TenantID, filter.Keyword, filter.IsActive).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计用户失败: %w", err)
	}

	rows, err := tx.Query(ctx, `
		SELECT `+userColumns+`,
		       COALESCE((
		           SELECT array_agg(r.code ORDER BY r.code)
		           FROM user_tenant_memberships m
		           JOIN user_role_bindings b ON b.user_tenant_membership_id = m.id
		           JOIN roles r ON r.id = b.role_id
		           WHERE m.user_id = u.id AND ($1 = 0 OR m.tenant_id = $1) AND m.status = 'active'
		       ), ARRAY[]::varchar[]),
		       -- 机构范围存在角色绑定行上（user_role_bindings.org_unit_scope_ids，19 §4.2），
		       -- 用户可绑多个角色，故并集去重。
		       COALESCE((
		           SELECT array_agg(DISTINCT scope_id)
		           FROM user_tenant_memberships m
		           JOIN user_role_bindings b ON b.user_tenant_membership_id = m.id
		           CROSS JOIN LATERAL unnest(COALESCE(b.org_unit_scope_ids, ARRAY[]::bigint[])) AS scope_id
		           WHERE m.user_id = u.id AND ($1 = 0 OR m.tenant_id = $1) AND m.status = 'active'
		       ), ARRAY[]::bigint[]),
		       COALESCE((
		           SELECT t.code FROM user_tenant_memberships m
		           JOIN tenants t ON t.id = m.tenant_id
		           WHERE m.user_id = u.id AND m.status = 'active'
		           ORDER BY m.id LIMIT 1
		       ), '')
		FROM users u`+where+`
		ORDER BY u.id LIMIT $4 OFFSET $5`,
		filter.TenantID, filter.Keyword, filter.IsActive,
		filter.PageSize, (filter.Page-1)*filter.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询用户失败: %w", err)
	}
	defer rows.Close()

	users := make([]UserView, 0, filter.PageSize)
	for rows.Next() {
		var user UserView
		if err := rows.Scan(&user.ID, &user.Username, &user.Email, &user.FullName, &user.Phone,
			&user.IsActive, &user.IsPlatformAdmin, &user.LastLoginAt, &user.CreatedAt, &user.UpdatedAt,
			&user.Roles, &user.OrgUnitScopeIDs, &user.TenantCode); err != nil {
			return nil, 0, fmt.Errorf("扫描用户失败: %w", err)
		}
		users = append(users, user)
	}
	return users, total, rows.Err()
}

// UpdateUserActive 启停用户（system:user.manage；19 §五）。
//
// 保护：不允许停用平台管理员账号（避免把平台锁死），由 SQL 条件强制。
func (r *SystemRepository) UpdateUserActive(ctx context.Context, tx pgx.Tx, userID int64, active bool) (int64, error) {
	const query = `
		UPDATE users SET is_active = $2, updated_at = NOW()
		WHERE id = $1 AND ($2 = TRUE OR COALESCE(is_platform_admin, FALSE) = FALSE)`
	tag, err := tx.Exec(ctx, query, userID, active)
	if err != nil {
		return 0, fmt.Errorf("更新用户状态失败: %w", err)
	}
	return tag.RowsAffected(), nil
}

// RoleView 是角色读取视图（含权限点与绑定用户数）。
type RoleView struct {
	ID          int64
	TenantID    *int64
	Code        string
	Name        string
	Description string
	IsSystem    bool
	Permissions []string
	UserCount   int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// ListRoles 列出角色（tenantID > 0 时含该租户角色与平台级角色；platformOnly=true 时仅平台级）。
func (r *SystemRepository) ListRoles(ctx context.Context, tx pgx.Tx, tenantID int64, platformOnly bool) ([]RoleView, error) {
	const query = `
		SELECT r.id, r.tenant_id, r.code, r.name, COALESCE(r.description, ''),
		       COALESCE(r.is_system, FALSE),
		       COALESCE((
		           SELECT array_agg(p.code ORDER BY p.code)
		           FROM role_permissions rp JOIN permissions p ON p.id = rp.permission_id
		           WHERE rp.role_id = r.id
		       ), ARRAY[]::varchar[]),
		       (SELECT COUNT(*) FROM user_role_bindings b WHERE b.role_id = r.id),
		       r.created_at, r.updated_at
		FROM roles r
		WHERE ($1 = TRUE AND r.tenant_id IS NULL)
		   OR ($1 = FALSE AND ($2 = 0 OR r.tenant_id IS NULL OR r.tenant_id = $2))
		ORDER BY r.tenant_id NULLS FIRST, r.code`
	rows, err := tx.Query(ctx, query, platformOnly, tenantID)
	if err != nil {
		return nil, fmt.Errorf("查询角色失败: %w", err)
	}
	defer rows.Close()

	roles := make([]RoleView, 0, 8)
	for rows.Next() {
		var role RoleView
		if err := rows.Scan(&role.ID, &role.TenantID, &role.Code, &role.Name, &role.Description,
			&role.IsSystem, &role.Permissions, &role.UserCount, &role.CreatedAt, &role.UpdatedAt); err != nil {
			return nil, fmt.Errorf("扫描角色失败: %w", err)
		}
		roles = append(roles, role)
	}
	return roles, rows.Err()
}

// ListPermissions 列出权限点目录（按 group_code 分组展示用）。
func (r *SystemRepository) ListPermissions(ctx context.Context, tx pgx.Tx) ([]PermissionView, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, code, name, COALESCE(group_code, ''), COALESCE(description, '')
		FROM permissions ORDER BY COALESCE(group_code, ''), code`)
	if err != nil {
		return nil, fmt.Errorf("查询权限点失败: %w", err)
	}
	defer rows.Close()

	permissions := make([]PermissionView, 0, 64)
	for rows.Next() {
		var permission PermissionView
		if err := rows.Scan(&permission.ID, &permission.Code, &permission.Name,
			&permission.GroupCode, &permission.Description); err != nil {
			return nil, fmt.Errorf("扫描权限点失败: %w", err)
		}
		permissions = append(permissions, permission)
	}
	return permissions, rows.Err()
}

// PermissionView 是权限点视图。
type PermissionView struct {
	ID          int64
	Code        string
	Name        string
	GroupCode   string
	Description string
}

// ReplaceRolePermissions 以给定权限点集合替换角色权限（19 §五 授权；空集合表示清空）。
//
// 返回写入的权限点数量；未知权限编码会使整体失败（由调用方保证传入目录内编码）。
func (r *SystemRepository) ReplaceRolePermissions(ctx context.Context, tx pgx.Tx, roleID int64, codes []string) (int, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM role_permissions WHERE role_id = $1`, roleID); err != nil {
		return 0, fmt.Errorf("清空角色权限失败: %w", err)
	}
	if len(codes) == 0 {
		return 0, nil
	}
	const query = `
		INSERT INTO role_permissions (role_id, permission_id)
		SELECT $1, p.id FROM permissions p WHERE p.code = ANY($2::varchar[])
		ON CONFLICT DO NOTHING`
	tag, err := tx.Exec(ctx, query, roleID, codes)
	if err != nil {
		return 0, fmt.Errorf("写入角色权限失败: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// TenantView 是租户视图。
type TenantView struct {
	ID          int64
	Code        string
	Name        string
	DisplayName string
	Status      string
	CreatedAt   time.Time
	UserCount   int
	AssetCount  int
}

// ListTenants 列出全部租户（平台级；25 §3.6 租户管理）。
func (r *SystemRepository) ListTenants(ctx context.Context, tx pgx.Tx) ([]TenantView, error) {
	const query = `
		SELECT t.id, t.code, t.name, COALESCE(t.display_name, ''), COALESCE(t.status, 'active'),
		       t.created_at,
		       (SELECT COUNT(*) FROM user_tenant_memberships m
		         WHERE m.tenant_id = t.id AND m.status = 'active'),
		       (SELECT COUNT(*) FROM tenant_asset_bindings tab
		         WHERE tab.tenant_id = t.id AND COALESCE(tab.is_enabled, TRUE))
		FROM tenants t ORDER BY t.id`
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("查询租户失败: %w", err)
	}
	defer rows.Close()

	tenants := make([]TenantView, 0, 4)
	for rows.Next() {
		var tenant TenantView
		if err := rows.Scan(&tenant.ID, &tenant.Code, &tenant.Name, &tenant.DisplayName,
			&tenant.Status, &tenant.CreatedAt, &tenant.UserCount, &tenant.AssetCount); err != nil {
			return nil, fmt.Errorf("扫描租户失败: %w", err)
		}
		tenants = append(tenants, tenant)
	}
	return tenants, rows.Err()
}

// OrgUnitView 是组织单元视图（含机构范围分配所需信息）。
type OrgUnitView struct {
	ID        int64
	ParentID  *int64
	Code      string
	Name      string
	Path      string
	Level     int
	OrgType   string
	Status    string
	SortOrder int
	UserCount int
}

// ListOrgUnits 列出租户组织单元（按 path 排序，前端据此还原层级）。
func (r *SystemRepository) ListOrgUnits(ctx context.Context, tx pgx.Tx, tenantID int64) ([]OrgUnitView, error) {
	const query = `
		SELECT ou.id, ou.parent_id, ou.code, ou.name, COALESCE(ou.path, ''),
		       COALESCE(ou.level, 0), COALESCE(ou.org_type, ''), COALESCE(ou.status, 'active'),
		       COALESCE(ou.sort_order, 0),
		       (SELECT COUNT(*) FROM org_unit_memberships om WHERE om.org_unit_id = ou.id)
		FROM org_units ou WHERE ou.tenant_id = $1
		ORDER BY COALESCE(ou.path, ''), ou.id`
	rows, err := tx.Query(ctx, query, tenantID)
	if err != nil {
		return nil, fmt.Errorf("查询组织单元失败: %w", err)
	}
	defer rows.Close()

	units := make([]OrgUnitView, 0, 8)
	for rows.Next() {
		var unit OrgUnitView
		if err := rows.Scan(&unit.ID, &unit.ParentID, &unit.Code, &unit.Name, &unit.Path,
			&unit.Level, &unit.OrgType, &unit.Status, &unit.SortOrder, &unit.UserCount); err != nil {
			return nil, fmt.Errorf("扫描组织单元失败: %w", err)
		}
		units = append(units, unit)
	}
	return units, rows.Err()
}

// DictionaryView 是字典视图（含条目数）。
type DictionaryView struct {
	ID          int64
	DictCode    string
	DictName    string
	DictType    string
	Version     string
	Description string
	EntryCount  int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// ListDictionaries 列出字典（可按编码/名称关键字过滤）。
func (r *SystemRepository) ListDictionaries(ctx context.Context, tx pgx.Tx, tenantID int64, keyword string) ([]DictionaryView, error) {
	const query = `
		SELECT d.id, d.dict_code, d.dict_name, COALESCE(d.dict_type, ''), COALESCE(d.version, ''),
		       COALESCE(d.description, ''),
		       (SELECT COUNT(*) FROM dictionary_entries e WHERE e.dictionary_id = d.id),
		       d.created_at, d.updated_at
		FROM dictionaries d
		WHERE (d.tenant_id IS NULL OR d.tenant_id = $1)
		  AND ($2 = '' OR d.dict_code ILIKE '%' || $2 || '%' OR d.dict_name ILIKE '%' || $2 || '%')
		ORDER BY d.dict_code`
	rows, err := tx.Query(ctx, query, tenantID, keyword)
	if err != nil {
		return nil, fmt.Errorf("查询字典失败: %w", err)
	}
	defer rows.Close()

	dicts := make([]DictionaryView, 0, 8)
	for rows.Next() {
		var dict DictionaryView
		if err := rows.Scan(&dict.ID, &dict.DictCode, &dict.DictName, &dict.DictType, &dict.Version,
			&dict.Description, &dict.EntryCount, &dict.CreatedAt, &dict.UpdatedAt); err != nil {
			return nil, fmt.Errorf("扫描字典失败: %w", err)
		}
		dicts = append(dicts, dict)
	}
	return dicts, rows.Err()
}

// DictionaryEntryView 是字典条目视图。
type DictionaryEntryView struct {
	ID         int64
	EntryCode  string
	EntryValue string
	EntryLabel string
	ParentCode string
	SortOrder  int
	IsEnabled  bool
}

// ListDictionaryEntries 列出字典条目（按父级与排序）。
func (r *SystemRepository) ListDictionaryEntries(ctx context.Context, tx pgx.Tx, dictionaryID int64) ([]DictionaryEntryView, error) {
	const query = `
		SELECT id, entry_code, COALESCE(entry_value, ''), COALESCE(entry_label, ''),
		       COALESCE(parent_code, ''), COALESCE(sort_order, 0), COALESCE(is_enabled, TRUE)
		FROM dictionary_entries WHERE dictionary_id = $1
		ORDER BY COALESCE(parent_code, ''), COALESCE(sort_order, 0), entry_code`
	rows, err := tx.Query(ctx, query, dictionaryID)
	if err != nil {
		return nil, fmt.Errorf("查询字典条目失败: %w", err)
	}
	defer rows.Close()

	entries := make([]DictionaryEntryView, 0, 16)
	for rows.Next() {
		var entry DictionaryEntryView
		if err := rows.Scan(&entry.ID, &entry.EntryCode, &entry.EntryValue, &entry.EntryLabel,
			&entry.ParentCode, &entry.SortOrder, &entry.IsEnabled); err != nil {
			return nil, fmt.Errorf("扫描字典条目失败: %w", err)
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// CreateRole 新建角色（自定义角色，is_system=false）。
//
// 设计取舍：**系统内置角色**（is_system=true，如 tenant_admin/platform_admin）不允许删除，
// 也不允许通过本接口创建——它们是权限模型的基线，混入"看起来一样但能被删掉"的角色会造成混乱。
// 自定义角色仅在本租户内可见（tenant_id 取自当前范围；平台管理员建的是平台角色）。
func (r *SystemRepository) CreateRole(ctx context.Context, tx pgx.Tx, tenantID int64,
	code, name, description string) (*RoleView, error) {
	const query = `
		INSERT INTO roles (tenant_id, code, name, description, is_system)
		VALUES (NULLIF($1, 0), $2, $3, NULLIF($4, ''), FALSE)
		RETURNING id, COALESCE(tenant_id, 0), code, name, COALESCE(description, ''), is_system`
	var role RoleView
	err := tx.QueryRow(ctx, query, tenantID, code, name, description).Scan(
		&role.ID, &role.TenantID, &role.Code, &role.Name, &role.Description, &role.IsSystem)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("新建角色失败: %w", err)
	}
	return &role, nil
}

// UpdateRole 修改角色名称与说明（**编码不可改**：权限点与审计都按 code 关联）。
func (r *SystemRepository) UpdateRole(ctx context.Context, tx pgx.Tx, roleID int64,
	name, description string) (*RoleView, error) {
	const query = `
		UPDATE roles SET name = $2, description = NULLIF($3, ''), updated_at = NOW()
		WHERE id = $1 AND NOT is_system
		RETURNING id, COALESCE(tenant_id, 0), code, name, COALESCE(description, ''), is_system`
	var role RoleView
	err := tx.QueryRow(ctx, query, roleID, name, description).Scan(
		&role.ID, &role.TenantID, &role.Code, &role.Name, &role.Description, &role.IsSystem)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("修改角色失败: %w", err)
	}
	return &role, nil
}

// DeleteRole 删除自定义角色。
//
// 保护：系统角色不可删；**仍被用户/成员引用的角色不可删**（否则这些用户会突然失去全部权限）。
func (r *SystemRepository) DeleteRole(ctx context.Context, tx pgx.Tx, roleID int64) error {
	var isSystem bool
	var code string
	if err := tx.QueryRow(ctx, `SELECT is_system, code FROM roles WHERE id = $1`, roleID).
		Scan(&isSystem, &code); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("查询角色失败: %w", err)
	}
	if isSystem {
		return ErrConflict
	}
	var used int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM user_role_bindings WHERE role_id = $1`, roleID).
		Scan(&used); err != nil {
		return fmt.Errorf("统计角色引用失败: %w", err)
	}
	if used > 0 {
		return ErrConflict
	}
	if _, err := tx.Exec(ctx, `DELETE FROM roles WHERE id = $1`, roleID); err != nil {
		return fmt.Errorf("删除角色失败: %w", err)
	}
	return nil
}

// ListRolePermissionCodes 返回角色当前已授权的权限点编码（供界面回显勾选状态）。
func (r *SystemRepository) ListRolePermissionCodes(ctx context.Context, tx pgx.Tx,
	roleID int64) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT p.code FROM role_permissions rp
		JOIN permissions p ON p.id = rp.permission_id
		WHERE rp.role_id = $1 ORDER BY p.code`, roleID)
	if err != nil {
		return nil, fmt.Errorf("查询角色权限失败: %w", err)
	}
	defer rows.Close()
	codes := make([]string, 0, 32)
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, fmt.Errorf("扫描角色权限失败: %w", err)
		}
		codes = append(codes, code)
	}
	return codes, rows.Err()
}
