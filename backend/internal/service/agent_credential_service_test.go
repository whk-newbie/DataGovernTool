package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/secret"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// ---- 内存依赖：单测不依赖 PostgreSQL（集成用 tests/integration）----

type fakeAgentCredentialRepo struct {
	creds     []repository.Credential
	findCalls int
}

func (f *fakeAgentCredentialRepo) FindByName(_ context.Context, _ pgx.Tx, tenantID int64, name string) (*repository.Credential, error) {
	f.findCalls++
	for _, cred := range f.creds {
		if cred.TenantID == tenantID && cred.Name == name {
			copyCred := cred
			return &copyCred, nil
		}
	}
	return nil, repository.ErrNotFound
}

type fakeAgentRunRepo struct {
	runs      map[int64]entity.TaskRun
	findCalls int
}

func newFakeAgentRunRepo() *fakeAgentRunRepo {
	return &fakeAgentRunRepo{runs: map[int64]entity.TaskRun{}}
}

func (f *fakeAgentRunRepo) FindRun(_ context.Context, _ pgx.Tx, runID int64) (*entity.TaskRun, error) {
	f.findCalls++
	run, ok := f.runs[runID]
	if !ok {
		return nil, repository.ErrNotFound
	}
	copyRun := run
	return &copyRun, nil
}

type fakeUseAuditor struct {
	entries []repository.AuditEntry
	calls   int
	failAt  int // 1-based；0 表示不失败
}

func (f *fakeUseAuditor) Record(_ context.Context, entry repository.AuditEntry) error {
	f.calls++
	if f.failAt > 0 && f.calls == f.failAt {
		return errors.New("audit store unavailable")
	}
	f.entries = append(f.entries, entry)
	return nil
}

type agentCredentialTestEnv struct {
	service *AgentCredentialService
	creds   *fakeAgentCredentialRepo
	runs    *fakeAgentRunRepo
	audit   *fakeUseAuditor
	logs    *bytes.Buffer
	scopes  []database.Scope
}

func newAgentCredentialTestEnv(t *testing.T, enabled bool) *agentCredentialTestEnv {
	t.Helper()
	return newAgentCredentialTestEnvWithResolver(t, enabled, secret.Resolver{})
}

func newAgentCredentialTestEnvWithResolver(t *testing.T, enabled bool,
	resolver secret.Resolver) *agentCredentialTestEnv {
	t.Helper()
	creds := &fakeAgentCredentialRepo{}
	runs := newFakeAgentRunRepo()
	audit := &fakeUseAuditor{}
	logs := &bytes.Buffer{}
	svc := NewAgentCredentialService(nil, nil, nil, nil,
		slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		resolver, enabled)
	svc.creds = creds
	svc.runs = runs
	svc.audit = audit
	env := &agentCredentialTestEnv{service: svc, creds: creds, runs: runs, audit: audit, logs: logs}
	svc.runTx = func(ctx context.Context, scope database.Scope, fn func(tx pgx.Tx) error) error {
		// 取用服务只能以租户范围访问数据库：不得用平台范围绕过租户边界。
		if scope.PlatformAdmin || scope.TenantID <= 0 {
			return fmt.Errorf("取用服务不得使用非租户范围: %+v", scope)
		}
		env.scopes = append(env.scopes, scope)
		return fn(nil)
	}
	return env
}

func testAcquireAgent() *entity.Agent {
	return &entity.Agent{ID: 11, TenantID: 1, AgentName: "agent_acquire", Status: entity.AgentIdle}
}

func testAcquireRun(agent *entity.Agent, runID int64, status string) entity.TaskRun {
	return entity.TaskRun{ID: runID, TenantID: agent.TenantID, AgentID: agent.ID, Status: status}
}

func (e *agentCredentialTestEnv) addCredential(tenantID int64, id int64, name, targetSystem, ref, status string, version int) {
	e.creds.creds = append(e.creds.creds, repository.Credential{
		ID: id, TenantID: tenantID, Name: name, TargetSystem: targetSystem,
		SecretRef: ref, Status: status, CurrentVersion: version,
	})
}

func acquireInput(agent *entity.Agent, runID int64, names ...string) AgentCredentialAcquireInput {
	return AgentCredentialAcquireInput{
		Agent: agent, RunID: runID, WorkflowCode: "wf_acquire_test",
		Purpose: "integration purpose", Names: names,
		RequestIP: "10.1.2.3", UserAgent: "agent-test/1.0", TraceID: "trace-acquire-1",
	}
}

