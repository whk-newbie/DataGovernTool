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
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// jobLeaseLockKey 是作业领取的 advisory lock 键（避免多实例同时领取同一批）。
const jobLeaseLockKey int64 = 4106008

// JobHandler 是单个作业类型的执行函数。
//
// 入参为作业实体与进度上报回调（回调把进度发布到 SSE 频道与日志）。
type JobHandler func(ctx context.Context, job *entity.BackgroundJob, report func(stage string, percent int, detail string)) error

// JobExecutor 执行后台作业（03 §7.1：领取-执行-尝试记录-完成/失败）。
//
// 设计：与 task claim 同款租约语义（SKIP LOCKED + lease + attempt），
// 多实例由 advisory lock + SKIP LOCKED 双重保证不重复执行。
type JobExecutor struct {
	pool     *pgxpool.Pool
	jobs     *repository.JobRepository
	progress JobProgressPublisher
	handlers map[string]JobHandler
	cfg      config.SchedulerConfig
	// metrics 记录作业耗时与重试（24 §五：作业成功率/重试；可为 nil）。
	metrics *metrics.Metrics
	log     *slog.Logger
}

// JobProgressPublisher 是作业进度发布能力（由 service.SseService 实现）。
type JobProgressPublisher interface {
	PublishEvent(ctx context.Context, tenantID int64, channel string, payload any)
}

// NewJobExecutor 构造作业执行器。
func NewJobExecutor(pool *pgxpool.Pool, jobs *repository.JobRepository, progress JobProgressPublisher,
	cfg config.SchedulerConfig, metricsInstance *metrics.Metrics, log *slog.Logger) *JobExecutor {
	return &JobExecutor{pool: pool, jobs: jobs, progress: progress, handlers: map[string]JobHandler{},
		cfg: cfg, metrics: metricsInstance, log: log}
}

// Register 注册作业类型处理器。
func (e *JobExecutor) Register(jobType string, handler JobHandler) {
	if e.handlers == nil {
		e.handlers = map[string]JobHandler{}
	}
	e.handlers[jobType] = handler
}

// RunOnce 领取并执行一个作业；返回是否有作业被处理。
func (e *JobExecutor) RunOnce(ctx context.Context) (bool, error) {
	jobTypes := make([]string, 0, len(e.handlers))
	for jobType := range e.handlers {
		jobTypes = append(jobTypes, jobType)
	}
	if len(jobTypes) == 0 {
		return false, nil
	}

	var claimed *entity.BackgroundJob
	if err := database.WithTx(ctx, e.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		var acquired bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", jobLeaseLockKey).Scan(&acquired); err != nil {
			return err
		}
		if !acquired {
			return nil
		}
		// 崩溃收敛与重试：先回收过期租约、再把退避到期的重试作业重新入队（18 §3.3）。
		if _, err := e.jobs.RecoverExpiredJobs(ctx, tx, 20); err != nil {
			return err
		}
		if _, err := e.jobs.RequeueRetryWaiting(ctx, tx, 20); err != nil {
			return err
		}
		job, err := e.jobs.ClaimJob(ctx, tx, jobTypes, 5*time.Minute)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return nil
			}
			return err
		}
		claimed = job
		return nil
	}); err != nil {
		return false, err
	}
	if claimed == nil {
		return false, nil
	}

	handler, ok := e.handlers[claimed.JobType]
	if !ok {
		// 理论上不会发生（领取已按类型过滤），防御性失败。
		e.finishJob(ctx, claimed, time.Now().UTC(), fmt.Errorf("未注册的作业类型: %s", claimed.JobType))
		return true, nil
	}

	report := func(stage string, percent int, detail string) {
		if e.progress != nil {
			e.progress.PublishEvent(ctx, claimed.TenantID, "pkg_import_progress", map[string]any{
				"job_id": claimed.ID, "job_type": claimed.JobType, "stage": stage,
				"percent": percent, "detail": detail, "at": time.Now().UTC(),
			})
		}
		e.log.Info("后台作业进度",
			slog.Int64("job_id", claimed.ID), slog.String("stage", stage),
			slog.Int("percent", percent), slog.String("detail", detail))
	}
	report("started", 0, "作业开始执行")

	claimedAt := time.Now().UTC()
	err := handler(ctx, claimed, report)
	e.finishJob(ctx, claimed, claimedAt, err)
	return true, nil
}

// finishJob 记录尝试并更新作业终态。
func (e *JobExecutor) finishJob(ctx context.Context, job *entity.BackgroundJob, claimedAt time.Time, cause error) {
	// 失败时的终态（retry_wait / failed）用于指标分桶，故在事务外可见。
	finalStatus := entity.JobSucceeded
	if err := database.WithTx(ctx, e.pool, database.TenantScope(job.TenantID), func(tx pgx.Tx) error {
		if cause != nil {
			status, err := e.jobs.FailJob(ctx, tx, job.ID, cause.Error())
			if err != nil {
				return err
			}
			finalStatus = status
			return e.jobs.InsertJobAttempt(ctx, tx, job.ID, job.RetryCount, status, cause.Error(), claimedAt)
		}
		if err := e.jobs.CompleteJob(ctx, tx, job.ID); err != nil {
			return err
		}
		return e.jobs.InsertJobAttempt(ctx, tx, job.ID, job.RetryCount, entity.JobSucceeded, "", claimedAt)
	}); err != nil {
		e.log.Error("回写作业状态失败", slog.Int64("job_id", job.ID), slog.Any("error", err))
		return
	}

	// 指标：耗时按结果分桶；失败按终态（retry_wait/failed）计重试（24 §五）。
	if e.metrics != nil {
		e.metrics.RecordBackgroundJob(job.JobType, finalStatus, time.Since(claimedAt))
	}

	if cause != nil {
		e.log.Warn("后台作业执行失败", slog.Int64("job_id", job.ID),
			slog.String("job_type", job.JobType), slog.String("status", finalStatus), slog.Any("error", cause))
		return
	}
	e.log.Info("后台作业执行完成", slog.Int64("job_id", job.ID), slog.String("job_type", job.JobType))
}

// StartScheduler 启动作业轮询（间隔复用 scheduler.dispatch_outbox 节奏）。
//
// 每次轮询同时完成：租约过期回收、retry_wait 退避重入队、领取执行。
func (e *JobExecutor) StartScheduler(ctx context.Context) (stop func()) {
	interval := e.cfg.DispatchOutbox
	if interval <= 0 {
		interval = 5 * time.Second
	}
	stopCh := make(chan struct{})
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
				if _, err := e.RunOnce(runCtx); err != nil {
					e.log.Error("后台作业轮询失败", slog.Any("error", err))
				}
				cancel()
			}
		}
	}()
	e.log.Info("后台作业调度已启动", slog.Duration("interval", interval), slog.Int("handlers", len(e.handlers)))
	return func() { close(stopCh) }
}
