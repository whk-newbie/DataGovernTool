// Package repository 提供数据访问实现（pgx）。
//
// 约定：
//   - 所有方法接收 context 与 pgx.Tx，事务与 RLS 上下文由上层用 database.WithTx 控制，
//     仓储层不自行开启事务，确保“一次请求一个租户上下文”；
//   - SQL 显式列名，禁止 SELECT *（避免列漂移与多余 IO）；
//   - 返回 error 时不做业务包装，由 service 层转换为 apperr。
package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
)

// ErrNotFound 表示记录不存在。
var ErrNotFound = errors.New("记录不存在")

// ErrConflict 表示唯一约束冲突（如资产码/契约版本已存在）。
var ErrConflict = errors.New("记录已存在")

// IdentityRepository 访问身份与权限相关表（01 §2）。
type IdentityRepository struct{}

// NewIdentityRepository 构造仓储。
func NewIdentityRepository() *IdentityRepository { return &IdentityRepository{} }

// FindUserByUsername 按用户名查找用户（users 无 tenant_id，不受 RLS 租户策略限制）。
func (r *IdentityRepository) FindUserByUsername(ctx context.Context, tx pgx.Tx, username string) (*entity.User, error) {
	const query = `
		SELECT id, username, email, password_hash, COALESCE(full_name, ''), COALESCE(phone, ''),
		       is_active, is_platform_admin, last_login_at, created_at, updated_at
		FROM users
		WHERE username = $1`
	return scanUser(tx.QueryRow(ctx, query, username))
}

// FindUserByID 按主键查找用户。
func (r *IdentityRepository) FindUserByID(ctx context.Context, tx pgx.Tx, userID int64) (*entity.User, error) {
	const query = `
		SELECT id, username, email, password_hash, COALESCE(full_name, ''), COALESCE(phone, ''),
		       is_active, is_platform_admin, last_login_at, created_at, updated_at
		FROM users
		WHERE id = $1`
	return scanUser(tx.QueryRow(ctx, query, userID))
}

// ListMemberships 列出用户的全部有效租户关系（含租户概要）。
func (r *IdentityRepository) ListMemberships(ctx context.Context, tx pgx.Tx, userID int64) ([]entity.Membership, error) {
	const query = `
		SELECT m.id, m.user_id, m.tenant_id, t.code, COALESCE(t.display_name, t.name), m.status
		FROM user_tenant_memberships m
		JOIN tenants t ON t.id = m.tenant_id
		WHERE m.user_id = $1 AND m.status = 'active'
		ORDER BY m.id`
	rows, err := tx.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("查询用户租户关系失败: %w", err)
	}
	defer rows.Close()

	var memberships []entity.Membership
	for rows.Next() {
		var m entity.Membership
		if err := rows.Scan(&m.ID, &m.UserID, &m.TenantID, &m.TenantCode, &m.TenantName, &m.Status); err != nil {
			return nil, fmt.Errorf("扫描用户租户关系失败: %w", err)
		}
		memberships = append(memberships, m)
	}
	return memberships, rows.Err()
}

// FindMembership 返回用户在指定租户下的有效关系。
func (r *IdentityRepository) FindMembership(ctx context.Context, tx pgx.Tx, userID, tenantID int64) (*entity.Membership, error) {
	const query = `
		SELECT m.id, m.user_id, m.tenant_id, t.code, COALESCE(t.display_name, t.name), m.status
		FROM user_tenant_memberships m
		JOIN tenants t ON t.id = m.tenant_id
		WHERE m.user_id = $1 AND m.tenant_id = $2 AND m.status = 'active'`
	var m entity.Membership
	err := tx.QueryRow(ctx, query, userID, tenantID).Scan(
		&m.ID, &m.UserID, &m.TenantID, &m.TenantCode, &m.TenantName, &m.Status,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询用户租户关系失败: %w", err)
	}
	return &m, nil
}

// FindTenant 按主键返回租户信息。
func (r *IdentityRepository) FindTenant(ctx context.Context, tx pgx.Tx, tenantID int64) (*entity.Tenant, error) {
	const query = `
		SELECT id, code, name, COALESCE(display_name, ''), status
		FROM tenants
		WHERE id = $1`
	var t entity.Tenant
	err := tx.QueryRow(ctx, query, tenantID).Scan(&t.ID, &t.Code, &t.Name, &t.DisplayName, &t.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询租户失败: %w", err)
	}
	return &t, nil
}