// ---- 入参校验 ----

func TestNormalizeCredentialAcquireRequest(t *testing.T) {
	valid, err := normalizeCredentialAcquireRequest(7, " wf_demo ", " sync ",
		[]string{" first ", "second"})
	if err != nil {
		t.Fatalf("合法入参不应报错: %v", err)
	}
	if valid.RunID != 7 || valid.WorkflowCode != "wf_demo" || valid.Purpose != "sync" {
		t.Fatalf("字段归一化不正确: %+v", valid)
	}
	if len(valid.Names) != 2 || valid.Names[0] != "first" || valid.Names[1] != "second" {
		t.Fatalf("names 归一化/顺序不正确: %+v", valid.Names)
	}

	// 20 个不重复名称合法。
	twenty := make([]string, 0, maxCredentialAcquireNames)
	for i := 0; i < maxCredentialAcquireNames; i++ {
		twenty = append(twenty, fmt.Sprintf("cred_%02d", i))
	}
	if _, err := normalizeCredentialAcquireRequest(1, "wf", "", twenty); err != nil {
		t.Fatalf("20 个凭证名应合法: %v", err)
	}

	tooMany := append(append([]string{}, twenty...), "cred_extra")
	tooLongWorkflow := strings.Repeat("w", maxCredentialAcquireWorkflowCodeLength+1)
	tooLongPurpose := strings.Repeat("p", maxCredentialAcquirePurposeLength+1)
	tooLongName := strings.Repeat("n", maxCredentialNameLength+1)
	cases := []struct {
		name     string
		runID    int64
		workflow string
		purpose  string
		names    []string
	}{
		{"run_id 为 0", 0, "wf", "", []string{"a"}},
		{"run_id 为负", -3, "wf", "", []string{"a"}},
		{"workflow_code 为空", 1, "", "", []string{"a"}},
		{"workflow_code 仅空白", 1, "   ", "", []string{"a"}},
		{"workflow_code 过长", 1, tooLongWorkflow, "", []string{"a"}},
		{"workflow_code 含换行", 1, "wf\nx", "", []string{"a"}},
		{"purpose 过长", 1, "wf", tooLongPurpose, []string{"a"}},
		{"purpose 含控制字符", 1, "wf", "purpose\x01bad", []string{"a"}},
		{"names 为空", 1, "wf", "", nil},
		{"names 空切片", 1, "wf", "", []string{}},
		{"names 超过 20 个", 1, "wf", "", tooMany},
		{"name 为空", 1, "wf", "", []string{"a", ""}},
		{"name 仅空白", 1, "wf", "", []string{"a", "   "}},
		{"name 过长", 1, "wf", "", []string{tooLongName}},
		{"name 含换行", 1, "wf", "", []string{"a\nb"}},
		{"names 重复", 1, "wf", "", []string{"a", "b", "a"}},
		{"names trim 后重复", 1, "wf", "", []string{"a", " a "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizeCredentialAcquireRequest(tc.runID, tc.workflow, tc.purpose, tc.names)
			if err == nil {
				t.Fatal("期望校验失败，实际通过")
			}
			if code := apperr.CodeOf(err); code != apperr.CodeCommonInvalidArgument {
				t.Fatalf("期望 COMMON_INVALID_ARGUMENT，实际 %s: %v", code, err)
			}
		})
	}
}

// TestAgentCredentialAcquireDisabledHasNoSideEffects 验证关闭开关时 503 且不查库/不解析/不审计。
func TestAgentCredentialAcquireDisabledHasNoSideEffects(t *testing.T) {
	const sentinel = "SENTINEL-ACQUIRE-DISABLED-2f9a"
	t.Setenv("DGP_IT_ACQUIRE_DISABLED", sentinel)
	env := newAgentCredentialTestEnv(t, false)
	agent := testAcquireAgent()
	env.runs.runs[5] = testAcquireRun(agent, 5, entity.RunRunning)
	env.addCredential(1, 101, "db_password", "target_sys", "env:DGP_IT_ACQUIRE_DISABLED",
		repository.CredentialStatusActive, 1)

	values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "db_password"))
	if values != nil {
		t.Fatalf("开关关闭时不应返回凭证: %+v", values)
	}
	if code := apperr.CodeOf(err); code != apperr.CodeCommonUnavailable {
		t.Fatalf("期望 COMMON_UNAVAILABLE，实际 %s: %v", code, err)
	}
	if env.runs.findCalls != 0 || env.creds.findCalls != 0 || env.audit.calls != 0 {
		t.Fatalf("开关关闭时不应查库/解析/审计: runs=%d creds=%d audit=%d",
			env.runs.findCalls, env.creds.findCalls, env.audit.calls)
	}
	if env.service.Enabled() {
		t.Fatal("关闭构造的服务 Enabled 应为 false")
	}
	if strings.Contains(env.logs.String(), sentinel) {
		t.Fatalf("日志泄露了明文值: %s", env.logs.String())
	}
}

