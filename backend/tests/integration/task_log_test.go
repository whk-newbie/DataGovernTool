//go:build integration

// Package integration 的 M5 任务运行日志链路用例（11 §5、§11）。
//
// 覆盖：热层写入 → 按 task_id / task_name / run_id 检索 → 归档到冷层（幂等）→
// 热层 key 清理 → 冷层回退查询；以及批量上限与非法条目跳过。
package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/redis/go-redis/v9"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/logentry"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// logEnv 聚合 M5 被测依赖。
type logEnv struct {
	redis *redis.Client
	mongo *mongo.Database
	svc   *service.TaskLogService
}

// newLogEnv 连接 Redis 与 Mongo 并装配日志服务。
func newLogEnv(t *testing.T) *logEnv {
	t.Helper()
	ctx := context.Background()

	redisClient := redis.NewClient(&redis.Options{Addr: envOr("DGP_TEST_REDIS", "localhost:6379")})
	if err := redisClient.Ping(ctx).Err(); err != nil {
		t.Fatalf("Redis 不可用（请先 make dev-up）: %v", err)
	}
	t.Cleanup(func() { _ = redisClient.Close() })

	mongoURI := envOr("DGP_TEST_MONGO_URI", "mongodb://app:app@localhost:27017/?authSource=admin")
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
	if err != nil {
		t.Fatalf("连接 MongoDB 失败: %v", err)
	}
	if err := client.Ping(ctx, nil); err != nil {
		t.Fatalf("MongoDB 不可用（请先 make dev-up）: %v", err)
	}
	t.Cleanup(func() { _ = client.Disconnect(ctx) })

	database := client.Database(envOr("DGP_TEST_MONGO_DB", "rpa_logs_test"))
	t.Cleanup(func() { _ = database.Collection("task_logs").Drop(ctx) })

	svc := service.NewTaskLogService(redisClient, database, metrics.New(),
		config.LogConfig{StreamMaxLen: 1000, ArchiveBatchSize: 500}, testLogger())
	return &logEnv{redis: redisClient, mongo: database, svc: svc}
}

// makeEntry 构造一条日志。
func makeEntry(tenantID, taskID, runID int64, taskName, level, message string, seq int64) logentry.Entry {
	return logentry.Entry{
		TaskType: logentry.TaskTypeCapture, TaskID: taskID, TaskName: taskName, RunID: runID,
		CaptureBatchID: 7, AgentID: 3, WorkerID: 0, Level: level, Message: message,
		TenantID: tenantID, Seq: seq, TS: time.Now().Add(time.Duration(seq) * time.Millisecond),
	}
}

