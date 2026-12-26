//go:build integration

// Package integration 的 Agent 运行时目标凭证取用与 credential.use 审计用例（20 §七、task-12）。
//
// 覆盖：
//   - 正常取用（env: 引用 + 合成值）：多凭证顺序/版本/目标系统；每个成功凭证一条同步
//     credential.use 审计，payload 含引用与 run 上下文、不含明文值；服务端日志不含明文；
//   - 开关关闭：HTTP 503 且不解析/不返回任何值，不写审计（含非法 body 时先 503）；
//   - run 不存在/不属于当前 Agent/已终态/跨租户 run；凭证不存在/跨租户/已吊销/不可解析；
//   - 审计不可用 fail-closed：HTTP 不返回任何 value；
//   - HTTP handler：统一包络、ctx 身份（忽略请求体自报 agent_id/tenant_id）、无效 names 400、
//     未认证 401、访问日志不含明文值。
//
// 运行前提：临时 PostgreSQL（独立容器/高端口，勿用预览栈），先执行 migrate up。
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/handler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/task"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/secret"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// credentialAcquireEnv 聚合凭证取用被测依赖。
type credentialAcquireEnv struct {
	*m3Env
	credentials *service.CredentialService
	acquire     *service.AgentCredentialService
	audit       *service.AuditService
	credRepo    *repository.CredentialRepository
	secretRefs  []trackedCredential
}

type trackedCredential struct {
	tenantID int64
	id       int64
}

// newCredentialAcquireEnv 装配真实 PostgreSQL 下的取用环境（默认开关开启）。
func newCredentialAcquireEnv(t *testing.T) *credentialAcquireEnv {
	t.Helper()
	return newCredentialAcquireEnvWith(t, true, false)
}

// newCredentialAcquireEnvWith 允许控制开关与审计装配（用于关闭开关 / 审计不可用用例）。
func newCredentialAcquireEnvWith(t *testing.T, enabled, withoutAudit bool) *credentialAcquireEnv {
	t.Helper()
	base := newM3Env(t)

	var auditService *service.AuditService
	if !withoutAudit {
		auditService = service.NewAuditService(base.pool, repository.NewAuditRepository(), testLogger())
		t.Cleanup(auditService.Close)
	}
	credRepo := repository.NewCredentialRepository()
	credentialService := service.NewCredentialService(base.pool, credRepo, auditService, testLogger(), secret.Resolver{})
	acquireService := service.NewAgentCredentialService(base.pool, credRepo, base.taskRepo, auditService, testLogger(), secret.Resolver{}, enabled)
	env := &credentialAcquireEnv{
		m3Env: base, credentials: credentialService, acquire: acquireService,
		audit: auditService, credRepo: credRepo,
	}
	t.Cleanup(func() {
		// 只回收本次用例登记的凭证（临时库也会整体销毁；这里避免污染共享测试库）。
		for _, item := range env.secretRefs {
			_ = database.WithTx(context.Background(), base.pool, database.TenantScope(item.tenantID),
				func(tx pgx.Tx) error {
					_, err := tx.Exec(context.Background(),
						`DELETE FROM target_credentials WHERE id = $1 AND tenant_id = $2`, item.id, item.tenantID)
					return err
				})
		}
	})
	return env
}

// createCredential 登记一条测试凭证（只登记引用），并返回当前 secret 引用值对应的 env 变量。
func (e *credentialAcquireEnv) createCredential(t *testing.T, ctx context.Context, tenantID int64,
	name, targetSystem, ref string) *repository.Credential {
	t.Helper()
	actor := testActor()
	if tenantID != actor.TenantID {
		actor = service.Actor{UserID: 99, Username: fmt.Sprintf("it_admin_%d", tenantID), TenantID: tenantID}
	}
	created, err := e.credentials.CreateCredential(ctx, service.CreateCredentialInput{
		Scope: database.TenantScope(tenantID), Actor: actor, Name: name,
		TargetSystem: targetSystem, Description: "凭证取用集成测试", SecretRef: ref,
	})
	if err != nil {
		t.Fatalf("登记凭证 %s 失败: %v", name, err)
	}
	e.secretRefs = append(e.secretRefs, trackedCredential{tenantID: tenantID, id: created.ID})
	return created
}

