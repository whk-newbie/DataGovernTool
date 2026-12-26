//go:build integration

// Package integration 的 M6 后台作业用例（03 §7.1/§7.2、12 §5.5 异步导入执行）。
//
// 覆盖：入队 → 领取（租约 + SKIP LOCKED）→ 成功/失败 → retry_wait 退避重入队 →
// 超过 max_retries 置 failed → 尝试记录 → 过期租约回收 → 进度事件发布 →
// 导入执行作业端到端（预览令牌 + 包体 → 批次 apply_status=applied）。
package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/executor"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// progressRecorder 捕获作业进度事件（实现 executor.JobProgressPublisher）。
type progressRecorder struct {
	channels []string
	events   []map[string]any
}

// PublishEvent 记录一次进度发布。
func (r *progressRecorder) PublishEvent(_ context.Context, tenantID int64, channel string, payload any) {
	r.channels = append(r.channels, channel)
	if event, ok := payload.(map[string]any); ok {
		event["tenant_id"] = tenantID
		r.events = append(r.events, event)
	}
}

// jobEnv 聚合后台作业被测依赖。
type jobEnv struct {
	pool    *pgxpool.Pool
	service *service.JobService
	repo    *repository.JobRepository
	exec    *executor.JobExecutor
	sink    *progressRecorder
}

// newJobEnv 装配作业服务与执行器（调度间隔取默认，用例手动 RunOnce）。
func newJobEnv(t *testing.T) *jobEnv {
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

	repo := repository.NewJobRepository()
	sink := &progressRecorder{}
	jobService := service.NewJobService(pool, repo, testLogger())
	jobExec := executor.NewJobExecutor(pool, repo, sink, config.SchedulerConfig{}, nil, testLogger())
	return &jobEnv{pool: pool, service: jobService, repo: repo, exec: jobExec, sink: sink}
}

// jobRow 读取作业状态快照。
func (e *jobEnv) jobRow(t *testing.T, jobID int64) (status, poolName string, retryCount int, attempts int) {
	t.Helper()
	ctx := context.Background()
	if err := e.pool.QueryRow(ctx, `SELECT status, pool_name, retry_count FROM background_jobs WHERE id = $1`, jobID).
		Scan(&status, &poolName, &retryCount); err != nil {
		t.Fatalf("读取作业失败: %v", err)
	}
	if err := e.pool.QueryRow(ctx, `SELECT COUNT(*) FROM background_job_attempts WHERE background_job_id = $1`, jobID).
		Scan(&attempts); err != nil {
		t.Fatalf("统计作业尝试失败: %v", err)
	}
	return status, poolName, retryCount, attempts
}

