//go:build integration

// Package integration 的 Agent 工作流注册 + 工作流级资产绑定端到端用例（06 §十六、16 §3.3）。
//
// 覆盖：
//   - 注册新资产/工作流：契约自动发布 → workflow_versions published → produce 绑定 + 审计；
//   - 同请求幂等重注册（不产生重复版本/契约/绑定）；
//   - 已发布工作流版本改 output_schema → 409 且无任何副作用；
//   - 契约 review → 工作流版本 draft →（draft 下发被拒）→ 审批发布后重注册 → published；
//   - Dispatch 按 workflow_asset_bindings 只绑定工作流生产资产（不绑定租户其它资产）；
//   - 缺少租户精确契约绑定 / 租户停用 → 明确 409；恢复精确绑定后可下发；
//   - 无任何绑定的历史工作流版本仍回退"租户全部 enabled 资产"；
//   - consume 绑定不纳入 capture 批次；非必需 produce 绑定未启用时跳过而非报错；
//   - HTTP 路由/handler 最小验证：鉴权身份取自 ctx（忽略请求体 agent_id/tenant_id）、
//     响应字段、fill/执行模式校验 400、schema 冲突 409、未认证 401。
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/handler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/task"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// workflowEnv 聚合工作流注册/下发被测依赖（复用 M3 测试环境）。
type workflowEnv struct {
	*m3Env
	assets    *service.AssetService
	workflows *service.WorkflowService
	audit     *service.AuditService
}

