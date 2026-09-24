package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// 作业类型（03 §7.1 job_type）。
const (
	JobTypePkgImport = "qc_config_import"
)

// JobService 提供后台作业入队与查询，并登记作业处理器（03 §7.1）。
type JobService struct {
	pool *pgxpool.Pool
	jobs *repository.JobRepository
	log  *slog.Logger
}

// NewJobService 构造作业服务。
func NewJobService(pool *pgxpool.Pool, jobs *repository.JobRepository, log *slog.Logger) *JobService {
	return &JobService{pool: pool, jobs: jobs, log: log}
}

// Enqueue 入队一个作业并返回 id（pool_name 按作业类型映射，03 §7.1 NOT NULL）。
func (s *JobService) Enqueue(ctx context.Context, tenantID int64, jobType, jobName, aggregateType string, aggregateID int64, payload any, priority int) (int64, error) {
	var jobID int64
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		created, err := s.jobs.InsertJob(ctx, tx, tenantID, jobType, jobName, aggregateType, aggregateID, entity.JobPoolName(jobType), payload, priority)
		if err != nil {
			return err
		}
		jobID = created
		return nil
	}); err != nil {
		return 0, apperr.Wrap(apperr.CodeCommonInternal, "入队后台作业失败", err)
	}
	return jobID, nil
}

// Get 读取作业（含租户归属校验）。
func (s *JobService) Get(ctx context.Context, tenantID, jobID int64) (*entity.BackgroundJob, error) {
	var job *entity.BackgroundJob
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		found, err := s.jobs.FindJob(ctx, tx, jobID)
		if err != nil {
			return err
		}
		job = found
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "作业不存在")
		}
		return nil, err
	}
	if job.TenantID != tenantID {
		return nil, apperr.New(apperr.CodePermissionDenied, "作业不属于当前租户")
	}
	return job, nil
}

// List 列出作业。
func (s *JobService) List(ctx context.Context, tenantID int64, jobType, status string, page, pageSize int) ([]entity.BackgroundJob, int64, error) {
	normalizePaging(&page, &pageSize)
	var (
		jobs  []entity.BackgroundJob
		total int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, count, err := s.jobs.ListJobs(ctx, tx, tenantID, jobType, status, page, pageSize)
		if err != nil {
			return err
		}
		jobs, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询后台作业失败", err)
	}
	return jobs, total, nil
}

// PkgImportJobHandler 返回「规则包导入执行」作业处理器（12 §5.5 异步执行 + SSE 进度）。
//
// 说明：返回值为普通函数类型，与 executor.JobHandler 结构一致——这样 service 层
// 无需 import executor（否则与 executor→service 的依赖形成环），由 main 完成注册。
func (s *JobService) PkgImportJobHandler(packages *QcPackageService) func(context.Context, *entity.BackgroundJob, func(string, int, string)) error {
	if packages == nil {
		return nil
	}
	return func(ctx context.Context, job *entity.BackgroundJob, report func(string, int, string)) error {
		payload := job.Payload
		if payload == nil {
			return fmt.Errorf("作业缺少 payload")
		}
		batchID := int64Value(payload["import_batch_id"])
		token, _ := payload["preview_token"].(string)
		content, _ := payload["content"].(string)
		if batchID <= 0 {
			return fmt.Errorf("作业 payload 缺少 import_batch_id")
		}

		report("applying", 30, "开始导入执行")
		result, err := packages.ApplyImport(ctx, ApplyImportInput{
			TenantID: job.TenantID, ImportBatchID: batchID, PreviewToken: token,
			Content: []byte(content),
			Actor:   Actor{TenantID: job.TenantID, Username: "system:import"},
		})
		if err != nil {
			report("failed", 100, err.Error())
			return err
		}
		report("applied", 100, fmt.Sprintf("规则 %d、模板 %d",
			result.Stats["rules_created"], result.Stats["templates_created"]))
		return nil
	}
}

// int64Value 归一 JSONB 数值。
func int64Value(value any) int64 {
	switch typed := value.(type) {
	case float64:
		return int64(typed)
	case int64:
		return typed
	case int:
		return int64(typed)
	default:
		return 0
	}
}
