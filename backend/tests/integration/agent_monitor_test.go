//go:build integration

// Package integration 的 M6 Agent 监控与告警用例（09 §2.3/§6.1）。
//
// 覆盖：心跳分钟级指标幂等 upsert、阈值告警巡检（CPU/内存/心跳超时 →
// 告警落审计 + 状态置 offline + 指标计数）、监控视图与告警附带、指标历史查询与归属校验。
package integration

import (
	"context"

	"github.com/jackc/pgx/v5"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/alert"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// monitorEnv 聚合监控被测依赖。
type monitorEnv struct {
	pool    *pgxpool.Pool
	monitor *service.AgentMonitorService
	agents  *repository.AgentRepository
}

// newMonitorEnv 装配监控服务（含 SSE 以便告警推送）。
func newMonitorEnv(t *testing.T) *monitorEnv {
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

	agentRepo := repository.NewAgentRepository()
	audit := service.NewAuditService(pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)

	monitor := service.NewAgentMonitorService(pool, agentRepo, audit, nil, metrics.New(),
		config.AlertsConfig{
			HeartbeatTimeout: 2 * time.Minute,
			CPUWarn:          80,
			MemoryWarnMB:     85,
			BrowserWarn:      20,
			FailRateWarn:     20,
		}, testLogger())
	return &monitorEnv{pool: pool, monitor: monitor, agents: agentRepo}
}

// seedMonitorAgent 建一个 Agent（可选直接设置资源与心跳）。
func (e *monitorEnv) seedMonitorAgent(t *testing.T, name string, status string, heartbeatAgo time.Duration,
	cpuPercent float64, memoryMB, memoryTotalMB int64, browserCount int) int64 {
	t.Helper()
	ctx := context.Background()
	var agentID int64
	heartbeat := time.Now().Add(-heartbeatAgo)
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO agents (tenant_id, agent_name, status, auth_type, last_heartbeat_at,
		    cpu_usage_percent, memory_usage_mb, memory_total_mb, browser_process_count)
		VALUES (1, $1, $2, 'token', $3, $4, $5, $6, $7)
		RETURNING id`, name, status, heartbeat, cpuPercent, memoryMB, memoryTotalMB, browserCount).Scan(&agentID); err != nil {
		t.Fatalf("创建 Agent 失败: %v", err)
	}
	return agentID
}

// TestAgentMetricsMinuteUpsert 覆盖 09 §2.3：同分钟多次心跳只保留一行（幂等 upsert）。
func TestAgentMetricsMinuteUpsert(t *testing.T) {
	env := newMonitorEnv(t)
	ctx := context.Background()

	agentID := env.seedMonitorAgent(t, uniqueCode("metrics_agent"), entity.AgentRunning, 5*time.Second, 10, 1024, 8192, 1)

	// 同一分钟三次上报 → 应合并为一行且取最后一次值。
	// 取「上一分钟」作为基准，避免跨分钟写入落在未来时间被查询窗口排除。
	base := time.Now().Add(-2 * time.Minute).Truncate(time.Minute).Add(10 * time.Second)
	for index, cpu := range []float64{10, 20, 30} {
		if err := env.monitor.RecordMetrics(ctx, service.RecordMetricsInput{
			AgentID: agentID, TenantID: 1, CPUPercent: cpu, MemoryMB: int64(1024 + index*100),
			WorkerCount: 2, At: base.Add(time.Duration(index) * time.Second),
		}); err != nil {
			t.Fatalf("写入指标失败: %v", err)
		}
	}

	var rows int
	var cpu float64
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(MAX(cpu_usage_percent), 0) FROM agent_metrics_history WHERE agent_id = $1`, agentID).
		Scan(&rows, &cpu); err != nil {
		t.Fatalf("查询指标历史失败: %v", err)
	}
	if rows != 1 {
		t.Fatalf("同分钟应只保留 1 行，实际 %d", rows)
	}
	if cpu != 30 {
		t.Fatalf("应保留最后一次上报值（30），实际 %.1f", cpu)
	}

	// 跨分钟 → 新行。
	if err := env.monitor.RecordMetrics(ctx, service.RecordMetricsInput{
		AgentID: agentID, TenantID: 1, CPUPercent: 40, MemoryMB: 2048, WorkerCount: 3,
		At: base.Add(time.Minute),
	}); err != nil {
		t.Fatalf("写入指标失败: %v", err)
	}
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM agent_metrics_history WHERE agent_id = $1`, agentID).Scan(&rows); err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if rows != 2 {
		t.Fatalf("跨分钟应新增一行（共 2），实际 %d", rows)
	}

	// 指标历史查询（含租户归属校验）。
	points, err := env.monitor.MetricsHistory(ctx, 1, agentID, 1)
	if err != nil {
		t.Fatalf("查询指标曲线失败: %v", err)
	}
	if len(points) != 2 {
		t.Fatalf("应查到 2 个点，实际 %d", len(points))
	}
	if _, err := env.monitor.MetricsHistory(ctx, 2, agentID, 1); err == nil {
		t.Fatal("跨租户读取指标应被拒绝")
	}
}

// TestAgentAlertSweep 覆盖 09 §6.1：阈值告警、状态置 offline 与审计留痕。
func TestAgentAlertSweep(t *testing.T) {
	env := newMonitorEnv(t)
	ctx := context.Background()

	// 1) 心跳超时 + CPU 过高 + 内存过高 + 浏览器泄漏。
	badAgent := env.seedMonitorAgent(t, uniqueCode("alert_bad"), entity.AgentRunning,
		5*time.Minute, 95, 8000, 8192, 42)
	// 2) 健康 Agent。
	goodAgent := env.seedMonitorAgent(t, uniqueCode("alert_good"), entity.AgentIdle,
		5*time.Second, 10, 512, 8192, 1)

	result, err := env.monitor.SweepAlerts(ctx, service.SweepInput{TenantID: 1})
	if err != nil {
		t.Fatalf("巡检失败: %v", err)
	}
	if result.Evaluated < 2 {
		t.Fatalf("应至少评估 2 个 Agent，实际 %d", result.Evaluated)
	}
	if result.Alerts < 4 {
		t.Fatalf("坏 Agent 应产生至少 4 条告警（心跳/CPU/内存/浏览器），实际 %d", result.Alerts)
	}
	// 说明：库中可能存在历史 Agent（其它用例遗留），故只断言「至少置位 1 个」，
	// 并通过下方两个 Agent 的状态核对确认精确行为。
	if result.Offline < 1 {
		t.Fatalf("心跳超时应至少置位 1 个 Agent offline，实际 %d", result.Offline)
	}

	// 坏 Agent 状态已置 offline（09 §6.1 第 1 条）。
	var status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM agents WHERE id = $1`, badAgent).Scan(&status); err != nil {
		t.Fatalf("查询状态失败: %v", err)
	}
	if status != entity.AgentOffline {
		t.Fatalf("心跳超时应置 offline，实际 %s", status)
	}
	// 健康 Agent 不受影响。
	if err := env.pool.QueryRow(ctx, `SELECT status FROM agents WHERE id = $1`, goodAgent).Scan(&status); err != nil {
		t.Fatalf("查询状态失败: %v", err)
	}
	if status != entity.AgentIdle {
		t.Fatalf("健康 Agent 状态不应变化，实际 %s", status)
	}

	// 告警落审计（异步入队，等待落库）。
	deadline := time.Now().Add(3 * time.Second)
	var auditCount int
	for time.Now().Before(deadline) {
		if err := env.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM audit_logs WHERE action LIKE 'agent.alert.%' AND resource_id = $1`, badAgent).
			Scan(&auditCount); err != nil {
			t.Fatalf("查询审计失败: %v", err)
		}
		if auditCount > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if auditCount == 0 {
		t.Fatal("告警应写入审计日志")
	}

	// 已 offline 的 Agent 再次巡检不重复心跳告警。
	if _, err := env.monitor.SweepAlerts(ctx, service.SweepInput{TenantID: 1}); err != nil {
		t.Fatalf("二次巡检失败: %v", err)
	}
	// 已 offline 的坏 Agent 不应被再次置位（幂等）。
	if err := env.pool.QueryRow(ctx, `SELECT status FROM agents WHERE id = $1`, badAgent).Scan(&status); err != nil {
		t.Fatalf("查询状态失败: %v", err)
	}
	if status != entity.AgentOffline {
		t.Fatalf("二次巡检后状态应保持 offline，实际 %s", status)
	}
}

// TestAgentSnapshotWindowOrdering 覆盖"Agent 数超过窗口上限时的窗口选择"（实测缺陷回归）。
//
// 背景：环境内 Agent 累积到数百个后，按 id 升序 LIMIT 的窗口被历史离线 Agent 占满，
// 导致 ① 巡检不再置位活跃 Agent 的心跳超时（监控失效）② 监控视图看不到正在运行的 Agent。
// 修复后：巡检"未离线优先 + 心跳最旧优先"，视图"最近心跳优先"。
func TestAgentSnapshotWindowOrdering(t *testing.T) {
	env := newMonitorEnv(t)
	ctx := context.Background()

	// 造两个 Agent：一个已 offline 且心跳很旧，一个 running 且心跳较新。
	oldOffline := env.seedMonitorAgent(t, uniqueCode("win_offline"), entity.AgentOffline,
		3*time.Hour, 10, 512, 8192, 1)
	freshRunning := env.seedMonitorAgent(t, uniqueCode("win_running"), entity.AgentRunning,
		10*time.Second, 20, 1024, 8192, 2)

	repo := repository.NewAgentRepository()
	var sweepFirst, overviewFirst repository.AgentSnapshotRow
	if err := database.WithTx(ctx, env.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		sweep, err := repo.ListAgentSnapshotsForSweep(ctx, tx, 1, 1)
		if err != nil {
			return err
		}
		if len(sweep) > 0 {
			sweepFirst = sweep[0]
		}
		overview, err := repo.ListAgentSnapshotsForOverview(ctx, tx, 1, 1)
		if err != nil {
			return err
		}
		if len(overview) > 0 {
			overviewFirst = overview[0]
		}
		return nil
	}); err != nil {
		t.Fatalf("查询快照窗口失败: %v", err)
	}

	// 巡检窗口首位必须是"未离线"的 Agent：已离线对象不该占据窗口（它们无需再次置位），
	// 具体是哪一个取决于环境内其它非离线 Agent 的心跳新旧（心跳最旧优先），故不断言具体 id。
	if sweepFirst.AgentID == 0 {
		t.Fatal("巡检窗口不应为空")
	}
	if sweepFirst.AgentID == oldOffline || sweepFirst.Status == entity.AgentOffline {
		t.Fatalf("巡检窗口不应被已离线 Agent 占据（实际 id=%d status=%s）", sweepFirst.AgentID, sweepFirst.Status)
	}

	// 视图窗口首位必须是最近有心跳的 Agent（不能是 3 小时无心跳的历史对象）。
	if overviewFirst.AgentID == 0 || overviewFirst.AgentID == oldOffline {
		t.Fatalf("监控视图窗口首位不应是历史离线 Agent（实际 id=%d）", overviewFirst.AgentID)
	}
	if overviewFirst.LastHeartbeatAt == nil || time.Since(*overviewFirst.LastHeartbeatAt) > time.Hour {
		t.Fatalf("监控视图窗口首位应为近期有心跳的 Agent（实际 %v）", overviewFirst.LastHeartbeatAt)
	}
	// 两个 Agent 都应存在（确保 seed 生效，避免断言落空）。
	var seeded int
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM agents WHERE id IN ($1, $2)`,
		oldOffline, freshRunning).Scan(&seeded); err != nil || seeded != 2 {
		t.Fatalf("种子 Agent 不完整: seeded=%d err=%v", seeded, err)
	}
}