// dispatchRun 为 Agent 下发一个任务 run（默认 pending；非终态）。
func (e *credentialAcquireEnv) dispatchRun(t *testing.T, ctx context.Context, agent *entity.Agent) int64 {
	t.Helper()
	workflowCode := uniqueCode("wf_cred_acq")
	e.prepareWorkflow(ctx, t, workflowCode, "1.0")
	result, err := e.tasks.Dispatch(ctx, service.DispatchInput{
		IdempotencyKey:       uniqueCode("idem_cred_acq"),
		WorkflowCode:         workflowCode,
		WorkflowVersion:      "1.0",
		AgentID:              agent.ID,
		BusinessBatchName:    "凭证取用测试业务批次",
		CaptureBatchName:     "凭证取用测试采集批次",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300},
		DataSource: service.DataSource{
			Type: "query_by_range", SourceSystem: "it_cred_acquire",
			Items: []service.TaskSpec{{Payload: map[string]any{"seq": 1}}},
		},
		Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("下发 run 失败: %v", err)
	}
	return result.TaskRunID
}

// newAcquireAgent 注册一个测试 Agent（租户 1）。
func (e *credentialAcquireEnv) newAcquireAgent(t *testing.T, ctx context.Context) *entity.Agent {
	t.Helper()
	agent, _ := e.registerAgent(ctx, t, 1, uniqueCode("agent_cred_acq"))
	return agent
}

// ensureSecondTenant 确保存在一个非 1 的租户（用于跨租户凭证不可见用例）。
func (e *credentialAcquireEnv) ensureSecondTenant(t *testing.T, ctx context.Context) int64 {
	t.Helper()
	code := "it_acq_tenant_other"
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO tenants (code, name, status, created_by)
		VALUES ($1, '凭证取用测试租户二', 'active', 'integration')
		ON CONFLICT (code) DO NOTHING`, code); err != nil {
		t.Fatalf("准备第二租户失败: %v", err)
	}
	var tenantID int64
	if err := e.pool.QueryRow(ctx, `SELECT id FROM tenants WHERE code = $1`, code).Scan(&tenantID); err != nil {
		t.Fatalf("查询第二租户失败: %v", err)
	}
	// 只在本用例期间保留第二租户：测试结束即删除（凭证/版本随租户级联清理），
	// 避免污染共享测试库或触发其它用例对"额外租户存在"的假设。
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(),
			`DELETE FROM tenants WHERE id = $1 AND code = $2`, tenantID, code)
	})
	return tenantID
}

// countCredentialUseAudits 统计指定 run 的 credential.use 审计条数。
func (e *credentialAcquireEnv) countCredentialUseAudits(t *testing.T, ctx context.Context, runID int64) int {
	t.Helper()
	var count int
	if err := e.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM audit_logs
		WHERE action = 'credential.use' AND (request_payload->>'run_id')::bigint = $1`, runID).Scan(&count); err != nil {
		t.Fatalf("统计 credential.use 审计失败: %v", err)
	}
	return count
}

