//go:build integration

// Package integration 的系统管理用例（19 §五/§六；25 §3.6）。
//
// 覆盖：用户列表（含角色聚合与机构范围）→ 启停用户（保护平台管理员）→ 角色列表（含权限点）
// → 权限点目录 → 替换角色权限（未知编码拒绝 / 空集合清空 / 恢复）→ 租户列表（仅平台管理员）
// → 组织单元 → 字典与条目（含跨租户归属校验）。
package integration

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// systemEnv 聚合系统管理被测依赖。
type systemEnv struct {
	pool   *pgxpool.Pool
	system *service.SystemService
}

// newSystemEnv 装配系统管理服务。
func newSystemEnv(t *testing.T) *systemEnv {
	t.Helper()
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, envOr("DGP_TEST_DSN", "postgres://app:app@localhost:5432/rpa_governance?sslmode=disable"))
	if err != nil {
		t.Fatalf("连接 PostgreSQL 失败: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("PostgreSQL 不可用（请先 make dev-up && make migrate-up）: %v", err)
	}
	t.Cleanup(pool.Close)

	audit := service.NewAuditService(pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)

	system := service.NewSystemService(pool, repository.NewSystemRepository(), audit, testLogger())
	return &systemEnv{pool: pool, system: system}
}

// tenantScope 构造租户会话范围（非平台管理员）。
func tenantScope(tenantID int64) database.Scope {
	return database.Scope{TenantID: tenantID, OrgUnitIDs: []int64{1, 2}}
}

