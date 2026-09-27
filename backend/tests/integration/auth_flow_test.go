//go:build integration

// Package integration 的 M1 认证/权限/审计端到端用例。
//
// 运行前提（见 Makefile）：
//
//	make dev-up        # 启动 PG15/Redis 开发依赖（容器）
//	make migrate-up    # 应用 000001-000008 迁移（含权限点/角色/演示用户种子）
//	make test-integration
//
// 环境变量（均有本地默认值）：
//
//	DGP_TEST_DSN    PostgreSQL DSN
//	DGP_TEST_REDIS  Redis 地址
//	DGP_TEST_JWT_SECRET JWT 密钥（>= 32 字节）
package integration

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// 演示种子中的账号（000008_seed_identity）。
const (
	tenantAdminUser     = "admin"
	tenantAdminPassword = "Admin@12345"
	orgScopedUser       = "org_user"
	platformAdminUser   = "sysadmin"
	platformAdminPass   = "Platform@12345"
)

// testEnv 聚合被测依赖。
type testEnv struct {
	pool   *pgxpool.Pool
	redis  *redis.Client
	auth   *service.AuthService
	audit  *service.AuditService
	tokens *token.Manager
}

// newTestEnv 连接依赖并装配服务。
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()

	dsn := envOr("DGP_TEST_DSN", "postgres://app:app@localhost:5432/rpa_governance?sslmode=disable")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("连接 PostgreSQL 失败: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("PostgreSQL 不可用（请先 make dev-up && make migrate-up）: %v", err)
	}
	t.Cleanup(pool.Close)

	redisClient := redis.NewClient(&redis.Options{Addr: envOr("DGP_TEST_REDIS", "localhost:6379")})
	if err := redisClient.Ping(ctx).Err(); err != nil {
		t.Fatalf("Redis 不可用（请先 make dev-up）: %v", err)
	}
	t.Cleanup(func() { _ = redisClient.Close() })

	manager, err := token.NewManager(token.Config{
		Issuer:     "rpa-governance",
		Secret:     []byte(envOr("DGP_TEST_JWT_SECRET", "integration-test-secret-key-at-least-32b")),
		AccessTTL:  15 * time.Minute,
		RefreshTTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("构造令牌管理器失败: %v", err)
	}

	identityRepo := repository.NewIdentityRepository()
	auditService := service.NewAuditService(pool, repository.NewAuditRepository(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	t.Cleanup(auditService.Close)

	return &testEnv{
		pool:   pool,
		redis:  redisClient,
		audit:  auditService,
		tokens: manager,
		auth:   service.NewAuthService(pool, manager, redisClient, identityRepo, auditService, slog.Default()),
	}
}

// TestLoginLoadsPermissionsAndScope 验证 19 §八 用例 1 的基础：登录装载权限与数据范围。
func TestLoginLoadsPermissionsAndScope(t *testing.T) {
	env := newTestEnv(t)

	result, err := env.auth.Login(context.Background(), service.LoginInput{
		Username: tenantAdminUser,
		Password: tenantAdminPassword,
	})
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}

	if result.Session.User.Username != tenantAdminUser {
		t.Fatalf("用户不匹配: %s", result.Session.User.Username)
	}
	if result.Session.Tenant.Code != "demo" {
		t.Fatalf("租户不匹配: %s", result.Session.Tenant.Code)
	}
	if len(result.Session.Roles) != 1 || result.Session.Roles[0].Code != "tenant_admin" {
		t.Fatalf("角色装载错误: %+v", result.Session.Roles)
	}
	// tenant_admin 排除 system:tenant.manage 与 setting:manage 后为 64 个权限点
	//（000014 迁移新增 export:approve 并授予租户管理员，20 §4.2）。
	if len(result.Session.Permissions) != 64 {
		t.Fatalf("权限点数量异常: %d", len(result.Session.Permissions))
	}
	if !contains(result.Session.Permissions, "audit:view") {
		t.Fatal("缺少 audit:view 权限点")
	}
	// 导出审批权限（20 §4.2 approver）：迁移必须授予租户管理员，否则审批页对本租户不可用。
	if !contains(result.Session.Permissions, "export:approve") {
		t.Fatal("缺少 export:approve 权限点（000014 迁移应授予 tenant_admin）")
	}
	if result.Session.OrgUnitScopes != nil {
		t.Fatalf("全租户用户的数据范围应为 nil，实际 %v", result.Session.OrgUnitScopes)
	}
	if result.Tokens.AccessToken == "" || result.Tokens.RefreshToken == "" {
		t.Fatal("令牌对不完整")
	}

	// 令牌可解析且携带权限与租户。
	claims, err := env.tokens.ParseAccess(result.Tokens.AccessToken)
	if err != nil {
		t.Fatalf("令牌解析失败: %v", err)
	}
	if claims.TenantID != result.Session.Tenant.ID || claims.Username != tenantAdminUser {
		t.Fatalf("令牌声明不匹配: %+v", claims)
	}
	// 令牌内权限点与会话一致（000014 后为 64 个，含 export:approve）。
	if len(claims.Permissions) != 64 {
		t.Fatalf("令牌内权限点数量异常: %d", len(claims.Permissions))
	}
	if !contains(claims.Permissions, "export:approve") {
		t.Fatal("令牌内缺少 export:approve 权限点")
	}
}

// TestLoginRejectsWrongPassword 验证口令错误返回统一错误码（不泄露用户是否存在）。
func TestLoginRejectsWrongPassword(t *testing.T) {
	env := newTestEnv(t)

	cases := []struct {
		name     string
		username string
		password string
	}{
		{"口令错误", tenantAdminUser, "WrongPassword1"},
		{"用户不存在", "no_such_user", "WrongPassword1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.auth.Login(context.Background(), service.LoginInput{Username: tc.username, Password: tc.password})
			if err == nil {
				t.Fatal("期望登录失败")
			}
			if code := apperr.CodeOf(err); code != apperr.CodeAuthUnauthorized {
				t.Fatalf("期望 AUTH_UNAUTHORIZED，实际 %s", code)
			}
		})
	}
}