// loadCredentialUseAudits 读取指定 run 的 credential.use 审计（按 id 升序，即写入顺序）。
func (e *credentialAcquireEnv) loadCredentialUseAudits(t *testing.T, ctx context.Context, runID int64) []acquireAuditRow {
	t.Helper()
	rows, err := e.pool.Query(ctx, `
		SELECT tenant_id, COALESCE(username, ''), action, COALESCE(resource_type, ''),
		       resource_id, COALESCE(resource_name, ''), COALESCE(action_result, ''),
		       COALESCE(request_ip, ''), COALESCE(request_user_agent, ''), COALESCE(trace_id, ''),
		       COALESCE(request_payload::text, '')
		FROM audit_logs
		WHERE action = 'credential.use' AND (request_payload->>'run_id')::bigint = $1
		ORDER BY id ASC`, runID)
	if err != nil {
		t.Fatalf("查询 credential.use 审计失败: %v", err)
	}
	defer rows.Close()
	result := make([]acquireAuditRow, 0, 4)
	for rows.Next() {
		var row acquireAuditRow
		if err := rows.Scan(&row.tenantID, &row.username, &row.action, &row.resourceType,
			&row.resourceID, &row.resourceName, &row.actionResult, &row.requestIP,
			&row.requestUserAgent, &row.traceID, &row.payload); err != nil {
			t.Fatalf("扫描 credential.use 审计失败: %v", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("读取 credential.use 审计失败: %v", err)
	}
	return result
}

type acquireAuditRow struct {
	tenantID         int64
	username         string
	action           string
	resourceType     string
	resourceID       *int64
	resourceName     string
	actionResult     string
	requestIP        string
	requestUserAgent string
	traceID          string
	payload          string
}

// TestAgentCredentialAcquireLifecycleAndAudit 覆盖正常取用（顺序/版本/目标系统）与 credential.use 审计。
func TestAgentCredentialAcquireLifecycleAndAudit(t *testing.T) {
	env := newCredentialAcquireEnv(t)
	ctx := context.Background()
	agent := env.newAcquireAgent(t, ctx)
	runID := env.dispatchRun(t, ctx, agent)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	refA1 := fmt.Sprintf("env:DGP_IT_ACQ_A1_%s", suffix)
	refA2 := fmt.Sprintf("env:DGP_IT_ACQ_A2_%s", suffix)
	refB := fmt.Sprintf("env:DGP_IT_ACQ_B_%s", suffix)
	const (
		sentinelA1 = "SENTINEL-IT-ACQ-A1-6f0c"
		sentinelA2 = "SENTINEL-IT-ACQ-A2-9d71"
		sentinelB  = "SENTINEL-IT-ACQ-B-2b83"
	)
	t.Setenv(strings.TrimPrefix(refA1, "env:"), sentinelA1)
	t.Setenv(strings.TrimPrefix(refA2, "env:"), sentinelA2)
	t.Setenv(strings.TrimPrefix(refB, "env:"), sentinelB)

	nameA := "it_acq_alpha_" + suffix
	nameB := "it_acq_beta_" + suffix
	credA := env.createCredential(t, ctx, 1, nameA, "it_sys_alpha", refA1)
	credB := env.createCredential(t, ctx, 1, nameB, "it_sys_beta", refB)

	// 轮换 alpha 到版本 2（引用与新值），取用必须解析**当前**引用与版本。
	if _, err := env.credentials.RotateCredential(ctx, service.RotateTargetCredentialInput{
		Scope: database.TenantScope(1), Actor: testActor(), CredentialID: credA.ID,
		SecretRef: refA2, Reason: "integration rotate acquire",
	}); err != nil {
		t.Fatalf("轮换凭证失败: %v", err)
	}

	// 请求顺序 beta → alpha；响应与审计均按请求顺序。
	values, err := env.acquire.Acquire(ctx, service.AgentCredentialAcquireInput{
		Agent: agent, RunID: runID, WorkflowCode: "wf_cred_acquire_it", Purpose: "integration acquire",
		Names: []string{nameB, nameA}, RequestIP: "10.9.8.7", UserAgent: "it-agent/1.0", TraceID: "trace-it-acquire",
	})
	if err != nil {
		t.Fatalf("取用目标凭证失败: %v", err)
	}
	if len(values) != 2 {
		t.Fatalf("应返回 2 个凭证，实际 %d", len(values))
	}
	if values[0].Name != nameB || values[0].CredentialID != credB.ID || values[0].TargetSystem != "it_sys_beta" ||
		values[0].Version != 1 || values[0].Value != sentinelB {
		t.Fatalf("beta 取用结果不正确: %+v", values[0])
	}
	if values[1].Name != nameA || values[1].CredentialID != credA.ID || values[1].TargetSystem != "it_sys_alpha" ||
		values[1].Version != 2 || values[1].Value != sentinelA2 {
		t.Fatalf("alpha 取用结果不正确（应解析轮换后的当前引用/版本）: %+v", values[1])
	}

	// 同步审计：每个成功凭证一条（写值后立即可查，无需轮询）。
	audits := env.loadCredentialUseAudits(t, ctx, runID)
	if len(audits) != 2 {
		t.Fatalf("应写 2 条 credential.use 审计，实际 %d", len(audits))
	}
	wantOrder := []struct {
		name         string
		credentialID int64
		targetSystem string
		version      int
		secretRef    string
	}{
		{nameB, credB.ID, "it_sys_beta", 1, refB},
		{nameA, credA.ID, "it_sys_alpha", 2, refA2},
	}
	for index, row := range audits {
		want := wantOrder[index]
		if row.tenantID != agent.TenantID || row.username != "agent:"+agent.AgentName {
			t.Fatalf("第 %d 条审计身份不正确: tenant=%d username=%s", index, row.tenantID, row.username)
		}
		if row.action != "credential.use" || row.resourceType != "target_credential" ||
			row.resourceID == nil || *row.resourceID != want.credentialID || row.resourceName != want.name ||
			row.actionResult != "success" {
			t.Fatalf("第 %d 条审计资源/结果不正确: %+v", index, row)
		}
		if row.requestIP != "10.9.8.7" || row.requestUserAgent != "it-agent/1.0" || row.traceID != "trace-it-acquire" {
			t.Fatalf("第 %d 条审计缺少 IP/UA/TraceID: %+v", index, row)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(row.payload), &payload); err != nil {
			t.Fatalf("第 %d 条审计 payload 非法: %v", index, err)
		}
		expect := map[string]any{
			"agent_id":      float64(agent.ID),
			"run_id":        float64(runID),
			"workflow_code": "wf_cred_acquire_it",
			"purpose":       "integration acquire",
			"credential_id": float64(want.credentialID),
			"name":          want.name,
			"target_system": want.targetSystem,
			"version":       float64(want.version),
			"secret_ref":    want.secretRef,
		}
		for key, expected := range expect {
			if payload[key] != expected {
				t.Fatalf("第 %d 条审计 payload[%s] = %v，期望 %v", index, key, payload[key], expected)
			}
		}
		if _, hasValue := payload["value"]; hasValue {
			t.Fatalf("第 %d 条审计 payload 不应含 value: %s", index, row.payload)
		}
		for _, sentinel := range []string{sentinelA1, sentinelA2, sentinelB} {
			if strings.Contains(row.payload, sentinel) {
				t.Fatalf("第 %d 条审计泄露了明文值 %q: %s", index, sentinel, row.payload)
			}
		}
	}
}

// TestAgentCredentialAcquireRunAndTenantChecks 覆盖 run 归属/终态、跨租户/吊销/不可解析（失败不返回部分值）。
func TestAgentCredentialAcquireRunAndTenantChecks(t *testing.T) {
	env := newCredentialAcquireEnv(t)
	ctx := context.Background()
	agent := env.newAcquireAgent(t, ctx)
	otherAgent := env.newAcquireAgent(t, ctx)
	runID := env.dispatchRun(t, ctx, agent)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	refOK := fmt.Sprintf("env:DGP_IT_ACQ_OK_%s", suffix)
	const sentinelOK = "SENTINEL-IT-ACQ-OK-31c7"
	t.Setenv(strings.TrimPrefix(refOK, "env:"), sentinelOK)

	nameOK := "it_acq_ok_" + suffix
	credOK := env.createCredential(t, ctx, 1, nameOK, "it_sys_ok", refOK)
	nameRevoked := "it_acq_revoked_" + suffix
	refRevoked := fmt.Sprintf("env:DGP_IT_ACQ_REVOKED_%s", suffix)
	t.Setenv(strings.TrimPrefix(refRevoked, "env:"), sentinelOK)
	credRevoked := env.createCredential(t, ctx, 1, nameRevoked, "it_sys_revoked", refRevoked)
	if _, err := env.credentials.RevokeCredential(ctx, service.RevokeCredentialInput{
		Scope: database.TenantScope(1), Actor: testActor(), CredentialID: credRevoked.ID,
		Reason: "integration revoke acquire",
	}); err != nil {
		t.Fatalf("吊销凭证失败: %v", err)
	}
	nameMissingFile := "it_acq_missing_file_" + suffix
	env.createCredential(t, ctx, 1, nameMissingFile, "it_sys_file",
		"file:///definitely/not/exist/dgp_it_acquire_"+suffix)

	// 跨租户凭证：在另一个租户登记，租户 1 的 Agent 不可见。
	tenant2 := env.ensureSecondTenant(t, ctx)
	nameOtherTenant := "it_acq_other_tenant_" + suffix
	refOther := fmt.Sprintf("env:DGP_IT_ACQ_T2_%s", suffix)
	t.Setenv(strings.TrimPrefix(refOther, "env:"), sentinelOK)
	env.createCredential(t, ctx, tenant2, nameOtherTenant, "it_sys_t2", refOther)

	baseInput := func(names ...string) service.AgentCredentialAcquireInput {
		return service.AgentCredentialAcquireInput{
			Agent: agent, RunID: runID, WorkflowCode: "wf_cred_acquire_it",
			Purpose: "run/tenant checks", Names: names,
			RequestIP: "10.9.8.8", UserAgent: "it-agent/1.0", TraceID: "trace-it-run-checks",
		}
	}

	// 1) run 不存在 → 404 RUN_NOT_FOUND。
	if values, err := env.acquire.Acquire(ctx, service.AgentCredentialAcquireInput{
		Agent: agent, RunID: runID + 9_000_000, WorkflowCode: "wf", Names: []string{nameOK},
	}); values != nil || apperr.CodeOf(err) != apperr.CodeRunNotFound {
		t.Fatalf("run 不存在应返回 RUN_NOT_FOUND 且无值，实际 values=%v err=%v", values, err)
	}

	// 2) 他人 run → 403 RUN_NOT_OWNED。
	otherInput := baseInput(nameOK)
	otherInput.Agent = otherAgent
	if values, err := env.acquire.Acquire(ctx, otherInput); values != nil || apperr.CodeOf(err) != apperr.CodeRunNotOwned {
		t.Fatalf("他人 run 应返回 RUN_NOT_OWNED 且无值，实际 values=%v err=%v", values, err)
	}

	// 3) 凭证不可见/吊销/不可解析：整单失败、不返回部分值。
	if values, err := env.acquire.Acquire(ctx, baseInput(nameOtherTenant)); values != nil || apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("跨租户凭证应按不存在处理，实际 values=%v err=%v", values, err)
	}
	if values, err := env.acquire.Acquire(ctx, baseInput(nameOK, nameRevoked)); values != nil || apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("已吊销凭证应整单失败且无部分值，实际 values=%v err=%v", values, err)
	}
	if values, err := env.acquire.Acquire(ctx, baseInput(nameOK, nameMissingFile)); values != nil || apperr.CodeOf(err) != apperr.CodeCommonUnavailable {
		t.Fatalf("不可解析引用应整单失败且无部分值，实际 values=%v err=%v", values, err)
	} else if strings.Contains(err.Error(), sentinelOK) {
		t.Fatalf("错误消息泄露了明文值: %v", err)
	}
	if count := env.countCredentialUseAudits(t, ctx, runID); count != 0 {
		t.Fatalf("失败请求不应写 credential.use 审计，实际 %d", count)
	}

	// 4) run 已终态 → 409 RUN_ALREADY_TERMINATED。
	if _, err := env.pool.Exec(ctx, `UPDATE task_runs SET status = 'completed' WHERE id = $1`, runID); err != nil {
		t.Fatalf("更新 run 终态失败: %v", err)
	}
	if values, err := env.acquire.Acquire(ctx, baseInput(nameOK)); values != nil || apperr.CodeOf(err) != apperr.CodeRunAlreadyTerminated {
		t.Fatalf("终态 run 应返回 RUN_ALREADY_TERMINATED 且无值，实际 values=%v err=%v", values, err)
	}
	if count := env.countCredentialUseAudits(t, ctx, runID); count != 0 {
		t.Fatalf("终态 run 不应写审计，实际 %d", count)
	}

	// 5) 恢复非终态后正常取用（确认前面的失败没有消耗/破坏状态）。
	if _, err := env.pool.Exec(ctx, `UPDATE task_runs SET status = 'running' WHERE id = $1`, runID); err != nil {
		t.Fatalf("恢复 run 非终态失败: %v", err)
	}
	values, err := env.acquire.Acquire(ctx, baseInput(nameOK))
	if err != nil {
		t.Fatalf("恢复非终态后取用应成功: %v", err)
	}
	if len(values) != 1 || values[0].Value != sentinelOK || values[0].CredentialID != credOK.ID {
		t.Fatalf("取用结果不正确: %+v", values)
	}
	if count := env.countCredentialUseAudits(t, ctx, runID); count != 1 {
		t.Fatalf("成功取用应写 1 条 credential.use 审计，实际 %d", count)
	}
}

