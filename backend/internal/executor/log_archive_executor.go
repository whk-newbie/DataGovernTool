package executor

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// logArchiveLockKey 是日志归档的 advisory lock 键（多实例互斥，18 §3.3）。
const logArchiveLockKey int64 = 4106006

// LogArchiveExecutor 周期把 Redis Stream 热层日志归档到 MongoDB 冷层（11 §5.4/§11.2）。
type LogArchiveExecutor struct {
	pool *pgxpool.Pool
	logs *service.TaskLogService
	cfg  config.LogConfig
	log  *slog.Logger
}

// NewLogArchiveExecutor 构造归档执行器。
func NewLogArchiveExecutor(pool *pgxpool.Pool, logs *service.TaskLogService, cfg config.LogConfig, log *slog.Logger) *LogArchiveExecutor {
	return &LogArchiveExecutor{pool: pool, logs: logs, cfg: cfg, log: log}
}

// ArchiveOnce 执行一轮归档（含冷层索引确保）。
func (e *LogArchiveExecutor) ArchiveOnce(ctx context.Context) error {
	batch := int64(e.cfg.ArchiveBatchSize)
	if batch <= 0 {
		batch = 500
	}
	return database.WithTx(ctx, e.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		var acquired bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", logArchiveLockKey).Scan(&acquired); err != nil {
			return err
		}
		if !acquired {
			return nil // 其它实例正在归档
		}
		archived, cleaned, err := e.logs.ArchiveOnce(ctx, batch)
		if err != nil {
			return err
		}
		if archived > 0 || cleaned > 0 {
			e.log.Info("日志归档完成", slog.Int("archived", archived), slog.Int("cleaned_keys", cleaned))
		}
		return nil
	})
}

// StartScheduler 启动归档周期任务（间隔取 config.Log.ArchiveInterval）。
func (e *LogArchiveExecutor) StartScheduler(ctx context.Context) (stop func()) {
	if e.logs == nil {
		return func() {}
	}
	interval := e.cfg.ArchiveInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}

	// 首次启动确保冷层索引（11 §5.4）。
	indexCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	if err := e.logs.EnsureIndexes(indexCtx); err != nil {
		e.log.Warn("创建日志冷层索引失败", slog.Any("error", err))
	}
	cancel()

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
				runCtx, runCancel := context.WithTimeout(ctx, 60*time.Second)
				if err := e.ArchiveOnce(runCtx); err != nil {
					e.log.Error("日志归档失败", slog.Any("error", err))
				}
				runCancel()
			}
		}
	}()
	e.log.Info("日志归档调度已启动", slog.Duration("interval", interval))
	return func() { close(stopCh) }
}