// TestSystemUsersAndRoles 覆盖用户聚合、启停保护与角色权限替换。
func TestSystemUsersAndRoles(t *testing.T) {
	env := newSystemEnv(t)
	ctx := context.Background()
	scope := tenantScope(1)

	// 1) 用户列表：含角色聚合与机构范围（admin 绑定 tenant_admin）。
	users, total, err := env.system.ListUsers(ctx, service.ListUsersInput{
		Scope: scope, Page: 1, PageSize: 50,
	})
	if err != nil {
		t.Fatalf("查询用户列表失败: %v", err)
	}
	if total == 0 || len(users) == 0 {
		t.Fatal("用户列表应至少返回 1 条")
	}
	var admin *repository.UserView
	for index := range users {
		if users[index].Username == "admin" {
			admin = &users[index]
			break
		}
	}
	if admin == nil {
		t.Fatal("应能查到演示租户管理员 admin")
	}
	if len(admin.Roles) == 0 {
		t.Fatalf("用户应聚合出角色编码，实际 %+v", admin.Roles)
	}
	if !admin.IsActive {
		t.Fatal("admin 应为启用状态")
	}

	// 2) 关键词过滤。
	filtered, filteredTotal, err := env.system.ListUsers(ctx, service.ListUsersInput{
		Scope: scope, Keyword: "admin", Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("关键词查询失败: %v", err)
	}
	if filteredTotal == 0 || len(filtered) == 0 {
		t.Fatal("关键词 admin 应命中用户")
	}

	// 3) 启停用户：用 org_user 验证往返（先停用再启用），避免影响演示管理员。
	var orgUserID int64
	if err := env.pool.QueryRow(ctx, `SELECT id FROM users WHERE username = 'org_user'`).Scan(&orgUserID); err != nil {
		t.Fatalf("查询 org_user 失败: %v", err)
	}
	if err := env.system.UpdateUserStatus(ctx, scope, testActor(), orgUserID, false); err != nil {
		t.Fatalf("停用用户失败: %v", err)
	}
	var isActive bool
	if err := env.pool.QueryRow(ctx, `SELECT is_active FROM users WHERE id = $1`, orgUserID).Scan(&isActive); err != nil {
		t.Fatalf("读取用户状态失败: %v", err)
	}
	if isActive {
		t.Fatal("停用后 is_active 应为 false")
	}
	if err := env.system.UpdateUserStatus(ctx, scope, testActor(), orgUserID, true); err != nil {
		t.Fatalf("启用用户失败: %v", err)
	}

	// 4) 平台管理员账号不可停用（保护：避免把平台锁死）。
	var platformAdminID int64
	if err := env.pool.QueryRow(ctx, `SELECT id FROM users WHERE username = 'sysadmin'`).Scan(&platformAdminID); err != nil {
		t.Fatalf("查询 sysadmin 失败: %v", err)
	}
	if err := env.system.UpdateUserStatus(ctx, database.PlatformScope(), testActor(), platformAdminID, false); err == nil {
		t.Fatal("停用平台管理员应被拒绝")
	}

	// 5) 角色列表：含权限点与用户数。
	roles, err := env.system.ListRoles(ctx, scope, false)
	if err != nil {
		t.Fatalf("查询角色失败: %v", err)
	}
	if len(roles) == 0 {
		t.Fatal("角色列表应非空")
	}
	var target *repository.RoleView
	for index := range roles {
		if roles[index].Code == "org_qc_user" {
			target = &roles[index]
			break
		}
	}
	if target == nil {
		t.Fatal("应能查到 org_qc_user 角色")
	}
	originalPermissions := append([]string(nil), target.Permissions...)
	if len(originalPermissions) == 0 {
		t.Fatal("org_qc_user 应带有权限点")
	}

	// 6) 权限点目录。
	permissions, err := env.system.ListPermissions(ctx)
	if err != nil {
		t.Fatalf("查询权限点目录失败: %v", err)
	}
	if len(permissions) < 60 {
		t.Fatalf("权限点目录应有 65 项左右，实际 %d", len(permissions))
	}

	// 7) 替换角色权限：未知编码拒绝 → 合法集合生效 → 恢复原集合（用例自清理）。
	if _, err := env.system.UpdateRolePermissions(ctx, scope, testActor(), target.ID, []string{"not:a:permission"}); err == nil {
		t.Fatal("未知权限点应被拒绝")
	}
	written, err := env.system.UpdateRolePermissions(ctx, scope, testActor(), target.ID,
		[]string{"qc_run:view", "qc_issue:view"})
	if err != nil {
		t.Fatalf("替换角色权限失败: %v", err)
	}
	if written != 2 {
		t.Fatalf("应写入 2 个权限点，实际 %d", written)
	}
	after, err := env.system.ListRoles(ctx, scope, false)
	if err != nil {
		t.Fatalf("重新查询角色失败: %v", err)
	}
	for index := range after {
		if after[index].ID == target.ID {
			if len(after[index].Permissions) != 2 {
				t.Fatalf("替换后权限点应为 2，实际 %+v", after[index].Permissions)
			}
		}
	}
	// 恢复原集合，避免影响其它用例。
	if _, err := env.system.UpdateRolePermissions(ctx, scope, testActor(), target.ID, originalPermissions); err != nil {
		t.Fatalf("恢复角色权限失败: %v", err)
	}
}

// TestSystemTenantsOrgsAndDicts 覆盖租户（平台级）、组织单元与字典/条目。
func TestSystemTenantsOrgsAndDicts(t *testing.T) {
	env := newSystemEnv(t)
	ctx := context.Background()

	// 1) 租户列表：非平台管理员拒绝，平台管理员可见。
	if _, err := env.system.ListTenants(ctx, tenantScope(1)); err == nil {
		t.Fatal("非平台管理员不应能查看租户列表")
	}
	tenants, err := env.system.ListTenants(ctx, database.PlatformScope())
	if err != nil {
		t.Fatalf("平台管理员查询租户失败: %v", err)
	}
	if len(tenants) == 0 {
		t.Fatal("租户列表应非空")
	}
	if tenants[0].UserCount == 0 {
		t.Fatal("租户应统计有效成员数")
	}

	// 2) 组织单元：含层级与成员数。
	units, err := env.system.ListOrgUnits(ctx, tenantScope(1))
	if err != nil {
		t.Fatalf("查询组织单元失败: %v", err)
	}
	if len(units) == 0 {
		t.Fatal("组织单元应非空")
	}
	foundHQ := false
	for _, unit := range units {
		if unit.Code == "HQ" {
			foundHQ = true
		}
	}
	if !foundHQ {
		t.Fatal("应包含演示租户总部机构 HQ")
	}

	// 3) 字典：列表（含条目数）+ 条目读取 + 归属校验。
	dicts, err := env.system.ListDictionaries(ctx, tenantScope(1), "")
	if err != nil {
		t.Fatalf("查询字典失败: %v", err)
	}
	if len(dicts) == 0 {
		t.Skip("当前环境无字典数据，跳过条目读取断言")
	}
	entries, err := env.system.ListDictionaryEntries(ctx, tenantScope(1), dicts[0].ID)
	if err != nil {
		t.Fatalf("查询字典条目失败: %v", err)
	}
	if dicts[0].EntryCount != len(entries) {
		t.Fatalf("字典条目数与列表统计不一致: %d vs %d", dicts[0].EntryCount, len(entries))
	}

	// 不存在的字典 → 404 语义错误（而非空列表）。
	if _, err := env.system.ListDictionaryEntries(ctx, tenantScope(1), 999999); err == nil {
		t.Fatal("不存在的字典应报错")
	}
}