// ---- Agent 身份与 run 语义 ----

func TestAgentCredentialAcquireAgentGuards(t *testing.T) {
	env := newAgentCredentialTestEnv(t, true)
	ctx := context.Background()

	if _, err := env.service.Acquire(ctx, acquireInput(nil, 1, "a")); apperr.CodeOf(err) != apperr.CodeAgentUnauthorized {
		t.Fatalf("缺少 Agent 应返回 AGENT_AUTH_UNAUTHORIZED，实际 %v", err)
	}

	revoked := testAcquireAgent()
	now := time.Now()
	revoked.RevokedAt = &now
	if _, err := env.service.Acquire(ctx, acquireInput(revoked, 1, "a")); apperr.CodeOf(err) != apperr.CodeAgentRevoked {
		t.Fatalf("已吊销 Agent 应返回 AGENT_AUTH_REVOKED，实际 %v", err)
	}

	noTenant := testAcquireAgent()
	noTenant.TenantID = 0
	if _, err := env.service.Acquire(ctx, acquireInput(noTenant, 1, "a")); apperr.CodeOf(err) != apperr.CodeAgentUnauthorized {
		t.Fatalf("缺少租户应返回 AGENT_AUTH_UNAUTHORIZED，实际 %v", err)
	}
	if env.runs.findCalls != 0 || env.creds.findCalls != 0 || env.audit.calls != 0 {
		t.Fatalf("身份校验失败时不应查库/审计: runs=%d creds=%d audit=%d",
			env.runs.findCalls, env.creds.findCalls, env.audit.calls)
	}
}

func TestAgentCredentialAcquireRunChecks(t *testing.T) {
	const sentinel = "SENTINEL-ACQUIRE-RUN-7c31"
	t.Setenv("DGP_IT_ACQUIRE_RUN", sentinel)
	agent := testAcquireAgent()

	t.Run("run 不存在", func(t *testing.T) {
		env := newAgentCredentialTestEnv(t, true)
		env.addCredential(1, 101, "db", "target_sys", "env:DGP_IT_ACQUIRE_RUN",
			repository.CredentialStatusActive, 1)
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 404, "db"))
		if values != nil || apperr.CodeOf(err) != apperr.CodeRunNotFound {
			t.Fatalf("期望 RUN_NOT_FOUND 且无值，实际 values=%v err=%v", values, err)
		}
		if env.creds.findCalls != 0 || env.audit.calls != 0 {
			t.Fatalf("run 不存在时不应查凭证/审计: creds=%d audit=%d", env.creds.findCalls, env.audit.calls)
		}
	})

	t.Run("run 属于其他 Agent", func(t *testing.T) {
		env := newAgentCredentialTestEnv(t, true)
		env.runs.runs[5] = entity.TaskRun{ID: 5, TenantID: 1, AgentID: 99, Status: entity.RunRunning}
		env.addCredential(1, 101, "db", "target_sys", "env:DGP_IT_ACQUIRE_RUN",
			repository.CredentialStatusActive, 1)
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "db"))
		if values != nil || apperr.CodeOf(err) != apperr.CodeRunNotOwned {
			t.Fatalf("期望 RUN_NOT_OWNED 且无值，实际 values=%v err=%v", values, err)
		}
		if env.creds.findCalls != 0 || env.audit.calls != 0 {
			t.Fatalf("run 归属不符时不应查凭证/审计: creds=%d audit=%d", env.creds.findCalls, env.audit.calls)
		}
	})

	t.Run("跨租户 run 视为不存在", func(t *testing.T) {
		env := newAgentCredentialTestEnv(t, true)
		env.runs.runs[5] = entity.TaskRun{ID: 5, TenantID: 2, AgentID: agent.ID, Status: entity.RunRunning}
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "db"))
		if values != nil || apperr.CodeOf(err) != apperr.CodeRunNotFound {
			t.Fatalf("跨租户 run 应按不存在处理，实际 values=%v err=%v", values, err)
		}
	})

	for _, status := range []string{
		entity.RunCompleted, entity.RunFailed, entity.RunCancelled, entity.RunRejected,
	} {
		t.Run("终态 run "+status, func(t *testing.T) {
			env := newAgentCredentialTestEnv(t, true)
			env.runs.runs[5] = testAcquireRun(agent, 5, status)
			env.addCredential(1, 101, "db", "target_sys", "env:DGP_IT_ACQUIRE_RUN",
				repository.CredentialStatusActive, 1)
			values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "db"))
			if values != nil || apperr.CodeOf(err) != apperr.CodeRunAlreadyTerminated {
				t.Fatalf("终态 run 应返回 RUN_ALREADY_TERMINATED，实际 values=%v err=%v", values, err)
			}
			if env.creds.findCalls != 0 || env.audit.calls != 0 {
				t.Fatalf("终态 run 不应查凭证/审计: creds=%d audit=%d", env.creds.findCalls, env.audit.calls)
			}
		})
	}

	// 非终态：pending / accepted / running 均可取用。
	for _, status := range []string{entity.RunPending, entity.RunAccepted, entity.RunRunning} {
		t.Run("非终态 run "+status, func(t *testing.T) {
			env := newAgentCredentialTestEnv(t, true)
			env.runs.runs[5] = testAcquireRun(agent, 5, status)
			env.addCredential(1, 101, "db", "target_sys", "env:DGP_IT_ACQUIRE_RUN",
				repository.CredentialStatusActive, 1)
			values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "db"))
			if err != nil {
				t.Fatalf("非终态 run 应可取用: %v", err)
			}
			if len(values) != 1 || values[0].Value != sentinel {
				t.Fatalf("取用结果不正确: %+v", values)
			}
		})
	}
}