// ListRolesByMembership 返回成员关系绑定的角色（含 org 数据范围）。
func (r *IdentityRepository) ListRolesByMembership(ctx context.Context, tx pgx.Tx, membershipID int64) ([]entity.Role, [][]int64, error) {
	const query = `
		SELECT r.id, COALESCE(r.tenant_id, 0), r.code, r.name, b.org_unit_scope_ids
		FROM user_role_bindings b
		JOIN roles r ON r.id = b.role_id
		WHERE b.user_tenant_membership_id = $1
		ORDER BY r.id`
	rows, err := tx.Query(ctx, query, membershipID)
	if err != nil {
		return nil, nil, fmt.Errorf("查询角色绑定失败: %w", err)
	}
	defer rows.Close()

	var roles []entity.Role
	var scopes [][]int64
	for rows.Next() {
		var (
			role  entity.Role
			scope []int64
		)
		if err := rows.Scan(&role.ID, &role.TenantID, &role.Code, &role.Name, &scope); err != nil {
			return nil, nil, fmt.Errorf("扫描角色绑定失败: %w", err)
		}
		roles = append(roles, role)
		scopes = append(scopes, scope)
	}
	return roles, scopes, rows.Err()
}

// ListPermissionCodesByMembership 返回成员关系经角色获得的权限点 code（去重）。
func (r *IdentityRepository) ListPermissionCodesByMembership(ctx context.Context, tx pgx.Tx, membershipID int64) ([]string, error) {
	const query = `
		SELECT DISTINCT p.code
		FROM user_role_bindings b
		JOIN role_permissions rp ON rp.role_id = b.role_id
		JOIN permissions p ON p.id = rp.permission_id
		WHERE b.user_tenant_membership_id = $1
		ORDER BY p.code`
	rows, err := tx.Query(ctx, query, membershipID)
	if err != nil {
		return nil, fmt.Errorf("查询权限点失败: %w", err)
	}
	defer rows.Close()

	var codes []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, fmt.Errorf("扫描权限点失败: %w", err)
		}
		codes = append(codes, code)
	}
	return codes, rows.Err()
}

// TouchLastLogin 更新最近登录时间。
func (r *IdentityRepository) TouchLastLogin(ctx context.Context, tx pgx.Tx, userID int64) error {
	if _, err := tx.Exec(ctx, "UPDATE users SET last_login_at = NOW(), updated_at = NOW() WHERE id = $1", userID); err != nil {
		return fmt.Errorf("更新最近登录时间失败: %w", err)
	}
	return nil
}

// ListOrgUnitsByScope 返回给定机构范围内可见的组织单元（用于前端组织树与范围展示）。
func (r *IdentityRepository) ListOrgUnitsByScope(ctx context.Context, tx pgx.Tx, orgUnitIDs []int64) ([]entity.OrgUnit, error) {
	const query = `
		SELECT id, tenant_id, parent_id, code, name, path, level, status
		FROM org_units
		WHERE ($1::BIGINT[] IS NULL OR id = ANY($1))
		ORDER BY level, sort_order, id`
	var scope any
	if orgUnitIDs != nil {
		scope = orgUnitIDs
	}
	rows, err := tx.Query(ctx, query, scope)
	if err != nil {
		return nil, fmt.Errorf("查询组织单元失败: %w", err)
	}
	defer rows.Close()

	var units []entity.OrgUnit
	for rows.Next() {
		var unit entity.OrgUnit
		if err := rows.Scan(&unit.ID, &unit.TenantID, &unit.ParentID, &unit.Code, &unit.Name, &unit.Path, &unit.Level, &unit.Status); err != nil {
			return nil, fmt.Errorf("扫描组织单元失败: %w", err)
		}
		units = append(units, unit)
	}
	return units, rows.Err()
}

// ListPermissions 返回权限点目录（按 resource/action 排序），供角色配置页使用。
func (r *IdentityRepository) ListPermissions(ctx context.Context, tx pgx.Tx) ([]entity.Permission, error) {
	const query = `
		SELECT id, code, name, resource, action, COALESCE(group_code, '')
		FROM permissions
		ORDER BY resource, action`
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("查询权限点目录失败: %w", err)
	}
	defer rows.Close()

	var permissions []entity.Permission
	for rows.Next() {
		var p entity.Permission
		if err := rows.Scan(&p.ID, &p.Code, &p.Name, &p.Resource, &p.Action, &p.Group); err != nil {
			return nil, fmt.Errorf("扫描权限点失败: %w", err)
		}
		permissions = append(permissions, p)
	}
	return permissions, rows.Err()
}

// scanUser 把单行结果扫描为 User。
func scanUser(row pgx.Row) (*entity.User, error) {
	var u entity.User
	err := row.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.FullName, &u.Phone,
		&u.IsActive, &u.IsPlatformAdmin, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("扫描用户失败: %w", err)
	}
	return &u, nil
}
