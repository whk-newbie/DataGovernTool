// Package database 提供 PostgreSQL / Redis / MongoDB 的连接构建与健康检查。
//
// 连接参数来自 config（24 §三）；PostgreSQL 采用 pgx/v5 连接池，
// 并提供 RLS 会话参数设置辅助（15 §4.2、19 §4.2）。
package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
)

// Postgres 封装 PostgreSQL 连接池。
type Postgres struct {
	Pool *pgxpool.Pool
}

// NewPostgres 建立连接池并做一次连通性探测。
func NewPostgres(ctx context.Context, cfg config.DatabaseConfig) (*Postgres, error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("解析 database.dsn 失败: %w", err)
	}
	if cfg.MaxOpenConns > 0 {
		poolCfg.MaxConns = int32(cfg.MaxOpenConns)
	}
	if cfg.MaxIdleConns > 0 {
		poolCfg.MinConns = int32(cfg.MaxIdleConns)
	}
	if cfg.ConnMaxLifetime > 0 {
		poolCfg.MaxConnLifetime = cfg.ConnMaxLifetime
	}
	if cfg.ConnectTimeout > 0 {
		poolCfg.ConnConfig.ConnectTimeout = cfg.ConnectTimeout
	}
	// 多租户 RLS：连接级注入租户参数，由 SetTenantScope 在事务内覆盖。
	poolCfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET search_path TO public")
		return err
	}

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("创建 PostgreSQL 连接池失败: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, orDuration(cfg.ConnectTimeout, 3*time.Second))
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("PostgreSQL 连通性检查失败: %w", err)
	}

	return &Postgres{Pool: pool}, nil
}

// Ping 检查连接可用性（供 /readyz 使用）。
func (p *Postgres) Ping(ctx context.Context) error {
	if p == nil || p.Pool == nil {
		return fmt.Errorf("PostgreSQL 未初始化")
	}
	return p.Pool.Ping(ctx)
}

// Close 释放连接池。
func (p *Postgres) Close() {
	if p != nil && p.Pool != nil {
		p.Pool.Close()
	}
}

// SetTenantScope 在当前事务/会话内设置租户与组织范围，供 RLS 策略读取。
//
// 对应规范：`app.tenant_id` / `app.org_unit_ids`（15 §4.2、03 §9.3）。
// 注意：orgUnitIDs 为空切片时写入空串，使 qc_scope 视图"缺省拒绝"生效。
func SetTenantScope(ctx context.Context, tx pgx.Tx, tenantID int64, orgUnitIDs []int64) error {
	if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", fmt.Sprintf("%d", tenantID)); err != nil {
		return fmt.Errorf("设置 app.tenant_id 失败: %w", err)
	}
	joined := joinInt64(orgUnitIDs)
	if _, err := tx.Exec(ctx, "SELECT set_config('app.org_unit_ids', $1, true)", joined); err != nil {
		return fmt.Errorf("设置 app.org_unit_ids 失败: %w", err)
	}
	return nil
}

// joinInt64 把 int64 切片拼为逗号分隔字符串。
func joinInt64(values []int64) string {
	if len(values) == 0 {
		return ""
	}
	buf := make([]byte, 0, len(values)*4)
	for i, v := range values {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = appendInt(buf, v)
	}
	return string(buf)
}

// appendInt 以十进制追加整数，避免引入 strconv 之外的分配。
func appendInt(buf []byte, v int64) []byte {
	if v == 0 {
		return append(buf, '0')
	}
	if v < 0 {
		buf = append(buf, '-')
		v = -v
	}
	var digits [20]byte
	i := len(digits)
	for v > 0 {
		i--
		digits[i] = byte('0' + v%10)
		v /= 10
	}
	return append(buf, digits[i:]...)
}

// orDuration 返回首个非零时长，否则返回 fallback。
func orDuration(value, fallback time.Duration) time.Duration {
	if value > 0 {
		return value
	}
	return fallback
}
