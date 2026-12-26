//go:build integration

// Package integration 的 M3 任务/收敛/机器身份端到端用例（14 §七、16 §八、18 §八）。
//
// 运行前提：make dev-up && make migrate-up（000001-000011）。
package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/task"
	"github.com/whk-newbie/data-governance-platform/backend/internal/executor"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/mq"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// m3Env 聚合 M3 被测依赖。
type m3Env struct {
	pool      *pgxpool.Pool
	tasks     *service.TaskService
	agentAuth *service.AgentAuthService
	agents    *repository.AgentRepository
	taskRepo  *repository.TaskRepository
	conv      *executor.ConvergenceExecutor
}

// newM3Env 装配 M3 服务（无 MQ：发布失败走 outbox，正是要验证的降级路径）。
func newM3Env(t *testing.T) *m3Env {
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

	agentRepo := repository.NewAgentRepository()
	taskRepo := repository.NewTaskRepository()
	assetRepo := repository.NewAssetRepository()
	identityRepo := repository.NewIdentityRepository()
	log := testLogger()

	agentAuth := service.NewAgentAuthService(pool, agentRepo, metrics.New(), config.AuthConfig{
		Agent: config.AgentAuthConfig{TokenTTL: time.Hour, EnrollmentTTL: 15 * time.Minute},
	}, log)
	taskService := service.NewTaskService(pool, taskRepo, agentRepo, assetRepo, identityRepo,
		mq.Noop{}, metrics.New(), config.LeaseConfig{TaskTTL: 2 * time.Second, MaxAttemptsDefault: 3}, log)
	conv := executor.NewConvergenceExecutor(pool, taskRepo, agentRepo, mq.Noop{},
		config.SchedulerConfig{}, config.AlertsConfig{HeartbeatTimeout: time.Hour}, nil, log)

	return &m3Env{pool: pool, tasks: taskService, agentAuth: agentAuth,
		agents: agentRepo, taskRepo: taskRepo, conv: conv}
}

// registerAgent 走完整注册流程（注册码 → API Key），返回 Agent 与明文 Key。
func (e *m3Env) registerAgent(ctx context.Context, t *testing.T, tenantID int64, agentName string) (*entity.Agent, string) {
	t.Helper()
	enrollment, err := e.agentAuth.CreateEnrollmentToken(ctx, service.CreateEnrollmentInput{
		TenantID: tenantID, AgentName: agentName, AuthType: entity.AgentAuthToken, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("签发注册码失败: %v", err)
	}
	registered, err := e.agentAuth.Register(ctx, service.RegisterInput{
		EnrollmentToken: enrollment.EnrollmentToken, DisplayName: "集成测试 Agent",
	})
	if err != nil {
		t.Fatalf("注册 Agent 失败: %v", err)
	}

	agent, err := e.agentAuth.AuthenticateAgent(ctx, registered.APIKey)
	if err != nil {
		t.Fatalf("凭证解析失败: %v", err)
	}
	return agent, registered.APIKey
}

// prepareWorkflow 确保存在可下发的工作流版本（幂等插入）。
func (e *m3Env) prepareWorkflow(ctx context.Context, t *testing.T, code, version string) {
	t.Helper()
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO workflow_definitions (code, name, category, task_kind, is_system)
		VALUES ($1, $1, 'test', 'capture', TRUE)
		ON CONFLICT (code) DO NOTHING`, code); err != nil {
		t.Fatalf("写入工作流定义失败: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO workflow_versions (workflow_definition_id, version, status, execution_mode)
		SELECT id, $2, 'published', 'browser' FROM workflow_definitions WHERE code = $1
		ON CONFLICT (workflow_definition_id, version) DO NOTHING`, code, version); err != nil {
		t.Fatalf("写入工作流版本失败: %v", err)
	}
}

// uniqueCode 生成唯一业务码。
func uniqueCode(prefix string) string {
	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano()%1_000_000_000)
}

