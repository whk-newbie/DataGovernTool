//go:build integration

// Package integration 的队列积压采样用例（24 §五 task_pending_by_batch / task_pending_age）。
//
// 覆盖：采样只统计 pending、按批次聚合且积压多的在前、全局总量与最老等待不受 limit 影响、
// 以及租约回收延迟统计（OldestExpiredLeaseLag）。
package integration

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// queueEnv 聚合队列采样被测依赖。
type queueEnv struct {
	pool  *pgxpool.Pool
	tasks *repository.TaskRepository
}

// newQueueEnv 装配队列采样依赖。
func newQueueEnv(t *testing.T) *queueEnv {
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
	return &queueEnv{pool: pool, tasks: repository.NewTaskRepository()}
}

// seedTasks 造任务（指定批次与创建时间偏移）。
func (e *queueEnv) seedTasks(t *testing.T, batchID int64, status string, count int, age time.Duration) {
	t.Helper()
	ctx := context.Background()
	for index := 0; index < count; index++ {
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO task_queue (tenant_id, capture_batch_id, workflow_code, workflow_version,
			    task_name, status, priority, payload, created_at, updated_at)
			VALUES (1, $1, 'queue_metrics', '1.0', $2, $3, 0, '{}'::jsonb,
			        NOW() - $4::interval, NOW() - $4::interval)`,
			batchID, "队列采样用例", status, age.String()); err != nil {
			t.Fatalf("造任务失败: %v", err)
		}
	}
}

// TestSamplePendingQueue 覆盖按批次的积压与等待龄采样。
func TestSamplePendingQueue(t *testing.T) {
	env := newQueueEnv(t)
	ctx := context.Background()

	busyBatch := int64(900001)
	lightBatch := int64(900002)
	// 用固定大 id 隔离本用例数据；先清理避免重复运行累积。
	if _, err := env.pool.Exec(ctx, `DELETE FROM task_queue WHERE capture_batch_id IN ($1, $2)`,
		busyBatch, lightBatch); err != nil {
		t.Fatalf("清理旧数据失败: %v", err)
	}
	env.seedTasks(t, busyBatch, "pending", 3, 10*time.Minute) // 最老 10 分钟（超 5min SLO）
	env.seedTasks(t, lightBatch, "pending", 1, time.Minute)
	env.seedTasks(t, busyBatch, "succeeded", 5, time.Minute) // 非 pending 不应计入

	// 生产默认只采样"积压最多的 N 个批次"（标签基数控制）；共享库中还有大量历史批次，
	// 故此处用足够大的 limit 覆盖全部批次，验证按批次的聚合口径本身。
	var samples []repository.QueueSampleRow
	var total int
	var maxAge float64
	if err := database.WithTx(ctx, env.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		rows, count, age, err := env.tasks.SamplePendingQueue(ctx, tx, 0, 100000)
		samples, total, maxAge = rows, count, age
		return err
	}); err != nil {
		t.Fatalf("采样失败: %v", err)
	}

	if total < 4 {
		t.Fatalf("全局待领取数应 >= 4（本用例 3+1），实际 %d", total)
	}
	// 本用例的两个批次都应在样本中，且积压多的在前。
	var busy, light *repository.QueueSampleRow
	for index := range samples {
		switch samples[index].CaptureBatchID {
		case busyBatch:
			busy = &samples[index]
		case lightBatch:
			light = &samples[index]
		}
	}
	if busy == nil || light == nil {
		t.Fatalf("两个批次都应出现在样本中: busy=%v light=%v", busy, light)
	}
	if busy.Pending != 3 {
		t.Fatalf("busy 批次待领取应为 3（succeeded 不计入），实际 %d", busy.Pending)
	}
	if busy.MaxAgeSeconds < 540 || busy.MaxAgeSeconds > 700 {
		t.Fatalf("busy 批次最老等待应约 600s，实际 %.1f", busy.MaxAgeSeconds)
	}
	if samples[0].Pending < samples[len(samples)-1].Pending {
		t.Fatal("样本应按待领取数倒序")
	}
	if maxAge < busy.MaxAgeSeconds {
		t.Fatalf("全局最老等待应 >= 单批次最老等待：%.1f vs %.1f", maxAge, busy.MaxAgeSeconds)
	}

	// limit=1：只返回 1 个批次标签，但全局总量/最老等待仍是全量（保证 all 视图可告警）。
	var (
		limited  []repository.QueueSampleRow
		limTotal int
		limAge   float64
	)
	if err := database.WithTx(ctx, env.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		rows, count, age, err := env.tasks.SamplePendingQueue(ctx, tx, 0, 1)
		limited, limTotal, limAge = rows, count, age
		return err
	}); err != nil {
		t.Fatalf("限量采样失败: %v", err)
	}
	if len(limited) != 1 {
		t.Fatalf("limit=1 应只返回 1 个批次标签，实际 %d", len(limited))
	}
	if limTotal != total || limAge < maxAge-1 {
		t.Fatalf("全局口径不应受 limit 影响：total %d→%d, age %.1f→%.1f", total, limTotal, maxAge, limAge)
	}
}

// TestOldestExpiredLeaseLag 覆盖租约过期延迟统计（24 §五 task_lease_recovery_lag）。
func TestOldestExpiredLeaseLag(t *testing.T) {
	env := newQueueEnv(t)
	ctx := context.Background()

	batchID := int64(900003)
	if _, err := env.pool.Exec(ctx, `DELETE FROM task_queue WHERE capture_batch_id = $1`, batchID); err != nil {
		t.Fatalf("清理旧数据失败: %v", err)
	}
	// 造一个已过期 2 分钟的租约（attempt 未耗尽，会被重派）。
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO task_queue (tenant_id, capture_batch_id, workflow_code, workflow_version,
		    task_name, status, priority, payload, attempt_count, max_attempts,
		    lease_token, lease_expires_at, created_at, updated_at)
		VALUES (1, $1, 'queue_metrics', '1.0', '租约回收用例', 'leased', 0, '{}'::jsonb, 1, 3,
		        gen_random_uuid(), NOW() - INTERVAL '2 minutes', NOW() - INTERVAL '5 minutes', NOW())`,
		batchID); err != nil {
		t.Fatalf("造过期租约失败: %v", err)
	}

	var lag float64
	if err := database.WithTx(ctx, env.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		value, err := env.tasks.OldestExpiredLeaseLag(ctx, tx, 0)
		lag = value
		return err
	}); err != nil {
		t.Fatalf("统计回收延迟失败: %v", err)
	}
	if lag < 110 || lag > 180 {
		t.Fatalf("最久过期租约应约 120s，实际 %.1f", lag)
	}

	// 回收后不应再有"过期租约"（延迟归零）。
	if err := database.WithTx(ctx, env.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		_, _, err := env.tasks.RecoverExpiredLeases(ctx, tx, 100)
		return err
	}); err != nil {
		t.Fatalf("回收失败: %v", err)
	}
	if err := database.WithTx(ctx, env.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		value, err := env.tasks.OldestExpiredLeaseLag(ctx, tx, 0)
		lag = value
		return err
	}); err != nil {
		t.Fatalf("回收后统计失败: %v", err)
	}
	if lag != 0 {
		t.Fatalf("回收后延迟应为 0，实际 %.1f", lag)
	}
}