// ---- 凭证查找/状态/租户隔离 ----

func TestAgentCredentialAcquireCredentialChecks(t *testing.T) {
	const sentinel = "SENTINEL-ACQUIRE-CRED-5e02"
	t.Setenv("DGP_IT_ACQUIRE_CRED", sentinel)
	agent := testAcquireAgent()

	newEnv := func(t *testing.T) *agentCredentialTestEnv {
		t.Helper()
		env := newAgentCredentialTestEnv(t, true)
		env.runs.runs[5] = testAcquireRun(agent, 5, entity.RunRunning)
		return env
	}

	t.Run("凭证不存在", func(t *testing.T) {
		env := newEnv(t)
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "missing"))
		if values != nil || apperr.CodeOf(err) != apperr.CodeCommonNotFound {
			t.Fatalf("期望 COMMON_NOT_FOUND 且无值，实际 values=%v err=%v", values, err)
		}
		if env.audit.calls != 0 {
			t.Fatalf("失败时不应写 credential.use 审计: %d", env.audit.calls)
		}
	})

	t.Run("跨租户凭证不可见", func(t *testing.T) {
		env := newEnv(t)
		env.addCredential(2, 202, "other_tenant_cred", "target_sys", "env:DGP_IT_ACQUIRE_CRED",
			repository.CredentialStatusActive, 1)
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "other_tenant_cred"))
		if values != nil || apperr.CodeOf(err) != apperr.CodeCommonNotFound {
			t.Fatalf("跨租户凭证应按不存在处理，实际 values=%v err=%v", values, err)
		}
		if env.audit.calls != 0 {
			t.Fatalf("失败时不应写审计: %d", env.audit.calls)
		}
	})

	t.Run("已吊销凭证 409", func(t *testing.T) {
		env := newEnv(t)
		env.addCredential(1, 101, "revoked_cred", "target_sys", "env:DGP_IT_ACQUIRE_CRED",
			repository.CredentialStatusRevoked, 2)
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "revoked_cred"))
		if values != nil || apperr.CodeOf(err) != apperr.CodeCommonConflict {
			t.Fatalf("已吊销凭证应返回 COMMON_CONFLICT，实际 values=%v err=%v", values, err)
		}
		if !strings.Contains(apperr.MessageOf(err), "已吊销") {
			t.Fatalf("错误消息应明确已吊销: %s", apperr.MessageOf(err))
		}
		if env.audit.calls != 0 {
			t.Fatalf("失败时不应写审计: %d", env.audit.calls)
		}
	})

	t.Run("任一凭证不可用时整单失败不返回部分值", func(t *testing.T) {
		env := newEnv(t)
		env.addCredential(1, 101, "ok_cred", "target_sys", "env:DGP_IT_ACQUIRE_CRED",
			repository.CredentialStatusActive, 1)
		env.addCredential(1, 102, "bad_cred", "target_sys", "env:DGP_IT_ACQUIRE_CRED",
			repository.CredentialStatusRevoked, 1)
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "ok_cred", "bad_cred"))
		if values != nil || apperr.CodeOf(err) != apperr.CodeCommonConflict {
			t.Fatalf("期望整单失败且无部分值，实际 values=%v err=%v", values, err)
		}
		if env.audit.calls != 0 {
			t.Fatalf("整单失败时不应写审计: %d", env.audit.calls)
		}
		if strings.Contains(err.Error(), sentinel) || strings.Contains(env.logs.String(), sentinel) {
			t.Fatalf("失败路径泄露了明文值: err=%v logs=%s", err, env.logs.String())
		}
	})
}