// newWorkflowEnv 装配工作流注册环境（契约自动发布开启，与生产默认一致）。
func newWorkflowEnv(t *testing.T) *workflowEnv {
	t.Helper()
	base := newM3Env(t)
	assetRepo := repository.NewAssetRepository()
	assetService := service.NewAssetService(base.pool, assetRepo, config.ContractConfig{
		AutoPublishCompatible: true,
		MaxFieldsPerContract:  300,
	}, testLogger())
	auditService := service.NewAuditService(base.pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(auditService.Close)
	workflowService := service.NewWorkflowService(base.pool, base.taskRepo, assetRepo, assetService, testLogger())
	workflowService.SetAudit(auditService)
	return &workflowEnv{m3Env: base, assets: assetService, workflows: workflowService, audit: auditService}
}

// newWorkflowAgent 注册一个测试 Agent（凭证身份，服务端权威）。
func (e *workflowEnv) newWorkflowAgent(t *testing.T, ctx context.Context) *entity.Agent {
	t.Helper()
	agent, _ := e.registerAgent(ctx, t, 1, uniqueCode("it_agent_wf"))
	return agent
}

// workflowRegisterInput 构造注册输入（默认 capture/api/none/task）。
func workflowRegisterInput(agent *entity.Agent, workflowCode, workflowVersion, assetCode, assetName string,
	fields []contract.Field) service.WorkflowRegisterInput {
	return service.WorkflowRegisterInput{
		Agent:           agent,
		WorkflowCode:    workflowCode,
		WorkflowVersion: workflowVersion,
		Name:            "集成测试工作流",
		Category:        "test",
		OutputSchema: service.WorkflowOutputSchema{
			AssetCode:     assetCode,
			AssetName:     assetName,
			ChangeSummary: "集成测试契约",
			Fields:        fields,
		},
	}
}

// dispatchWorkflowInput 构造一次下发输入（最小 1 个任务项）。
func dispatchWorkflowInput(agent *entity.Agent, workflowCode, workflowVersion, key string) service.DispatchInput {
	return service.DispatchInput{
		IdempotencyKey:       key,
		WorkflowCode:         workflowCode,
		WorkflowVersion:      workflowVersion,
		AgentID:              agent.ID,
		BusinessBatchName:    "工作流绑定测试业务批次",
		CaptureBatchName:     "工作流绑定测试采集批次",
		AgentExecutionConfig: task.AgentExecutionConfig{ProcessCount: 1, TaskTimeoutSeconds: 300, MaxRetries: 1},
		DataSource: service.DataSource{
			Type:         "query_by_range",
			SourceSystem: "it_workflow_test",
			Items:        []service.TaskSpec{{Payload: map[string]any{"seq": 1}}},
		},
		Actor: testActor(),
	}
}

// captureBatchAsset 是采集批次钉住的资产行。
type captureBatchAsset struct {
	AssetID           int64
	ContractVersionID int64
	RequiredForQC     bool
}

// captureBatchAssets 读取采集批次绑定的资产。
func (e *workflowEnv) captureBatchAssets(t *testing.T, ctx context.Context, captureBatchID int64) []captureBatchAsset {
	t.Helper()
	rows, err := e.pool.Query(ctx, `
		SELECT asset_id, contract_version_id, required_for_qc
		FROM capture_batch_assets WHERE capture_batch_id = $1 ORDER BY asset_id`, captureBatchID)
	if err != nil {
		t.Fatalf("查询采集批次资产失败: %v", err)
	}
	defer rows.Close()
	assets := make([]captureBatchAsset, 0, 4)
	for rows.Next() {
		var item captureBatchAsset
		if err := rows.Scan(&item.AssetID, &item.ContractVersionID, &item.RequiredForQC); err != nil {
			t.Fatalf("扫描采集批次资产失败: %v", err)
		}
		assets = append(assets, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("读取采集批次资产失败: %v", err)
	}
	return assets
}

// countRows 执行计数查询。
func (e *workflowEnv) countRows(t *testing.T, ctx context.Context, query string, args ...any) int {
	t.Helper()
	var count int
	if err := e.pool.QueryRow(ctx, query, args...).Scan(&count); err != nil {
		t.Fatalf("计数查询失败: %v", err)
	}
	return count
}

// TestWorkflowRegisterPublishesContractBindingAndAudit 覆盖注册主路径、审计与同请求幂等。
func TestWorkflowRegisterPublishesContractBindingAndAudit(t *testing.T) {
	env := newWorkflowEnv(t)
	ctx := context.Background()
	agent := env.newWorkflowAgent(t, ctx)

	workflowCode := uniqueCode("wf_it_reg")
	assetCode := uniqueAssetCode(t, "wf_reg")
	input := workflowRegisterInput(agent, workflowCode, "1.0.0", assetCode, "工作流注册资产",
		[]contract.Field{field("person_name", contract.TypeString), field("birth_date", contract.TypeDate)})

	result, err := env.workflows.RegisterAgentWorkflow(ctx, input)
	if err != nil {
		t.Fatalf("注册失败: %v", err)
	}
	if result.WorkflowVersionStatus != entity.WorkflowVersionPublished || result.ContractStatus != entity.ContractPublished {
		t.Fatalf("契约自动发布后工作流版本应为 published: version=%s contract=%s",
			result.WorkflowVersionStatus, result.ContractStatus)
	}
	if !result.AutoPublished || result.RequiresReview {
		t.Fatalf("auto_published/requires_review 不正确: auto=%v review=%v", result.AutoPublished, result.RequiresReview)
	}
	if result.WorkflowName != "集成测试工作流" || result.TaskKind != entity.WorkflowTaskKindCapture {
		t.Fatalf("定义元数据不正确: name=%s kind=%s", result.WorkflowName, result.TaskKind)
	}
	if result.ExecutionMode != "api" || result.BrowserEngine != "none" || result.SessionScope != "task" {
		t.Fatalf("执行配置缺省不正确: %s/%s/%s", result.ExecutionMode, result.BrowserEngine, result.SessionScope)
	}
	if result.WorkflowDefinitionID == 0 || result.WorkflowVersionID == 0 || result.AssetID == 0 ||
		result.ContractVersionID == 0 || result.BindingID == 0 {
		t.Fatalf("响应缺少关键 id: %+v", result)
	}
	if result.AssetCode != assetCode || result.BindingType != entity.WorkflowBindingProduce || !result.IsRequired {
		t.Fatalf("资产/绑定字段不正确: %+v", result)
	}

	// DB：workflow_versions 状态/output_schema/published_*。
	var (
		status, publishedBy, outputText string
		publishedAt                     *time.Time
	)
	if err := env.pool.QueryRow(ctx, `
		SELECT wv.status, COALESCE(wv.published_by, ''), wv.output_schema::text, wv.published_at
		FROM workflow_versions wv JOIN workflow_definitions wd ON wd.id = wv.workflow_definition_id
		WHERE wd.code = $1 AND wv.version = $2`, workflowCode, "1.0.0").
		Scan(&status, &publishedBy, &outputText, &publishedAt); err != nil {
		t.Fatalf("查询工作流版本失败: %v", err)
	}
	if status != entity.WorkflowVersionPublished || publishedAt == nil || publishedBy != "agent:"+agent.AgentName {
		t.Fatalf("工作流版本发布信息不正确: status=%s published_by=%s at=%v", status, publishedBy, publishedAt)
	}
	if !strings.Contains(outputText, assetCode) || !strings.Contains(outputText, "person_name") {
		t.Fatalf("workflow_versions.output_schema 未按注册写入: %s", outputText)
	}

	// DB：workflow_asset_bindings（produce/required/asset+contract 来自契约结果）。
	var (
		bindingAssetID, bindingContractID int64
		bindingType                       string
		bindingRequired                   bool
	)
	if err := env.pool.QueryRow(ctx, `
		SELECT data_asset_id, contract_version_id, binding_type, is_required
		FROM workflow_asset_bindings WHERE workflow_version_id = $1`, result.WorkflowVersionID).
		Scan(&bindingAssetID, &bindingContractID, &bindingType, &bindingRequired); err != nil {
		t.Fatalf("查询工作流绑定失败: %v", err)
	}
	if bindingAssetID != result.AssetID || bindingContractID != result.ContractVersionID ||
		bindingType != entity.WorkflowBindingProduce || !bindingRequired {
		t.Fatalf("工作流绑定行不正确: asset=%d contract=%d type=%s required=%v",
			bindingAssetID, bindingContractID, bindingType, bindingRequired)
	}

	// DB：契约 published + 租户绑定指向该契约版本（自动发布写入）。
	var contractStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM data_contract_versions WHERE id = $1`,
		result.ContractVersionID).Scan(&contractStatus); err != nil {
		t.Fatalf("查询契约状态失败: %v", err)
	}
	if contractStatus != entity.ContractPublished {
		t.Fatalf("契约应为 published，实际 %s", contractStatus)
	}
	var tenantBoundContract int64
	if err := env.pool.QueryRow(ctx, `
		SELECT contract_version_id FROM tenant_asset_bindings
		WHERE tenant_id = $1 AND data_asset_id = $2 AND is_enabled = TRUE`,
		agent.TenantID, result.AssetID).Scan(&tenantBoundContract); err != nil {
		t.Fatalf("租户绑定未写入: %v", err)
	}
	if tenantBoundContract != result.ContractVersionID {
		t.Fatalf("租户绑定契约版本不匹配: %d vs %d", tenantBoundContract, result.ContractVersionID)
	}

	// 审计 agent.workflow.register：租户/用户名/资源正确，安全摘要不含字段值。
	var (
		auditTenant   *int64
		auditUsername string
		auditResource string
		auditName     string
		auditPayload  map[string]any
	)
	if err := env.pool.QueryRow(ctx, `
		SELECT tenant_id, COALESCE(username, ''), COALESCE(resource_type, ''),
		       COALESCE(resource_name, ''), request_payload
		FROM audit_logs
		WHERE action = 'agent.workflow.register' AND resource_name = $1
		ORDER BY id DESC LIMIT 1`, workflowCode+"@1.0.0").
		Scan(&auditTenant, &auditUsername, &auditResource, &auditName, &auditPayload); err != nil {
		t.Fatalf("查询注册审计失败: %v", err)
	}
	if auditTenant == nil || *auditTenant != agent.TenantID {
		t.Fatalf("审计租户应为 Agent 所属租户 %d，实际 %v", agent.TenantID, auditTenant)
	}
	if auditUsername != "agent:"+agent.AgentName {
		t.Fatalf("审计用户名应为 agent:<name>，实际 %s", auditUsername)
	}
	if auditResource != "workflow" {
		t.Fatalf("审计 resource_type 应为 workflow，实际 %s", auditResource)
	}
	payloadBytes, _ := json.Marshal(auditPayload)
	if strings.Contains(string(payloadBytes), "person_name") || strings.Contains(string(payloadBytes), "birth_date") {
		t.Fatalf("审计安全摘要不应包含字段值/字段编码: %s", payloadBytes)
	}
	if auditPayload["field_count"] != float64(2) {
		t.Fatalf("审计摘要 field_count 应为 2，实际 %v", auditPayload["field_count"])
	}

	// 幂等重注册：不产生重复工作流版本/契约版本/绑定，状态一致。
	workflowVersionsBefore := env.countRows(t, ctx, `
		SELECT COUNT(*) FROM workflow_versions wv JOIN workflow_definitions wd ON wd.id = wv.workflow_definition_id
		WHERE wd.code = $1`, workflowCode)
	contractVersionsBefore := env.countRows(t, ctx,
		`SELECT COUNT(*) FROM data_contract_versions WHERE data_asset_id = $1`, result.AssetID)
	bindingsBefore := env.countRows(t, ctx,
		`SELECT COUNT(*) FROM workflow_asset_bindings WHERE workflow_version_id = $1`, result.WorkflowVersionID)

	second, err := env.workflows.RegisterAgentWorkflow(ctx, input)
	if err != nil {
		t.Fatalf("幂等重注册失败: %v", err)
	}
	if second.WorkflowVersionID != result.WorkflowVersionID ||
		second.ContractVersionID != result.ContractVersionID ||
		second.BindingID != result.BindingID || second.AssetID != result.AssetID {
		t.Fatalf("幂等重注册返回了新版本/新绑定: first=%+v second=%+v", result, second)
	}
	if second.WorkflowVersionStatus != entity.WorkflowVersionPublished ||
		second.ContractStatus != entity.ContractPublished || second.RequiresReview {
		t.Fatalf("幂等重注册状态不正确: %+v", second)
	}
	if second.AutoPublished {
		t.Fatal("幂等复用已发布契约时 auto_published 应为 false")
	}
	workflowVersionsAfter := env.countRows(t, ctx, `
		SELECT COUNT(*) FROM workflow_versions wv JOIN workflow_definitions wd ON wd.id = wv.workflow_definition_id
		WHERE wd.code = $1`, workflowCode)
	contractVersionsAfter := env.countRows(t, ctx,
		`SELECT COUNT(*) FROM data_contract_versions WHERE data_asset_id = $1`, result.AssetID)
	bindingsAfter := env.countRows(t, ctx,
		`SELECT COUNT(*) FROM workflow_asset_bindings WHERE workflow_version_id = $1`, result.WorkflowVersionID)
	if workflowVersionsBefore != workflowVersionsAfter || contractVersionsBefore != contractVersionsAfter ||
		bindingsBefore != bindingsAfter {
		t.Fatalf("幂等重注册产生了重复数据: wf %d→%d contract %d→%d binding %d→%d",
			workflowVersionsBefore, workflowVersionsAfter, contractVersionsBefore, contractVersionsAfter,
			bindingsBefore, bindingsAfter)
	}

	// 定义元数据可 upsert（name/category/description 不随版本冻结）；同一已发布版本仍幂等。
	renamedInput := input
	renamedInput.Name = "集成测试工作流（改名）"
	renamedInput.Category = "renamed"
	renamed, err := env.workflows.RegisterAgentWorkflow(ctx, renamedInput)
	if err != nil {
		t.Fatalf("已发布版本重注册更新定义元数据失败: %v", err)
	}
	if renamed.WorkflowVersionID != result.WorkflowVersionID ||
		renamed.ContractVersionID != result.ContractVersionID || renamed.WorkflowName != "集成测试工作流（改名）" {
		t.Fatalf("定义元数据 upsert 结果不正确: %+v", renamed)
	}
	var definitionName, definitionCategory string
	if err := env.pool.QueryRow(ctx, `
		SELECT name, COALESCE(category, '') FROM workflow_definitions WHERE code = $1`, workflowCode).
		Scan(&definitionName, &definitionCategory); err != nil {
		t.Fatalf("查询定义元数据失败: %v", err)
	}
	if definitionName != "集成测试工作流（改名）" || definitionCategory != "renamed" {
		t.Fatalf("定义元数据未 upsert: name=%s category=%s", definitionName, definitionCategory)
	}
}

// snapshotPublishedVersion 读取已发布工作流版本 + 绑定 + 契约行数，用于断言 409 无副作用。
type publishedSnapshot struct {
	WorkflowStatus string
	OutputSchema   string
	PublishedBy    string
	BindingCount   int
	BindingAsset   int64
	BindingCV      int64
	ContractCount  int
	TenantBoundCV  int64
	ObjectChange   int
}

func (e *workflowEnv) snapshotPublishedVersion(t *testing.T, ctx context.Context,
	tenantID, workflowVersionID, assetID int64) publishedSnapshot {
	t.Helper()
	var snapshot publishedSnapshot
	if err := e.pool.QueryRow(ctx, `
		SELECT wv.status, wv.output_schema::text, COALESCE(wv.published_by, '')
		FROM workflow_versions wv WHERE wv.id = $1`, workflowVersionID).
		Scan(&snapshot.WorkflowStatus, &snapshot.OutputSchema, &snapshot.PublishedBy); err != nil {
		t.Fatalf("查询工作流版本快照失败: %v", err)
	}
	snapshot.BindingCount = e.countRows(t, ctx,
		`SELECT COUNT(*) FROM workflow_asset_bindings WHERE workflow_version_id = $1`, workflowVersionID)
	if err := e.pool.QueryRow(ctx, `
		SELECT data_asset_id, contract_version_id FROM workflow_asset_bindings
		WHERE workflow_version_id = $1 LIMIT 1`, workflowVersionID).
		Scan(&snapshot.BindingAsset, &snapshot.BindingCV); err != nil {
		t.Fatalf("查询绑定快照失败: %v", err)
	}
	snapshot.ContractCount = e.countRows(t, ctx,
		`SELECT COUNT(*) FROM data_contract_versions WHERE data_asset_id = $1`, assetID)
	if err := e.pool.QueryRow(ctx, `
		SELECT contract_version_id FROM tenant_asset_bindings
		WHERE tenant_id = $1 AND data_asset_id = $2`, tenantID, assetID).
		Scan(&snapshot.TenantBoundCV); err != nil {
		t.Fatalf("查询租户绑定快照失败: %v", err)
	}
	snapshot.ObjectChange = e.countRows(t, ctx,
		`SELECT COUNT(*) FROM object_change_logs WHERE obj_type = 'data_contract' AND obj_code =
			(SELECT code FROM data_assets WHERE id = $1)`, assetID)
	return snapshot
}

// TestWorkflowRegisterPublishedSchemaMismatchConflict 覆盖已发布版本改 schema 的 409 无副作用路径。
func TestWorkflowRegisterPublishedSchemaMismatchConflict(t *testing.T) {
	env := newWorkflowEnv(t)
	ctx := context.Background()
	agent := env.newWorkflowAgent(t, ctx)

	workflowCode := uniqueCode("wf_it_conflict")
	assetCode := uniqueAssetCode(t, "wf_conflict")
	input := workflowRegisterInput(agent, workflowCode, "1.0.0", assetCode, "冲突用例资产",
		[]contract.Field{field("person_name", contract.TypeString), field("birth_date", contract.TypeDate)})
	result, err := env.workflows.RegisterAgentWorkflow(ctx, input)
	if err != nil {
		t.Fatalf("注册失败: %v", err)
	}

	before := env.snapshotPublishedVersion(t, ctx, agent.TenantID, result.WorkflowVersionID, result.AssetID)

	// 改 schema（字段类型/字段集变化）→ 409，且在契约提交前拦截。
	changed := input
	changed.OutputSchema.Fields = []contract.Field{
		field("person_name", contract.TypeString),
		field("birth_date", contract.TypeString),
	}
	if _, err := env.workflows.RegisterAgentWorkflow(ctx, changed); err == nil {
		t.Fatal("已发布工作流版本改 output_schema 应返回冲突")
	} else if apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("期望 COMMON_CONFLICT（409），实际 %s: %v", apperr.CodeOf(err), err)
	} else if apperr.HTTPStatus(apperr.CodeOf(err)) != http.StatusConflict {
		t.Fatalf("期望 HTTP 409，实际 %d", apperr.HTTPStatus(apperr.CodeOf(err)))
	}

	after := env.snapshotPublishedVersion(t, ctx, agent.TenantID, result.WorkflowVersionID, result.AssetID)
	if before != after {
		t.Fatalf("409 路径不应有副作用：before=%+v after=%+v", before, after)
	}
}

// TestWorkflowRegisterReviewDraftThenPublish 覆盖 Major review → draft → 审批 → 重注册升 published。
func TestWorkflowRegisterReviewDraftThenPublish(t *testing.T) {
	env := newWorkflowEnv(t)
	ctx := context.Background()
	agent := env.newWorkflowAgent(t, ctx)

	workflowCode := uniqueCode("wf_it_review")
	assetCode := uniqueAssetCode(t, "wf_review")

	// 1) 首版 published（person_name + legacy_field）。
	firstInput := workflowRegisterInput(agent, workflowCode, "1.0.0", assetCode, "评审用例资产",
		[]contract.Field{field("person_name", contract.TypeString), field("legacy_field", contract.TypeString)})
	first, err := env.workflows.RegisterAgentWorkflow(ctx, firstInput)
	if err != nil {
		t.Fatalf("首版注册失败: %v", err)
	}
	if first.WorkflowVersionStatus != entity.WorkflowVersionPublished {
		t.Fatalf("首版应 published，实际 %s", first.WorkflowVersionStatus)
	}

	// 2) 新版本 2.0.0 删除字段（Major）→ 契约 review，工作流版本仍 draft（不得产生发布版本）。
	secondInput := workflowRegisterInput(agent, workflowCode, "2.0.0", assetCode, "评审用例资产",
		[]contract.Field{field("person_name", contract.TypeString)})
	second, err := env.workflows.RegisterAgentWorkflow(ctx, secondInput)
	if err != nil {
		t.Fatalf("Major 注册失败: %v", err)
	}
	if second.WorkflowVersionStatus != entity.WorkflowVersionDraft || second.ContractStatus != entity.ContractReview {
		t.Fatalf("Major 应为 draft/review，实际 %s/%s", second.WorkflowVersionStatus, second.ContractStatus)
	}
	if !second.RequiresReview || second.AutoPublished {
		t.Fatalf("requires_review/auto_published 不正确: review=%v auto=%v", second.RequiresReview, second.AutoPublished)
	}
	if second.WorkflowVersionID == first.WorkflowVersionID || second.ContractVersionID == first.ContractVersionID {
		t.Fatalf("新版本应产生新的工作流版本与契约版本: %+v vs %+v", second, first)
	}
	var draftPublishedAt *time.Time
	if err := env.pool.QueryRow(ctx, `SELECT published_at FROM workflow_versions WHERE id = $1`,
		second.WorkflowVersionID).Scan(&draftPublishedAt); err != nil {
		t.Fatalf("查询 draft 版本失败: %v", err)
	}
	if draftPublishedAt != nil {
		t.Fatal("draft 工作流版本不应有 published_at")
	}
	var draftBindingContract int64
	if err := env.pool.QueryRow(ctx, `SELECT contract_version_id FROM workflow_asset_bindings WHERE workflow_version_id = $1`,
		second.WorkflowVersionID).Scan(&draftBindingContract); err != nil {
		t.Fatalf("draft 版本应已写入 produce 绑定: %v", err)
	}
	if draftBindingContract != second.ContractVersionID {
		t.Fatalf("draft 绑定应指向 review 契约版本: %d vs %d", draftBindingContract, second.ContractVersionID)
	}

	// 3) 注册 draft 版本的下发被拒（409，且不产生批次）。
	dispatchKey := uniqueCode("idem_draft")
	if _, err := env.tasks.Dispatch(ctx, dispatchWorkflowInput(agent, workflowCode, "2.0.0", dispatchKey)); err == nil {
		t.Fatal("draft 工作流版本不应允许下发")
	} else if apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("draft 下发期望 COMMON_CONFLICT（409），实际 %s: %v", apperr.CodeOf(err), err)
	} else if !strings.Contains(err.Error(), "尚未发布") {
		t.Fatalf("draft 下发错误信息应说明未发布: %v", err)
	}
	if count := env.countRows(t, ctx, `SELECT COUNT(*) FROM business_batches WHERE idempotency_key = $1`, dispatchKey); count != 0 {
		t.Fatalf("draft 下发被拒后不应产生批次，实际 %d", count)
	}

	// 4) review 期间同请求重注册应幂等 200（复用未发布契约，不误报冲突）。
	again, err := env.workflows.RegisterAgentWorkflow(ctx, secondInput)
	if err != nil {
		t.Fatalf("review 期间同请求重注册失败: %v", err)
	}
	if again.WorkflowVersionID != second.WorkflowVersionID ||
		again.ContractVersionID != second.ContractVersionID ||
		again.WorkflowVersionStatus != entity.WorkflowVersionDraft ||
		again.ContractStatus != entity.ContractReview || !again.RequiresReview {
		t.Fatalf("review 期间幂等重注册结果不正确: %+v", again)
	}
	if count := env.countRows(t, ctx, `SELECT COUNT(*) FROM data_contract_versions WHERE data_asset_id = $1`,
		first.AssetID); count != 2 {
		t.Fatalf("review 期间重注册不应产生新契约版本，实际 %d", count)
	}

	// 5) owner 审批发布（职责分离：评审人不是提交人 agent:<name>）。
	reviewer := service.Actor{UserID: 9, Username: "it_workflow_reviewer", TenantID: agent.TenantID}
	approved, _, err := env.assets.ApproveContract(ctx, second.ContractVersionID, "字段核对完成，同意发布", reviewer)
	if err != nil {
		t.Fatalf("审批发布失败: %v", err)
	}
	if approved.Status != entity.ContractPublished {
		t.Fatalf("审批后契约应 published，实际 %s", approved.Status)
	}

	// 6) 契约发布后 Agent 重注册 → 工作流版本升为 published（不产生新契约）。
	final, err := env.workflows.RegisterAgentWorkflow(ctx, secondInput)
	if err != nil {
		t.Fatalf("契约发布后重注册失败: %v", err)
	}
	if final.WorkflowVersionStatus != entity.WorkflowVersionPublished || final.ContractStatus != entity.ContractPublished {
		t.Fatalf("审批后重注册应升为 published，实际 %s/%s", final.WorkflowVersionStatus, final.ContractStatus)
	}
	if final.RequiresReview || final.AutoPublished {
		t.Fatalf("审批后重注册 requires_review/auto_published 不正确: review=%v auto=%v",
			final.RequiresReview, final.AutoPublished)
	}
	if final.WorkflowVersionID != second.WorkflowVersionID || final.ContractVersionID != second.ContractVersionID {
		t.Fatalf("重注册应复用同一版本: %+v vs %+v", final, second)
	}
	var (
		finalStatus  string
		finalPubAt   *time.Time
		finalPubBy   string
		finalBoundCV int64
	)
	if err := env.pool.QueryRow(ctx,
		`SELECT status, published_at, COALESCE(published_by, '') FROM workflow_versions WHERE id = $1`,
		final.WorkflowVersionID).Scan(&finalStatus, &finalPubAt, &finalPubBy); err != nil {
		t.Fatalf("查询升级后的工作流版本失败: %v", err)
	}
	if finalStatus != entity.WorkflowVersionPublished || finalPubAt == nil ||
		finalPubBy != "agent:"+agent.AgentName {
		t.Fatalf("升级后的发布信息不正确: status=%s at=%v by=%s", finalStatus, finalPubAt, finalPubBy)
	}
	if err := env.pool.QueryRow(ctx,
		`SELECT contract_version_id FROM workflow_asset_bindings WHERE workflow_version_id = $1`,
		final.WorkflowVersionID).Scan(&finalBoundCV); err != nil {
		t.Fatalf("查询最终绑定失败: %v", err)
	}
	if finalBoundCV != second.ContractVersionID {
		t.Fatalf("最终绑定应指向已发布契约版本: %d vs %d", finalBoundCV, second.ContractVersionID)
	}
	if count := env.countRows(t, ctx, `SELECT COUNT(*) FROM data_contract_versions WHERE data_asset_id = $1`,
		first.AssetID); count != 2 {
		t.Fatalf("审批后重注册不应产生新契约版本，实际 %d", count)
	}

	// 7) 升级后的版本可下发，且批次钉住的契约版本 = 工作流绑定版本。
	out, err := env.tasks.Dispatch(ctx, dispatchWorkflowInput(agent, workflowCode, "2.0.0", uniqueCode("idem_live")))
	if err != nil {
		t.Fatalf("published 版本下发失败: %v", err)
	}
	assets := env.captureBatchAssets(t, ctx, out.CaptureBatchID)
	if len(assets) != 1 || assets[0].AssetID != second.AssetID ||
		assets[0].ContractVersionID != second.ContractVersionID {
		t.Fatalf("下发钉住的资产/契约不正确: %+v", assets)
	}
}

// TestDispatchUsesWorkflowAssetBindings 验证下发只绑定工作流生产资产，不绑定租户其它资产。
func TestDispatchUsesWorkflowAssetBindings(t *testing.T) {
	env := newWorkflowEnv(t)
	ctx := context.Background()
	agent := env.newWorkflowAgent(t, ctx)

	// 租户另一个已启用且发布契约的资产（不应被纳入该工作流的采集批次）。
	otherCode := uniqueAssetCode(t, "wf_other")
	if _, err := env.assets.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: otherCode, AssetName: "租户其它资产",
		Fields: []contract.Field{field("other_field", contract.TypeString)}, Actor: testActor(),
	}); err != nil {
		t.Fatalf("创建租户其它资产失败: %v", err)
	}

	// 工作流注册资产。
	workflowCode := uniqueCode("wf_it_bind")
	assetCode := uniqueAssetCode(t, "wf_bound")
	result, err := env.workflows.RegisterAgentWorkflow(ctx, workflowRegisterInput(agent, workflowCode, "1.0.0",
		assetCode, "工作流生产资产", []contract.Field{field("person_name", contract.TypeString)}))
	if err != nil {
		t.Fatalf("注册失败: %v", err)
	}

	out, err := env.tasks.Dispatch(ctx, dispatchWorkflowInput(agent, workflowCode, "1.0.0", uniqueCode("idem_bind")))
	if err != nil {
		t.Fatalf("下发失败: %v", err)
	}
	assets := env.captureBatchAssets(t, ctx, out.CaptureBatchID)
	if len(assets) != 1 {
		t.Fatalf("工作流绑定时批次应只含 1 个生产资产，实际 %d: %+v", len(assets), assets)
	}
	if assets[0].AssetID != result.AssetID || assets[0].ContractVersionID != result.ContractVersionID ||
		!assets[0].RequiredForQC {
		t.Fatalf("批次钉住的资产/契约不正确: %+v vs %+v", assets[0], result)
	}
}

// TestDispatchRequiresTenantExactWorkflowBinding 验证缺少租户精确绑定/租户停用时明确 409，
// 以及恢复精确绑定后可正常下发。
func TestDispatchRequiresTenantExactWorkflowBinding(t *testing.T) {
	env := newWorkflowEnv(t)
	ctx := context.Background()
	agent := env.newWorkflowAgent(t, ctx)

	workflowCode := uniqueCode("wf_it_exact")
	assetCode := uniqueAssetCode(t, "wf_exact")
	v1, err := env.workflows.RegisterAgentWorkflow(ctx, workflowRegisterInput(agent, workflowCode, "1.0.0",
		assetCode, "精确绑定资产", []contract.Field{field("person_name", contract.TypeString)}))
	if err != nil {
		t.Fatalf("v1 注册失败: %v", err)
	}
	// 兼容变更（新增可空字段）→ 自动发布新契约版本，租户默认绑定随之切到新版本。
	v2, err := env.workflows.RegisterAgentWorkflow(ctx, workflowRegisterInput(agent, workflowCode, "2.0.0",
		assetCode, "精确绑定资产",
		[]contract.Field{field("person_name", contract.TypeString), field("phone", contract.TypeString)}))
	if err != nil {
		t.Fatalf("v2 注册失败: %v", err)
	}
	if v2.ContractVersionID == v1.ContractVersionID {
		t.Fatal("兼容变更应产生新契约版本")
	}
	// 此时租户绑定指向 v2 契约；下发 v1（绑定旧契约）必须明确拒绝，不能静默遗漏或回退全量。
	keyMismatch := uniqueCode("idem_mismatch")
	_, err = env.tasks.Dispatch(ctx, dispatchWorkflowInput(agent, workflowCode, "1.0.0", keyMismatch))
	if err == nil {
		t.Fatal("租户绑定的契约版本与工作流绑定不一致时应拒绝下发")
	} else if apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("期望 COMMON_CONFLICT（409），实际 %s: %v", apperr.CodeOf(err), err)
	}
	message := err.Error()
	if !strings.Contains(message, assetCode) || !strings.Contains(message, v1.ContractVersion) {
		t.Fatalf("错误信息应写清资产码与契约版本: %v", err)
	}
	if !strings.Contains(message, "租户当前绑定的契约版本") {
		t.Fatalf("错误信息应说明精确绑定不满足的原因: %v", err)
	}
	if count := env.countRows(t, ctx, `SELECT COUNT(*) FROM business_batches WHERE idempotency_key = $1`, keyMismatch); count != 0 {
		t.Fatalf("下发失败不应留下批次，实际 %d", count)
	}

	// 租户停用该资产 → 同样明确 409（原因：租户未启用该资产）。
	if _, err := env.pool.Exec(ctx, `
		UPDATE tenant_asset_bindings SET is_enabled = FALSE
		WHERE tenant_id = $1 AND data_asset_id = $2`, agent.TenantID, v1.AssetID); err != nil {
		t.Fatalf("停用租户绑定失败: %v", err)
	}
	keyDisabled := uniqueCode("idem_disabled")
	_, err = env.tasks.Dispatch(ctx, dispatchWorkflowInput(agent, workflowCode, "1.0.0", keyDisabled))
	if err == nil {
		t.Fatal("租户停用工作流生产资产时应拒绝下发")
	} else if apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("期望 COMMON_CONFLICT（409），实际 %s: %v", apperr.CodeOf(err), err)
	} else if !strings.Contains(err.Error(), "租户未启用该资产") {
		t.Fatalf("错误信息应说明租户未启用该资产: %v", err)
	}

	// 恢复为租户精确启用 v1 契约（与工作流绑定一致）→ 可正常下发并钉住 v1 契约。
	if _, err := env.pool.Exec(ctx, `
		UPDATE tenant_asset_bindings SET is_enabled = TRUE, contract_version_id = $3
		WHERE tenant_id = $1 AND data_asset_id = $2`, agent.TenantID, v1.AssetID, v1.ContractVersionID); err != nil {
		t.Fatalf("恢复租户精确绑定失败: %v", err)
	}
	out, err := env.tasks.Dispatch(ctx, dispatchWorkflowInput(agent, workflowCode, "1.0.0", uniqueCode("idem_exact_ok")))
	if err != nil {
		t.Fatalf("恢复精确绑定后下发失败: %v", err)
	}
	assets := env.captureBatchAssets(t, ctx, out.CaptureBatchID)
	if len(assets) != 1 || assets[0].AssetID != v1.AssetID || assets[0].ContractVersionID != v1.ContractVersionID {
		t.Fatalf("恢复精确绑定后批次应钉住 v1 契约: %+v", assets)
	}
}

// TestDispatchLegacyNoBindingsFallback 验证无任何绑定的历史工作流版本仍回退"租户全部 enabled 资产"。
func TestDispatchLegacyNoBindingsFallback(t *testing.T) {
	env := newWorkflowEnv(t)
	ctx := context.Background()
	agent := env.newWorkflowAgent(t, ctx)

	assetCode := uniqueAssetCode(t, "wf_fallback")
	submitted, err := env.assets.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode, AssetName: "回退用例资产",
		Fields: []contract.Field{field("person_name", contract.TypeString)}, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("创建租户资产失败: %v", err)
	}

	// 历史工作流版本：published 但没有任何 workflow_asset_bindings。
	workflowCode := uniqueCode("wf_it_legacy")
	env.prepareWorkflow(ctx, t, workflowCode, "1.0")
	if count := env.countRows(t, ctx, `
		SELECT COUNT(*) FROM workflow_asset_bindings b
		JOIN workflow_versions v ON v.id = b.workflow_version_id
		JOIN workflow_definitions d ON d.id = v.workflow_definition_id
		WHERE d.code = $1`, workflowCode); count != 0 {
		t.Fatalf("历史工作流不应有绑定，实际 %d", count)
	}

	out, err := env.tasks.Dispatch(ctx, dispatchWorkflowInput(agent, workflowCode, "1.0", uniqueCode("idem_legacy")))
	if err != nil {
		t.Fatalf("无绑定工作流下发失败（旧全量回退应保持）: %v", err)
	}
	assets := env.captureBatchAssets(t, ctx, out.CaptureBatchID)
	found := false
	for _, item := range assets {
		if item.AssetID == submitted.Asset.ID && item.ContractVersionID == submitted.ContractVersion.ID {
			found = true
			if !item.RequiredForQC {
				t.Fatal("旧回退绑定的资产 required_for_qc 应为 true")
			}
		}
	}
	if !found {
		t.Fatalf("无绑定工作流应回退绑定租户全部 enabled 资产（缺少 %d），实际 %+v",
			submitted.Asset.ID, assets)
	}
	// 回退集合应等于租户当前 enabled 且 published 的资产集合。
	expected := env.countRows(t, ctx, `
		SELECT COUNT(*) FROM tenant_asset_bindings b
		JOIN data_contract_versions cv ON cv.id = b.contract_version_id AND cv.status = 'published'
		WHERE b.tenant_id = $1 AND b.is_enabled = TRUE`, agent.TenantID)
	if len(assets) != expected {
		t.Fatalf("旧全量回退应绑定 %d 个租户资产，实际 %d", expected, len(assets))
	}
}

// TestDispatchIgnoresConsumeAndOptionalUnsatisfiedBindings 验证 consume 不纳入 capture 批次，
// 以及非必需 produce 绑定未在租户精确启用时跳过（不报错、不回退全量）。
func TestDispatchIgnoresConsumeAndOptionalUnsatisfiedBindings(t *testing.T) {
	env := newWorkflowEnv(t)
	ctx := context.Background()
	agent := env.newWorkflowAgent(t, ctx)

	// 场景一：版本仅有 consume 绑定 → 不纳入 capture 批次，也不回退租户全量资产。
	consumeAssetCode := uniqueAssetCode(t, "wf_consume")
	consumeContract, err := env.assets.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: consumeAssetCode, AssetName: "消费资产",
		Fields: []contract.Field{field("person_name", contract.TypeString)}, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("创建消费资产失败: %v", err)
	}
	consumeWorkflow := uniqueCode("wf_it_consume")
	env.prepareWorkflow(ctx, t, consumeWorkflow, "1.0")
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO workflow_asset_bindings (workflow_version_id, data_asset_id, contract_version_id, binding_type, is_required)
		SELECT v.id, $2, $3, 'consume', TRUE
		FROM workflow_versions v JOIN workflow_definitions d ON d.id = v.workflow_definition_id
		WHERE d.code = $1 AND v.version = '1.0'`,
		consumeWorkflow, consumeContract.Asset.ID, consumeContract.ContractVersion.ID); err != nil {
		t.Fatalf("写入 consume 绑定失败: %v", err)
	}
	out, err := env.tasks.Dispatch(ctx, dispatchWorkflowInput(agent, consumeWorkflow, "1.0", uniqueCode("idem_consume")))
	if err != nil {
		t.Fatalf("仅 consume 绑定的工作流下发不应报错: %v", err)
	}
	if assets := env.captureBatchAssets(t, ctx, out.CaptureBatchID); len(assets) != 0 {
		t.Fatalf("consume 绑定不应纳入 capture 批次，实际 %+v", assets)
	}

	// 场景二：非必需 produce 绑定 + 租户未启用该资产 → 跳过（成功、批次无资产、不回退全量）。
	optionalAssetCode := uniqueAssetCode(t, "wf_optional")
	optionalContract, err := env.assets.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: optionalAssetCode, AssetName: "可选生产资产",
		Fields: []contract.Field{field("person_name", contract.TypeString)}, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("创建可选生产资产失败: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		UPDATE tenant_asset_bindings SET is_enabled = FALSE
		WHERE tenant_id = $1 AND data_asset_id = $2`, agent.TenantID, optionalContract.Asset.ID); err != nil {
		t.Fatalf("停用可选资产租户绑定失败: %v", err)
	}
	optionalWorkflow := uniqueCode("wf_it_optional")
	env.prepareWorkflow(ctx, t, optionalWorkflow, "1.0")
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO workflow_asset_bindings (workflow_version_id, data_asset_id, contract_version_id, binding_type, is_required)
		SELECT v.id, $2, $3, 'produce', FALSE
		FROM workflow_versions v JOIN workflow_definitions d ON d.id = v.workflow_definition_id
		WHERE d.code = $1 AND v.version = '1.0'`,
		optionalWorkflow, optionalContract.Asset.ID, optionalContract.ContractVersion.ID); err != nil {
		t.Fatalf("写入可选 produce 绑定失败: %v", err)
	}
	out, err = env.tasks.Dispatch(ctx, dispatchWorkflowInput(agent, optionalWorkflow, "1.0", uniqueCode("idem_optional")))
	if err != nil {
		t.Fatalf("非必需 produce 未启用时下发不应报错: %v", err)
	}
	if assets := env.captureBatchAssets(t, ctx, out.CaptureBatchID); len(assets) != 0 {
		t.Fatalf("非必需 produce 未在租户启用时不应纳入批次，实际 %+v", assets)
	}
}

// postWorkflowRegister 以 JSON 请求 POST /agent/v1/workflows/register。
func postWorkflowRegister(t *testing.T, engine *gin.Engine, body any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("序列化请求体失败: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/agent/v1/workflows/register", bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "integration-workflow-test")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

// decodeRegisterEnvelope 解析统一响应包络。
func decodeRegisterEnvelope(t *testing.T, recorder *httptest.ResponseRecorder) (string, string, dto.WorkflowRegisterResponse) {
	t.Helper()
	var envelope struct {
		Code    string                       `json:"code"`
		Message string                       `json:"message"`
		Data    dto.WorkflowRegisterResponse `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("解析响应失败: %v（body=%s）", err, recorder.Body.String())
	}
	return envelope.Code, envelope.Message, envelope.Data
}

// TestWorkflowRegisterHTTPHandler 覆盖路由/handler 最小验证：
// 身份取自 ctx（忽略请求体自报）、响应字段、400 校验、409 schema 冲突、未认证 401。
func TestWorkflowRegisterHTTPHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	env := newWorkflowEnv(t)
	ctx := context.Background()
	agent := env.newWorkflowAgent(t, ctx)

	agentHandler := handler.NewAgentHandler(nil, nil, nil, nil)
	agentHandler.SetWorkflowService(env.workflows)

	buildEngine := func(withAgent bool) *gin.Engine {
		engine := gin.New()
		if withAgent {
			// 模拟机器面鉴权中间件：Agent 身份来自凭证解析结果（ctx），不读请求体。
			engine.Use(func(c *gin.Context) {
				middleware.SetAgent(c, agent)
				c.Next()
			})
		}
		engine.POST("/agent/v1/workflows/register", agentHandler.RegisterWorkflow)
		return engine
	}
	engine := buildEngine(true)

	workflowCode := uniqueCode("wf_it_http")
	assetCode := uniqueAssetCode(t, "wf_http")
	fields := []map[string]any{{"field_code": "person_name", "field_type": "string", "is_nullable": true}}
	body := map[string]any{
		"workflow_code":    workflowCode,
		"workflow_version": "1.0.0",
		"name":             "HTTP 注册工作流",
		"description":      "handler 测试",
		"category":         "test",
		// 自报身份必须被忽略（16 §3.2 S-3）：服务端只认 ctx 中的 Agent。
		"agent_id":  999999,
		"tenant_id": 999999,
		"output_schema": map[string]any{
			"asset_code":     assetCode,
			"asset_name":     "HTTP 注册资产",
			"change_summary": "首版",
			"fields":         fields,
		},
	}
	recorder := postWorkflowRegister(t, engine, body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("注册应返回 200，实际 %d: %s", recorder.Code, recorder.Body.String())
	}
	code, _, data := decodeRegisterEnvelope(t, recorder)
	if code != "OK" {
		t.Fatalf("响应 code 应为 OK，实际 %s", code)
	}
	// 响应必须保留的字段（Agent CLI 兼容）。
	if data.WorkflowVersionID == 0 || data.WorkflowVersion != "1.0.0" ||
		data.WorkflowVersionStatus != entity.WorkflowVersionPublished ||
		data.ContractVersionID == 0 || data.ContractStatus != entity.ContractPublished ||
		data.AssetCode != assetCode || data.AssetID == 0 || data.RequiresReview {
		t.Fatalf("响应字段不完整/不正确: %+v", data)
	}
	if data.WorkflowCode != workflowCode || data.WorkflowName != "HTTP 注册工作流" ||
		data.BindingType != entity.WorkflowBindingProduce || !data.IsRequired || data.BindingID == 0 {
		t.Fatalf("响应工作流/绑定字段不正确: %+v", data)
	}

	// 身份取自 ctx：资产 created_by 与审计 username/tenant 均为 ctx Agent（不是请求体自报值）。
	var createdBy string
	if err := env.pool.QueryRow(ctx, `SELECT COALESCE(created_by, '') FROM data_assets WHERE id = $1`,
		data.AssetID).Scan(&createdBy); err != nil {
		t.Fatalf("查询资产创建人失败: %v", err)
	}
	if createdBy != "agent:"+agent.AgentName {
		t.Fatalf("资产创建人应为 ctx Agent，实际 %s", createdBy)
	}
	var (
		auditTenant   *int64
		auditUsername string
	)
	if err := env.pool.QueryRow(ctx, `
		SELECT tenant_id, COALESCE(username, '') FROM audit_logs
		WHERE action = 'agent.workflow.register' AND resource_name = $1
		ORDER BY id DESC LIMIT 1`, workflowCode+"@1.0.0").Scan(&auditTenant, &auditUsername); err != nil {
		t.Fatalf("查询 HTTP 注册审计失败: %v", err)
	}
	if auditTenant == nil || *auditTenant != agent.TenantID || auditUsername != "agent:"+agent.AgentName {
		t.Fatalf("审计身份应取自 ctx Agent（tenant=%d username=%s），实际 tenant=%v username=%s",
			agent.TenantID, "agent:"+agent.AgentName, auditTenant, auditUsername)
	}

	// 已发布版本改 schema → 409 + COMMON_CONFLICT。
	mismatchBody := map[string]any{
		"workflow_code":    workflowCode,
		"workflow_version": "1.0.0",
		"output_schema": map[string]any{
			"asset_code":     assetCode,
			"asset_name":     "HTTP 注册资产",
			"change_summary": "首版",
			"fields":         []map[string]any{{"field_code": "person_name", "field_type": "integer", "is_nullable": true}},
		},
	}
	recorder = postWorkflowRegister(t, engine, mismatchBody)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("已发布版本改 schema 应返回 409，实际 %d: %s", recorder.Code, recorder.Body.String())
	}
	if code, _, _ := decodeRegisterEnvelope(t, recorder); code != string(apperr.CodeCommonConflict) {
		t.Fatalf("409 响应 code 应为 COMMON_CONFLICT，实际 %s", code)
	}

	// 400 校验：fill 明确不支持；api 配浏览器引擎非法；缺少 output_schema；缺少 workflow_code。
	validationCases := []struct {
		name string
		body map[string]any
	}{
		{"fill 不支持", map[string]any{
			"workflow_code": uniqueCode("wf_val_fill"), "workflow_version": "1.0.0", "task_kind": "fill",
			"output_schema": map[string]any{"asset_code": uniqueAssetCode(t, "wf_val_fill"), "asset_name": "x", "fields": fields},
		}},
		{"api 配浏览器引擎", map[string]any{
			"workflow_code": uniqueCode("wf_val_mode"), "workflow_version": "1.0.0",
			"execution_mode": "api", "browser_engine": "playwright",
			"output_schema": map[string]any{"asset_code": uniqueAssetCode(t, "wf_val_mode"), "asset_name": "x", "fields": fields},
		}},
		{"browser 无引擎", map[string]any{
			"workflow_code": uniqueCode("wf_val_browser"), "workflow_version": "1.0.0",
			"execution_mode": "browser",
			"output_schema":  map[string]any{"asset_code": uniqueAssetCode(t, "wf_val_browser"), "asset_name": "x", "fields": fields},
		}},
		{"缺少 output_schema", map[string]any{
			"workflow_code": uniqueCode("wf_val_missing"), "workflow_version": "1.0.0",
		}},
		{"缺少 workflow_code", map[string]any{
			"workflow_version": "1.0.0",
			"output_schema":    map[string]any{"asset_code": uniqueAssetCode(t, "wf_val_code"), "asset_name": "x", "fields": fields},
		}},
	}
	for _, tc := range validationCases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := postWorkflowRegister(t, engine, tc.body)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("期望 400，实际 %d: %s", recorder.Code, recorder.Body.String())
			}
		})
	}

	// 未认证（ctx 无 Agent）→ 401。
	anonymousEngine := buildEngine(false)
	recorder = postWorkflowRegister(t, anonymousEngine, body)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("未认证应返回 401，实际 %d: %s", recorder.Code, recorder.Body.String())
	}
}