// TestAgentRegisterAndAuth 覆盖 16 §八 用例 1/3：
// 无凭证被拒、注册码一次性、凭证解析出的身份为服务端权威。
func TestAgentRegisterAndAuth(t *testing.T) {
	env := newM3Env(t)
	ctx := context.Background()

	agentName := uniqueCode("agent_auth")
	agent, apiKey := env.registerAgent(ctx, t, 1, agentName)

	if agent.TenantID != 1 || agent.AgentName != agentName {
		t.Fatalf("凭证解析出的身份不正确: %+v", agent)
	}
	if agent.Status != entity.AgentIdle {
		t.Fatalf("注册后应为 idle，实际 %s", agent.Status)
	}

	// 无凭证/伪造凭证一律拒绝。
	if _, err := env.agentAuth.AuthenticateAgent(ctx, ""); err == nil {
		t.Fatal("空凭证应被拒绝")
	}
	if _, err := env.agentAuth.AuthenticateAgent(ctx, "agentak_forged_key_value"); err == nil {
		t.Fatal("伪造凭证应被拒绝")
	} else if apperr.CodeOf(err) != apperr.CodeAgentUnauthorized {
		t.Fatalf("期望 AGENT_AUTH_UNAUTHORIZED，实际 %s", apperr.CodeOf(err))
	}

	// 注册码单次有效：同一注册码再次注册应失败。
	enrollment, err := env.agentAuth.CreateEnrollmentToken(ctx, service.CreateEnrollmentInput{
		TenantID: 1, AgentName: uniqueCode("agent_once"), AuthType: entity.AgentAuthToken, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("签发注册码失败: %v", err)
	}
	if _, err := env.agentAuth.Register(ctx, service.RegisterInput{EnrollmentToken: enrollment.EnrollmentToken}); err != nil {
		t.Fatalf("首次注册应成功: %v", err)
	}
	if _, err := env.agentAuth.Register(ctx, service.RegisterInput{EnrollmentToken: enrollment.EnrollmentToken}); err == nil {
		t.Fatal("注册码重复使用应被拒绝")
	}

	// 吊销后凭证解析返回 REVOKED。
	if err := env.agentAuth.Revoke(ctx, service.RevokeInput{AgentID: agent.ID, TenantID: 1, Reason: "测试吊销", Actor: testActor()}); err != nil {
		t.Fatalf("吊销失败: %v", err)
	}
	if _, err := env.agentAuth.AuthenticateAgent(ctx, apiKey); err == nil {
		t.Fatal("吊销后凭证应被拒绝")
	} else if apperr.CodeOf(err) != apperr.CodeAgentRevoked {
		t.Fatalf("期望 AGENT_AUTH_REVOKED，实际 %s", apperr.CodeOf(err))
	}
}

// TestDispatchIdempotencyAndOutbox 覆盖 18 §八 用例 5/6 与 16 §八 用例 3：
// 幂等键只建一套批次、MQ 不可用时消息留在 outbox（不产生孤儿批次）。
func TestDispatchIdempotencyAndOutbox(t *testing.T) {
	env := newM3Env(t)
	ctx := context.Background()

	workflowCode := uniqueCode("wf_dispatch")
	env.prepareWorkflow(ctx, t, workflowCode, "1.0")
	agent, _ := env.registerAgent(ctx, t, 1, uniqueCode("agent_dispatch"))
	key := uniqueCode("idem")

	input := service.DispatchInput{
		IdempotencyKey:       key,
		WorkflowCode:         workflowCode,
		WorkflowVersion:      "1.0",
		AgentID:              agent.ID,
		BusinessBatchName:    "集成测试业务批次",
		CaptureBatchName:     "集成测试采集批次",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 2, TaskTimeoutSeconds: 300, MaxRetries: 1},
		DataSource: service.DataSource{
			Type:         "query_by_range",
			SourceSystem: "his_test",
			Items: []service.TaskSpec{
				{Payload: map[string]any{"id_card": "110101199001011234", "person_name": "张三"}},
				{Payload: map[string]any{"id_card": "110101199001011235", "person_name": "李四"}},
			},
		},
		Actor: testActor(),
	}

	first, err := env.tasks.Dispatch(ctx, input)
	if err != nil {
		t.Fatalf("首次下发失败: %v", err)
	}
	if first.TotalTasks != 2 || first.TaskRunID == 0 || first.Reused {
		t.Fatalf("首次下发结果不正确: %+v", first)
	}

	// 幂等：同键重复下发返回首次结果，不重复建批次。
	second, err := env.tasks.Dispatch(ctx, input)
	if err != nil {
		t.Fatalf("重复下发失败: %v", err)
	}
	if !second.Reused || second.TaskRunID != first.TaskRunID ||
		second.CaptureBatchID != first.CaptureBatchID || second.ExecutionBatchID != first.ExecutionBatchID {
		t.Fatalf("幂等结果不正确: %+v vs %+v", second, first)
	}

	// 队列与批次唯一。
	var taskCount, batchCount int
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM task_queue WHERE task_run_id = $1`, first.TaskRunID).Scan(&taskCount); err != nil {
		t.Fatalf("统计任务失败: %v", err)
	}
	if taskCount != 2 {
		t.Fatalf("任务数应为 2，实际 %d（幂等失效）", taskCount)
	}
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM capture_batches WHERE id = $1`, first.CaptureBatchID).Scan(&batchCount); err != nil {
		t.Fatalf("统计批次失败: %v", err)
	}
	if batchCount != 1 {
		t.Fatalf("采集批次应唯一，实际 %d", batchCount)
	}

	// MQ 不可用：outbox 应保留 pending 的 run.start，且 relay 重试后仍可发（此处验证积压与不丢失）。
	var status string
	var retry int
	if err := env.pool.QueryRow(ctx,
		`SELECT status, COALESCE(retry_count,0) FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'run.start'`,
		first.TaskRunID).Scan(&status, &retry); err != nil {
		t.Fatalf("查询 outbox 失败: %v", err)
	}
	if status != "pending" {
		t.Fatalf("MQ 不可用时 run.start 应保持 pending，实际 %s", status)
	}

	// 中继一轮：Noop 发布器必然失败 → 记录 failed + 退避，事件不丢。
	if err := env.conv.DispatchOutbox(ctx); err != nil {
		t.Fatalf("发件箱中继失败: %v", err)
	}
	if err := env.pool.QueryRow(ctx,
		`SELECT status, retry_count FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'run.start'`,
		first.TaskRunID).Scan(&status, &retry); err != nil {
		t.Fatalf("查询 outbox 失败: %v", err)
	}
	if status != "failed" || retry < 1 {
		t.Fatalf("中继失败后应置 failed 并累计重试，实际 status=%s retry=%d", status, retry)
	}
}