// TestOrgScopedUserGetsOrgScope 验证机构范围用户的数据范围被服务端裁剪（19 §八 用例 5）。
func TestOrgScopedUserGetsOrgScope(t *testing.T) {
	env := newTestEnv(t)

	result, err := env.auth.Login(context.Background(), service.LoginInput{
		Username: orgScopedUser,
		Password: tenantAdminPassword,
	})
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}
	if len(result.Session.OrgUnitScopes) != 1 {
		t.Fatalf("数据范围应为 1 个机构，实际 %v", result.Session.OrgUnitScopes)
	}

	claims, err := env.tokens.ParseAccess(result.Tokens.AccessToken)
	if err != nil {
		t.Fatalf("令牌解析失败: %v", err)
	}
	if len(claims.OrgUnitScopes) != 1 || claims.OrgUnitScopes[0] != result.Session.OrgUnitScopes[0] {
		t.Fatalf("令牌内数据范围与数据库不一致: %v vs %v", claims.OrgUnitScopes, result.Session.OrgUnitScopes)
	}
}

// TestPermissionSeparation 验证职责分离：qc_operator 有 execute 无 publish（19 §八 用例 1）。
func TestPermissionSeparation(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// 直接按角色读取权限点，避免依赖额外种子用户。
	permissions, err := env.permissionsOfRole(ctx, "qc_operator")
	if err != nil {
		t.Fatalf("查询角色权限失败: %v", err)
	}
	if !contains(permissions, "qc_run:execute") {
		t.Fatal("qc_operator 应具备 qc_run:execute")
	}
	if contains(permissions, "qc_rule:publish") {
		t.Fatal("qc_operator 不应具备 qc_rule:publish（职责分离）")
	}

	reviewerPermissions, err := env.permissionsOfRole(ctx, "qc_reviewer")
	if err != nil {
		t.Fatalf("查询角色权限失败: %v", err)
	}
	if contains(reviewerPermissions, "qc_rule:edit") || contains(reviewerPermissions, "qc_rule:publish") {
		t.Fatal("qc_reviewer 不应具备编辑/发布权限（与 qc_manager 分离）")
	}
	if !contains(reviewerPermissions, "qc_package:recheck") {
		t.Fatal("qc_reviewer 应具备规则包复核权限")
	}
}