// acquireEnvelope 是统一响应包络（机器面）。
type acquireEnvelope struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id"`
	Data    struct {
		Credentials []dto.AgentCredentialAcquireItem `json:"credentials"`
	} `json:"data"`
}

// buildAcquireEngine 构造仅含取用端点的测试引擎（含访问日志/链路 ID/模拟机器面身份）。
func buildAcquireEngine(agent *entity.Agent, svc *service.AgentCredentialService,
	withAgent bool, logs *bytes.Buffer) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	engine.Use(middleware.RequestID(), middleware.Logging(logger))
	if withAgent {
		engine.Use(func(c *gin.Context) {
			middleware.SetAgent(c, agent)
			c.Next()
		})
	}
	agentHandler := handler.NewAgentHandler(nil, nil, nil, nil)
	agentHandler.SetCredentialService(svc)
	engine.POST("/agent/v1/credentials:acquire", agentHandler.AcquireCredentials)
	return engine
}

// postAcquire 发送 JSON 请求并解析统一包络。
func postAcquire(t *testing.T, engine *gin.Engine, body any) (*httptest.ResponseRecorder, acquireEnvelope) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("序列化请求体失败: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/agent/v1/credentials:acquire", bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "integration-acquire-agent/1.0")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	var envelope acquireEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("解析响应包络失败: %v（body=%s）", err, recorder.Body.String())
	}
	return recorder, envelope
}