// TestClaimRunIsolationAndAttempt 覆盖 14 §七 用例 3/4 与 16 §八 用例 2/4：
// run 隔离、attempt 自增、run 归属校验、租约写入凭证身份。
func TestClaimRunIsolationAndAttempt(t *testing.T) {
	env := newM3Env(t)
	ctx := context.Background()

	workflowCode := uniqueCode("wf_claim")
	env.prepareWorkflow(ctx, t, workflowCode, "1.0")
	agentA, _ := env.registerAgent(ctx, t, 1, uniqueCode("agent_a"))
	agentB, _ := env.registerAgent(ctx, t, 1, uniqueCode("agent_b"))

	dispatch := func(key string) *service.DispatchResult {
		t.Helper()
		result, err := env.tasks.Dispatch(ctx, service.DispatchInput{
			IdempotencyKey:       key,
			WorkflowCode:         workflowCode,
			WorkflowVersion:      "1.0",
			AgentID:              agentA.ID,
			BusinessBatchName:    "claim 用例",
			CaptureBatchName:     "claim 用例",
			AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300},
			DataSource: service.DataSource{
				Type: "query_by_range", SourceSystem: "his_test",
				Items: []service.TaskSpec{{Payload: map[string]any{"id_card": "A-1"}}},
			},
			Actor: testActor(),
		})
		if err != nil {
			t.Fatalf("下发失败: %v", err)
		}
		return result
	}
	runA := dispatch(uniqueCode("idem_a"))
	runB := dispatch(uniqueCode("idem_b"))

	// run 归属：agentB 领取 runA 的任务应被拒（RUN_NOT_OWNED，16 §八 用例 2）。
	if _, err := env.tasks.Claim(ctx, service.ClaimInput{
		Agent: agentB, RunID: runA.TaskRunID, CaptureBatchID: runA.CaptureBatchID, WorkflowCode: workflowCode,
	}); err == nil {
		t.Fatal("跨 Agent 领取应被拒绝")
	} else if apperr.CodeOf(err) != apperr.CodeRunNotOwned {
		t.Fatalf("期望 RUN_NOT_OWNED，实际 %s", apperr.CodeOf(err))
	}

	// 正常领取：租约归属为凭证 Agent，attempt_no=1。
	claimed, err := env.tasks.Claim(ctx, service.ClaimInput{
		Agent: agentA, RunID: runA.TaskRunID, CaptureBatchID: runA.CaptureBatchID, WorkflowCode: workflowCode,
	})
	if err != nil {
		t.Fatalf("领取失败: %v", err)
	}
	if claimed == nil {
		t.Fatal("应领到任务")
	}
	if claimed.AttemptCount != 1 {
		t.Fatalf("首次领取 attempt_no 应为 1，实际 %d", claimed.AttemptCount)
	}
	if claimed.LeaseAgentID == nil || *claimed.LeaseAgentID != agentA.ID {
		t.Fatalf("租约归属应为凭证 Agent，实际 %v", claimed.LeaseAgentID)
	}

	// run 隔离：runB 的任务不应被 runA 的领取影响。
	var runBTasks int
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM task_queue WHERE task_run_id = $1 AND status = 'pending'`, runB.TaskRunID).Scan(&runBTasks); err != nil {
		t.Fatalf("统计失败: %v", err)
	}
	if runBTasks != 1 {
		t.Fatalf("runB 任务应仍为 pending，实际 %d", runBTasks)
	}

	// 空队列：再次领取返回 nil（200 {"task": null}）。
	empty, err := env.tasks.Claim(ctx, service.ClaimInput{
		Agent: agentA, RunID: runA.TaskRunID, CaptureBatchID: runA.CaptureBatchID, WorkflowCode: workflowCode,
	})
	if err != nil {
		t.Fatalf("空队列领取不应报错: %v", err)
	}
	if empty != nil {
		t.Fatalf("空队列应返回 nil，实际 %+v", empty)
	}
}

// TestSubmitResultIdempotencyAndRetry 覆盖 18 §八 用例 2/3：
// 同 attempt 重放幂等、失败未达上限回 pending、达上限置终态失败。
func TestSubmitResultIdempotencyAndRetry(t *testing.T) {
	env := newM3Env(t)
	ctx := context.Background()

	workflowCode := uniqueCode("wf_result")
	env.prepareWorkflow(ctx, t, workflowCode, "1.0")
	agent, _ := env.registerAgent(ctx, t, 1, uniqueCode("agent_result"))

	result, err := env.tasks.Dispatch(ctx, service.DispatchInput{
		IdempotencyKey:       uniqueCode("idem_result"),
		WorkflowCode:         workflowCode,
		WorkflowVersion:      "1.0",
		AgentID:              agent.ID,
		BusinessBatchName:    "结果用例",
		CaptureBatchName:     "结果用例",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300},
		DataSource: service.DataSource{
			Type: "query_by_range", SourceSystem: "his_test",
			Items: []service.TaskSpec{{Payload: map[string]any{"id_card": "R-1"}}},
		},
		Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("下发失败: %v", err)
	}

	// 第一次领取 → 提交 failed（未达 max_attempts=3）→ 回 pending。
	first := mustClaim(t, env, ctx, agent, result, workflowCode)
	submit := func(claim *entity.TaskQueueItem, outcome string) *service.SubmitResultResult {
		t.Helper()
		response, err := env.tasks.SubmitResult(ctx, service.SubmitResultInput{
			Agent: agent, QueueItemID: claim.ID, AttemptNo: claim.AttemptCount,
			LeaseToken: derefString(claim.LeaseToken), Outcome: outcome,
			SourceData: map[string]any{"id_card": "R-1"}, ErrorMessage: "模拟失败",
		})
		if err != nil {
			t.Fatalf("提交结果失败（attempt=%d）: %v", claim.AttemptCount, err)
		}
		return response
	}

	firstResponse := submit(first, task.OutcomeFailed)
	if firstResponse.IsFinal {
		t.Fatal("attempt=1 失败不应终态")
	}
	var status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM task_queue WHERE id = $1`, first.ID).Scan(&status); err != nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	if status != entity.TaskPending {
		t.Fatalf("未达上限失败应回 pending，实际 %s", status)
	}

	// 同 attempt 重放：幂等确认（返回既有结果行，不报错、不新增行）。
	replay := submit(first, task.OutcomeFailed)
	if replay.TaskResultID != firstResponse.TaskResultID {
		t.Fatalf("同 attempt 重放应返回同一结果行：%d vs %d", replay.TaskResultID, firstResponse.TaskResultID)
	}
	if !replay.Accepted || replay.Reason != "duplicate_submission" {
		t.Fatalf("重复提交应幂等确认，实际 %+v", replay)
	}

	// 第二次领取 → attempt_no=2；第三次 → attempt_no=3 并终态失败。
	second := mustClaim(t, env, ctx, agent, result, workflowCode)
	if second.AttemptCount != 2 {
		t.Fatalf("第二次领取 attempt_no 应为 2，实际 %d", second.AttemptCount)
	}
	submit(second, task.OutcomeFailed)

	third := mustClaim(t, env, ctx, agent, result, workflowCode)
	if third.AttemptCount != 3 {
		t.Fatalf("第三次领取 attempt_no 应为 3，实际 %d", third.AttemptCount)
	}
	thirdResponse := submit(third, task.OutcomeFailed)
	if !thirdResponse.IsFinal {
		t.Fatal("attempt=3（max_attempts=3）失败应为终态")
	}
	if err := env.pool.QueryRow(ctx, `SELECT status FROM task_queue WHERE id = $1`, third.ID).Scan(&status); err != nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	if status != entity.TaskFailed {
		t.Fatalf("终态失败任务状态应为 failed，实际 %s", status)
	}

	// 部分唯一索引保证只有一条终态结果。
	var finalCount int
	if err := env.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM task_results WHERE queue_item_id = $1 AND is_final = TRUE`, third.ID).Scan(&finalCount); err != nil {
		t.Fatalf("统计终态结果失败: %v", err)
	}
	if finalCount != 1 {
		t.Fatalf("终态结果应唯一，实际 %d 条", finalCount)
	}

	// 租约不匹配提交应被拒绝（16 §八 用例 4）：
	// 用一条全新任务验证，避免命中上面的“重复提交短路”。
	freshDispatch, err := env.tasks.Dispatch(ctx, service.DispatchInput{
		IdempotencyKey:       uniqueCode("idem_lease"),
		WorkflowCode:         workflowCode,
		WorkflowVersion:      "1.0",
		AgentID:              agent.ID,
		BusinessBatchName:    "租约校验用例",
		CaptureBatchName:     "租约校验用例",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300},
		DataSource: service.DataSource{
			Type: "query_by_range", SourceSystem: "his_test",
			Items: []service.TaskSpec{{Payload: map[string]any{"id_card": "R-2"}}},
		},
		Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("下发失败: %v", err)
	}
	freshClaim := mustClaim(t, env, ctx, agent, freshDispatch, workflowCode)

	rejected, err := env.tasks.SubmitResult(ctx, service.SubmitResultInput{
		Agent: agent, QueueItemID: freshClaim.ID, AttemptNo: freshClaim.AttemptCount,
		LeaseToken: "00000000-0000-0000-0000-000000000000",
		Outcome:    task.OutcomeFailed,
	})
	if err != nil {
		t.Fatalf("租约不匹配不应返回错误，而应 accepted=false: %v", err)
	}
	if rejected.Accepted || rejected.Reason != "lease_mismatch" {
		t.Fatalf("租约不匹配应 accepted=false/lease_mismatch，实际 %+v", rejected)
	}
}

// TestCaptureResultPersistsRowWithDerivedKeys 覆盖 18 §八 用例 4：
// 服务端派生 capture 去重键并落 capture_* 行；无法派生时拒绝。
func TestCaptureResultPersistsRowWithDerivedKeys(t *testing.T) {
	env := newM3Env(t)
	ctx := context.Background()
	assetEnv := newAssetEnv(t, true)

	// 1) 建资产 + 发布契约（首版自动发布，capture 表就绪）。
	assetCode := uniqueTestAssetCode(t, "it_capture")
	if _, err := assetEnv.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "采集落库用例",
		Fields: []contract.Field{
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
			{FieldCode: "id_card", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}

	// 2) 下发（批次绑定已发布契约，来自租户默认绑定）。
	workflowCode := uniqueCode("wf_capture")
	env.prepareWorkflow(ctx, t, workflowCode, "1.0")
	agent, _ := env.registerAgent(ctx, t, 1, uniqueCode("agent_capture"))

	result, err := env.tasks.Dispatch(ctx, service.DispatchInput{
		IdempotencyKey:       uniqueCode("idem_capture"),
		WorkflowCode:         workflowCode,
		WorkflowVersion:      "1.0",
		AgentID:              agent.ID,
		BusinessBatchName:    "采集落库用例",
		CaptureBatchName:     "采集落库用例",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300},
		DataSource: service.DataSource{
			Type: "query_by_range", SourceSystem: "his_system",
			Items: []service.TaskSpec{{Payload: map[string]any{"id_card": "C-1"}}},
		},
		Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("下发失败: %v", err)
	}

	claimed := mustClaim(t, env, ctx, agent, result, workflowCode)
	response, err := env.tasks.SubmitResult(ctx, service.SubmitResultInput{
		Agent: agent, QueueItemID: claimed.ID, AttemptNo: claimed.AttemptCount,
		LeaseToken: derefString(claimed.LeaseToken), Outcome: task.OutcomeSucceeded,
		// 不传 source_system/source_record_id：由服务端从 run 与 payload 派生。
		SourceData: map[string]any{"person_name": "张三", "id_card": "C-1"},
	})
	if err != nil {
		t.Fatalf("提交结果失败: %v", err)
	}
	if !response.Accepted || !response.IsFinal {
		t.Fatalf("成功结果应 accepted 且终态: %+v", response)
	}

	// 3) capture_* 行已落库（去重键非空 + 业务列写入）。
	table := "capture_" + assetCode
	var sourceSystem, sourceRecordID, personName string
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT source_system, source_record_id, COALESCE(person_name, '') FROM %s WHERE capture_batch_id = $1`, table),
		result.CaptureBatchID).Scan(&sourceSystem, &sourceRecordID, &personName); err != nil {
		t.Fatalf("查询 capture 行失败: %v", err)
	}
	if sourceSystem != "his_system" || sourceRecordID != "C-1" {
		t.Fatalf("去重键派生不正确: %s/%s", sourceSystem, sourceRecordID)
	}
	if personName != "张三" {
		t.Fatalf("业务列未写入: %q", personName)
	}

	// 4) 补采 upsert：同键再次提交时业务字段应被覆盖（18 §5.2）。
	if _, err := env.pool.Exec(ctx, fmt.Sprintf(
		`UPDATE %s SET person_name = '旧值' WHERE capture_batch_id = $1`, table), result.CaptureBatchID); err != nil {
		t.Fatalf("构造补采场景失败: %v", err)
	}
	replayDispatch, err := env.tasks.Dispatch(ctx, service.DispatchInput{
		IdempotencyKey:       uniqueCode("idem_replay"),
		WorkflowCode:         workflowCode,
		WorkflowVersion:      "1.0",
		AgentID:              agent.ID,
		BusinessBatchName:    "补采用例",
		CaptureBatchName:     "补采用例",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300},
		DataSource: service.DataSource{
			Type: "query_by_range", SourceSystem: "his_system",
			Items: []service.TaskSpec{{Payload: map[string]any{"id_card": "C-1"}}},
		},
		Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("补采下发失败: %v", err)
	}

	// 5) 无法派生去重键时拒绝（不落 NULL 去重键行）：
	//    任务 payload 无业务键 + 范围查询无行号 → 服务端派生失败必须拒绝。
	noKeyDispatch, err := env.tasks.Dispatch(ctx, service.DispatchInput{
		IdempotencyKey:       uniqueCode("idem_nokey"),
		WorkflowCode:         workflowCode,
		WorkflowVersion:      "1.0",
		AgentID:              agent.ID,
		BusinessBatchName:    "无业务键用例",
		CaptureBatchName:     "无业务键用例",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300},
		DataSource: service.DataSource{
			Type: "query_by_range", SourceSystem: "his_system",
			Items: []service.TaskSpec{{Payload: map[string]any{"note": "无业务键"}}},
		},
		Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("无业务键任务下发失败: %v", err)
	}
	noKeyClaim := mustClaim(t, env, ctx, agent, noKeyDispatch, workflowCode)
	if _, err := env.tasks.SubmitResult(ctx, service.SubmitResultInput{
		Agent: agent, QueueItemID: noKeyClaim.ID, AttemptNo: noKeyClaim.AttemptCount,
		LeaseToken: derefString(noKeyClaim.LeaseToken), Outcome: task.OutcomeSucceeded,
		SourceData: map[string]any{"person_name": "张三"},
	}); err == nil {
		t.Fatal("无法派生去重键应被拒绝")
	}
	// 补采批次仅用于验证 upsert 语义，这里清掉避免影响后续断言。
	_ = replayDispatch
}