// TestRefreshRotationAndLogout 验证刷新令牌轮换与登出吊销。
func TestRefreshRotationAndLogout(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	login, err := env.auth.Login(ctx, service.LoginInput{Username: tenantAdminUser, Password: tenantAdminPassword})
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}

	refreshed, err := env.auth.Refresh(ctx, service.RefreshInput{RefreshToken: login.Tokens.RefreshToken})
	if err != nil {
		t.Fatalf("刷新失败: %v", err)
	}
	if refreshed.Tokens.AccessToken == login.Tokens.AccessToken {
		t.Fatal("刷新后应签发新的访问令牌")
	}

	// 旧 refresh token 已被轮换作废。
	if _, err := env.auth.Refresh(ctx, service.RefreshInput{RefreshToken: login.Tokens.RefreshToken}); err == nil {
		t.Fatal("已轮换的刷新令牌不应可用")
	}

	// 登出吊销当前 refresh token。
	claims, err := env.tokens.ParseRefresh(refreshed.Tokens.RefreshToken)
	if err != nil {
		t.Fatalf("解析刷新令牌失败: %v", err)
	}
	if err := env.auth.Logout(ctx, claims); err != nil {
		t.Fatalf("登出失败: %v", err)
	}
	if _, err := env.auth.Refresh(ctx, service.RefreshInput{RefreshToken: refreshed.Tokens.RefreshToken}); err == nil {
		t.Fatal("登出后的刷新令牌不应可用")
	}
}

// TestLogoutWithAccessTokenRevokesSession 验证用 access token 登出即废止整会话。
//
// 回归用例：曾经 access 与 refresh 各自独立 jti，导致“登出后 refresh 仍可用”。
// 现以共享 sid + 会话白名单修正，登出后刷新必须失败。
func TestLogoutWithAccessTokenRevokesSession(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	login, err := env.auth.Login(ctx, service.LoginInput{Username: tenantAdminUser, Password: tenantAdminPassword})
	if err != nil {
		t.Fatalf("登录失败: %v", err)
	}
	accessClaims, err := env.tokens.ParseAccess(login.Tokens.AccessToken)
	if err != nil {
		t.Fatalf("解析访问令牌失败: %v", err)
	}
	refreshClaims, err := env.tokens.ParseRefresh(login.Tokens.RefreshToken)
	if err != nil {
		t.Fatalf("解析刷新令牌失败: %v", err)
	}
	if accessClaims.SessionID == "" || accessClaims.SessionID != refreshClaims.SessionID {
		t.Fatalf("access/refresh 应共享同一会话 id：%q vs %q", accessClaims.SessionID, refreshClaims.SessionID)
	}

	if err := env.auth.Logout(ctx, accessClaims); err != nil {
		t.Fatalf("登出失败: %v", err)
	}
	if _, err := env.auth.Refresh(ctx, service.RefreshInput{RefreshToken: login.Tokens.RefreshToken}); err == nil {
		t.Fatal("登出后刷新令牌不应可用")
	}
}