// TestAgentCredentialAcquireHTTP 覆盖 HTTP handler 成功/失败路径、ctx 身份与无明文泄漏。
func TestAgentCredentialAcquireHTTP(t *testing.T) {
	env := newCredentialAcquireEnv(t)
	ctx := context.Background()
	agent := env.newAcquireAgent(t, ctx)
	runID := env.dispatchRun(t, ctx, agent)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	ref := fmt.Sprintf("env:DGP_IT_ACQ_HTTP_%s", suffix)
	const sentinel = "SENTINEL-IT-ACQ-HTTP-0a9e"
	t.Setenv(strings.TrimPrefix(ref, "env:"), sentinel)
	name := "it_acq_http_" + suffix
	cred := env.createCredential(t, ctx, 1, name, "it_sys_http", ref)
	nameRevoked := "it_acq_http_revoked_" + suffix
	refRevoked := fmt.Sprintf("env:DGP_IT_ACQ_HTTP_REVOKED_%s", suffix)
	t.Setenv(strings.TrimPrefix(refRevoked, "env:"), sentinel)
	credRevoked := env.createCredential(t, ctx, 1, nameRevoked, "it_sys_http", refRevoked)
	if _, err := env.credentials.RevokeCredential(ctx, service.RevokeCredentialInput{
		Scope: database.TenantScope(1), Actor: testActor(), CredentialID: credRevoked.ID,
		Reason: "integration revoke http",
	}); err != nil {
		t.Fatalf("吊销凭证失败: %v", err)
	}

	logs := &bytes.Buffer{}
	oldDefault := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(oldDefault) })

	engine := buildAcquireEngine(agent, env.acquire, true, logs)

	// 1) 成功：自报 agent_id/tenant_id 必须被忽略；响应顺序/字段/明文正确。
	recorder, envelope := postAcquire(t, engine, map[string]any{
		"run_id": runID, "workflow_code": "wf_cred_acquire_http", "purpose": "http acquire",
		"names": []string{name},
		// 自报身份字段（应被忽略；服务端只认 ctx 中的 Agent）。
		"agent_id": 999999, "tenant_id": 999999,
	})
	if recorder.Code != http.StatusOK || envelope.Code != "OK" {
		t.Fatalf("取用应返回 200/OK，实际 %d: %s", recorder.Code, recorder.Body.String())
	}
	if envelope.TraceID == "" {
		t.Fatal("响应应带 trace_id（RequestID 中间件已启用）")
	}
	if len(envelope.Data.Credentials) != 1 {
		t.Fatalf("应返回 1 个凭证，实际 %+v", envelope.Data.Credentials)
	}
	item := envelope.Data.Credentials[0]
	if item.Name != name || item.CredentialID != cred.ID || item.TargetSystem != "it_sys_http" ||
		item.Version != 1 || item.Value != sentinel {
		t.Fatalf("响应凭证字段不正确: %+v", item)
	}

	// 审计身份取自 ctx，且带 IP/UA/TraceID；payload 不含明文。
	audits := env.loadCredentialUseAudits(t, ctx, runID)
	if len(audits) != 1 {
		t.Fatalf("HTTP 成功取用应写 1 条审计，实际 %d", len(audits))
	}
	row := audits[0]
	if row.tenantID != agent.TenantID || row.username != "agent:"+agent.AgentName ||
		row.requestIP == "" || row.requestUserAgent != "integration-acquire-agent/1.0" ||
		row.traceID != envelope.TraceID {
		t.Fatalf("HTTP 审计身份/请求上下文不正确: %+v（ctx agent=%d/%s）", row, agent.TenantID, agent.AgentName)
	}
	if strings.Contains(row.payload, sentinel) {
		t.Fatalf("HTTP 审计泄露了明文值: %s", row.payload)
	}
	if strings.Contains(row.payload, "999999") {
		t.Fatalf("审计不应采用请求体自报身份: %s", row.payload)
	}

	// 2) 失败路径错误响应不含明文：已吊销凭证 409、无效 names 400、未认证 401。
	recorder, envelope = postAcquire(t, engine, map[string]any{
		"run_id": runID, "workflow_code": "wf_cred_acquire_http", "names": []string{nameRevoked},
	})
	if recorder.Code != http.StatusConflict || envelope.Code != string(apperr.CodeCommonConflict) {
		t.Fatalf("已吊销凭证应返回 409/COMMON_CONFLICT，实际 %d: %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), sentinel) {
		t.Fatalf("409 响应泄露了明文值: %s", recorder.Body.String())
	}

	recorder, envelope = postAcquire(t, engine, map[string]any{
		"run_id": runID, "workflow_code": "wf_cred_acquire_http", "names": []string{name, name},
	})
	if recorder.Code != http.StatusBadRequest || envelope.Code != string(apperr.CodeCommonInvalidArgument) {
		t.Fatalf("重复 names 应返回 400/COMMON_INVALID_ARGUMENT，实际 %d: %s", recorder.Code, recorder.Body.String())
	}

	// 未认证（无 Agent 上下文）→ 401，且不泄露明文。
	anonymousEngine := buildAcquireEngine(nil, env.acquire, false, logs)
	recorder, envelope = postAcquire(t, anonymousEngine, map[string]any{
		"run_id": runID, "workflow_code": "wf_cred_acquire_http", "names": []string{name},
	})
	if recorder.Code != http.StatusUnauthorized || envelope.Code != string(apperr.CodeAgentUnauthorized) {
		t.Fatalf("未认证应返回 401/AGENT_AUTH_UNAUTHORIZED，实际 %d: %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), sentinel) {
		t.Fatalf("401 响应泄露了明文值: %s", recorder.Body.String())
	}

	// 成功后仅一条审计（失败请求不新增）。
	if count := env.countCredentialUseAudits(t, ctx, runID); count != 1 {
		t.Fatalf("失败请求不应新增 credential.use 审计，实际 %d", count)
	}

	// 日志（含访问日志与 slog 默认输出）不得出现明文值。
	logText := logs.String()
	if strings.Contains(logText, sentinel) {
		t.Fatalf("服务端日志泄露了明文值: %s", logText)
	}
}

// TestAgentCredentialAcquireHTTPDisabled 校验开关关闭时 HTTP 503、不解析/不返回任何值（非法 body 也先 503）。
func TestAgentCredentialAcquireHTTPDisabled(t *testing.T) {
	env := newCredentialAcquireEnvWith(t, false, false)
	ctx := context.Background()
	agent := env.newAcquireAgent(t, ctx)
	runID := env.dispatchRun(t, ctx, agent)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	ref := fmt.Sprintf("env:DGP_IT_ACQ_OFF_%s", suffix)
	const sentinel = "SENTINEL-IT-ACQ-OFF-5e31"
	t.Setenv(strings.TrimPrefix(ref, "env:"), sentinel)
	name := "it_acq_off_" + suffix
	env.createCredential(t, ctx, 1, name, "it_sys_off", ref)

	logs := &bytes.Buffer{}
	engine := buildAcquireEngine(agent, env.acquire, true, logs)
	recorder, envelope := postAcquire(t, engine, map[string]any{
		"run_id": runID, "workflow_code": "wf_cred_acquire_http", "names": []string{name},
	})
	if recorder.Code != http.StatusServiceUnavailable || envelope.Code != string(apperr.CodeCommonUnavailable) {
		t.Fatalf("开关关闭应返回 503/COMMON_UNAVAILABLE，实际 %d: %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), sentinel) {
		t.Fatalf("关闭开关的响应泄露了明文值: %s", recorder.Body.String())
	}
	if count := env.countCredentialUseAudits(t, ctx, runID); count != 0 {
		t.Fatalf("开关关闭不应写审计，实际 %d", count)
	}

	// 开关关闭在读取/校验 body 之前：即使非法 JSON 也应先得到 503（不解析任何凭证）。
	request := httptest.NewRequest(http.MethodPost, "/agent/v1/credentials:acquire", strings.NewReader("{not-json"))
	request.Header.Set("Content-Type", "application/json")
	rawRecorder := httptest.NewRecorder()
	engine.ServeHTTP(rawRecorder, request)
	if rawRecorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("开关关闭时非法 body 也应返回 503，实际 %d: %s", rawRecorder.Code, rawRecorder.Body.String())
	}
	if strings.Contains(rawRecorder.Body.String(), sentinel) {
		t.Fatalf("响应泄露了明文值: %s", rawRecorder.Body.String())
	}
	if count := env.countCredentialUseAudits(t, ctx, runID); count != 0 {
		t.Fatalf("开关关闭不应写审计，实际 %d", count)
	}
	if strings.Contains(logs.String(), sentinel) {
		t.Fatalf("日志泄露了明文值: %s", logs.String())
	}
}

// TestAgentCredentialAcquireHTTPAuditUnavailableFailClosed 校验审计不可用时 fail-closed：不返回任何 value。
func TestAgentCredentialAcquireHTTPAuditUnavailableFailClosed(t *testing.T) {
	env := newCredentialAcquireEnvWith(t, true, true) // audit=nil
	ctx := context.Background()
	agent := env.newAcquireAgent(t, ctx)
	runID := env.dispatchRun(t, ctx, agent)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	ref := fmt.Sprintf("env:DGP_IT_ACQ_NOAUDIT_%s", suffix)
	const sentinel = "SENTINEL-IT-ACQ-NOAUDIT-7d44"
	t.Setenv(strings.TrimPrefix(ref, "env:"), sentinel)
	name := "it_acq_noaudit_" + suffix
	env.createCredential(t, ctx, 1, name, "it_sys_noaudit", ref)

	logs := &bytes.Buffer{}
	engine := buildAcquireEngine(agent, env.acquire, true, logs)
	recorder, envelope := postAcquire(t, engine, map[string]any{
		"run_id": runID, "workflow_code": "wf_cred_acquire_http", "names": []string{name},
	})
	if recorder.Code != http.StatusServiceUnavailable || envelope.Code != string(apperr.CodeCommonUnavailable) {
		t.Fatalf("审计未装配应 fail-closed 返回 503/COMMON_UNAVAILABLE，实际 %d: %s", recorder.Code, recorder.Body.String())
	}
	if envelope.Data.Credentials != nil {
		t.Fatalf("审计不可用时不得返回任何凭证: %+v", envelope.Data.Credentials)
	}
	if strings.Contains(recorder.Body.String(), sentinel) {
		t.Fatalf("审计不可用时响应泄露了明文值: %s", recorder.Body.String())
	}
	if count := env.countCredentialUseAudits(t, ctx, runID); count != 0 {
		t.Fatalf("审计不可用时不应有 credential.use 记录，实际 %d", count)
	}
	if strings.Contains(logs.String(), sentinel) {
		t.Fatalf("日志泄露了明文值: %s", logs.String())
	}
}