// TestTaskLogWriteAndQueryByTaskID 覆盖 11 §十六：按任务 id 查询（热层）。
func TestTaskLogWriteAndQueryByTaskID(t *testing.T) {
	env := newLogEnv(t)
	ctx := context.Background()

	taskID := time.Now().UnixNano() % 1_000_000
	taskName := fmt.Sprintf("居民档案采集-%d", taskID)
	entries := []logentry.Entry{
		makeEntry(1, taskID, 88, taskName, logentry.LevelInfo, "登录目标系统成功", 1),
		makeEntry(1, taskID, 88, taskName, logentry.LevelError, "第 2 页元素未找到，将重试", 2),
		makeEntry(1, taskID, 88, taskName, logentry.LevelSuccess, "任务完成，共 12 条", 3),
	}
	if err := env.svc.Write(ctx, entries); err != nil {
		t.Fatalf("写入日志失败: %v", err)
	}
	t.Cleanup(func() {
		_ = env.redis.Del(context.Background(), logentry.StreamKeyFor(1, logentry.TaskTypeCapture, taskID)).Err()
	})

	// 按任务 id 检索：热层命中，时间倒序（最新在前）。
	page, err := env.svc.List(ctx, service.TaskLogQuery{
		TenantID: 1, TaskType: logentry.TaskTypeCapture, TaskID: taskID, Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(page.Items) != 3 {
		t.Fatalf("应检索到 3 条日志，实际 %d", len(page.Items))
	}
	if page.Source != "hot" {
		t.Fatalf("数据来源应为 hot，实际 %s", page.Source)
	}
	if page.Items[0].Message != "任务完成，共 12 条" {
		t.Fatalf("应时间倒序（最新在前），实际首条 %q", page.Items[0].Message)
	}
	if page.Items[0].TaskName != taskName {
		t.Fatalf("任务名未随日志携带: %q", page.Items[0].TaskName)
	}

	// 级别过滤。
	filtered, err := env.svc.List(ctx, service.TaskLogQuery{
		TenantID: 1, TaskType: logentry.TaskTypeCapture, TaskID: taskID,
		Level: logentry.LevelError, Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(filtered.Items) != 1 || filtered.Items[0].Level != logentry.LevelError {
		t.Fatalf("级别过滤不正确: %+v", filtered.Items)
	}

	// 未指定任务维度：拒绝（日志必须按任务/运行区分）。
	if _, err := env.svc.List(ctx, service.TaskLogQuery{TenantID: 1, Page: 1, PageSize: 10}); err == nil {
		t.Fatal("未指定 task_id/task_name/run_id 应被拒绝")
	}
}

// TestTaskLogArchiveAndColdFallback 覆盖 11 §11.2/§11.3：归档幂等 + key 清理 + 冷层回退。
func TestTaskLogArchiveAndColdFallback(t *testing.T) {
	env := newLogEnv(t)
	ctx := context.Background()

	taskID := time.Now().UnixNano()%1_000_000 + 1
	taskName := fmt.Sprintf("回填任务-%d", taskID)
	entries := []logentry.Entry{
		makeEntry(1, taskID, 99, taskName, logentry.LevelInfo, "开始回填", 1),
		makeEntry(1, taskID, 99, taskName, logentry.LevelError, "字段 id_card 校验失败", 2),
	}
	if err := env.svc.Write(ctx, entries); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	key := logentry.StreamKeyFor(1, logentry.TaskTypeCapture, taskID)

	// 归档一轮：冷层写入 + 消费确认 + 空 key 清理。
	archived, cleaned, err := env.svc.ArchiveOnce(ctx, 500)
	if err != nil {
		t.Fatalf("归档失败: %v", err)
	}
	if archived < 2 {
		t.Fatalf("应归档至少 2 条，实际 %d", archived)
	}
	if cleaned < 1 {
		t.Fatalf("消费完后应清理任务 key，实际清理 %d", cleaned)
	}
	if exists, _ := env.redis.Exists(ctx, key).Result(); exists != 0 {
		t.Fatal("归档确认后热层 key 应被删除（11 §11.1）")
	}

	// 冷层落库校验（含稳定 _id）。
	var doc map[string]any
	if err := env.mongo.Collection("task_logs").FindOne(ctx, bson.M{"_id": entries[0].DocID()}).Decode(&doc); err != nil {
		t.Fatalf("冷层未找到日志: %v", err)
	}
	if doc["task_name"] != taskName || doc["task_id"] != int64(taskID) {
		t.Fatalf("冷层文档字段不正确: %+v", doc)
	}

	// 热层已清空 → 查询自动回退冷层。
	page, err := env.svc.List(ctx, service.TaskLogQuery{
		TenantID: 1, TaskType: logentry.TaskTypeCapture, TaskID: taskID, Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("冷层回退应返回 2 条，实际 %d", len(page.Items))
	}
	if page.Source != "hot+cold" {
		t.Fatalf("数据来源应含冷层，实际 %s", page.Source)
	}

	// 归档幂等：重复归档不产生重复文档（replaceOne upsert + 稳定 _id）。
	if err := env.svc.Write(ctx, entries); err != nil {
		t.Fatalf("重写失败: %v", err)
	}
	if _, _, err := env.svc.ArchiveOnce(ctx, 500); err != nil {
		t.Fatalf("二次归档失败: %v", err)
	}
	count, err := env.mongo.Collection("task_logs").CountDocuments(ctx, bson.M{"task_id": taskID})
	if err != nil {
		t.Fatalf("统计冷层文档失败: %v", err)
	}
	if count != 2 {
		t.Fatalf("幂等归档后应仍为 2 条，实际 %d", count)
	}
}

// TestTaskLogQueryByTaskNameAndRun 覆盖按任务名与 run 视角检索（11 §5.6）。
func TestTaskLogQueryByTaskNameAndRun(t *testing.T) {
	env := newLogEnv(t)
	ctx := context.Background()

	suffix := time.Now().UnixNano() % 1_000_000
	taskA := suffix * 10
	taskB := suffix*10 + 1
	runID := suffix*10 + 7
	namePrefix := fmt.Sprintf("档案采集-%d", suffix)

	batch := []logentry.Entry{
		makeEntry(1, taskA, runID, namePrefix+"-张三", logentry.LevelInfo, "抓取完成", 1),
		makeEntry(1, taskB, runID, namePrefix+"-李四", logentry.LevelWarning, "字段缺失", 2),
	}
	if err := env.svc.Write(ctx, batch); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	t.Cleanup(func() {
		_ = env.redis.Del(context.Background(),
			logentry.StreamKeyFor(1, logentry.TaskTypeCapture, taskA),
			logentry.StreamKeyFor(1, logentry.TaskTypeCapture, taskB)).Err()
	})

	// 按任务名（包含匹配）检索：应同时命中两个任务。
	byName, err := env.svc.List(ctx, service.TaskLogQuery{
		TenantID: 1, TaskName: namePrefix, Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("按任务名查询失败: %v", err)
	}
	if len(byName.Items) != 2 {
		t.Fatalf("按任务名应命中 2 条，实际 %d", len(byName.Items))
	}

	// run 视角检索：两条共享同一 run。
	byRun, err := env.svc.List(ctx, service.TaskLogQuery{
		TenantID: 1, RunID: runID, Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("按 run 查询失败: %v", err)
	}
	if len(byRun.Items) != 2 {
		t.Fatalf("按 run 应命中 2 条，实际 %d", len(byRun.Items))
	}

	// 关键词过滤。
	byKeyword, err := env.svc.List(ctx, service.TaskLogQuery{
		TenantID: 1, TaskName: namePrefix, Keyword: "字段缺失", Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("关键词查询失败: %v", err)
	}
	if len(byKeyword.Items) != 1 || byKeyword.Items[0].Message != "字段缺失" {
		t.Fatalf("关键词过滤不正确: %+v", byKeyword.Items)
	}
}

// TestTaskLogSkipsInvalidAndLimitsBatch 覆盖批量上限与非法条目跳过。
func TestTaskLogSkipsInvalidAndLimitsBatch(t *testing.T) {
	env := newLogEnv(t)
	ctx := context.Background()
	taskID := time.Now().UnixNano()%1_000_000 + 2

	// 非法条目（缺 task_id）不阻断整批。
	valid := makeEntry(1, taskID, 0, "混合批次", logentry.LevelInfo, "合法日志", 1)
	invalid := valid
	invalid.TaskID = 0
	if err := env.svc.Write(ctx, []logentry.Entry{invalid, valid}); err != nil {
		t.Fatalf("单条非法不应导致整批失败: %v", err)
	}
	t.Cleanup(func() {
		_ = env.redis.Del(context.Background(), logentry.StreamKeyFor(1, logentry.TaskTypeCapture, taskID)).Err()
	})
	page, err := env.svc.List(ctx, service.TaskLogQuery{
		TenantID: 1, TaskType: logentry.TaskTypeCapture, TaskID: taskID, Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("应只写入 1 条合法日志，实际 %d", len(page.Items))
	}

	// 超过单批上限：拒绝。
	tooMany := make([]logentry.Entry, logentry.MaxBatchSize+1)
	for index := range tooMany {
		tooMany[index] = makeEntry(1, taskID, 0, "超限批次", logentry.LevelInfo, "x", int64(index+1))
	}
	if err := env.svc.Write(ctx, tooMany); err == nil {
		t.Fatal("超过单批上限应被拒绝")
	}
}

// TestTaskLogQcRunTaskType 验证非采集类任务（QC 运行）同样可按任务区分（11 §5.5）。
func TestTaskLogQcRunTaskType(t *testing.T) {
	env := newLogEnv(t)
	ctx := context.Background()
	taskID := time.Now().UnixNano()%1_000_000 + 3

	entry := makeEntry(1, taskID, 0, "质控运行-姓名非空", logentry.LevelInfo, "规则执行完成", 1)
	entry.TaskType = logentry.TaskTypeQcRun
	if err := env.svc.Write(ctx, []logentry.Entry{entry}); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	t.Cleanup(func() {
		_ = env.redis.Del(context.Background(), logentry.StreamKeyFor(1, logentry.TaskTypeQcRun, taskID)).Err()
	})

	page, err := env.svc.List(ctx, service.TaskLogQuery{
		TenantID: 1, TaskType: logentry.TaskTypeQcRun, TaskID: taskID, Page: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].TaskType != logentry.TaskTypeQcRun {
		t.Fatalf("QC 运行日志未按任务类型区分: %+v", page.Items)
	}
}

// 编译期断言：确保 entity 包被引用（任务类型枚举来自实体层语义）。
var _ = entity.TaskSucceeded
