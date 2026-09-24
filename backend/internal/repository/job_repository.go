package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
)

// JobRepository 访问后台作业表（03 §7.1/§7.2）。
//
// 领取语义与 task claim 同款：`FOR UPDATE SKIP LOCKED` + 租约 + attempt 递增，
// 保证多实例下同一作业只被一个执行器领取（18 §3.3）。
type JobRepository struct{}

// NewJobRepository 构造仓储。
func NewJobRepository() *JobRepository { return &JobRepository{} }

// InsertJob 入队后台作业（同类型同聚合去重由调用方控制；agent-pool 列均为 NOT NULL）。
func (r *JobRepository) InsertJob(ctx context.Context, tx pgx.Tx, tenantID int64, jobType, jobName, aggregateType string, aggregateID int64, poolName string, payload any, priority int) (int64, error) {
	const query = `
		INSERT INTO background_jobs (tenant_id, job_type, job_name, aggregate_type, aggregate_id,
		    pool_name, status, priority, payload)
		VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, 'queued', $7, $8)
		RETURNING id`
	if payload == nil {
		// payload 为 NOT NULL JSONB（000013）：无入参作业写入空对象，避免三值逻辑（03 §7.1）。
		payload = map[string]any{}
	}
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, jobType, jobName, aggregateType, aggregateID,
		poolName, priority, payload).Scan(&id); err != nil {
		return 0, fmt.Errorf("入队后台作业失败: %w", err)
	}
	return id, nil
}

// ClaimJob 领取一个待执行作业（按优先级；leaseTTL 内有效）。
func (r *JobRepository) ClaimJob(ctx context.Context, tx pgx.Tx, jobTypes []string, leaseTTL time.Duration) (*entity.BackgroundJob, error) {
	const query = `
		UPDATE background_jobs
		SET status = 'running',
		    retry_count = retry_count + 1,
		    lease_token = $1,
		    lease_expires_at = NOW() + $2::interval,
		    started_at = COALESCE(started_at, NOW()),
		    updated_at = NOW()
		WHERE id = (
		    SELECT id FROM background_jobs
		    WHERE status = 'queued'
		      AND (COALESCE(array_length($3::text[], 1), 0) = 0 OR job_type = ANY($3))
		    ORDER BY priority DESC, id ASC
		    LIMIT 1
		    FOR UPDATE SKIP LOCKED
		)
		RETURNING id, tenant_id, job_type, COALESCE(job_name, ''), status, retry_count,
		          COALESCE(max_retries, 3), payload, lease_token, lease_expires_at`
	var job entity.BackgroundJob
	err := tx.QueryRow(ctx, query, uuid.NewString(), fmt.Sprintf("%d seconds", int(leaseTTL.Seconds())), jobTypes).
		Scan(&job.ID, &job.TenantID, &job.JobType, &job.JobName, &job.Status, &job.RetryCount,
			&job.MaxRetries, &job.Payload, &job.LeaseToken, &job.LeaseExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("领取后台作业失败: %w", err)
	}
	return &job, nil
}

