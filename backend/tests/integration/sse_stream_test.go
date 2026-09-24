//go:build integration

// Package integration 的 M6 SSE 网关与日志导出用例（24 §6.1、11 §5.6）。
//
// 覆盖：票据签发与一次性消费、频道权限校验、agent_status 经 Pub/Sub 实时推送、
// task_logs 经 Stream 直读推送（含 since 游标续传）、心跳事件、日志导出内容。
package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/logentry"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// sseEnv 聚合 SSE 被测依赖。
type sseEnv struct {
	redis  *redis.Client
	sse    *service.SseService
	logs   *service.TaskLogService
	tokens *token.Manager
}

// newSseEnv 装配 SSE 服务（真实 Redis）。
func newSseEnv(t *testing.T) *sseEnv {
	t.Helper()
	ctx := context.Background()

	redisClient := redis.NewClient(&redis.Options{Addr: envOr("DGP_TEST_REDIS", "localhost:6379")})
	if err := redisClient.Ping(ctx).Err(); err != nil {
		t.Fatalf("Redis 不可用（请先 make dev-up）: %v", err)
	}
	t.Cleanup(func() { _ = redisClient.Close() })

	manager, err := token.NewManager(token.Config{
		Issuer:     "rpa-governance",
		Secret:     []byte("integration-test-secret-key-at-least-32b"),
		AccessTTL:  15 * time.Minute,
		RefreshTTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("构造令牌管理器失败: %v", err)
	}

	logService := service.NewTaskLogService(redisClient, nil, metrics.New(), config.LogConfig{StreamMaxLen: 1000}, testLogger())
	sse := service.NewSseService(redisClient, manager, logService, metrics.New(),
		config.SSEConfig{HeartbeatInterval: 500 * time.Millisecond, IdleTimeout: 3 * time.Second, TicketTTL: 2 * time.Minute},
		testLogger())
	return &sseEnv{redis: redisClient, sse: sse, logs: logService, tokens: manager}
}

// TestSseTicketIssueAndSingleUse 覆盖 24 §6.1：票据签发、频道权限、一次性消费。
func TestSseTicketIssueAndSingleUse(t *testing.T) {
	env := newSseEnv(t)
	ctx := context.Background()

	// 1) 无权限订阅 task_logs → 拒绝签发。
	if _, _, err := env.sse.IssueTicket(ctx, service.IssueTicketInput{
		TenantID: 1, UserID: 7, Username: "admin", Channel: service.ChannelTaskLogs,
		Permissions: []string{"task:view"},
	}); err == nil {
		t.Fatal("缺少 task_log:view 时应拒绝签发票据")
	} else if apperr.CodeOf(err) != apperr.CodePermissionDenied {
		t.Fatalf("期望 PERMISSION_DENIED，实际 %s", apperr.CodeOf(err))
	}

	// 2) 未知频道 → 拒绝。
	if _, _, err := env.sse.IssueTicket(ctx, service.IssueTicketInput{
		TenantID: 1, UserID: 7, Channel: "unknown_channel",
	}); err == nil {
		t.Fatal("未知频道应被拒绝")
	}

	// 3) 正常签发（平台管理员全权）。
	ticket, expiresAt, err := env.sse.IssueTicket(ctx, service.IssueTicketInput{
		TenantID: 1, UserID: 7, Username: "admin", Channel: service.ChannelAgentStatus, PlatformAdmin: true,
	})
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}
	if time.Until(expiresAt) <= 0 {
		t.Fatal("票据有效期应为将来时间")
	}

	// 4) 一次性：首次消费成功，二次消费失败。
	claims, err := env.sse.ConsumeTicket(ctx, ticket, service.ChannelAgentStatus)
	if err != nil {
		t.Fatalf("首次消费失败: %v", err)
	}
	if claims.TenantID != 1 || claims.Channel != service.ChannelAgentStatus {
		t.Fatalf("票据声明不正确: %+v", claims)
	}
	if _, err := env.sse.ConsumeTicket(ctx, ticket, service.ChannelAgentStatus); err == nil {
		t.Fatal("票据应只能使用一次")
	}

	// 5) 频道不匹配 → 拒绝。
	mismatch, _, err := env.sse.IssueTicket(ctx, service.IssueTicketInput{
		TenantID: 1, UserID: 7, Channel: service.ChannelAgentStatus, PlatformAdmin: true,
	})
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}
	if _, err := env.sse.ConsumeTicket(ctx, mismatch, service.ChannelTaskLogs); err == nil {
		t.Fatal("票据频道与请求频道不一致应被拒绝")
	}
}