// ---- 正常取用：顺序/版本/目标系统/审计/无明文泄露 ----

func TestAgentCredentialAcquireSuccessOrderVersionAuditAndNoLeak(t *testing.T) {
	const (
		sentinelA = "SENTINEL-ACQUIRE-A-91bd0c"
		sentinelB = "SENTINEL-ACQUIRE-B-77fe21"
	)
	t.Setenv("DGP_IT_ACQUIRE_A", sentinelA)
	t.Setenv("DGP_IT_ACQUIRE_B", sentinelB)

	env := newAgentCredentialTestEnv(t, true)
	agent := testAcquireAgent()
	env.runs.runs[5] = testAcquireRun(agent, 5, entity.RunRunning)
	env.addCredential(1, 101, "alpha", "sys_alpha", "env:DGP_IT_ACQUIRE_A",
		repository.CredentialStatusActive, 3)
	env.addCredential(1, 102, "beta", "sys_beta", "env:DGP_IT_ACQUIRE_B",
		repository.CredentialStatusActive, 1)

	// 请求顺序 beta → alpha，响应与审计都必须保持该顺序。
	values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "beta", "alpha"))
	if err != nil {
		t.Fatalf("取用失败: %v", err)
	}
	if len(values) != 2 {
		t.Fatalf("应返回 2 个凭证，实际 %d", len(values))
	}
	if values[0].Name != "beta" || values[0].CredentialID != 102 || values[0].TargetSystem != "sys_beta" ||
		values[0].Version != 1 || values[0].Value != sentinelB {
		t.Fatalf("第一个凭证结果不正确: %+v", values[0])
	}
	if values[1].Name != "alpha" || values[1].CredentialID != 101 || values[1].TargetSystem != "sys_alpha" ||
		values[1].Version != 3 || values[1].Value != sentinelA {
		t.Fatalf("第二个凭证结果不正确: %+v", values[1])
	}

	// 严格租户范围（不得使用平台范围绕过边界）。
	if len(env.scopes) == 0 {
		t.Fatal("应通过租户事务访问数据库")
	}
	for _, scope := range env.scopes {
		if scope.PlatformAdmin || scope.TenantID != agent.TenantID {
			t.Fatalf("取用服务必须使用 Agent 租户范围，实际 %+v", scope)
		}
	}

	// 每个成功取用的凭证一条 credential.use 审计，顺序与请求一致。
	if len(env.audit.entries) != 2 {
		t.Fatalf("应写 2 条 credential.use 审计，实际 %d", len(env.audit.entries))
	}
	wants := []struct {
		name         string
		credentialID int64
		targetSystem string
		version      int
		secretRef    string
	}{
		{"beta", 102, "sys_beta", 1, "env:DGP_IT_ACQUIRE_B"},
		{"alpha", 101, "sys_alpha", 3, "env:DGP_IT_ACQUIRE_A"},
	}
	for index, entry := range env.audit.entries {
		want := wants[index]
		if entry.TenantID == nil || *entry.TenantID != agent.TenantID {
			t.Fatalf("第 %d 条审计 TenantID 不正确: %v", index, entry.TenantID)
		}
		if entry.Username != "agent:"+agent.AgentName {
			t.Fatalf("第 %d 条审计 Username 不正确: %q", index, entry.Username)
		}
		if entry.Action != AuditActionCredentialUse {
			t.Fatalf("第 %d 条审计 Action 不正确: %q", index, entry.Action)
		}
		if entry.ResourceType != "target_credential" || entry.ResourceID == nil ||
			*entry.ResourceID != want.credentialID || entry.ResourceName != want.name {
			t.Fatalf("第 %d 条审计资源信息不正确: %+v", index, entry)
		}
		if entry.ActionResult != "success" || entry.RequestIP != "10.1.2.3" ||
			entry.RequestUserAgent != "agent-test/1.0" || entry.TraceID != "trace-acquire-1" {
			t.Fatalf("第 %d 条审计应按 IP/UA/TraceID 留痕: %+v", index, entry)
		}
		var payload map[string]any
		if err := json.Unmarshal(entry.RequestPayload, &payload); err != nil {
			t.Fatalf("第 %d 条审计 payload 不是合法 JSON: %v", index, err)
		}
		checkPayload := map[string]any{
			"agent_id":      float64(agent.ID),
			"run_id":        float64(5),
			"workflow_code": "wf_acquire_test",
			"purpose":       "integration purpose",
			"credential_id": float64(want.credentialID),
			"name":          want.name,
			"target_system": want.targetSystem,
			"version":       float64(want.version),
			"secret_ref":    want.secretRef,
		}
		for key, expected := range checkPayload {
			if payload[key] != expected {
				t.Fatalf("第 %d 条审计 payload[%s] = %v，期望 %v", index, key, payload[key], expected)
			}
		}
		if _, hasValue := payload["value"]; hasValue {
			t.Fatalf("审计 payload 不应包含 value 字段: %s", string(entry.RequestPayload))
		}
		raw, _ := json.Marshal(entry)
		payloadText := string(entry.RequestPayload)
		for _, sentinel := range []string{sentinelA, sentinelB} {
			if strings.Contains(payloadText, sentinel) || strings.Contains(string(raw), sentinel) {
				t.Fatalf("审计泄露了明文值 %q: %s", sentinel, payloadText)
			}
		}
	}

	// 日志：只含审计标签，绝不含明文值。
	logText := env.logs.String()
	if !strings.Contains(logText, "目标系统凭证已取用") {
		t.Fatalf("成功取用应记录一条不含值的日志: %s", logText)
	}
	for _, sentinel := range []string{sentinelA, sentinelB} {
		if strings.Contains(logText, sentinel) {
			t.Fatalf("日志泄露了明文值 %q: %s", sentinel, logText)
		}
	}
}

