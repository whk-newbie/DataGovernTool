//go:build integration

// Package integration 的依赖故障降级用例（24 §七 降级矩阵、§十 验收用例 7）。
//
// 与 `scripts/degradation-drill.sh`（容器级停机演练）互补：本文件用**不可达依赖**在进程内
// 复现故障，验证代码路径的降级/拒绝语义，避免停机演练污染共享环境。
//
// 覆盖：
//   - Redis 不可用：SSE 票据降级为签名票据（签发与消费仍可用）；
//   - Mongo 不可用：热层有数据时日志检索仍成功（source=hot），热层无数据时显式失败（不静默空）；
//   - PostgreSQL 不可用：作业执行器返回错误且不 panic（worker 不当空队列退出，14 语义）。
package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/logentry"
	"github.com/whk-newbie/data-governance-platform/backend/internal/executor"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// unreachableRedis 返回一个指向关闭端口的 Redis 客户端（模拟 Redis 故障）。
func unreachableRedis() *redis.Client {
	return redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 300 * time.Millisecond})
}

// unreachableMongo 返回一个指向关闭端口的 Mongo client（连接惰性，查询时才失败）。
func unreachableMongo(t *testing.T) *mongo.Client {
	t.Helper()
	client, err := mongo.Connect(context.Background(), options.Client().
		ApplyURI("mongodb://127.0.0.1:1/?serverSelectionTimeoutMS=500&connectTimeoutMS=300"))
	if err != nil {
		t.Fatalf("构造不可达 Mongo 客户端失败: %v", err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	return client
}

// newTicketManager 构造票据/令牌管理器（密钥来自测试常量）。
func newTicketManager(t *testing.T) *token.Manager {
	t.Helper()
	manager, err := token.NewManager(token.Config{
		Issuer: "integration", Secret: []byte("integration-test-secret-0123456789"),
		AccessTTL: 15 * time.Minute, RefreshTTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("构造令牌管理器失败: %v", err)
	}
	return manager
}

// TestSseTicketDegradesWithoutRedis 覆盖 24 §6.1：Redis 不可用时票据降级为签名票据。
func TestSseTicketDegradesWithoutRedis(t *testing.T) {
	ctx := context.Background()
	manager := newTicketManager(t)
	sse := service.NewSseService(unreachableRedis(), manager, nil, metrics.New(), config.SSEConfig{}, testLogger())

	ticket, expiresAt, err := sse.IssueTicket(ctx, service.IssueTicketInput{
		TenantID: 1, UserID: 2, Username: "admin", Channel: "agent_status",
		Permissions: []string{"agent:view"},
	})
	if err != nil {
		t.Fatalf("Redis 故障时票据应可签发（签名降级），实际失败: %v", err)
	}
	if strings.TrimSpace(ticket) == "" {
		t.Fatal("降级签发的票据不应为空")
	}
	if time.Until(expiresAt) <= 0 {
		t.Fatalf("票据有效期应为未来时间，实际 %s", expiresAt)
	}

	// 消费：Redis 无记录时按签名票据校验（频道绑定与租户/权限来自票据本身）。
	claims, err := sse.ConsumeTicket(ctx, ticket, "agent_status")
	if err != nil {
		t.Fatalf("降级票据应可消费，实际失败: %v", err)
	}
	if claims.TenantID != 1 || claims.Channel != "agent_status" {
		t.Fatalf("票据声明不符：tenant=%d channel=%s", claims.TenantID, claims.Channel)
	}

	// 频道不匹配必须拒绝（防票据跨频道复用）。
	if _, err := sse.ConsumeTicket(ctx, ticket, "task_logs"); err == nil {
		t.Fatal("跨频道使用降级票据应被拒绝")
	}
}

// TestTaskLogListDegradesWithColdLayerDown 覆盖 24 §七 + 11 §5.6：
// Mongo 不可用时热层结果照常返回；热层无数据时显式失败（不返回静默空集）。
func TestTaskLogListDegradesWithColdLayerDown(t *testing.T) {
	ctx := context.Background()
	redisClient := redis.NewClient(&redis.Options{Addr: envOr("DGP_TEST_REDIS", "localhost:6379")})
	if err := redisClient.Ping(ctx).Err(); err != nil {
		t.Skipf("Redis 不可用，跳过（请先 make dev-up）: %v", err)
	}
	t.Cleanup(func() { _ = redisClient.Close() })

	svc := service.NewTaskLogService(redisClient, unreachableMongo(t).Database("rpa_logs"), metrics.New(),
		config.LogConfig{StreamMaxLen: 1000, IndexTTL: time.Hour}, testLogger())

	taskName := uniqueCode("drill_task")
	entry := logentry.Entry{
		TenantID: 1, TaskType: "capture_task", TaskID: 1, TaskName: taskName, RunID: 1,
		Level: "info", Message: "降级用例热层日志", TS: time.Now().UTC(),
	}
	if err := svc.Write(ctx, []logentry.Entry{entry}); err != nil {
		t.Fatalf("写入热层日志失败: %v", err)
	}

	// 1) 热层有数据：冷层不可用不影响检索（source=hot）。
	page, err := svc.List(ctx, service.TaskLogQuery{TenantID: 1, TaskName: taskName, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("冷层不可用但热层有数据时应返回结果，实际失败: %v", err)
	}
	if len(page.Items) == 0 {
		t.Fatal("应至少返回 1 条热层日志")
	}
	if page.Source != "hot" {
		t.Fatalf("冷层不可用时来源应为 hot，实际 %s", page.Source)
	}

	// 2) 热层无数据：必须显式失败，不能把“查不到”伪装成“无日志”（合规检索语义）。
	if _, err := svc.List(ctx, service.TaskLogQuery{
		TenantID: 1, TaskName: uniqueCode("drill_missing"), Page: 1, PageSize: 10,
	}); err == nil {
		t.Fatal("冷层不可用且热层无数据时应返回错误，而不是空结果")
	}
}

// TestJobExecutorDegradesWithPostgresDown 覆盖 24 §七 + 14 语义：
// PG 不可用时作业执行器返回错误且不 panic（worker 不得当空队列退出）。
func TestJobExecutorDegradesWithPostgresDown(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, "postgres://app:app@127.0.0.1:1/rpa_governance?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatalf("构造不可达 PG 连接池失败: %v", err)
	}
	t.Cleanup(pool.Close)

	sink := &progressRecorder{}
	jobExec := executor.NewJobExecutor(pool, repository.NewJobRepository(), sink, config.SchedulerConfig{}, nil, testLogger())
	jobExec.Register(service.JobTypePkgImport, func(context.Context, *entity.BackgroundJob, func(string, int, string)) error {
		t.Fatal("PG 不可用时不应执行到处理器")
		return nil
	})

	handled, err := jobExec.RunOnce(ctx)
	if err == nil {
		t.Fatal("PG 不可用时 RunOnce 应返回错误（fail-closed）")
	}
	if handled {
		t.Fatal("PG 不可用时不应报告已处理作业")
	}
}
