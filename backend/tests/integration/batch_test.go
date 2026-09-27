//go:build integration

// Package integration 的采集批次用例（18 §3.2 封存闸口；25 §3.2 批次页）。
//
// 覆盖：列表（状态/关键词过滤 + 机构范围裁剪）→ 详情（含资产执行情况）→ 封存闸口
// （未排空拒绝）→ 排空后封存 → 解封（原因必填）→ 幂等与状态约束。
package integration

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// batchEnv 聚合批次被测依赖。
type batchEnv struct {
	pool    *pgxpool.Pool
	batches *service.BatchService
}

// newBatchEnv 装配批次服务（SSE 为 nil：单测不校验实时推送）。
func newBatchEnv(t *testing.T) *batchEnv {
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

	batches := service.NewBatchService(pool, repository.NewBatchRepository(), audit, nil, testLogger())
	return &batchEnv{pool: pool, batches: batches}
}

// seedBatch 造一个批次（含可选任务），返回批次 id 与编号。
func (e *batchEnv) seedBatch(t *testing.T, taskStatuses map[string]int) (int64, string) {
	t.Helper()
	ctx := context.Background()
	no := uniqueCode("HTTP_BATCH")
	var batchID int64
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO capture_batches (tenant_id, capture_batch_no, name, status, source_systems, created_by)
		VALUES (1, $1, $2, 'capture_completed', ARRAY['his','lis'], 'integration-test')
		RETURNING id`, no, "批次用例 "+no).Scan(&batchID); err != nil {
		t.Fatalf("造批次失败: %v", err)
	}
	for status, count := range taskStatuses {
		for index := 0; index < count; index++ {
			// task_queue 无 task_type 列（任务类型由 workflow_code 表达，11 §5.1）。
			if _, err := e.pool.Exec(ctx, `
				INSERT INTO task_queue (tenant_id, capture_batch_id, workflow_code, workflow_version,
				    task_name, status, priority, payload)
				VALUES (1, $2, 'capture_basic', '1.0.0', $1, $3, 0, '{}'::jsonb)`,
				"批次任务 "+no, batchID, status); err != nil {
				t.Fatalf("造任务失败: %v", err)
			}
		}
	}
	return batchID, no
}

// TestBatchListDetailAndSealGate 覆盖 18 §3.2 封存闸口与详情读取。
func TestBatchListDetailAndSealGate(t *testing.T) {
	env := newBatchEnv(t)
	ctx := context.Background()

	// 1) 造批次：一个已排空（含 2 个 succeeded），一个仍 pending。
	sealableID, sealableNo := env.seedBatch(t, map[string]int{"succeeded": 2, "failed": 1})
	busyID, _ := env.seedBatch(t, map[string]int{"pending": 1, "leased": 1})

	// 2) 列表：关键词命中（列表读取与详情口径一致）。
	batches, total, err := env.batches.ListBatches(ctx, service.ListBatchesInput{
		Scope: database.TenantScope(1), Keyword: sealableNo, Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("查询批次列表失败: %v", err)
	}
	if total == 0 || len(batches) == 0 {
		t.Fatalf("关键词应命中批次 %s", sealableNo)
	}
	found := batches[0]
	if found.CaptureBatchNo != sealableNo {
		t.Fatalf("命中批次不符: %s", found.CaptureBatchNo)
	}
	if found.TaskStats["succeeded"] != 2 || found.TaskStats["failed"] != 1 {
		t.Fatalf("任务统计不符: %+v", found.TaskStats)
	}
	if found.OutstandingTasks() != 0 {
		t.Fatalf("已排空批次不应有未完成任务: %d", found.OutstandingTasks())
	}

	// 3) 详情：含资产执行情况（本用例未造资产绑定，故为空但不报错）。
	detail, err := env.batches.GetBatch(ctx, database.TenantScope(1), sealableID)
	if err != nil {
		t.Fatalf("查询批次详情失败: %v", err)
	}
	if detail.Batch.ID != sealableID {
		t.Fatalf("详情批次 id 不符: %d", detail.Batch.ID)
	}

	// 4) 封存闸口：未排空批次拒绝（错误信息含 pending/leased 明细）。
	if _, err := env.batches.SealBatch(ctx, database.TenantScope(1), busyID, testActor()); err == nil {
		t.Fatal("未排空批次应拒绝封存")
	}
	busy, err := env.batches.GetBatch(ctx, database.TenantScope(1), busyID)
	if err != nil {
		t.Fatalf("读取未排空批次失败: %v", err)
	}
	if busy.Batch.Status != "capture_completed" {
		t.Fatalf("闸口拒绝后状态不应变化，实际 %s", busy.Batch.Status)
	}

	// 5) 排空后封存成功：状态迁移 + sealed_at 落库。
	if _, err := env.pool.Exec(ctx, `
		UPDATE task_queue SET status = 'succeeded' WHERE capture_batch_id = $1`, busyID); err != nil {
		t.Fatalf("排空批次失败: %v", err)
	}
	sealed, err := env.batches.SealBatch(ctx, database.TenantScope(1), busyID, testActor())
	if err != nil {
		t.Fatalf("封存失败: %v", err)
	}
	if sealed.Status != "sealed" || sealed.SealedAt == nil {
		t.Fatalf("封存后状态/时间不符: %+v", sealed)
	}

	// 6) 重复封存：状态约束拒绝（sealed 不在可封存集合内）。
	if _, err := env.batches.SealBatch(ctx, database.TenantScope(1), busyID, testActor()); err == nil {
		t.Fatal("已封存批次不应可再次封存")
	}

	// 7) 解封：原因必填 + 状态回退 + sealed_at 清空。
	if _, err := env.batches.UnsealBatch(ctx, database.TenantScope(1), busyID, "   ", testActor()); err == nil {
		t.Fatal("解封原因必填")
	}
	unsealed, err := env.batches.UnsealBatch(ctx, database.TenantScope(1), busyID, "补采缺失记录", testActor())
	if err != nil {
		t.Fatalf("解封失败: %v", err)
	}
	if unsealed.Status != "capture_completed" || unsealed.SealedAt != nil {
		t.Fatalf("解封后状态/时间不符: %+v", unsealed)
	}

	// 8) 机构范围裁剪：显式空范围（空切片）应返回空集（fail-closed）。
	empty, emptyTotal, err := env.batches.ListBatches(ctx, service.ListBatchesInput{
		Scope: database.Scope{TenantID: 1, OrgUnitIDs: []int64{}}, Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("空范围查询失败: %v", err)
	}
	if emptyTotal != 0 || len(empty) != 0 {
		t.Fatalf("空机构范围应返回空集: total=%d items=%d", emptyTotal, len(empty))
	}
}