// ---- 解析失败 / 字面量禁用 ----

func TestAgentCredentialAcquireResolveFailuresAreFailClosed(t *testing.T) {
	const sentinel = "SENTINEL-ACQUIRE-RESOLVE-c40d"
	t.Setenv("DGP_IT_ACQUIRE_OK", sentinel)
	agent := testAcquireAgent()

	t.Run("file 引用不可解析整单失败", func(t *testing.T) {
		env := newAgentCredentialTestEnv(t, true)
		env.runs.runs[5] = testAcquireRun(agent, 5, entity.RunRunning)
		env.addCredential(1, 101, "ok_cred", "target_sys", "env:DGP_IT_ACQUIRE_OK",
			repository.CredentialStatusActive, 1)
		env.addCredential(1, 102, "missing_file", "target_sys",
			"file:///definitely/not/exist/dgp_acquire_secret_missing",
			repository.CredentialStatusActive, 1)

		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "ok_cred", "missing_file"))
		if values != nil {
			t.Fatalf("不可解析时不得返回任何值（含部分值）: %+v", values)
		}
		if code := apperr.CodeOf(err); code != apperr.CodeCommonUnavailable {
			t.Fatalf("期望 COMMON_UNAVAILABLE，实际 %s: %v", code, err)
		}
		if env.audit.calls != 0 {
			t.Fatalf("解析失败不应写 credential.use 审计: %d", env.audit.calls)
		}
		if strings.Contains(err.Error(), sentinel) || strings.Contains(env.logs.String(), sentinel) {
			t.Fatalf("解析失败路径泄露了明文值: err=%v logs=%s", err, env.logs.String())
		}
	})

	t.Run("未设置 env 引用失败", func(t *testing.T) {
		env := newAgentCredentialTestEnv(t, true)
		env.runs.runs[5] = testAcquireRun(agent, 5, entity.RunRunning)
		env.addCredential(1, 101, "unset_env", "target_sys", "env:DGP_IT_ACQUIRE_NOT_SET",
			repository.CredentialStatusActive, 1)
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "unset_env"))
		if values != nil || apperr.CodeOf(err) != apperr.CodeCommonUnavailable {
			t.Fatalf("未设置的 env 引用应失败且无值，实际 values=%v err=%v", values, err)
		}
	})
}