// ageJob 把作业的 updated_at 前移，模拟退避到期（避免用例等待 30s+/次）。
func (e *jobEnv) ageJob(t *testing.T, jobID int64, ago time.Duration) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE background_jobs SET updated_at = NOW() - $2::interval WHERE id = $1`,
		jobID, ago.String()); err != nil {
		t.Fatalf("前移作业时间失败: %v", err)
	}
}

// TestBackgroundJobLifecycle 覆盖 03 §7.1/§7.2：入队领取、成功、失败重试、终态 failed、尝试记录。
func TestBackgroundJobLifecycle(t *testing.T) {
	env := newJobEnv(t)
	ctx := context.Background()

	// 1) 入队：默认 queued + pool_name 按类型映射 + payload 原样保存。
	jobID, err := env.service.Enqueue(ctx, 1, service.JobTypePkgImport, "作业用例A", "qc_config_import_batch", 4242,
		map[string]any{"import_batch_id": 4242}, 5)
	if err != nil {
		t.Fatalf("入队作业失败: %v", err)
	}
	status, poolName, retryCount, attempts := env.jobRow(t, jobID)
	if status != entity.JobQueued {
		t.Fatalf("新作业应为 queued，实际 %s", status)
	}
	if poolName != "importPool" {
		t.Fatalf("pool_name 应按作业类型映射为 importPool，实际 %s", poolName)
	}
	if retryCount != 0 || attempts != 0 {
		t.Fatalf("新作业不应有重试/尝试记录: retry=%d attempts=%d", retryCount, attempts)
	}

	// 2) 执行成功：状态 succeeded + 1 条成功尝试 + 进度事件走 pkg_import_progress。
	var reports int
	env.exec.Register(service.JobTypePkgImport, func(_ context.Context, job *entity.BackgroundJob, report func(string, int, string)) error {
		if job.ID != jobID {
			t.Errorf("领取到的作业 id 不符: got=%d want=%d", job.ID, jobID)
		}
		reports++
		report("applying", 50, "处理中")
		return nil
	})
	handled, err := env.exec.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce 失败: %v", err)
	}
	if !handled {
		t.Fatal("应领取到作业")
	}
	status, _, retryCount, attempts = env.jobRow(t, jobID)
	if status != entity.JobSucceeded {
		t.Fatalf("执行成功后应为 succeeded，实际 %s", status)
	}
	if retryCount != 1 || attempts != 1 {
		t.Fatalf("应有 1 次领取与 1 条尝试记录: retry=%d attempts=%d", retryCount, attempts)
	}
	if reports != 1 {
		t.Fatalf("处理器应被调用 1 次，实际 %d", reports)
	}
	if len(env.sink.channels) < 2 { // started + 处理器上报
		t.Fatalf("进度事件应至少 2 条，实际 %+v", env.sink.channels)
	}
	for _, channel := range env.sink.channels {
		if channel != "pkg_import_progress" {
			t.Fatalf("进度应发布到 pkg_import_progress，实际 %s", channel)
		}
	}

	// 3) 执行失败：进入 retry_wait；退避到期后重新入队再次执行，超过 max_retries 置 failed。
	failingJobID, err := env.service.Enqueue(ctx, 1, service.JobTypePkgImport, "作业用例B", "qc_config_import_batch", 4243, nil, 0)
	if err != nil {
		t.Fatalf("入队失败作业失败: %v", err)
	}
	env.exec.Register(service.JobTypePkgImport, func(_ context.Context, _ *entity.BackgroundJob, report func(string, int, string)) error {
		report("failed", 100, "模拟失败")
		return errors.New("模拟执行失败")
	})
	for attempt := 1; attempt <= 3; attempt++ {
		handled, err := env.exec.RunOnce(ctx)
		if err != nil {
			t.Fatalf("第 %d 次 RunOnce 失败: %v", attempt, err)
		}
		if !handled {
			t.Fatalf("第 %d 次应领取到作业", attempt)
		}
		status, _, retryCount, attempts = env.jobRow(t, failingJobID)
		if retryCount != attempt || attempts != attempt {
			t.Fatalf("第 %d 次执行后 retry/attempts 应为 %d: retry=%d attempts=%d",
				attempt, attempt, retryCount, attempts)
		}
		want := entity.JobRetryWait
		if attempt == 3 {
			want = entity.JobFailed
		}
		if status != want {
			t.Fatalf("第 %d 次执行后状态应为 %s，实际 %s", attempt, want, status)
		}
		if attempt < 3 {
			// 退避未到期不应被再次领取。
			env.ageJob(t, failingJobID, 2*time.Hour)
		}
	}

	var lastError string
	if err := env.pool.QueryRow(ctx, `SELECT COALESCE(error_message, '') FROM background_jobs WHERE id = $1`, failingJobID).
		Scan(&lastError); err != nil {
		t.Fatalf("读取错误信息失败: %v", err)
	}
	if lastError != "模拟执行失败" {
		t.Fatalf("失败作业应记录错误信息，实际 %q", lastError)
	}

	// 4) 租户隔离：作业不属于其他租户（按 job_id 读取应拒绝）。
	if _, err := env.service.Get(ctx, 1, jobID); err != nil {
		t.Fatalf("同租户读取作业失败: %v", err)
	}
	otherJobs, otherTotal, err := env.service.List(ctx, 2, service.JobTypePkgImport, "", 1, 20)
	if err != nil {
		t.Fatalf("其他租户列表查询失败: %v", err)
	}
	if otherTotal != 0 || len(otherJobs) != 0 {
		t.Fatalf("其他租户不应看到本租户作业: total=%d items=%d", otherTotal, len(otherJobs))
	}
}

// TestBackgroundJobRecoverExpiredLease 覆盖 18 §3.3：租约过期的 running 作业被回收为 queued。
func TestBackgroundJobRecoverExpiredLease(t *testing.T) {
	env := newJobEnv(t)
	ctx := context.Background()

	jobID, err := env.service.Enqueue(ctx, 1, "archive", "租约回收用例", "archive_run", 77, nil, 0)
	if err != nil {
		t.Fatalf("入队作业失败: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'running', lease_token = gen_random_uuid(), lease_expires_at = NOW() - INTERVAL '1 minute'
		WHERE id = $1`, jobID); err != nil {
		t.Fatalf("构造过期租约失败: %v", err)
	}

	var recovered int
	if err := database.WithTx(ctx, env.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		count, err := env.repo.RecoverExpiredJobs(ctx, tx, 10)
		recovered = count
		return err
	}); err != nil {
		t.Fatalf("回收过期作业失败: %v", err)
	}
	if recovered != 1 {
		t.Fatalf("应回收 1 个过期作业，实际 %d", recovered)
	}
	status, _, _, _ := env.jobRow(t, jobID)
	if status != entity.JobQueued {
		t.Fatalf("回收后应为 queued，实际 %s", status)
	}
}