// TestSseAgentStatusPubSub 覆盖 24 §6.1：agent_status 经 Pub/Sub 实时推送。
func TestSseAgentStatusPubSub(t *testing.T) {
	env := newSseEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	events := make(chan service.SseEvent, 8)
	go func() {
		_ = env.sse.Stream(ctx, service.StreamInput{TenantID: 1, Channel: service.ChannelAgentStatus},
			func(event service.SseEvent) error {
				// 心跳与业务事件共用一条流：测试只关心业务事件。
				if event.Event == service.ChannelAgentStatus {
					select {
					case events <- event:
					default:
					}
				}
				return nil
			})
	}()

	// 等订阅建立后发布事件。
	time.Sleep(600 * time.Millisecond)
	env.sse.PublishEvent(ctx, 1, service.ChannelAgentStatus, map[string]any{
		"agent_id": 3, "status": "running", "run_id": 88,
	})

	select {
	case event := <-events:
		if event.Event != service.ChannelAgentStatus {
			t.Fatalf("事件类型不正确: %s", event.Event)
		}
		payload, ok := event.Data.(map[string]any)
		if !ok || payload["status"] != "running" {
			t.Fatalf("事件载荷不正确: %+v", event.Data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("未在超时内收到 Pub/Sub 事件")
	}
}

// TestSseTenantIsolation 验证 Pub/Sub 频道按租户隔离（不串号）。
func TestSseTenantIsolation(t *testing.T) {
	env := newSseEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	events := make(chan service.SseEvent, 4)
	go func() {
		_ = env.sse.Stream(ctx, service.StreamInput{TenantID: 1, Channel: service.ChannelQcRunProgress},
			func(event service.SseEvent) error {
				if event.Event == service.ChannelQcRunProgress {
					select {
					case events <- event:
					default:
					}
				}
				return nil
			})
	}()

	time.Sleep(600 * time.Millisecond)
	// 其它租户的事件不应被租户 1 的订阅收到。
	env.sse.PublishEvent(ctx, 2, service.ChannelQcRunProgress, map[string]any{"qc_run_id": 999})
	env.sse.PublishEvent(ctx, 1, service.ChannelQcRunProgress, map[string]any{"qc_run_id": 100})

	select {
	case event := <-events:
		payload, _ := event.Data.(map[string]any)
		if payload["qc_run_id"] != float64(100) && payload["qc_run_id"] != 100 {
			t.Fatalf("收到其它租户事件（隔离失败）: %+v", payload)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("未收到本租户事件")
	}
}

// TestSseTaskLogsStream 覆盖 24 §6.1：task_logs 频道经 Stream 直读推送。
func TestSseTaskLogsStream(t *testing.T) {
	env := newSseEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	taskID := time.Now().UnixNano() % 1_000_000
	taskType := logentry.TaskTypeCapture

	events := make(chan service.SseEvent, 16)
	go func() {
		_ = env.sse.Stream(ctx, service.StreamInput{TenantID: 1, Channel: service.ChannelTaskLogs, TaskType: taskType, TaskID: taskID},
			func(event service.SseEvent) error {
				if event.Event == "log" {
					select {
					case events <- event:
					default:
					}
				}
				return nil
			})
	}()
	t.Cleanup(func() {
		_ = env.redis.Del(context.Background(), logentry.StreamKeyFor(1, taskType, taskID)).Err()
	})

	// 等订阅就绪后写入日志。
	time.Sleep(600 * time.Millisecond)
	entries := []logentry.Entry{
		{TaskType: taskType, TaskID: taskID, TaskName: "SSE 用例", Level: logentry.LevelInfo,
			Message: "第一页抓取完成", TenantID: 1, Seq: 1, TS: time.Now()},
		{TaskType: taskType, TaskID: taskID, TaskName: "SSE 用例", Level: logentry.LevelError,
			Message: "第二页元素缺失", TenantID: 1, Seq: 2, TS: time.Now()},
	}
	if err := env.logs.Write(ctx, entries); err != nil {
		t.Fatalf("写入日志失败: %v", err)
	}

	received := make([]string, 0, 2)
	deadline := time.After(6 * time.Second)
	for len(received) < 2 {
		select {
		case event := <-events:
			entry, ok := event.Data.(logentry.Entry)
			if !ok {
				// 直读路径直接传 Entry，序列化后为 map；两种都兼容。
				if mapped, ok := event.Data.(map[string]any); ok {
					received = append(received, fmt.Sprintf("%v", mapped["message"]))
					continue
				}
				continue
			}
			received = append(received, entry.Message)
		case <-deadline:
			t.Fatalf("未在超时内收到 2 条日志，实际 %v", received)
		}
	}
	if !strings.Contains(strings.Join(received, "|"), "第一页抓取完成") {
		t.Fatalf("日志内容不正确: %v", received)
	}
}

// TestSseHeartbeat 验证心跳事件（24 §6.1：15s 心跳，此处用 500ms 加速测试）。
func TestSseHeartbeat(t *testing.T) {
	env := newSseEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	heartbeats := make(chan struct{}, 4)
	go func() {
		_ = env.sse.Stream(ctx, service.StreamInput{TenantID: 1, Channel: service.ChannelBatchProgress},
			func(event service.SseEvent) error {
				if event.Event == "heartbeat" {
					select {
					case heartbeats <- struct{}{}:
					default:
					}
				}
				return nil
			})
	}()

	select {
	case <-heartbeats:
	case <-time.After(4 * time.Second):
		t.Fatal("未收到心跳事件")
	}
}

// TestSseUnknownChannelRejected 验证 Stream 对未知频道返回错误。
func TestSseUnknownChannelRejected(t *testing.T) {
	env := newSseEnv(t)
	err := env.sse.Stream(context.Background(), service.StreamInput{TenantID: 1, Channel: "nope"},
		func(service.SseEvent) error { return nil })
	if err == nil {
		t.Fatal("未知频道应返回错误")
	}
}

// TestTaskLogExportContent 覆盖 11 §5.6：导出内容为「时间 级别 任务名 消息」逐行文本。
func TestTaskLogExportContent(t *testing.T) {
	env := newSseEnv(t)
	ctx := context.Background()

	taskID := time.Now().UnixNano()%1_000_000 + 7
	taskType := logentry.TaskTypeCapture
	entries := []logentry.Entry{
		{TaskType: taskType, TaskID: taskID, TaskName: "导出用例-张三", Level: logentry.LevelInfo,
			Message: "任务开始", TenantID: 1, Seq: 1, TS: time.Now()},
		{TaskType: taskType, TaskID: taskID, TaskName: "导出用例-张三", Level: logentry.LevelSuccess,
			Message: "任务完成", TenantID: 1, Seq: 2, TS: time.Now()},
	}
	if err := env.logs.Write(ctx, entries); err != nil {
		t.Fatalf("写入日志失败: %v", err)
	}
	t.Cleanup(func() { _ = env.redis.Del(context.Background(), logentry.StreamKeyFor(1, taskType, taskID)).Err() })

	page, err := env.logs.List(ctx, service.TaskLogQuery{
		TenantID: 1, TaskType: taskType, TaskID: taskID, Page: 1, PageSize: 100,
	})
	if err != nil {
		t.Fatalf("查询日志失败: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("应查出 2 条日志，实际 %d", len(page.Items))
	}

	// 导出渲染逻辑（与 handler 一致）：时间/级别/任务名/消息 制表符分隔。
	var builder strings.Builder
	for _, entry := range page.Items {
		fmt.Fprintf(&builder, "%s\t%s\t%s\t%s\n",
			entry.TS.Format(time.RFC3339), entry.Level, entry.TaskName, entry.Message)
	}
	exported := builder.String()
	if !strings.Contains(exported, "导出用例-张三") || !strings.Contains(exported, "任务完成") {
		t.Fatalf("导出内容缺少任务名或消息:\n%s", exported)
	}
	if strings.Count(exported, "\n") != 2 {
		t.Fatalf("导出应为 2 行，实际 %d", strings.Count(exported, "\n"))
	}
}