// TestNewAgentCredentialServiceForcesLiteralOff 验证构造时强制关闭字面量，且字面量引用不会被当作值返回。
func TestNewAgentCredentialServiceForcesLiteralOff(t *testing.T) {
	const literal = "SENTINEL-LITERAL-ACQUIRE-6d9e"
	svc := NewAgentCredentialService(nil, nil, nil, nil, nil, secret.Resolver{AllowLiteral: true}, true)
	if svc.resolver.AllowLiteral {
		t.Fatal("目标凭证取用服务必须强制关闭 AllowLiteral（凭证引用永远不允许明文）")
	}

	agent := testAcquireAgent()
	creds := &fakeAgentCredentialRepo{creds: []repository.Credential{{
		ID: 101, TenantID: 1, Name: "literal_cred", TargetSystem: "target_sys",
		SecretRef: literal, Status: repository.CredentialStatusActive, CurrentVersion: 1,
	}}}
	runs := newFakeAgentRunRepo()
	runs.runs[5] = testAcquireRun(agent, 5, entity.RunRunning)
	audit := &fakeUseAuditor{}
	svc.creds = creds
	svc.runs = runs
	svc.audit = audit
	svc.runTx = func(ctx context.Context, scope database.Scope, fn func(tx pgx.Tx) error) error {
		return fn(nil)
	}

	values, err := svc.Acquire(context.Background(), acquireInput(agent, 5, "literal_cred"))
	if values != nil {
		t.Fatalf("字面量引用不得作为凭证值返回: %+v", values)
	}
	if apperr.CodeOf(err) != apperr.CodeCommonUnavailable {
		t.Fatalf("字面量引用应被拒绝，实际 %v", err)
	}
	if strings.Contains(err.Error(), literal) {
		t.Fatalf("错误信息不应回显字面量: %v", err)
	}
	if audit.calls != 0 {
		t.Fatalf("解析失败不应写审计: %d", audit.calls)
	}
}

// ---- 审计 fail-closed ----

func TestAgentCredentialAcquireAuditFailureIsFailClosed(t *testing.T) {
	const (
		sentinelA = "SENTINEL-AUDIT-A-3f71"
		sentinelB = "SENTINEL-AUDIT-B-8a42"
	)
	t.Setenv("DGP_IT_ACQUIRE_AUDIT_A", sentinelA)
	t.Setenv("DGP_IT_ACQUIRE_AUDIT_B", sentinelB)
	agent := testAcquireAgent()

	prepare := func(t *testing.T, failAt int, withAuditor bool) *agentCredentialTestEnv {
		t.Helper()
		env := newAgentCredentialTestEnv(t, true)
		env.runs.runs[5] = testAcquireRun(agent, 5, entity.RunRunning)
		env.addCredential(1, 101, "alpha", "sys_alpha", "env:DGP_IT_ACQUIRE_AUDIT_A",
			repository.CredentialStatusActive, 1)
		env.addCredential(1, 102, "beta", "sys_beta", "env:DGP_IT_ACQUIRE_AUDIT_B",
			repository.CredentialStatusActive, 1)
		env.audit.failAt = failAt
		if !withAuditor {
			env.service.audit = nil
		}
		return env
	}

	t.Run("第一条审计失败", func(t *testing.T) {
		env := prepare(t, 1, true)
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "alpha", "beta"))
		if values != nil {
			t.Fatalf("审计失败时不得返回任何值: %+v", values)
		}
		if code := apperr.CodeOf(err); code != apperr.CodeCommonInternal {
			t.Fatalf("期望 COMMON_INTERNAL，实际 %s: %v", code, err)
		}
		if len(env.audit.entries) != 0 {
			t.Fatalf("第一条审计失败时不应有成功审计: %d", len(env.audit.entries))
		}
		for _, sentinel := range []string{sentinelA, sentinelB} {
			if strings.Contains(err.Error(), sentinel) || strings.Contains(env.logs.String(), sentinel) {
				t.Fatalf("审计失败路径泄露了明文值 %q: err=%v logs=%s", sentinel, err, env.logs.String())
			}
		}
	})

	t.Run("第二条审计失败", func(t *testing.T) {
		env := prepare(t, 2, true)
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "alpha", "beta"))
		if values != nil {
			t.Fatalf("任一审计失败都不得返回任何值: %+v", values)
		}
		if apperr.CodeOf(err) != apperr.CodeCommonInternal {
			t.Fatalf("期望 COMMON_INTERNAL，实际 %v", err)
		}
		if len(env.audit.entries) != 1 {
			t.Fatalf("第二条审计失败时应有 1 条成功审计，实际 %d", len(env.audit.entries))
		}
		if strings.Contains(string(env.audit.entries[0].RequestPayload), sentinelA) ||
			strings.Contains(string(env.audit.entries[0].RequestPayload), sentinelB) {
			t.Fatal("审计 payload 泄露了明文值")
		}
		if strings.Contains(env.logs.String(), sentinelA) || strings.Contains(env.logs.String(), sentinelB) {
			t.Fatalf("日志泄露了明文值: %s", env.logs.String())
		}
	})

	t.Run("审计未装配", func(t *testing.T) {
		env := prepare(t, 0, false)
		values, err := env.service.Acquire(context.Background(), acquireInput(agent, 5, "alpha"))
		if values != nil || apperr.CodeOf(err) != apperr.CodeCommonUnavailable {
			t.Fatalf("审计未装配应 fail-closed，实际 values=%v err=%v", values, err)
		}
		for _, sentinel := range []string{sentinelA, sentinelB} {
			if strings.Contains(err.Error(), sentinel) || strings.Contains(env.logs.String(), sentinel) {
				t.Fatalf("缺少审计时泄露了明文值 %q", sentinel)
			}
		}
	})
}