// TestPkgImportAsyncJob 覆盖 12 §5.5：预览 → 入队异步执行 → 执行器落库（批次 applied）。
func TestPkgImportAsyncJob(t *testing.T) {
	pkgEnv := newPkgEnv(t)
	jobEnv := newJobEnv(t)
	ctx := context.Background()

	assetCode := uniqueTestAssetCode(t, "job_asset")
	if _, err := pkgEnv.assetE.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "异步导入用例资产",
		Fields: []contract.Field{
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}

	content := []byte(buildPackageYAML(assetCode, uniqueCode("async_pkg")))
	preview, err := pkgEnv.svc.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: content, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("导入预览失败: %v", err)
	}

	// 入队（与 HTTP ?async=true 相同的 payload 结构）并绑定批次。
	jobID, err := jobEnv.service.Enqueue(ctx, 1, service.JobTypePkgImport,
		"规则包导入执行", "qc_config_import_batch", preview.ImportBatchID,
		map[string]any{
			"import_batch_id": preview.ImportBatchID,
			"preview_token":   preview.PreviewToken,
			"content":         string(content),
		}, 0)
	if err != nil {
		t.Fatalf("入队导入作业失败: %v", err)
	}
	if err := pkgEnv.svc.BindImportJob(ctx, 1, preview.ImportBatchID, jobID); err != nil {
		t.Fatalf("绑定导入作业失败: %v", err)
	}

	// 注册正式处理器并执行。
	if handler := jobEnv.service.PkgImportJobHandler(pkgEnv.svc); handler != nil {
		jobEnv.exec.Register(service.JobTypePkgImport, handler)
	} else {
		t.Fatal("应返回导入作业处理器")
	}
	handled, err := jobEnv.exec.RunOnce(ctx)
	if err != nil {
		t.Fatalf("执行导入作业失败: %v", err)
	}
	if !handled {
		t.Fatal("应领取到导入作业")
	}

	status, _, _, attempts := jobEnv.jobRow(t, jobID)
	if status != entity.JobSucceeded || attempts != 1 {
		t.Fatalf("导入作业应成功且仅 1 次尝试: status=%s attempts=%d", status, attempts)
	}

	batch, err := pkgEnv.svc.GetImportBatch(ctx, 1, preview.ImportBatchID)
	if err != nil {
		t.Fatalf("读取导入批次失败: %v", err)
	}
	if batch.ApplyStatus != "applied" {
		t.Fatalf("批次应为 applied，实际 %s", batch.ApplyStatus)
	}
	if batch.BackgroundJobID == nil || *batch.BackgroundJobID != jobID {
		t.Fatalf("批次应回写 background_job_id=%d，实际 %v", jobID, batch.BackgroundJobID)
	}

	// 幂等：同一批次再次执行应被拒绝（already applied）。
	handler := jobEnv.service.PkgImportJobHandler(pkgEnv.svc)
	job := &entity.BackgroundJob{ID: jobID, TenantID: 1, JobType: service.JobTypePkgImport,
		Payload: map[string]any{
			"import_batch_id": float64(preview.ImportBatchID),
			"preview_token":   preview.PreviewToken,
			"content":         string(content),
		}}
	if err := handler(ctx, job, func(string, int, string) {}); err == nil {
		t.Fatal("重复执行同一导入批次应报错")
	}
}
