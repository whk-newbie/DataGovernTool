package database

import (
	"context"
	"fmt"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Scope 描述一次数据库事务内要设置的 RLS 上下文。
//
// 与 000007_rls_policies 迁移中的 app_* 函数一一对应：
//
//	PlatformAdmin=true  → app.platform_admin='true'（跨租户运维/认证引导，谨慎使用）
//	TenantID>0          → app.tenant_id=<id>（租户内常规读写）
//	OrgUnitIDs          → app.org_unit_ids（数据范围裁剪；空切片写入空串=缺省拒绝）
//
// 未设置任何值时策略退化为“仅平台行可见”，即默认拒绝（15 §4.2）。
type Scope struct {
	TenantID      int64
	OrgUnitIDs    []int64
	PlatformAdmin bool
}

// TenantScope 构造租户范围。
func TenantScope(tenantID int64, orgUnitIDs ...int64) Scope {
	return Scope{TenantID: tenantID, OrgUnitIDs: orgUnitIDs}
}

// PlatformScope 构造平台管理员范围（跨租户）。
func PlatformScope() Scope {
	return Scope{PlatformAdmin: true}
}

// WithTx 在事务内执行 fn，并在开始处设置 RLS 上下文。
//
// fn 返回错误时回滚；成功时提交。回调内的所有查询都共享同一租户上下文，
// 避免“同一请求不同语句看到不同租户数据”的隐患（19 §4.2）。
func WithTx(ctx context.Context, pool *pgxpool.Pool, scope Scope, fn func(tx pgx.Tx) error) error {
	if pool == nil {
		return fmt.Errorf("PostgreSQL 连接池未初始化")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	defer func() {
		// 提交成功后 Rollback 返回 ErrTxClosed，可安全忽略。
		_ = tx.Rollback(ctx)
	}()

	if err := applyScope(ctx, tx, scope); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("提交事务失败: %w", err)
	}
	return nil
}

// QueryWithScope 在只读事务内执行查询并设置 RLS 上下文。
func QueryWithScope(ctx context.Context, pool *pgxpool.Pool, scope Scope, fn func(tx pgx.Tx) error) error {
	return WithTx(ctx, pool, scope, fn)
}

// applyScope 设置本次事务的 app.* 会话参数（事务级 is_local=true）。
func applyScope(ctx context.Context, tx pgx.Tx, scope Scope) error {
	platformAdmin := "false"
	if scope.PlatformAdmin {
		platformAdmin = "true"
	}
	if _, err := tx.Exec(ctx, "SELECT set_config('app.platform_admin', $1, true)", platformAdmin); err != nil {
		return fmt.Errorf("设置 app.platform_admin 失败: %w", err)
	}
	if err := SetTenantScope(ctx, tx, scope.TenantID, scope.OrgUnitIDs); err != nil {
		return err
	}
	return nil
}

// RequireTenantID 从范围中取租户 id，取不到时返回**可操作的业务错误**。
//
// 背景（实测缺陷）：平台管理员（sysadmin）的会话是**平台范围**（TenantID=0），
// 但不少接口是租户级写操作（如导出作业落 `tenant_id` 外键）。此前直接拿 0 去写库，
// 触发外键约束 → 返回 500「内部错误」，运维完全看不出"是身份用错了"。
// 统一用本函数在入口处拦下，并给出明确指引。
//
// 用法：租户级写接口在拿到 scope 后立即调用，例如
//
//	tenantID, err := database.RequireTenantID(scope)
//	if err != nil { dto.Fail(c, err); return }
func RequireTenantID(scope Scope) (int64, error) {
	if scope.TenantID <= 0 {
		return 0, apperr.New(apperr.CodeCommonInvalidArgument,
			"当前账号是平台管理员（无租户上下文），不能执行租户级操作：请改用租户管理员账号，"+
				"或由平台侧指定目标租户后再操作")
	}
	return scope.TenantID, nil
}