// TestAuditRecordedForLoginAndSearchable 验证登录审计落库并可检索（11 §4.5）。
func TestAuditRecordedForLoginAndSearchable(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	before := env.countAudit(ctx, t, "auth.login")

	if _, err := env.auth.Login(ctx, service.LoginInput{
		Username:  tenantAdminUser,
		Password:  tenantAdminPassword,
		RequestIP: "10.0.0.9",
		UserAgent: "integration-test",
	}); err != nil {
		t.Fatalf("登录失败: %v", err)
	}
	// 异步写入：等待队列排空（最多 2s）。
	after := env.waitAuditCount(ctx, t, "auth.login", before+1, 2*time.Second)
	if after < before+1 {
		t.Fatalf("登录审计未落库: before=%d after=%d", before, after)
	}

	records, total, err := env.audit.SearchAuditLogs(ctx, database.PlatformScope(), repository.AuditQuery{
		Action:   "auth.login",
		Username: tenantAdminUser,
		Page:     1,
		PageSize: 5,
	})
	if err != nil {
		t.Fatalf("检索审计失败: %v", err)
	}
	if total == 0 || len(records) == 0 {
		t.Fatal("审计检索结果为空")
	}
	latest := records[0]
	if latest.Username != tenantAdminUser || latest.RequestIP != "10.0.0.9" {
		t.Fatalf("审计记录字段不匹配: %+v", latest)
	}
	if latest.ActionResult != "success" {
		t.Fatalf("审计结果应为 success，实际 %s", latest.ActionResult)
	}
}

// TestAuditRecordedForFailedLogin 验证失败登录也写审计且结果为 failure。
func TestAuditRecordedForFailedLogin(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	if _, err := env.auth.Login(ctx, service.LoginInput{Username: tenantAdminUser, Password: "WrongPassword1"}); err == nil {
		t.Fatal("期望登录失败")
	}
	env.waitAuditCount(ctx, t, "auth.login", 1, 2*time.Second)

	records, _, err := env.audit.SearchAuditLogs(ctx, database.PlatformScope(), repository.AuditQuery{
		Action:   "auth.login",
		Username: tenantAdminUser,
		Page:     1,
		PageSize: 5,
	})
	if err != nil {
		t.Fatalf("检索审计失败: %v", err)
	}
	if len(records) == 0 || records[0].ActionResult != "failure" {
		t.Fatalf("失败登录应记录 action_result=failure，实际 %+v", records)
	}
}

// TestRLSIsolatesTenantQuery 验证跨租户写入被 RLS 拒绝（15 §4.2）。
func TestRLSIsolatesTenantQuery(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// 以 app_rw 角色 + 空租户上下文（非平台管理员）：应看不到任何租户行。
	var visible int
	err := database.WithTx(ctx, env.pool, database.TenantScope(0), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE app_rw"); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT COUNT(*) FROM org_units").Scan(&visible)
	})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if visible != 0 {
		t.Fatalf("未设置租户上下文时应看不到租户行（deny-by-default），实际 %d", visible)
	}

	// 写入平台行应被 RLS 拒绝（WITH CHECK 不含 tenant_id IS NULL 分支）。
	err = database.WithTx(ctx, env.pool, database.TenantScope(0), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE app_rw"); err != nil {
			return err
		}
		_, execErr := tx.Exec(ctx, "INSERT INTO roles (tenant_id, code, name) VALUES (NULL, 'rls_probe', 'x')")
		return execErr
	})
	if err == nil {
		t.Fatal("租户/非管理会话写平台行应被 RLS 拒绝")
	}
}

