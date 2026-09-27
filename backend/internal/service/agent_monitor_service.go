package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/alert"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// AgentMonitorService 负责 Agent 监控：指标落库、阈值告警评估与监控视图（09 §二/§6）。
type AgentMonitorService struct {
	pool    *pgxpool.Pool
	agents  *repository.AgentRepository
	audit   *AuditService
	sse     *SseService
	metrics *metrics.Metrics
	alerts  config.AlertsConfig
	log     *slog.Logger
}

// NewAgentMonitorService 构造监控服务。
func NewAgentMonitorService(
	pool *pgxpool.Pool,
	agents *repository.AgentRepository,
	audit *AuditService,
	sse *SseService,
	metricsInstance *metrics.Metrics,
	alerts config.AlertsConfig,
	log *slog.Logger,
) *AgentMonitorService {
	return &AgentMonitorService{pool: pool, agents: agents, audit: audit, sse: sse,
		metrics: metricsInstance, alerts: alerts, log: log}
}

// RecordMetricsInput 是心跳触发的指标写入输入。
type RecordMetricsInput struct {
	AgentID     int64
	TenantID    int64
	CPUPercent  float64
	MemoryMB    int64
	WorkerCount int
	At          time.Time
}

// RecordMetrics 按分钟幂等写入资源指标（09 §2.3：同分钟多次心跳只留一行）。
func (s *AgentMonitorService) RecordMetrics(ctx context.Context, input RecordMetricsInput) error {
	at := input.At
	if at.IsZero() {
		at = time.Now()
	}
	// 截断到分钟：与唯一索引 (agent_id, metric_time) 配合实现分钟聚合。
	minute := at.UTC().Truncate(time.Minute)

	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		return s.agents.UpsertAgentMetrics(ctx, tx, input.AgentID, minute, input.CPUPercent, input.MemoryMB, input.WorkerCount)
	}); err != nil {
		return apperr.Wrap(apperr.CodeCommonInternal, "写入 Agent 指标失败", err)
	}
	return nil
}

// SweepInput 是巡检输入。
type SweepInput struct {
	// TenantID 为 0 表示全租户巡检（调度器使用）。
	TenantID int64
	Limit    int
}

// SweepResult 是巡检结果。
type SweepResult struct {
	Evaluated int `json:"evaluated"`
	Alerts    int `json:"alerts"`
	Offline   int `json:"marked_offline"`
}

// SweepAlerts 巡检全部 Agent：评估阈值 → 写审计与指标 → 心跳超时置 offline（09 §6.1）。
func (s *AgentMonitorService) SweepAlerts(ctx context.Context, input SweepInput) (*SweepResult, error) {
	limit := input.Limit
	if limit <= 0 {
		limit = 500
	}
	now := time.Now()
	result := &SweepResult{}

	var collected []alert.Alert
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		// 用巡检专用排序（未离线优先 + 心跳最旧优先）：避免历史离线 Agent 占满窗口，
		// 导致活跃 Agent 的心跳超时永远不会被置位（实测缺陷，见 repository 注释）。
		snapshots, err := s.agents.ListAgentSnapshotsForSweep(ctx, tx, input.TenantID, limit)
		if err != nil {
			return err
		}
		result.Evaluated = len(snapshots)

		for _, snapshot := range snapshots {
			alerts := alert.Dedupe(alert.Evaluate(alert.AgentSnapshot{
				AgentID: snapshot.AgentID, AgentName: snapshot.AgentName, TenantID: snapshot.TenantID,
				Status: snapshot.Status, LastHeartbeatAt: snapshot.LastHeartbeatAt,
				CPUUsagePercent: snapshot.CPUUsagePercent, MemoryUsageMB: snapshot.MemoryUsageMB,
				MemoryTotalMB: snapshot.MemoryTotalMB, DiskUsagePercent: snapshot.DiskUsagePercent,
				BrowserProcessCount: snapshot.BrowserProcessCount,
			}, s.alerts, now))
			if len(alerts) == 0 {
				continue
			}
			collected = append(collected, alerts...)

			// 心跳超时联动状态置位（09 §6.1 第 1 条）。
			for _, item := range alerts {
				if item.Type != alert.TypeAgentOffline {
					continue
				}
				if err := s.agents.MarkAgentOfflineWithReason(ctx, tx, snapshot.AgentID); err != nil {
					return err
				}
				result.Offline++
			}
		}
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "Agent 巡检失败", err)
	}

	// 告警落审计 + 指标 + 实时推送（事务外，失败不影响巡检结论）。
	for _, item := range collected {
		if s.metrics != nil {
			s.metrics.RecordAlert(item.Type)
		}
		if s.sse != nil {
			s.sse.PublishEvent(ctx, item.TenantID, ChannelAgentStatus, map[string]any{
				"alert_type": item.Type, "level": item.Level, "agent_id": item.AgentID, "message": item.Message,
			})
		}
		s.writeAlertAudit(ctx, item)
	}
	result.Alerts = len(collected)

	if len(collected) > 0 {
		s.log.Warn("Agent 监控巡检产生告警",
			slog.Int("evaluated", result.Evaluated),
			slog.Int("alerts", result.Alerts),
			slog.Int("marked_offline", result.Offline),
		)
	}
	return result, nil
}