// CompleteJob 标记作业成功。
func (r *JobRepository) CompleteJob(ctx context.Context, tx pgx.Tx, jobID int64) error {
	const query = `
		UPDATE background_jobs
		SET status = 'succeeded', completed_at = NOW(), lease_token = NULL, lease_expires_at = NULL,
		    updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, jobID); err != nil {
		return fmt.Errorf("完成后台作业失败: %w", err)
	}
	return nil
}

// FailJob 标记作业失败：未达 max_retries 时进入 retry_wait（由 RequeueRetryWaiting 按退避重新入队），
// 否则置 failed（03 §7.1）。
func (r *JobRepository) FailJob(ctx context.Context, tx pgx.Tx, jobID int64, message string) (string, error) {
	const query = `
		UPDATE background_jobs
		SET status = CASE WHEN retry_count < COALESCE(max_retries, 3) THEN 'retry_wait' ELSE 'failed' END,
		    error_message = NULLIF($2, ''),
		    lease_token = NULL, lease_expires_at = NULL,
		    completed_at = CASE WHEN retry_count >= COALESCE(max_retries, 3) THEN NOW() ELSE completed_at END,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING status`
	var status string
	if err := tx.QueryRow(ctx, query, jobID, message).Scan(&status); err != nil {
		return "", fmt.Errorf("标记后台作业失败状态失败: %w", err)
	}
	return status, nil
}

// FindJob 读取作业。
func (r *JobRepository) FindJob(ctx context.Context, tx pgx.Tx, jobID int64) (*entity.BackgroundJob, error) {
	const query = `
		SELECT id, tenant_id, job_type, COALESCE(job_name, ''), status, retry_count,
		       COALESCE(max_retries, 3), payload, lease_token, lease_expires_at,
		       COALESCE(error_message, ''), started_at, completed_at, created_at, updated_at
		FROM background_jobs WHERE id = $1`
	var job entity.BackgroundJob
	err := tx.QueryRow(ctx, query, jobID).Scan(&job.ID, &job.TenantID, &job.JobType, &job.JobName,
		&job.Status, &job.RetryCount, &job.MaxRetries, &job.Payload, &job.LeaseToken,
		&job.LeaseExpiresAt, &job.ErrorMessage, &job.StartedAt, &job.CompletedAt,
		&job.CreatedAt, &job.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询后台作业失败: %w", err)
	}
	return &job, nil
}

// InsertJobAttempt 记录一次执行尝试（03 §7.2；started_at 为 NOT NULL，由调用方传入领取时刻）。
func (r *JobRepository) InsertJobAttempt(ctx context.Context, tx pgx.Tx, jobID int64, attemptNo int, status, errorMessage string, startedAt time.Time) error {
	const query = `
		INSERT INTO background_job_attempts (background_job_id, attempt_no, status, error_message, started_at, completed_at)
		VALUES ($1, $2, $3::varchar, NULLIF($4, ''), $5, NOW())`
	if _, err := tx.Exec(ctx, query, jobID, attemptNo, status, errorMessage, startedAt); err != nil {
		return fmt.Errorf("记录作业尝试失败: %w", err)
	}
	return nil
}

// RecoverExpiredJobs 回收过期租约的作业（running → queued，18 §3.3 崩溃收敛）。
func (r *JobRepository) RecoverExpiredJobs(ctx context.Context, tx pgx.Tx, limit int) (int, error) {
	const query = `
		WITH expired AS (
		    SELECT id FROM background_jobs
		    WHERE status = 'running' AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW()
		    ORDER BY lease_expires_at LIMIT $1 FOR UPDATE SKIP LOCKED
		)
		UPDATE background_jobs j
		SET status = 'queued', lease_token = NULL, lease_expires_at = NULL, updated_at = NOW()
		FROM expired WHERE j.id = expired.id`
	tag, err := tx.Exec(ctx, query, limit)
	if err != nil {
		return 0, fmt.Errorf("回收过期作业失败: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// RequeueRetryWaiting 把退避到期的 retry_wait 作业重新入队（退避 = 30s × retry_count）。
func (r *JobRepository) RequeueRetryWaiting(ctx context.Context, tx pgx.Tx, limit int) (int, error) {
	const query = `
		WITH due AS (
		    SELECT id FROM background_jobs
		    WHERE status = 'retry_wait'
		      AND updated_at + (INTERVAL '30 seconds' * GREATEST(retry_count, 1)) <= NOW()
		    ORDER BY updated_at LIMIT $1 FOR UPDATE SKIP LOCKED
		)
		UPDATE background_jobs j
		SET status = 'queued', updated_at = NOW()
		FROM due WHERE j.id = due.id`
	tag, err := tx.Exec(ctx, query, limit)
	if err != nil {
		return 0, fmt.Errorf("重入队重试作业失败: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// ListJobs 列出作业（可按类型/状态过滤）。
func (r *JobRepository) ListJobs(ctx context.Context, tx pgx.Tx, tenantID int64, jobType, status string, page, pageSize int) ([]entity.BackgroundJob, int64, error) {
	const filter = `WHERE tenant_id = $1 AND ($2 = '' OR job_type = $2) AND ($3 = '' OR status = $3)`
	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM background_jobs `+filter, tenantID, jobType, status).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计后台作业失败: %w", err)
	}

	const query = `
		SELECT id, tenant_id, job_type, COALESCE(job_name, ''), status, retry_count,
		       COALESCE(max_retries, 3), payload, lease_token, lease_expires_at,
		       COALESCE(error_message, ''), started_at, completed_at, created_at, updated_at
		FROM background_jobs ` + filter + `
		ORDER BY id DESC LIMIT $4 OFFSET $5`
	rows, err := tx.Query(ctx, query, tenantID, jobType, status, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询后台作业失败: %w", err)
	}
	defer rows.Close()

	jobs := make([]entity.BackgroundJob, 0, pageSize)
	for rows.Next() {
		var job entity.BackgroundJob
		if err := rows.Scan(&job.ID, &job.TenantID, &job.JobType, &job.JobName, &job.Status,
			&job.RetryCount, &job.MaxRetries, &job.Payload, &job.LeaseToken, &job.LeaseExpiresAt,
			&job.ErrorMessage, &job.StartedAt, &job.CompletedAt, &job.CreatedAt, &job.UpdatedAt); err != nil {
			return nil, 0, fmt.Errorf("扫描后台作业失败: %w", err)
		}
		jobs = append(jobs, job)
	}
	return jobs, total, rows.Err()
}