// TestAgentMonitorOverview 覆盖 09 §5.1：监控视图含资源、心跳年龄与当前告警。
func TestAgentMonitorOverview(t *testing.T) {
	env := newMonitorEnv(t)
	ctx := context.Background()

	healthy := env.seedMonitorAgent(t, uniqueCode("overview_ok"), entity.AgentIdle, 3*time.Second, 20, 1024, 8192, 2)
	noisy := env.seedMonitorAgent(t, uniqueCode("overview_cpu"), entity.AgentRunning, 3*time.Second, 92, 1024, 8192, 2)

	overview, err := env.monitor.Overview(ctx, 1)
	if err != nil {
		t.Fatalf("查询监控视图失败: %v", err)
	}

	byID := map[int64]service.AgentOverview{}
	for _, item := range overview {
		byID[item.AgentID] = item
	}
	good, ok := byID[healthy]
	if !ok {
		t.Fatal("监控视图应包含健康 Agent")
	}
	if len(good.Alerts) != 0 {
		t.Fatalf("健康 Agent 不应有告警: %+v", good.Alerts)
	}
	if good.HeartbeatAgeSeconds < 0 {
		t.Fatalf("心跳年龄不应为负: %.1f", good.HeartbeatAgeSeconds)
	}

	busy, ok := byID[noisy]
	if !ok {
		t.Fatal("监控视图应包含高 CPU Agent")
	}
	foundCPU := false
	for _, item := range busy.Alerts {
		if item.Type == alert.TypeHighCPU {
			foundCPU = true
		}
	}
	if !foundCPU {
		t.Fatalf("高 CPU Agent 应带 high_cpu 告警: %+v", busy.Alerts)
	}
}