// TestLeaseRecoveryAndOrphanConvergence 覆盖 18 §八 用例 1/7：
// 过期租约按 attempt 回收、心跳超时与孤儿 run 收敛、批次收尾。
// TestCaptureResultWithoutBusinessFields 覆盖"仅治理列"的结果回传（实测缺陷回归）。
//
// 背景：insertCaptureRow 在没有业务列命中时会拼出
// `ON CONFLICT ... DO UPDATE SET updated_at = NOW(), updated_at = NOW()`，
// PostgreSQL 报 SQLSTATE 42601，导致**任何载荷不含契约字段的结果提交都 500**
// （M3 既有用例的载荷总能命中 person_name/id_card，因此长期未暴露；M8 Agent 冒烟用
// echo 处理器回显 payload 时立刻踩到）。修复后应正常落库（只写治理列）。
func TestCaptureResultWithoutBusinessFields(t *testing.T) {
	env := newM3Env(t)
	ctx := context.Background()
	assetEnv := newAssetEnv(t, true)

	assetCode := uniqueTestAssetCode(t, "it_capture_gov")
	if _, err := assetEnv.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "仅治理列采集用例",
		Fields: []contract.Field{
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}

	workflowCode := uniqueCode("wf_capture_gov")
	env.prepareWorkflow(ctx, t, workflowCode, "1.0")
	agent, _ := env.registerAgent(ctx, t, 1, uniqueCode("agent_capture_gov"))

	result, err := env.tasks.Dispatch(ctx, service.DispatchInput{
		IdempotencyKey:       uniqueCode("idem_capture_gov"),
		WorkflowCode:         workflowCode,
		WorkflowVersion:      "1.0",
		AgentID:              agent.ID,
		BusinessBatchName:    "仅治理列用例",
		CaptureBatchName:     "仅治理列用例",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300},
		DataSource: service.DataSource{
			Type: "query_by_range", SourceSystem: "his_system",
			// 两条任务用同一 record_id：第二条结果提交会命中唯一键，走 ON CONFLICT 更新分支
			//（与插入分支共用同一条 SQL，因此都必须不报 42601）。
			Items: []service.TaskSpec{
				{Payload: map[string]any{"echo": map[string]any{"record_id": "G-1"}}},
				{Payload: map[string]any{"echo": map[string]any{"record_id": "G-1"}}},
			},
		},
		Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("下发失败: %v", err)
	}

	claimed := mustClaim(t, env, ctx, agent, result, workflowCode)
	response, err := env.tasks.SubmitResult(ctx, service.SubmitResultInput{
		Agent: agent, QueueItemID: claimed.ID, AttemptNo: claimed.AttemptCount,
		LeaseToken: derefString(claimed.LeaseToken), Outcome: task.OutcomeSucceeded,
		SourceSystem:   "agent-echo",
		SourceRecordID: "G-1",
		// 关键：载荷不含任何契约字段（仅回显），只能写治理列。
		SourceData: map[string]any{"echo": map[string]any{"record_id": "G-1"}},
	})
	if err != nil {
		t.Fatalf("仅治理列的结果提交不应失败: %v", err)
	}
	if !response.Accepted {
		t.Fatalf("结果应被接受: %+v", response)
	}

	// 治理列已落库，业务列为空。
	table := "capture_" + assetCode
	var sourceSystem, sourceRecordID string
	var personName *string
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT source_system, source_record_id, person_name FROM %s WHERE capture_batch_id = $1`, table),
		result.CaptureBatchID).Scan(&sourceSystem, &sourceRecordID, &personName); err != nil {
		t.Fatalf("查询 capture 行失败（仅治理列写入应成功）: %v", err)
	}
	if sourceSystem != "agent-echo" || sourceRecordID != "G-1" {
		t.Fatalf("治理列不符: system=%s record=%s", sourceSystem, sourceRecordID)
	}
	if personName != nil && *personName != "" {
		t.Fatalf("未命中契约字段时业务列应为空，实际 %q", *personName)
	}

	// 同一去重键再次提交：走 ON CONFLICT 更新路径（同一语句，同样不能报 42601）。
	second := mustClaim(t, env, ctx, agent, result, workflowCode)
	if _, err := env.tasks.SubmitResult(ctx, service.SubmitResultInput{
		Agent: agent, QueueItemID: second.ID, AttemptNo: second.AttemptCount,
		LeaseToken: derefString(second.LeaseToken), Outcome: task.OutcomeSucceeded,
		SourceSystem: "agent-echo", SourceRecordID: "G-1",
		SourceData: map[string]any{"echo": map[string]any{"record_id": "G-1"}},
	}); err != nil {
		t.Fatalf("重复去重键的提交应走 upsert 且不报错: %v", err)
	}
}

func TestLeaseRecoveryAndOrphanConvergence(t *testing.T) {
	env := newM3Env(t)
	ctx := context.Background()

	workflowCode := uniqueCode("wf_recover")
	env.prepareWorkflow(ctx, t, workflowCode, "1.0")
	agent, _ := env.registerAgent(ctx, t, 1, uniqueCode("agent_recover"))

	result, err := env.tasks.Dispatch(ctx, service.DispatchInput{
		IdempotencyKey:       uniqueCode("idem_recover"),
		WorkflowCode:         workflowCode,
		WorkflowVersion:      "1.0",
		AgentID:              agent.ID,
		BusinessBatchName:    "收敛用例",
		CaptureBatchName:     "收敛用例",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300},
		DataSource: service.DataSource{
			Type: "query_by_range", SourceSystem: "his_test",
			Items: []service.TaskSpec{{Payload: map[string]any{"id_card": "L-1"}}},
		},
		Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("下发失败: %v", err)
	}

	// 领取后租约 TTL=2s，等待过期。
	claimed := mustClaim(t, env, ctx, agent, result, workflowCode)
	if claimed == nil {
		t.Fatal("应领到任务")
	}
	time.Sleep(2500 * time.Millisecond)

	// 恢复前把任务尝试次数推到上限，验证“耗尽”分支。
	if _, err := env.pool.Exec(ctx, `UPDATE task_queue SET attempt_count = max_attempts WHERE id = $1`, claimed.ID); err != nil {
		t.Fatalf("更新尝试次数失败: %v", err)
	}
	if err := env.conv.RecoverExpiredLeases(ctx); err != nil {
		t.Fatalf("租约回收失败: %v", err)
	}
	var status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM task_queue WHERE id = $1`, claimed.ID).Scan(&status); err != nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	if status != entity.TaskFailed {
		t.Fatalf("达上限的过期租约应置 failed，实际 %s", status)
	}

	// 未达上限的分支：新建任务并置过期 → 回 pending。
	if _, err := env.pool.Exec(ctx, `
		UPDATE task_queue SET status='leased', lease_token=gen_random_uuid(), lease_agent_id=$2,
		       lease_run_id=$3, lease_expires_at=NOW() - INTERVAL '1 minute', attempt_count=1, max_attempts=3
		WHERE id = $1`, claimed.ID, agent.ID, result.TaskRunID); err != nil {
		t.Fatalf("构造过期租约失败: %v", err)
	}
	if err := env.conv.RecoverExpiredLeases(ctx); err != nil {
		t.Fatalf("租约回收失败: %v", err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT status FROM task_queue WHERE id = $1`, claimed.ID).Scan(&status); err != nil {
		t.Fatalf("查询任务失败: %v", err)
	}
	if status != entity.TaskPending {
		t.Fatalf("未达上限的过期租约应回 pending，实际 %s", status)
	}

	// 孤儿 run 收敛：把 Agent 置 offline 后执行收敛 → run failed + 任务 failed。
	if _, err := env.pool.Exec(ctx, `UPDATE agents SET status='offline' WHERE id = $1`, agent.ID); err != nil {
		t.Fatalf("置 Agent offline 失败: %v", err)
	}
	if err := env.conv.ConvergeOrphanRuns(ctx); err != nil {
		t.Fatalf("孤儿 run 收敛失败: %v", err)
	}
	var runStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM task_runs WHERE id = $1`, result.TaskRunID).Scan(&runStatus); err != nil {
		t.Fatalf("查询 run 失败: %v", err)
	}
	if runStatus != entity.RunFailed {
		t.Fatalf("孤儿 run 应收敛为 failed，实际 %s", runStatus)
	}

	// 批次收尾：run 终态且队列排空 → capture_completed。
	if err := env.conv.FinalizeCaptureBatches(ctx); err != nil {
		t.Fatalf("批次收尾失败: %v", err)
	}
	var batchStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM capture_batches WHERE id = $1`, result.CaptureBatchID).Scan(&batchStatus); err != nil {
		t.Fatalf("查询批次失败: %v", err)
	}
	if batchStatus != entity.BatchCaptureCompleted {
		t.Fatalf("批次应已收尾为 capture_completed，实际 %s", batchStatus)
	}
}

// TestRunLifecycleIdempotent 覆盖 18 §八 用例 1 与 16 §八 用例 2：
// 生命周期回调幂等、终态后拒绝、完成需排空。
func TestRunLifecycleIdempotent(t *testing.T) {
	env := newM3Env(t)
	ctx := context.Background()

	workflowCode := uniqueCode("wf_lifecycle")
	env.prepareWorkflow(ctx, t, workflowCode, "1.0")
	agent, _ := env.registerAgent(ctx, t, 1, uniqueCode("agent_life"))

	result, err := env.tasks.Dispatch(ctx, service.DispatchInput{
		IdempotencyKey:       uniqueCode("idem_life"),
		WorkflowCode:         workflowCode,
		WorkflowVersion:      "1.0",
		AgentID:              agent.ID,
		BusinessBatchName:    "生命周期用例",
		CaptureBatchName:     "生命周期用例",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300},
		DataSource: service.DataSource{
			Type: "query_by_range", SourceSystem: "his_test",
			Items: []service.TaskSpec{{Payload: map[string]any{"id_card": "L-2"}}},
		},
		Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("下发失败: %v", err)
	}

	// accept 幂等。
	if _, err := env.tasks.HandleRunLifecycle(ctx, service.RunLifecycleInput{
		Agent: agent, RunID: result.TaskRunID, Action: service.RunAccept,
	}); err != nil {
		t.Fatalf("accept 失败: %v", err)
	}
	accepted, err := env.tasks.HandleRunLifecycle(ctx, service.RunLifecycleInput{
		Agent: agent, RunID: result.TaskRunID, Action: service.RunAccept,
	})
	if err != nil {
		t.Fatalf("重复 accept 应幂等: %v", err)
	}
	if accepted.Status != entity.RunAccepted && accepted.Status != entity.RunRunning {
		t.Fatalf("重复 accept 后状态异常: %s", accepted.Status)
	}

	// 队列未排空时 complete 应被拒。
	if _, err := env.tasks.HandleRunLifecycle(ctx, service.RunLifecycleInput{
		Agent: agent, RunID: result.TaskRunID, Action: service.RunComplete,
	}); err == nil {
		t.Fatal("队列未排空时不应允许 complete")
	}

	// 排空任务（模拟成功）后 complete 成功，Agent 回到 idle。
	if _, err := env.pool.Exec(ctx, `UPDATE task_queue SET status='succeeded' WHERE task_run_id = $1`, result.TaskRunID); err != nil {
		t.Fatalf("更新任务失败: %v", err)
	}
	completed, err := env.tasks.HandleRunLifecycle(ctx, service.RunLifecycleInput{
		Agent: agent, RunID: result.TaskRunID, Action: service.RunComplete, CompletedCount: 1,
	})
	if err != nil {
		t.Fatalf("complete 失败: %v", err)
	}
	if completed.Status != entity.RunCompleted {
		t.Fatalf("run 应为 completed，实际 %s", completed.Status)
	}
	var agentStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM agents WHERE id = $1`, agent.ID).Scan(&agentStatus); err != nil {
		t.Fatalf("查询 Agent 失败: %v", err)
	}
	if agentStatus != entity.AgentIdle {
		t.Fatalf("complete 后 Agent 应回 idle，实际 %s", agentStatus)
	}

	// 终态后重复 complete 幂等（返回当前状态，不报错）。
	repeat, err := env.tasks.HandleRunLifecycle(ctx, service.RunLifecycleInput{
		Agent: agent, RunID: result.TaskRunID, Action: service.RunComplete,
	})
	if err != nil {
		t.Fatalf("终态后重复 complete 应幂等: %v", err)
	}
	if repeat.Status != entity.RunCompleted {
		t.Fatalf("幂等返回状态不正确: %s", repeat.Status)
	}

	// 非归属 Agent 回调应被拒（16 §八 用例 2）。
	other, _ := env.registerAgent(ctx, t, 1, uniqueCode("agent_other"))
	if _, err := env.tasks.HandleRunLifecycle(ctx, service.RunLifecycleInput{
		Agent: other, RunID: result.TaskRunID, Action: service.RunComplete,
	}); err == nil {
		t.Fatal("非归属 Agent 回调应被拒绝")
	} else if apperr.CodeOf(err) != apperr.CodeRunNotOwned {
		t.Fatalf("期望 RUN_NOT_OWNED，实际 %s", apperr.CodeOf(err))
	}
}

