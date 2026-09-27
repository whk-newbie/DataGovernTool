package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// auditQueueSize 是异步审计队列长度；写满时丢弃并告警，绝不阻塞业务请求（11 §4.6）。
const auditQueueSize = 1024

// auditWriteTimeout 是单条审计写入的超时。
const auditWriteTimeout = 3 * time.Second

// AuditService 负责审计写入与检索（11 §4）。
//
// 写入策略：审计是追加写且不属于业务事务的一部分——业务回滚不应丢失审计，
// 业务成功也不应因审计失败而失败，故采用「异步队列 + 失败告警」。
type AuditService struct {
	pool   *pgxpool.Pool
	repo   *repository.AuditRepository
	log    *slog.Logger
	queue  chan queuedAudit
	done   chan struct{}
	closed bool
	// metrics 记录审计写入延迟（24 §五 audit_write_lag；可为 nil）。
	metrics *metrics.Metrics
}

// queuedAudit 是队列元素：审计条目 + 入队时刻（用于计算"入队 → 落库"延迟）。
type queuedAudit struct {
	entry      repository.AuditEntry
	enqueuedAt time.Time
}

// SetMetrics 注入指标采集（装配顺序解耦，避免构造参数膨胀）。
func (s *AuditService) SetMetrics(metricsInstance *metrics.Metrics) {
	if s != nil {
		s.metrics = metricsInstance
	}
}

// NewAuditService 构造审计服务并启动后台写入协程。
func NewAuditService(pool *pgxpool.Pool, repo *repository.AuditRepository, log *slog.Logger) *AuditService {
	svc := &AuditService{
		pool:  pool,
		repo:  repo,
		log:   log,
		queue: make(chan queuedAudit, auditQueueSize),
		done:  make(chan struct{}),
	}
	go svc.consume()
	return svc
}

// Record 同步写入一条审计记录。
func (s *AuditService) Record(ctx context.Context, entry repository.AuditEntry) error {
	scope := scopeForTenant(entry.TenantID)
	if err := database.WithTx(ctx, s.pool, scope, func(tx pgx.Tx) error {
		return s.repo.InsertAuditLog(ctx, tx, entry)
	}); err != nil {
		return apperr.Wrap(apperr.CodeCommonInternal, "写入审计日志失败", err)
	}
	return nil
}

// RecordAsync 异步写入审计记录：队列满时丢弃并告警（审计不得拖垮业务）。
func (s *AuditService) RecordAsync(_ context.Context, entry repository.AuditEntry) {
	if s == nil || s.closed {
		return
	}
	select {
	case s.queue <- queuedAudit{entry: entry, enqueuedAt: time.Now()}:
	default:
		s.log.Warn("审计队列已满，丢弃记录",
			slog.String("action", entry.Action),
			slog.String("username", entry.Username),
		)
	}
}

// Close 停止后台写入协程并等待队列排空（优雅退出时调用）。
func (s *AuditService) Close() {
	if s == nil || s.closed {
		return
	}
	s.closed = true
	close(s.queue)
	<-s.done
}

// consume 后台消费审计队列。
func (s *AuditService) consume() {
	defer close(s.done)
	for item := range s.queue {
		ctx, cancel := context.WithTimeout(context.Background(), auditWriteTimeout)
		if err := s.Record(ctx, item.entry); err != nil {
			s.log.Error("审计写入失败",
				slog.Any("error", err),
				slog.String("action", item.entry.Action),
				slog.String("username", item.entry.Username),
			)
		} else if s.metrics != nil {
			// 审计写入延迟（24 §五）：队列积压/DB 慢会直接体现在这里。
			s.metrics.RecordAuditWrite(item.entry.Action, time.Since(item.enqueuedAt))
		}
		cancel()
	}
}

// SearchAuditLogs 检索审计记录（租户范围由调用方传入）。
func (s *AuditService) SearchAuditLogs(ctx context.Context, scope database.Scope, query repository.AuditQuery) ([]repository.AuditRecord, int64, error) {
	normalizePaging(&query.Page, &query.PageSize)
	var (
		records []repository.AuditRecord
		total   int64
	)
	if err := database.WithTx(ctx, s.pool, scope, func(tx pgx.Tx) error {
		list, count, err := s.repo.SearchAuditLogs(ctx, tx, query)
		if err != nil {
			return err
		}
		records, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询审计日志失败", err)
	}
	return records, total, nil
}

// SearchObjectChanges 检索对象变更日志（11 §4.5 对象变更历史）。
func (s *AuditService) SearchObjectChanges(ctx context.Context, scope database.Scope, query repository.ObjectChangeQuery) ([]repository.ObjectChangeRecord, int64, error) {
	normalizePaging(&query.Page, &query.PageSize)
	var (
		records []repository.ObjectChangeRecord
		total   int64
	)
	if err := database.WithTx(ctx, s.pool, scope, func(tx pgx.Tx) error {
		list, count, err := s.repo.SearchObjectChanges(ctx, tx, query)
		if err != nil {
			return err
		}
		records, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询变更日志失败", err)
	}
	return records, total, nil
}

// scopeForTenant 依据审计归属推导 RLS 范围：
// 平台级记录（tenant_id NULL）以平台管理员范围写入，租户记录以该租户范围写入。
func scopeForTenant(tenantID *int64) database.Scope {
	if tenantID == nil {
		return database.PlatformScope()
	}
	return database.TenantScope(*tenantID)
}

// normalizePaging 统一分页缺省与上限（24 §四：默认 20，上限 200）。
func normalizePaging(page, pageSize *int) {
	if *page <= 0 {
		*page = 1
	}
	if *pageSize <= 0 {
		*pageSize = 20
	}
	if *pageSize > 200 {
		*pageSize = 200
	}
}