// ---- 审计载荷构造（纯逻辑）----

func TestBuildCredentialUseAuditEntryFields(t *testing.T) {
	entry := buildCredentialUseAuditEntry(credentialUseAuditInput{
		TenantID: 9, AgentID: 77, AgentName: "edge-agent", RunID: 123,
		WorkflowCode: "wf_purpose", Purpose: "sync batch", CredentialID: 456,
		Name: "target_password", TargetSystem: "crm", Version: 4,
		SecretRef: "vault://secret/crm#password",
		RequestIP: "192.0.2.10", UserAgent: "edge-agent/2.0", TraceID: "trace-xyz",
	})
	if entry.TenantID == nil || *entry.TenantID != 9 {
		t.Fatalf("TenantID 不正确: %v", entry.TenantID)
	}
	if entry.UserID != nil {
		t.Fatalf("机器面取用审计不应写用户 ID: %v", entry.UserID)
	}
	if entry.Username != "agent:edge-agent" || entry.Action != "credential.use" ||
		entry.ResourceType != "target_credential" || entry.ResourceID == nil || *entry.ResourceID != 456 ||
		entry.ResourceName != "target_password" || entry.ActionResult != "success" ||
		entry.RequestIP != "192.0.2.10" || entry.RequestUserAgent != "edge-agent/2.0" ||
		entry.TraceID != "trace-xyz" {
		t.Fatalf("审计条目字段不正确: %+v", entry)
	}

	var payload map[string]any
	if err := json.Unmarshal(entry.RequestPayload, &payload); err != nil {
		t.Fatalf("payload 不是合法 JSON: %v", err)
	}
	expected := map[string]any{
		"agent_id":      float64(77),
		"run_id":        float64(123),
		"workflow_code": "wf_purpose",
		"purpose":       "sync batch",
		"credential_id": float64(456),
		"name":          "target_password",
		"target_system": "crm",
		"version":       float64(4),
		"secret_ref":    "vault://secret/crm#password",
	}
	for key, want := range expected {
		if payload[key] != want {
			t.Fatalf("payload[%s] = %v，期望 %v", key, payload[key], want)
		}
	}
	if len(payload) != len(expected) {
		t.Fatalf("payload 不应包含额外字段（尤其不能有 value）: %v", payload)
	}
}

// ---- 开关/依赖装配 ----

func TestAgentCredentialServiceEnabledAndMissingDeps(t *testing.T) {
	if (&AgentCredentialService{}).Enabled() {
		t.Fatal("默认 Enabled 应为 false")
	}
	var nilService *AgentCredentialService
	if nilService.Enabled() {
		t.Fatal("nil 服务 Enabled 应为 false")
	}
	enabled := NewAgentCredentialService(nil, nil, nil, nil, nil, secret.Resolver{}, true)
	if !enabled.Enabled() {
		t.Fatal("enabled=true 时 Enabled 应为 true")
	}
	if _, err := enabled.Acquire(context.Background(), acquireInput(testAcquireAgent(), 1, "a")); apperr.CodeOf(err) != apperr.CodeCommonUnavailable {
		t.Fatalf("未装配仓储时应返回 COMMON_UNAVAILABLE，实际 %v", err)
	}
}
