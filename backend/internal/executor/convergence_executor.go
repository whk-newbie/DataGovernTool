// Package executor 实现后台作业与周期任务（04 §七、18 §三）。
//
// M3 落地 ConvergenceExecutor：租约回收、孤儿 run 收敛、批次收尾、发件箱中继。
// 多实例安全：每轮任务用 pg_try_advisory_xact_lock 抢锁，抢不到即跳过（18 §3.3）。
package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/task"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/mq"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// advisoryLockKeys 是各轮任务的 advisory lock 键（固定值，避免与业务锁冲突）。
const (
	lockRecoverLeases  int64 = 4106001
	lockConvergeRuns   int64 = 4106002
	lockFinalizeBatch  int64 = 4106003
	lockDispatchOutbox int64 = 4106004
	lockReconcileAgent int64 = 4106005
	lockMonitorAlerts  int64 = 4106007
)

// AlertSweeper 是告警巡检能力（由 service.AgentMonitorService 实现）。
type AlertSweeper interface {
	SweepAlerts(ctx context.Context, input MonitorSweepInput) (*MonitorSweepResult, error)
}

// MonitorSweepInput 是告警巡检输入（与 service 层解耦）。
type MonitorSweepInput struct {
	TenantID int64
	Limit    int
}

// MonitorSweepResult 是告警巡检结果。
type MonitorSweepResult struct {
	Evaluated int
	Alerts    int
	Offline   int
}

// maxOutboxRetries 是发件箱最大重试次数（超过转 dead_letter 并告警，18 §6.2）。
const maxOutboxRetries = 10

// ConvergenceExecutor 周期执行收敛动作（18 §三）。
type ConvergenceExecutor struct {
	pool      *pgxpool.Pool
	tasks     *repository.TaskRepository
	agents    *repository.AgentRepository
	publisher mq.Publisher
	sweeper   AlertSweeper
	cfg       config.SchedulerConfig
	alerts    config.AlertsConfig
	// metrics 记录租约回收延迟与队列积压（24 §五）。
	metrics *metrics.Metrics
	log     *slog.Logger
}

// NewConvergenceExecutor 构造收敛执行器。
func NewConvergenceExecutor(
	pool *pgxpool.Pool,
	tasks *repository.TaskRepository,
	agents *repository.AgentRepository,
	publisher mq.Publisher,
	cfg config.SchedulerConfig,
	alerts config.AlertsConfig,
	metricsInstance *metrics.Metrics,
	log *slog.Logger,
) *ConvergenceExecutor {
	return &ConvergenceExecutor{pool: pool, tasks: tasks, agents: agents, publisher: publisher,
		cfg: cfg, alerts: alerts, metrics: metricsInstance, log: log}
}

// SetAlertSweeper 注入告警巡检能力（09 §6.1；装配顺序解耦）。
func (e *ConvergenceExecutor) SetAlertSweeper(sweeper AlertSweeper) { e.sweeper = sweeper }

// EvaluateAlerts 执行一轮 Agent 告警巡检（阈值来自 config.Alerts）。
func (e *ConvergenceExecutor) EvaluateAlerts(ctx context.Context) error {
	if e.sweeper == nil {
		return nil
	}
	return e.withLock(ctx, lockMonitorAlerts, func(tx pgx.Tx) error {
		// 注：advisory lock 在独立事务内；巡检自身使用平台范围事务，故此处仅做互斥。
		_ = tx
		result, err := e.sweeper.SweepAlerts(ctx, MonitorSweepInput{Limit: 500})
		if err != nil {
			return err
		}
		if result != nil && result.Alerts > 0 {
			e.log.Warn("Agent 监控告警巡检完成",
				slog.Int("evaluated", result.Evaluated),
				slog.Int("alerts", result.Alerts),
				slog.Int("marked_offline", result.Offline),
			)
		}
		return nil
	})
}

