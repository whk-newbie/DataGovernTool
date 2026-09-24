package alert

import (
	"testing"
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
)

// testConfig 构造测试阈值。
func testConfig() config.AlertsConfig {
	return config.AlertsConfig{
		HeartbeatTimeout: 90 * time.Second,
		CPUWarn:          80,
		MemoryWarnMB:     85, // 有总量时按百分比解释
		BrowserWarn:      20,
	}
}

// TestEvaluateHealthy 验证健康 Agent 不产生告警。
func TestEvaluateHealthy(t *testing.T) {
	now := time.Now()
	heartbeat := now.Add(-10 * time.Second)
	snapshot := AgentSnapshot{
		AgentID: 1, AgentName: "agent-a", TenantID: 1, Status: "idle",
		LastHeartbeatAt: &heartbeat, CPUUsagePercent: 10, MemoryUsageMB: 1024, MemoryTotalMB: 8192,
		BrowserProcessCount: 2, DiskUsagePercent: 30,
	}
	if alerts := Evaluate(snapshot, testConfig(), now); len(alerts) != 0 {
		t.Fatalf("健康 Agent 不应告警: %+v", alerts)
	}
}

// TestEvaluateThresholds 验证各阈值命中与级别（09 §6.1）。
func TestEvaluateThresholds(t *testing.T) {
	now := time.Now()
	base := AgentSnapshot{
		AgentID: 1, AgentName: "agent-a", TenantID: 1, Status: "running",
		LastHeartbeatAt: ptr(now.Add(-10 * time.Second)),
		MemoryTotalMB:   8192, DiskUsagePercent: 30,
	}

	cases := map[string]struct {
		mutate    func(*AgentSnapshot)
		alertType string
		level     string
	}{
		"心跳超时": {
			mutate:    func(s *AgentSnapshot) { s.LastHeartbeatAt = ptr(now.Add(-5 * time.Minute)) },
			alertType: TypeAgentOffline,
			level:     LevelCritical,
		},
		"从未心跳": {
			mutate:    func(s *AgentSnapshot) { s.LastHeartbeatAt = nil },
			alertType: TypeAgentOffline,
			level:     LevelCritical,
		},
		"CPU 过高": {
			mutate:    func(s *AgentSnapshot) { s.CPUUsagePercent = 95 },
			alertType: TypeHighCPU,
			level:     LevelWarning,
		},
		"内存过高（百分比）": {
			mutate:    func(s *AgentSnapshot) { s.MemoryUsageMB = 8000 },
			alertType: TypeHighMemory,
			level:     LevelWarning,
		},
		"浏览器进程泄漏": {
			mutate:    func(s *AgentSnapshot) { s.BrowserProcessCount = 42 },
			alertType: TypeBrowserLeak,
			level:     LevelWarning,
		},
		"磁盘告警": {
			mutate:    func(s *AgentSnapshot) { s.DiskUsagePercent = 95 },
			alertType: TypeLowDisk,
			level:     LevelWarning,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			snapshot := base
			tc.mutate(&snapshot)
			alerts := Evaluate(snapshot, testConfig(), now)
			if len(alerts) == 0 {
				t.Fatal("应产生告警")
			}
			found := false
			for _, item := range alerts {
				if item.Type == tc.alertType && item.Level == tc.level {
					found = true
				}
			}
			if !found {
				t.Fatalf("期望 %s(%s)，实际 %+v", tc.alertType, tc.level, alerts)
			}
		})
	}
}

// TestEvaluateSkipsOfflineAgent 验证已 offline 的 Agent 不重复心跳告警。
func TestEvaluateSkipsOfflineAgent(t *testing.T) {
	now := time.Now()
	snapshot := AgentSnapshot{
		AgentID: 1, AgentName: "agent-a", Status: "offline",
		LastHeartbeatAt: ptr(now.Add(-30 * time.Minute)),
	}
	alerts := Evaluate(snapshot, testConfig(), now)
	for _, item := range alerts {
		if item.Type == TypeAgentOffline {
			t.Fatalf("已 offline 的 Agent 不应重复心跳告警: %+v", alerts)
		}
	}
}

// TestDedupe 验证同类告警去重。
func TestDedupe(t *testing.T) {
	alerts := []Alert{
		{Type: TypeHighCPU, AgentID: 1},
		{Type: TypeHighCPU, AgentID: 1},
		{Type: TypeHighCPU, AgentID: 2},
		{Type: TypeHighMemory, AgentID: 1},
	}
	deduped := Dedupe(alerts)
	if len(deduped) != 3 {
		t.Fatalf("去重后应为 3 条，实际 %d（%+v）", len(deduped), deduped)
	}
}

// ptr 返回指针（测试辅助）。
func ptr[T any](value T) *T { return &value }