// permissionsOfRole 读取指定角色（演示租户范围）的权限点 code。
func (e *testEnv) permissionsOfRole(ctx context.Context, roleCode string) ([]string, error) {
	var codes []string
	err := database.WithTx(ctx, e.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT p.code
			FROM roles r
			JOIN role_permissions rp ON rp.role_id = r.id
			JOIN permissions p ON p.id = rp.permission_id
			WHERE r.code = $1
			ORDER BY p.code`, roleCode)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var code string
			if err := rows.Scan(&code); err != nil {
				return err
			}
			codes = append(codes, code)
		}
		return rows.Err()
	})
	return codes, err
}

// countAudit 统计指定 action 的审计条数。
func (e *testEnv) countAudit(ctx context.Context, t *testing.T, action string) int64 {
	t.Helper()
	var count int64
	err := database.WithTx(ctx, e.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT COUNT(*) FROM audit_logs WHERE action = $1", action).Scan(&count)
	})
	if err != nil {
		t.Fatalf("统计审计失败: %v", err)
	}
	return count
}

// waitAuditCount 轮询等待审计异步落库达到期望条数。
func (e *testEnv) waitAuditCount(ctx context.Context, t *testing.T, action string, want int64, timeout time.Duration) int64 {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var count int64
	for time.Now().Before(deadline) {
		count = e.countAudit(ctx, t, action)
		if count >= want {
			return count
		}
		time.Sleep(50 * time.Millisecond)
	}
	return count
}

// contains 判断字符串切片是否包含目标值。
func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// envOr 返回环境变量值或默认值。
func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// TestAuditActionPrefixFilter 覆盖 20 §4.2 的"谁查过敏感数据"过滤语义：
// 动作值以 `*` 结尾按前缀匹配（LIKE，元字符转义），单独 `*` 等价于不过滤，其余按精确匹配。
func TestAuditActionPrefixFilter(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// 造三种动作族的审计记录（直接经审计服务写，避免依赖具体业务路径）。
	for _, action := range []string{"data.read", "data.read.person_name", "qc.run.execute"} {
		if err := env.audit.Record(ctx, repository.AuditEntry{
			Username: tenantAdminUser, Action: action, ActionResult: "success",
		}); err != nil {
			t.Fatalf("写审计失败（%s）: %v", action, err)
		}
	}
	env.waitAuditCount(ctx, t, "data.read.person_name", 1, 2*time.Second)

	prefix, total, err := env.audit.SearchAuditLogs(ctx, database.PlatformScope(), repository.AuditQuery{
		Action: "data.read*", Page: 1, PageSize: 50,
	})
	if err != nil {
		t.Fatalf("前缀检索失败: %v", err)
	}
	if total < 2 {
		t.Fatalf("data.read* 应命中 data.read 与 data.read.person_name，实际 total=%d", total)
	}
	for _, record := range prefix {
		if !strings.HasPrefix(record.Action, "data.read") {
			t.Fatalf("前缀过滤返回了不匹配的动作: %s", record.Action)
		}
	}

	// 单独 `*`：等价于不过滤。
	all, allTotal, err := env.audit.SearchAuditLogs(ctx, database.PlatformScope(), repository.AuditQuery{
		Action: "*", Page: 1, PageSize: 1,
	})
	if err != nil || len(all) == 0 {
		t.Fatalf("`*` 应等价于不过滤: %v", err)
	}
	_, noFilterTotal, err := env.audit.SearchAuditLogs(ctx, database.PlatformScope(), repository.AuditQuery{
		Page: 1, PageSize: 1,
	})
	if err != nil {
		t.Fatalf("不过滤检索失败: %v", err)
	}
	if allTotal != noFilterTotal {
		t.Fatalf("`*` 与不过滤总数应一致：%d vs %d", allTotal, noFilterTotal)
	}

	// 精确匹配仍然生效（前缀语义只在有 `*` 时启用）。
	exact, exactTotal, err := env.audit.SearchAuditLogs(ctx, database.PlatformScope(), repository.AuditQuery{
		Action: "qc.run.execute", Page: 1, PageSize: 50,
	})
	if err != nil || exactTotal == 0 {
		t.Fatalf("精确匹配应生效: total=%d err=%v", exactTotal, err)
	}
	for _, record := range exact {
		if record.Action != "qc.run.execute" {
			t.Fatalf("精确过滤返回了其它动作: %s", record.Action)
		}
	}

	// LIKE 元字符按字面匹配：`data.read%` 不应命中 data.read 系列（% 需被转义）。
	literal, literalTotal, err := env.audit.SearchAuditLogs(ctx, database.PlatformScope(), repository.AuditQuery{
		Action: "data.read%", Page: 1, PageSize: 50,
	})
	if err != nil {
		t.Fatalf("含百分号检索失败: %v", err)
	}
	if literalTotal != 0 || len(literal) != 0 {
		t.Fatalf("未带 * 的百分号应按字面匹配（应为 0 条），实际 %d", literalTotal)
	}
}