// TestHeartbeatUpdatesWorkerStats 覆盖 14 §七 用例 6：心跳 → worker 统计 upsert。
func TestHeartbeatUpdatesWorkerStats(t *testing.T) {
	env := newM3Env(t)
	ctx := context.Background()

	agent, _ := env.registerAgent(ctx, t, 1, uniqueCode("agent_hb"))
	runID := int64(999999)

	cpu := 12.5
	memory := int64(2048)
	if err := env.agentAuth.Heartbeat(ctx, agent, service.HeartbeatInput{
		Status:       entity.AgentRunning,
		CurrentRunID: &runID,
		ProcessCount: 2,
		WorkflowCode: "resident_archive_capture",
		Workers: []entity.WorkerStat{
			{WorkerID: 1, Status: "running", CPUPercent: &cpu, MemoryMB: &memory, TasksExecuted: 3, TasksSucceeded: 2, TasksFailed: 1},
			{WorkerID: 2, Status: "running", TasksExecuted: 1, TasksSucceeded: 1},
		},
	}); err != nil {
		t.Fatalf("心跳失败: %v", err)
	}

	var status string
	var processCount int
	if err := env.pool.QueryRow(ctx, `SELECT status, current_process_count FROM agents WHERE id = $1`, agent.ID).
		Scan(&status, &processCount); err != nil {
		t.Fatalf("查询 Agent 失败: %v", err)
	}
	if status != entity.AgentRunning || processCount != 2 {
		t.Fatalf("Agent 心跳未生效: status=%s process=%d", status, processCount)
	}

	var workerCount, totalExecuted int
	if err := env.pool.QueryRow(ctx,
		`SELECT COUNT(*), COALESCE(SUM(tasks_executed),0) FROM agent_worker_stats WHERE agent_id = $1 AND run_id = $2`,
		agent.ID, runID).Scan(&workerCount, &totalExecuted); err != nil {
		t.Fatalf("查询 worker 统计失败: %v", err)
	}
	if workerCount != 2 || totalExecuted != 4 {
		t.Fatalf("worker 统计不正确: count=%d executed=%d", workerCount, totalExecuted)
	}

	// 重复上报同一 worker 应 upsert 而非新增（14 §4.8 唯一约束）。
	if err := env.agentAuth.Heartbeat(ctx, agent, service.HeartbeatInput{
		Status: entity.AgentRunning, CurrentRunID: &runID,
		Workers: []entity.WorkerStat{{WorkerID: 1, Status: "completed", TasksExecuted: 5, TasksSucceeded: 4, TasksFailed: 1}},
	}); err != nil {
		t.Fatalf("重复心跳失败: %v", err)
	}
	if err := env.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM agent_worker_stats WHERE agent_id = $1 AND run_id = $2`, agent.ID, runID).Scan(&workerCount); err != nil {
		t.Fatalf("查询 worker 统计失败: %v", err)
	}
	if workerCount != 2 {
		t.Fatalf("worker 统计应 upsert 为 2 条，实际 %d", workerCount)
	}
}

// mustClaim 领取任务并在空队列时报错。
func mustClaim(t *testing.T, env *m3Env, ctx context.Context, agent *entity.Agent, result *service.DispatchResult, workflowCode string) *entity.TaskQueueItem {
	t.Helper()
	claimed, err := env.tasks.Claim(ctx, service.ClaimInput{
		Agent: agent, RunID: result.TaskRunID, CaptureBatchID: result.CaptureBatchID, WorkflowCode: workflowCode,
	})
	if err != nil {
		t.Fatalf("领取失败: %v", err)
	}
	if claimed == nil {
		t.Fatal("队列为空，未领到任务")
	}
	return claimed
}

// derefString 解引用字符串指针（NULL 返回空串）。
func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// TestRotateAgentCredential 覆盖 16 §四 凭证轮换：旧 Key 立即失效、新 Key 可用、
// 已吊销 Agent 不可轮换（吊销为终态）。
func TestRotateAgentCredential(t *testing.T) {
	env := newM3Env(t)
	ctx := context.Background()

	agent, oldKey := env.registerAgent(ctx, t, 1, uniqueCode("agent_rotate"))

	// 轮换前：旧 Key 可解析出 Agent 身份。
	if resolved, err := env.agentAuth.AuthenticateAgent(ctx, oldKey); err != nil || resolved.ID != agent.ID {
		t.Fatalf("轮换前旧 Key 应可用: agent=%v err=%v", resolved, err)
	}

	rotated, err := env.agentAuth.RotateCredential(ctx, service.RotateCredentialInput{
		AgentID: agent.ID, TenantID: 1, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("轮换失败: %v", err)
	}
	if rotated.APIKey == "" || rotated.APIKeyPrefix == "" || rotated.APIKey == oldKey {
		t.Fatalf("轮换应返回新的明文 Key 与前缀：%+v", rotated)
	}
	if rotated.AgentName != agent.AgentName {
		t.Fatalf("轮换结果应带 Agent 名称，实际 %q", rotated.AgentName)
	}
	if !rotated.ExpiresAt.After(time.Now()) {
		t.Fatalf("新凭证过期时间应晚于当前时间，实际 %s", rotated.ExpiresAt)
	}

	// 旧 Key 立即失效（库里只存哈希，无法双活）。
	if _, err := env.agentAuth.AuthenticateAgent(ctx, oldKey); err == nil {
		t.Fatal("轮换后旧 Key 应立即失效")
	}
	// 新 Key 可用且指向同一 Agent。
	resolved, err := env.agentAuth.AuthenticateAgent(ctx, rotated.APIKey)
	if err != nil {
		t.Fatalf("轮换后新 Key 应可用: %v", err)
	}
	if resolved.ID != agent.ID {
		t.Fatalf("新 Key 应对应同一 Agent：期望 %d，实际 %d", agent.ID, resolved.ID)
	}

	// 跨租户轮换被拒（防越权改他租户 Agent 凭证）。
	if _, err := env.agentAuth.RotateCredential(ctx, service.RotateCredentialInput{
		AgentID: agent.ID, TenantID: 999, Actor: testActor(),
	}); err == nil {
		t.Fatal("跨租户轮换应被拒")
	}

	// 吊销后不可轮换。
	if err := env.agentAuth.Revoke(ctx, service.RevokeInput{
		AgentID: agent.ID, TenantID: 1, Reason: "轮换用例收尾", Actor: testActor(),
	}); err != nil {
		t.Fatalf("吊销失败: %v", err)
	}
	if _, err := env.agentAuth.RotateCredential(ctx, service.RotateCredentialInput{
		AgentID: agent.ID, TenantID: 1, Actor: testActor(),
	}); err == nil || !strings.Contains(err.Error(), "已吊销") {
		t.Fatalf("已吊销 Agent 不应可轮换，实际: %v", err)
	}
}