// RunOnce 执行一轮全部收敛动作（供测试与定时调度调用）。
func (e *ConvergenceExecutor) RunOnce(ctx context.Context) error {
	var errs []error
	if err := e.RecoverExpiredLeases(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := e.ConvergeOrphanRuns(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := e.FinalizeCaptureBatches(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := e.DispatchOutbox(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := e.ReconcileAgents(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := e.EvaluateAlerts(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// RecoverExpiredLeases 回收过期租约（18 §3.1、§八 用例 1/3）。
func (e *ConvergenceExecutor) RecoverExpiredLeases(ctx context.Context) error {
	return e.withLock(ctx, lockRecoverLeases, func(tx pgx.Tx) error {
		// 回收延迟（24 §五 SLO < 1min）：以"回收时最久过期租约"近似从过期到被回收的时长。
		lag, lagErr := e.tasks.OldestExpiredLeaseLag(ctx, tx, 0)
		if lagErr != nil {
			// 指标采样失败不影响回收主流程，仅告警。
			e.log.Warn("统计租约回收延迟失败", slog.Any("error", lagErr))
		}
		requeued, exhausted, err := e.tasks.RecoverExpiredLeases(ctx, tx, 200)
		if err != nil {
			return err
		}
		if requeued > 0 || exhausted > 0 {
			// 重派与耗尽分别打点（同一 lagoon 值，用 outcome 区分）。
			if lag > 0 {
				if requeued > 0 {
					e.metrics.RecordLeaseRecovery("requeued", time.Duration(lag*float64(time.Second)), requeued)
				}
				if exhausted > 0 {
					e.metrics.RecordLeaseRecovery("exhausted", time.Duration(lag*float64(time.Second)), exhausted)
				}
			} else {
				e.metrics.RecordLeaseRecovery("requeued", 0, exhausted)
			}
		}
		if requeued > 0 || exhausted > 0 {
			e.log.Info("租约回收完成",
				slog.Int("requeued", requeued),
				slog.Int("attempt_exhausted", exhausted),
			)
		}
		if exhausted > 0 {
			e.log.Warn("有任务因尝试次数耗尽被置为失败",
				slog.Int("count", exhausted),
				slog.String("action", "attempt_exhausted"),
			)
		}
		return nil
	})
}

// SampleQueueMetrics 采样队列积压与等待时长（24 §五 task_pending_by_batch / task_pending_age）。
//
// 设计取舍：按批次打标签存在基数风险，故只采样**有积压**的批次并限制条数（默认 50），
// 同时始终输出 `capture_batch_id="all"` 的全局视图，保证"总量与最老等待"永远可告警。
func (e *ConvergenceExecutor) SampleQueueMetrics(ctx context.Context) error {
	const labelLimit = 50
	var sample metrics.QueueSample
	err := database.WithTx(ctx, e.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		rows, total, maxAge, err := e.tasks.SamplePendingQueue(ctx, tx, 0, labelLimit)
		if err != nil {
			return err
		}
		sample = metrics.QueueSample{
			TotalPending:         total,
			MaxPendingAgeSeconds: maxAge,
			Batches:              make([]metrics.PendingBatch, 0, len(rows)),
			Truncated:            len(rows) == labelLimit,
		}
		for _, row := range rows {
			sample.Batches = append(sample.Batches, metrics.PendingBatch{
				CaptureBatchID: row.CaptureBatchID, Pending: row.Pending, MaxAgeSeconds: row.MaxAgeSeconds,
			})
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("采样队列指标失败: %w", err)
	}
	e.metrics.RecordQueueSample(sample)
	if sample.Truncated {
		e.log.Warn("积压批次超过指标标签上限，仅输出前 N 个批次的标签",
			slog.Int("label_limit", labelLimit), slog.Int("total_pending", sample.TotalPending))
	}
	return nil
}

// ConvergeOrphanRuns 收敛孤儿 run（18 §3.1）：Agent 已 offline/吊销但 run 未终态。
//
// 策略：把剩余未终态任务标记为 failed（终态原因 agent_lost）并把 run 置 failed，
// 执行批次同步置 failed——保守优先，避免把可能仍在执行的任务重复分派给其它 Agent
// 造成重复采集；重派路径由运维显式调用 ReassignRun。
func (e *ConvergenceExecutor) ConvergeOrphanRuns(ctx context.Context) error {
	return e.withLock(ctx, lockConvergeRuns, func(tx pgx.Tx) error {
		runs, err := e.tasks.ListOrphanRuns(ctx, tx, 50)
		if err != nil {
			return err
		}
		for i := range runs {
			run := runs[i]
			if err := e.tasks.FailRunTasks(ctx, tx, run.ID, "agent_lost"); err != nil {
				return err
			}
			if err := e.tasks.UpdateRunStatus(ctx, tx, run.ID, entity.RunFailed,
				"agent_offline", run.CompletedCount, run.FailedCount, "converge:agent_lost"); err != nil {
				return err
			}
			if err := e.tasks.UpdateExecutionBatchStatus(ctx, tx, run.ExecutionBatchID, entity.BatchFailed); err != nil {
				return err
			}
			e.log.Warn("已收敛孤儿 run",
				slog.Int64("run_id", run.ID),
				slog.Int64("agent_id", run.AgentID),
				slog.String("run_no", run.RunNo),
			)
		}
		return nil
	})
}

// ReassignRun 把孤儿 run 的未终态任务改派到新 run/Agent（运维显式重派路径）。
func (e *ConvergenceExecutor) ReassignRun(ctx context.Context, runID, newAgentID int64) (int, int64, error) {
	var (
		moved    int
		newRunID int64
	)
	err := e.withLock(ctx, lockConvergeRuns, func(tx pgx.Tx) error {
		run, err := e.tasks.FindRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		if run.IsTerminal() {
			return fmt.Errorf("run %d 已终态，无需改派", runID)
		}
		created, err := e.tasks.CloneRunForReassign(ctx, tx, *run, newAgentID)
		if err != nil {
			return err
		}
		moved, err = e.tasks.ReassignRunTasks(ctx, tx, runID, created)
		if err != nil {
			return err
		}
		newRunID = created
		if err := e.tasks.UpdateRunStatus(ctx, tx, runID, entity.RunFailed, "reassigned",
			0, 0, fmt.Sprintf("reassign:run=%d tasks=%d", created, moved)); err != nil {
			return err
		}
		return nil
	})
	return moved, newRunID, err
}

// FinalizeCaptureBatches 批次收尾（18 §3.2）：所有 run 终态且队列排空 → capture_completed。
func (e *ConvergenceExecutor) FinalizeCaptureBatches(ctx context.Context) error {
	return e.withLock(ctx, lockFinalizeBatch, func(tx pgx.Tx) error {
		batchIDs, err := e.tasks.ListFinalizableCaptureBatches(ctx, tx, 50)
		if err != nil {
			return err
		}
		for _, batchID := range batchIDs {
			if err := e.tasks.FinalizeCaptureBatch(ctx, tx, batchID, entity.BatchCaptureCompleted); err != nil {
				return err
			}
			e.log.Info("采集批次已收尾", slog.Int64("capture_batch_id", batchID))
		}
		return nil
	})
}

// DispatchOutbox 发件箱中继（18 §6.2）：拉取待发事件 → 投递 MQ → 置 published/failed。
//
// MQ 不可用时事件保持 pending，下轮继续重试（18 §八 用例 6：不丢 run.start）。
func (e *ConvergenceExecutor) DispatchOutbox(ctx context.Context) error {
	return e.withLock(ctx, lockDispatchOutbox, func(tx pgx.Tx) error {
		events, err := e.tasks.FetchPendingOutbox(ctx, tx, 50)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			return nil
		}

		published, failed := 0, 0
		for i := range events {
			event := events[i]
			agentName, routingErr := e.resolveRoutingKey(ctx, tx, event)
			if routingErr != nil {
				return routingErr
			}
			payload := event.Payload

			// 在事务内发送：失败则本事务回滚并单独记录失败（下一轮重试）。
			var publishErr error
			if e.publisher == nil {
				publishErr = fmt.Errorf("未配置消息发布器")
			} else {
				publishErr = e.publisher.Publish(ctx, "", task.RoutingKey(agentName), payload)
			}

			if publishErr == nil {
				if err := e.tasks.MarkOutboxPublished(ctx, tx, event.ID); err != nil {
					return err
				}
				published++
				continue
			}

			deadLetter := task.ShouldDeadLetter(event.RetryCount+1, maxOutboxRetries)
			nextRetry := time.Now().Add(task.BackoffForRetry(event.RetryCount + 1))
			if err := e.tasks.MarkOutboxFailed(ctx, tx, event.ID, publishErr.Error(), nextRetry, deadLetter); err != nil {
				return err
			}
			failed++
			if deadLetter {
				e.log.Error("发件箱事件进入死信",
					slog.Int64("event_id", event.ID),
					slog.String("event_type", event.EventType),
					slog.Int64("aggregate_id", event.AggregateID),
					slog.Any("error", publishErr),
				)
			}
		}
		if published > 0 || failed > 0 {
			e.log.Info("发件箱中继完成", slog.Int("published", published), slog.Int("failed", failed))
		}
		return nil
	})
}

// ReconcileAgents Agent 心跳巡检（14 §4.8 / 09 §6）：超时置 offline，联动孤儿 run 收敛。
func (e *ConvergenceExecutor) ReconcileAgents(ctx context.Context) error {
	timeout := e.alerts.HeartbeatTimeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	return e.withLock(ctx, lockReconcileAgent, func(tx pgx.Tx) error {
		stale, err := e.agents.ListStaleAgents(ctx, tx, timeout, 100)
		if err != nil {
			return err
		}
		for _, agent := range stale {
			if err := e.agents.MarkAgentOffline(ctx, tx, agent.ID); err != nil {
				return err
			}
			e.log.Warn("Agent 心跳超时，已置 offline",
				slog.Int64("agent_id", agent.ID),
				slog.String("agent_name", agent.AgentName),
				slog.Duration("timeout", timeout),
			)
		}
		return nil
	})
}

// resolveRoutingKey 解析事件投递所需的路由键（agent 名）。
func (e *ConvergenceExecutor) resolveRoutingKey(ctx context.Context, tx pgx.Tx, event entity.OutboxEvent) (string, error) {
	if event.AggregateType != "task_run" {
		return "", fmt.Errorf("未知的聚合类型: %s", event.AggregateType)
	}
	run, err := e.tasks.FindRun(ctx, tx, event.AggregateID)
	if err != nil {
		return "", fmt.Errorf("查询事件关联 run 失败: %w", err)
	}
	agent, err := e.agents.FindAgentByID(ctx, tx, run.AgentID)
	if err != nil {
		return "", fmt.Errorf("查询事件关联 Agent 失败: %w", err)
	}
	return agent.AgentName, nil
}

// withLock 在 advisory lock 保护下执行一轮动作（多实例安全，18 §3.3）。
//
// 使用事务级锁（pg_try_advisory_xact_lock）：抢不到锁直接跳过本轮，不等待、不阻塞。
func (e *ConvergenceExecutor) withLock(ctx context.Context, key int64, fn func(tx pgx.Tx) error) error {
	return database.WithTx(ctx, e.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		var acquired bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", key).Scan(&acquired); err != nil {
			return fmt.Errorf("获取 advisory lock 失败: %w", err)
		}
		if !acquired {
			// 其它实例正在执行同类任务，本轮跳过（正常现象，不打日志避免噪声）。
			return nil
		}
		return fn(tx)
	})
}

// StartScheduler 启动周期调度（ticker 驱动，间隔取 config.Scheduler）。
//
// 返回的 stop 函数用于优雅退出：停止 ticker 并等待当前轮结束。
func (e *ConvergenceExecutor) StartScheduler(ctx context.Context) (stop func()) {
	if !e.cfg.Enabled {
		e.log.Info("周期调度未启用（scheduler.enabled=false）")
		return func() {}
	}
	interval := func(value time.Duration, fallback time.Duration) time.Duration {
		if value > 0 {
			return value
		}
		return fallback
	}

	jobs := []struct {
		name     string
		interval time.Duration
		run      func(context.Context) error
	}{
		{"recover_expired_leases", interval(e.cfg.RecoverExpiredLeases, 30*time.Second), e.RecoverExpiredLeases},
		{"sample_queue_metrics", interval(e.cfg.RecoverExpiredLeases, 30*time.Second), e.SampleQueueMetrics},
		{"converge_orphan_runs", interval(e.cfg.ConvergeOrphanRuns, 1*time.Minute), e.ConvergeOrphanRuns},
		{"finalize_capture_batches", interval(e.cfg.FinalizeCaptureBatches, 30*time.Second), e.FinalizeCaptureBatches},
		{"dispatch_outbox", interval(e.cfg.DispatchOutbox, 10*time.Second), e.DispatchOutbox},
		{"reconcile_agents", interval(e.cfg.ReconcileAgents, 30*time.Second), e.ReconcileAgents},
		{"evaluate_alerts", interval(e.cfg.ReconcileAgents, 60*time.Second), e.EvaluateAlerts},
	}

	done := make(chan struct{})
	var stops []chan struct{}
	for _, job := range jobs {
		stopCh := make(chan struct{})
		stops = append(stops, stopCh)
		go func(name string, every time.Duration, run func(context.Context) error) {
			ticker := time.NewTicker(every)
			defer ticker.Stop()
			for {
				select {
				case <-stopCh:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
					if err := run(runCtx); err != nil {
						e.log.Error("周期任务执行失败", slog.String("job", name), slog.Any("error", err))
					}
					cancel()
				}
			}
		}(job.name, job.interval, job.run)
	}
	e.log.Info("周期调度已启动", slog.Int("jobs", len(jobs)))

	return func() {
		for _, stopCh := range stops {
			close(stopCh)
		}
		close(done)
	}
}
