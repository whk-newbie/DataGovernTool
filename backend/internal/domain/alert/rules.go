// Package alert 实现 Agent 监控阈值评估（09 §六：告警规则）。
//
// 纯函数：输入 Agent 快照与配置阈值，输出告警清单；
// 阈值统一来自 config.AlertsConfig（24 号 Config），代码内不写死。
package alert

import (
	"fmt"
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
)

// 告警类型（09 §6.1）。
const (
	TypeAgentOffline = "agent_offline"
	TypeHighCPU      = "high_cpu"
	TypeHighMemory   = "high_memory"
	TypeBrowserLeak  = "browser_leak"
	TypeLowDisk      = "low_disk"
)

// 告警级别。
const (
	LevelCritical = "critical"
	LevelWarning  = "warning"
)

// AgentSnapshot 是评估所需的 Agent 快照（09 §二 agents 扩展列）。
type AgentSnapshot struct {
	AgentID             int64
	AgentName           string
	TenantID            int64
	Status              string
	LastHeartbeatAt     *time.Time
	CPUUsagePercent     float64
	MemoryUsageMB       int64
	MemoryTotalMB       int64
	DiskUsagePercent    float64
	BrowserProcessCount int
}

// Alert 是一条告警。
type Alert struct {
	Level    string `json:"level"`
	Type     string `json:"type"`
	AgentID  int64  `json:"agent_id"`
	TenantID int64  `json:"tenant_id"`
	Name     string `json:"agent_name"`
	Message  string `json:"message"`
}

// Evaluate 按配置阈值评估单个 Agent，返回全部命中告警。
//
// 评估顺序固定（心跳 → CPU → 内存 → 浏览器 → 磁盘），便于测试与告警去重。
func Evaluate(snapshot AgentSnapshot, cfg config.AlertsConfig, now time.Time) []Alert {
	alerts := make([]Alert, 0, 3)

	// 1) 心跳超时：仅对在线（idle/running/draining）Agent 告警，已 offline 的不重复告警。
	timeout := cfg.HeartbeatTimeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	if snapshot.Status != "offline" {
		if snapshot.LastHeartbeatAt == nil {
			alerts = append(alerts, newAlert(snapshot, LevelCritical, TypeAgentOffline,
				fmt.Sprintf("Agent %s 从未上报心跳", snapshot.AgentName)))
		} else if now.Sub(*snapshot.LastHeartbeatAt) > timeout {
			alerts = append(alerts, newAlert(snapshot, LevelCritical, TypeAgentOffline,
				fmt.Sprintf("Agent %s 心跳超时 %.0f 秒（阈值 %.0f 秒）",
					snapshot.AgentName, now.Sub(*snapshot.LastHeartbeatAt).Seconds(), timeout.Seconds())))
		}
	}

	// 2) CPU 使用率。
	if cfg.CPUWarn > 0 && snapshot.CPUUsagePercent > cfg.CPUWarn {
		alerts = append(alerts, newAlert(snapshot, LevelWarning, TypeHighCPU,
			fmt.Sprintf("Agent %s CPU 使用率 %.1f%%（阈值 %.1f%%）",
				snapshot.AgentName, snapshot.CPUUsagePercent, cfg.CPUWarn)))
	}

	// 3) 内存：优先按百分比（有总量时），否则按绝对 MB 阈值。
	if snapshot.MemoryTotalMB > 0 {
		usagePercent := float64(snapshot.MemoryUsageMB) / float64(snapshot.MemoryTotalMB) * 100
		if cfg.MemoryWarnMB > 0 && usagePercent > float64(cfg.MemoryWarnMB) {
			alerts = append(alerts, newAlert(snapshot, LevelWarning, TypeHighMemory,
				fmt.Sprintf("Agent %s 内存使用率 %.1f%%（阈值 %d%%）",
					snapshot.AgentName, usagePercent, cfg.MemoryWarnMB)))
		}
	} else if cfg.MemoryWarnMB > 0 && snapshot.MemoryUsageMB > int64(cfg.MemoryWarnMB) {
		alerts = append(alerts, newAlert(snapshot, LevelWarning, TypeHighMemory,
			fmt.Sprintf("Agent %s 内存占用 %d MB（阈值 %d MB）",
				snapshot.AgentName, snapshot.MemoryUsageMB, cfg.MemoryWarnMB)))
	}

	// 4) 浏览器进程泄漏。
	if cfg.BrowserWarn > 0 && snapshot.BrowserProcessCount > cfg.BrowserWarn {
		alerts = append(alerts, newAlert(snapshot, LevelWarning, TypeBrowserLeak,
			fmt.Sprintf("Agent %s 浏览器进程数 %d（阈值 %d），疑似泄漏",
				snapshot.AgentName, snapshot.BrowserProcessCount, cfg.BrowserWarn)))
	}

	// 5) 磁盘使用率（固定 90% 上限，09 §6.1 未配置化；此处按 CPUWarn 语义使用 90）。
	if snapshot.DiskUsagePercent > 90 {
		alerts = append(alerts, newAlert(snapshot, LevelWarning, TypeLowDisk,
			fmt.Sprintf("Agent %s 磁盘使用率 %.1f%%（阈值 90%%）", snapshot.AgentName, snapshot.DiskUsagePercent)))
	}

	return alerts
}

// newAlert 构造告警。
func newAlert(snapshot AgentSnapshot, level, alertType, message string) Alert {
	return Alert{
		Level: level, Type: alertType, AgentID: snapshot.AgentID,
		TenantID: snapshot.TenantID, Name: snapshot.AgentName, Message: message,
	}
}

// DedupeKey 返回告警去重键（同 Agent 同类型在一次巡检内只报一次）。
func (a Alert) DedupeKey() string {
	return fmt.Sprintf("%s:%d", a.Type, a.AgentID)
}

// Dedupe 按去重键保留首条（同类型多条件命中时不重复告警）。
func Dedupe(alerts []Alert) []Alert {
	seen := make(map[string]struct{}, len(alerts))
	result := make([]Alert, 0, len(alerts))
	for _, item := range alerts {
		key := item.DedupeKey()
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, item)
	}
	return result
}