// AgentOverview 返回租户的 Agent 监控视图（09 §5.1）。
type AgentOverview struct {
	AgentID             int64         `json:"agent_id"`
	AgentName           string        `json:"agent_name"`
	Status              string        `json:"status"`
	ImageVersion        string        `json:"image_version,omitempty"`
	CurrentRunID        *int64        `json:"current_run_id,omitempty"`
	CurrentWorkflowCode string        `json:"current_workflow_code,omitempty"`
	CPUUsagePercent     float64       `json:"cpu_usage_percent"`
	MemoryUsageMB       int64         `json:"memory_usage_mb"`
	MemoryTotalMB       int64         `json:"memory_total_mb"`
	DiskUsagePercent    float64       `json:"disk_usage_percent"`
	BrowserProcessCount int           `json:"browser_process_count"`
	LastHeartbeatAt     *time.Time    `json:"last_heartbeat_at,omitempty"`
	HeartbeatAgeSeconds float64       `json:"heartbeat_age_seconds"`
	Alerts              []alert.Alert `json:"alerts"`
}

// Overview 汇总租户 Agent 状态与当前告警（前端监控页数据源）。
func (s *AgentMonitorService) Overview(ctx context.Context, tenantID int64) ([]AgentOverview, error) {
	now := time.Now()
	var overview []AgentOverview
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		// 监控视图按"最近心跳优先"取窗：Agent 数超过上限时被截断的是最久无心跳的历史对象，
		// 而不是正在运行的 Agent（实测缺陷，见 repository 注释）。
		snapshots, err := s.agents.ListAgentSnapshotsForOverview(ctx, tx, tenantID, 500)
		if err != nil {
			return err
		}
		overview = make([]AgentOverview, 0, len(snapshots))
		for _, snapshot := range snapshots {
			item := AgentOverview{
				AgentID: snapshot.AgentID, AgentName: snapshot.AgentName, Status: snapshot.Status,
				ImageVersion: snapshot.ImageVersion, CurrentRunID: snapshot.CurrentRunID,
				CurrentWorkflowCode: snapshot.CurrentWorkflowCode, CPUUsagePercent: snapshot.CPUUsagePercent,
				MemoryUsageMB: snapshot.MemoryUsageMB, MemoryTotalMB: snapshot.MemoryTotalMB,
				DiskUsagePercent: snapshot.DiskUsagePercent, BrowserProcessCount: snapshot.BrowserProcessCount,
				LastHeartbeatAt: snapshot.LastHeartbeatAt,
			}
			if snapshot.LastHeartbeatAt != nil {
				item.HeartbeatAgeSeconds = now.Sub(*snapshot.LastHeartbeatAt).Seconds()
			}
			item.Alerts = alert.Dedupe(alert.Evaluate(alert.AgentSnapshot{
				AgentID: snapshot.AgentID, AgentName: snapshot.AgentName, TenantID: snapshot.TenantID,
				Status: snapshot.Status, LastHeartbeatAt: snapshot.LastHeartbeatAt,
				CPUUsagePercent: snapshot.CPUUsagePercent, MemoryUsageMB: snapshot.MemoryUsageMB,
				MemoryTotalMB: snapshot.MemoryTotalMB, DiskUsagePercent: snapshot.DiskUsagePercent,
				BrowserProcessCount: snapshot.BrowserProcessCount,
			}, s.alerts, now))
			overview = append(overview, item)
		}
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询 Agent 监控视图失败", err)
	}
	return overview, nil
}

// MetricsHistory 返回指定 Agent 最近 hours 小时的指标曲线（09 §5.2）。
func (s *AgentMonitorService) MetricsHistory(ctx context.Context, tenantID, agentID int64, hours int) ([]repository.AgentMetricPoint, error) {
	if hours <= 0 {
		hours = 6
	}
	if hours > 168 {
		hours = 168
	}
	to := time.Now()
	from := to.Add(-time.Duration(hours) * time.Hour)

	var points []repository.AgentMetricPoint
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		// 校验归属，避免跨租户读取。
		agent, err := s.agents.FindAgentByID(ctx, tx, agentID)
		if err != nil {
			return err
		}
		if agent.TenantID != tenantID {
			return apperr.New(apperr.CodePermissionDenied, "Agent 不属于当前租户")
		}
		list, err := s.agents.ListAgentMetrics(ctx, tx, agentID, from, to)
		if err != nil {
			return err
		}
		points = list
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "Agent 不存在")
		}
		return nil, err
	}
	return points, nil
}

// writeAlertAudit 写告警审计（11 §4.4：告警属安全/运维事件，必须留痕）。
func (s *AgentMonitorService) writeAlertAudit(ctx context.Context, item alert.Alert) {
	if s.audit == nil {
		return
	}
	tenantID := item.TenantID
	payload, _ := json.Marshal(map[string]string{
		"alert_type": item.Type, "level": item.Level, "agent_name": item.Name,
	})

	resourceID := item.AgentID
	s.audit.RecordAsync(ctx, repository.AuditEntry{
		TenantID: &tenantID, Username: "system:monitor", Action: "agent.alert." + item.Type,
		ResourceType: "agent", ResourceID: &resourceID, ResourceName: item.Name,
		ActionResult: "warning", ErrorMessage: item.Message, RequestPayload: payload,
	})
}
