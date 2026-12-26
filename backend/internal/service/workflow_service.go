// WorkflowService 负责 Agent 工作流注册与工作流级资产绑定（06 §2.2-2.3/§十六、16 §3.3）。
//
// 引用链闭环（T3）：注册一次请求内同时完成
//
//	契约（AssetService.SubmitContractTx，走既有生命周期，不直接 DDL）
//	→ workflow_definitions / workflow_versions（存 output_schema）
//	→ workflow_asset_bindings（produce 绑定到契约版本）
//
// 并在后续 Dispatch 中按该绑定把采集批次钉到工作流的生产资产上。
package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// WorkflowService 实现 Agent 工作流注册与绑定引用链。
type WorkflowService struct {
	pool     *pgxpool.Pool
	tasks    *repository.TaskRepository
	assets   *repository.AssetRepository
	assetSvc *AssetService
	audit    *AuditService
	log      *slog.Logger
}

// NewWorkflowService 构造工作流服务。
func NewWorkflowService(pool *pgxpool.Pool, tasks *repository.TaskRepository,
	assets *repository.AssetRepository, assetSvc *AssetService, log *slog.Logger) *WorkflowService {
	return &WorkflowService{pool: pool, tasks: tasks, assets: assets, assetSvc: assetSvc, log: log}
}

// SetAudit 注入审计服务（可选；注入后注册成功写 agent.workflow.register）。
func (s *WorkflowService) SetAudit(audit *AuditService) { s.audit = audit }

// WorkflowOutputSchema 是 output_schema 的服务层输入（结构对应 dto.ContractSubmitRequest）。
type WorkflowOutputSchema struct {
	AssetCode      string
	AssetName      string
	AssetCategory  string
	BusinessDomain string
	ChangeSummary  string
	Fields         []contract.Field
}

// WorkflowRegisterInput 是 Agent 工作流注册输入（身份由机器面凭证解析后传入）。
type WorkflowRegisterInput struct {
	Agent           *entity.Agent
	WorkflowCode    string
	WorkflowVersion string

	Name        string
	Description string
	Category    string

	TaskKind      string
	ExecutionMode string
	BrowserEngine string
	SessionScope  string

	InputSchema     map[string]any
	AgentCapability map[string]any
	RetryPolicy     map[string]any
	TimeoutPolicy   map[string]any

	OutputSchema WorkflowOutputSchema

	// 审计上下文（可由 handler 传入；均可空）。
	RequestIP string
	UserAgent string
	TraceID   string
}

// WorkflowRegisterResult 是注册结果（含工作流版本、契约与绑定引用）。
type WorkflowRegisterResult struct {
	WorkflowCode          string
	WorkflowName          string
	WorkflowDefinitionID  int64
	WorkflowVersionID     int64
	WorkflowVersion       string
	WorkflowVersionStatus string
	TaskKind              string
	ExecutionMode         string
	BrowserEngine         string
	SessionScope          string

	AssetID           int64
	AssetCode         string
	ContractVersionID int64
	ContractVersion   string
	ContractStatus    string

	AutoPublished  bool
	RequiresReview bool

	BindingID   int64
	BindingType string
	IsRequired  bool
}

// workflowOutputSchemaJSON 是 output_schema 的规范写入形状（与 dto.ContractSubmitRequest 同构）。
//
// 存入 workflow_versions.output_schema 后用于已发布版本的 schema 一致性预检（06 §十六）。
type workflowOutputSchemaJSON struct {
	AssetCode      string           `json:"asset_code"`
	AssetName      string           `json:"asset_name"`
	AssetCategory  string           `json:"asset_category"`
	BusinessDomain string           `json:"business_domain"`
	ChangeSummary  string           `json:"change_summary"`
	Fields         []contract.Field `json:"fields"`
}

// normalizedWorkflowRegistration 是校验/归一化后的注册参数。
type normalizedWorkflowRegistration struct {
	workflowCode     string
	workflowVersion  string
	name             string
	description      string
	category         string
	taskKind         string
	executionMode    string
	browserEngine    string
	sessionScope     string
	inputSchema      map[string]any
	agentCapability  map[string]any
	retryPolicy      map[string]any
	timeoutPolicy    map[string]any
	output           workflowOutputSchemaJSON
	outputMap        map[string]any
	normalizedFields []contract.Field
}

// RegisterAgentWorkflow 处理 POST /agent/v1/workflows/register。
//
// 语义（task-10）：
//   - Agent 身份仅来自 ctx（不信任请求体自报 agent_id/tenant_id），Actor=agent:<name>；
//   - 契约最终 published → 工作流版本升为 published 并 upsert produce 绑定；
//   - 契约处于 submitted/draft/review → 工作流版本为 draft（必须已有 produce 绑定），
//     返回 requires_review=true；待契约发布后 Agent 重注册即升为 published；
//   - 已存在 published 版本：output_schema 语义不一致 → 409 且不产生任何改动（预检在
//     契约提交之前）；一致 → 幂等返回现有状态，不产生新版本/新契约版本；
//   - 已存在 deprecated 版本 → 409。
func (s *WorkflowService) RegisterAgentWorkflow(ctx context.Context, input WorkflowRegisterInput) (*WorkflowRegisterResult, error) {
	if input.Agent == nil {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
	}
	if input.Agent.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "Agent 未绑定租户，不能注册工作流")
	}
	registration, err := normalizeWorkflowRegistration(input)
	if err != nil {
		return nil, err
	}

	actor := Actor{
		Username:  "agent:" + input.Agent.AgentName,
		TenantID:  input.Agent.TenantID,
		RequestIP: input.RequestIP,
		UserAgent: input.UserAgent,
		TraceID:   input.TraceID,
	}

	var result *WorkflowRegisterResult
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		// 1) 预检：已存在同 code+version 的版本。已发布版本的 schema 一致性检查必须在
		//    调用契约提交之前完成——不一致直接 409，既不改资产契约也不改工作流。
		existingVersion, err := s.tasks.FindWorkflowVersionByCodeAndVersion(ctx, tx,
			registration.workflowCode, registration.workflowVersion)
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return err
		}
		if existingVersion != nil {
			switch existingVersion.Status {
			case entity.WorkflowVersionPublished:
				if !workflowOutputSchemaEqual(existingVersion.OutputSchema, registration.outputMap) {
					return apperr.Newf(apperr.CodeCommonConflict,
						"工作流版本 %s@%s 已发布，output_schema 不可修改（已发布版本不可变；如需变更请使用新的 workflow_version）",
						registration.workflowCode, registration.workflowVersion)
				}
				// 定义元数据（name/category/task_kind/description）不随版本冻结，可 upsert；
				// 版本 output_schema/契约/绑定保持不变（幂等返回现有状态）。
				if _, err := s.tasks.UpsertWorkflowDefinition(ctx, tx, registration.workflowCode,
					registration.name, registration.description, registration.category, registration.taskKind); err != nil {
					return apperr.Wrap(apperr.CodeCommonInternal, "upsert 工作流定义失败", err)
				}
				existing, err := s.existingPublishedResult(ctx, tx, existingVersion, registration)
				if err != nil {
					return err
				}
				result = existing
				return nil
			case entity.WorkflowVersionDeprecated:
				return apperr.Newf(apperr.CodeCommonConflict,
					"工作流版本 %s@%s 已废弃（deprecated），不能重新注册；请使用新的 workflow_version",
					registration.workflowCode, registration.workflowVersion)
			case entity.WorkflowVersionDraft:
				// 继续走注册流程（draft 可更新，且契约发布后可升为 published）。
			default:
				return apperr.Newf(apperr.CodeCommonConflict,
					"工作流版本 %s@%s 当前状态 %s 不支持注册",
					registration.workflowCode, registration.workflowVersion, existingVersion.Status)
			}
		}

		// 2) 定义元数据 upsert（name/category/task_kind/description）。
		definition, err := s.tasks.UpsertWorkflowDefinition(ctx, tx, registration.workflowCode,
			registration.name, registration.description, registration.category, registration.taskKind)
		if err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "upsert 工作流定义失败", err)
		}

		// 3) 契约：优先识别"同字段的未发布契约"以实现 review/submitted 期间的幂等重注册
		//    （SubmitContract 对未发布版本占号会明确 409；幂等重注册不应误报冲突）；
		//    否则走 AssetService.SubmitContractTx（同一事务，沿用 auto_publish_compatible 策略）。
		asset, contractVersion, submitResult, err := s.ensureContract(ctx, tx, registration, actor)
		if err != nil {
			return err
		}
		contractPublished := contractVersion.Status == entity.ContractPublished
		targetStatus := entity.WorkflowVersionDraft
		if contractPublished {
			targetStatus = entity.WorkflowVersionPublished
		}

		// 4) 工作流版本：新建或更新草稿；契约已发布时草稿升级为 published。
		versionInput := entity.WorkflowVersion{
			WorkflowDefinitionID: definition.ID,
			Version:              registration.workflowVersion,
			Status:               targetStatus,
			InputSchema:          registration.inputSchema,
			OutputSchema:         registration.outputMap,
			ExecutionMode:        registration.executionMode,
			BrowserEngine:        registration.browserEngine,
			SessionScope:         registration.sessionScope,
			AgentCapability:      registration.agentCapability,
			RetryPolicy:          registration.retryPolicy,
			TimeoutPolicy:        registration.timeoutPolicy,
		}
		if contractPublished {
			versionInput.PublishedBy = actor.Username
		}
		var version *entity.WorkflowVersion
		if existingVersion != nil {
			versionInput.ID = existingVersion.ID
			updated, updateErr := s.tasks.UpdateWorkflowVersionDraft(ctx, tx, versionInput)
			if updateErr != nil {
				if errors.Is(updateErr, repository.ErrConflict) {
					return apperr.Newf(apperr.CodeCommonConflict,
						"工作流版本 %s@%s 状态已变化（可能被并发注册/发布），请重试",
						registration.workflowCode, registration.workflowVersion)
				}
				return apperr.Wrap(apperr.CodeCommonInternal, "更新工作流版本失败", updateErr)
			}
			version = updated
		} else {
			if contractPublished {
				now := time.Now()
				versionInput.PublishedAt = &now
			}
			inserted, insertErr := s.tasks.InsertWorkflowVersion(ctx, tx, versionInput)
			if insertErr != nil {
				if errors.Is(insertErr, repository.ErrConflict) {
					return apperr.Newf(apperr.CodeCommonConflict,
						"工作流版本 %s@%s 已被并发注册，请重试",
						registration.workflowCode, registration.workflowVersion)
				}
				return apperr.Wrap(apperr.CodeCommonInternal, "创建工作流版本失败", insertErr)
			}
			version = inserted
		}

		// 5) produce 绑定：指向契约结果（asset + contract_version）。
		binding, err := s.tasks.UpsertWorkflowAssetBinding(ctx, tx, entity.WorkflowAssetBinding{
			WorkflowVersionID: version.ID,
			DataAssetID:       asset.ID,
			ContractVersionID: contractVersion.ID,
			BindingType:       entity.WorkflowBindingProduce,
			IsRequired:        true,
		})
		if err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "写入工作流资产绑定失败", err)
		}

		result = &WorkflowRegisterResult{
			WorkflowCode:          definition.Code,
			WorkflowName:          definition.Name,
			WorkflowDefinitionID:  definition.ID,
			WorkflowVersionID:     version.ID,
			WorkflowVersion:       version.Version,
			WorkflowVersionStatus: version.Status,
			TaskKind:              definition.TaskKind,
			ExecutionMode:         version.ExecutionMode,
			BrowserEngine:         version.BrowserEngine,
			SessionScope:          version.SessionScope,
			AssetID:               asset.ID,
			AssetCode:             asset.Code,
			ContractVersionID:     contractVersion.ID,
			ContractVersion:       contractVersion.Version,
			ContractStatus:        contractVersion.Status,
			AutoPublished:         submitResult != nil && submitResult.AutoPublished,
			RequiresReview:        !contractPublished,
			BindingID:             binding.ID,
			BindingType:           binding.BindingType,
			IsRequired:            binding.IsRequired,
		}
		return nil
	}); err != nil {
		return nil, err
	}

	s.recordRegisterAudit(ctx, input, result)
	return result, nil
}

// ensureContract 返回本次注册应绑定的资产与契约版本。
//
// 幂等处理：若资产最新契约版本尚未发布且字段与本次完全一致（同请求在 review/draft 期间重注册），
// 复用该版本，避免 SubmitContract 的"存在未发布版本"409；其余情况调用 SubmitContractTx。
func (s *WorkflowService) ensureContract(ctx context.Context, tx pgx.Tx,
	registration normalizedWorkflowRegistration, actor Actor) (entity.DataAsset, entity.ContractVersion, *SubmitContractResult, error) {
	asset, findErr := s.assets.FindAssetByCode(ctx, tx, registration.output.AssetCode)
	if findErr != nil && !errors.Is(findErr, repository.ErrNotFound) {
		return entity.DataAsset{}, entity.ContractVersion{}, nil, findErr
	}
	if findErr == nil {
		latest, latestErr := s.assets.FindLatestContractVersion(ctx, tx, asset.ID)
		if latestErr == nil && latest != nil && latest.IsMutable() {
			storedFields, fieldErr := s.assets.ListContractFields(ctx, tx, latest.ID)
			if fieldErr == nil && contractFieldsEquivalent(storedFields, registration.normalizedFields) {
				return *asset, *latest, nil, nil
			}
		}
	}
	submitResult, err := s.assetSvc.SubmitContractTx(ctx, tx, SubmitContractInput{
		AssetCode:      registration.output.AssetCode,
		AssetName:      registration.output.AssetName,
		AssetCategory:  registration.output.AssetCategory,
		BusinessDomain: registration.output.BusinessDomain,
		ChangeSummary:  registration.output.ChangeSummary,
		Fields:         registration.output.Fields,
		Actor:          actor,
	})
	if err != nil {
		return entity.DataAsset{}, entity.ContractVersion{}, nil, err
	}
	return submitResult.Asset, submitResult.ContractVersion, submitResult, nil
}

// existingPublishedResult 组装已发布版本的幂等返回（只读；不改契约/工作流/绑定）。
func (s *WorkflowService) existingPublishedResult(ctx context.Context, tx pgx.Tx,
	version *entity.WorkflowVersion, registration normalizedWorkflowRegistration) (*WorkflowRegisterResult, error) {
	definition, err := s.tasks.FindWorkflowDefinitionByCode(ctx, tx, registration.workflowCode)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return nil, err
	}
	result := &WorkflowRegisterResult{
		WorkflowCode:          registration.workflowCode,
		WorkflowVersionID:     version.ID,
		WorkflowVersion:       version.Version,
		WorkflowVersionStatus: version.Status,
		TaskKind:              entity.WorkflowTaskKindCapture,
		ExecutionMode:         version.ExecutionMode,
		BrowserEngine:         version.BrowserEngine,
		SessionScope:          version.SessionScope,
		AssetCode:             registration.output.AssetCode,
		RequiresReview:        false,
	}
	if definition != nil {
		result.WorkflowDefinitionID = definition.ID
		result.WorkflowCode = definition.Code
		result.WorkflowName = definition.Name
		result.TaskKind = definition.TaskKind
	}

	// 优先使用该版本已存在的 produce 绑定（工作流级资产绑定）；无绑定时只读解析资产/契约，
	// 不写任何记录（兼容历史已发布但未建绑定的版本；下发仍走无绑定旧回退）。
	bindings, err := s.tasks.ListWorkflowAssetBindings(ctx, tx, version.ID)
	if err != nil {
		return nil, err
	}
	var produce *repository.WorkflowBindingView
	for index := range bindings {
		if bindings[index].BindingType != entity.WorkflowBindingProduce {
			continue
		}
		if bindings[index].AssetCode == registration.output.AssetCode {
			produce = &bindings[index]
			break
		}
		if produce == nil {
			produce = &bindings[index]
		}
	}
	if produce != nil {
		result.AssetID = produce.DataAssetID
		result.AssetCode = produce.AssetCode
		result.ContractVersionID = produce.ContractVersionID
		result.ContractVersion = produce.ContractVersion
		result.ContractStatus = produce.ContractStatus
		result.BindingID = produce.ID
		result.BindingType = produce.BindingType
		result.IsRequired = produce.IsRequired
		return result, nil
	}

	asset, err := s.assets.FindAssetByCode(ctx, tx, registration.output.AssetCode)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return result, nil
		}
		return nil, err
	}
	result.AssetID = asset.ID
	result.AssetCode = asset.Code
	if published, pubErr := s.assets.FindLatestPublishedVersion(ctx, tx, asset.ID); pubErr == nil && published != nil {
		result.ContractVersionID = published.ID
		result.ContractVersion = published.Version
		result.ContractStatus = published.Status
	}
	return result, nil
}

// recordRegisterAudit 写审计 agent.workflow.register（11 §4；安全摘要不含 fields 值/凭据）。
func (s *WorkflowService) recordRegisterAudit(ctx context.Context, input WorkflowRegisterInput, result *WorkflowRegisterResult) {
	if s.audit == nil || result == nil {
		return
	}
	tenantID := input.Agent.TenantID
	summary, err := json.Marshal(map[string]any{
		"workflow_code":           result.WorkflowCode,
		"workflow_version":        result.WorkflowVersion,
		"workflow_version_id":     result.WorkflowVersionID,
		"workflow_version_status": result.WorkflowVersionStatus,
		"task_kind":               result.TaskKind,
		"execution_mode":          result.ExecutionMode,
		"browser_engine":          result.BrowserEngine,
		"session_scope":           result.SessionScope,
		"asset_code":              result.AssetCode,
		"contract_version_id":     result.ContractVersionID,
		"contract_version":        result.ContractVersion,
		"contract_status":         result.ContractStatus,
		"auto_published":          result.AutoPublished,
		"requires_review":         result.RequiresReview,
		"binding_id":              result.BindingID,
		"binding_type":            result.BindingType,
		"is_required":             result.IsRequired,
		// 只记录字段数量：字段编码/名称/默认值/校验规则均可能携带业务敏感信息，不落审计摘要。
		"field_count": len(input.OutputSchema.Fields),
	})
	if err != nil {
		summary = nil
	}
	resourceID := result.WorkflowDefinitionID
	entry := repository.AuditEntry{
		TenantID:         &tenantID,
		Username:         "agent:" + input.Agent.AgentName,
		Action:           "agent.workflow.register",
		ResourceType:     "workflow",
		ResourceID:       &resourceID,
		ResourceName:     result.WorkflowCode + "@" + result.WorkflowVersion,
		ActionResult:     "success",
		RequestIP:        input.RequestIP,
		RequestUserAgent: input.UserAgent,
		RequestPayload:   summary,
		TraceID:          input.TraceID,
	}
	if err := s.audit.Record(ctx, entry); err != nil {
		s.log.Warn("写入工作流注册审计失败（不影响注册结果）",
			slog.Any("error", err), slog.String("workflow_code", result.WorkflowCode))
	}
}

// normalizeWorkflowRegistration 校验并归一化注册参数（默认值与枚举约束集中在此）。
func normalizeWorkflowRegistration(input WorkflowRegisterInput) (normalizedWorkflowRegistration, error) {
	registration := normalizedWorkflowRegistration{
		workflowCode:    strings.TrimSpace(input.WorkflowCode),
		workflowVersion: strings.TrimSpace(input.WorkflowVersion),
		name:            strings.TrimSpace(input.Name),
		description:     strings.TrimSpace(input.Description),
		category:        strings.TrimSpace(input.Category),
		inputSchema:     input.InputSchema,
		agentCapability: input.AgentCapability,
		retryPolicy:     input.RetryPolicy,
		timeoutPolicy:   input.TimeoutPolicy,
	}
	if registration.workflowCode == "" {
		return registration, apperr.New(apperr.CodeCommonInvalidArgument, "workflow_code 不能为空")
	}
	if len(registration.workflowCode) > 100 {
		return registration, apperr.New(apperr.CodeCommonInvalidArgument, "workflow_code 过长（最多 100 字符）")
	}
	if registration.workflowVersion == "" {
		return registration, apperr.New(apperr.CodeCommonInvalidArgument, "workflow_version 不能为空")
	}
	if len(registration.workflowVersion) > 50 {
		return registration, apperr.New(apperr.CodeCommonInvalidArgument, "workflow_version 过长（最多 50 字符）")
	}
	if len(registration.name) > 200 {
		return registration, apperr.New(apperr.CodeCommonInvalidArgument, "name 过长（最多 200 字符）")
	}
	if len(registration.category) > 50 {
		return registration, apperr.New(apperr.CodeCommonInvalidArgument, "category 过长（最多 50 字符）")
	}

	taskKind := strings.ToLower(strings.TrimSpace(input.TaskKind))
	if taskKind == "" {
		taskKind = entity.WorkflowTaskKindCapture
	}
	switch taskKind {
	case entity.WorkflowTaskKindCapture:
	case entity.WorkflowTaskKindFill:
		return registration, apperr.New(apperr.CodeCommonInvalidArgument,
			"task_kind=fill 本轮不支持：工作流注册当前仅接受 task_kind=capture")
	default:
		return registration, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"task_kind 非法（%s）：允许 capture（fill 本轮不支持）", input.TaskKind)
	}
	registration.taskKind = taskKind

	executionMode := strings.ToLower(strings.TrimSpace(input.ExecutionMode))
	if executionMode == "" {
		executionMode = "api"
	}
	if executionMode != "api" && executionMode != "browser" {
		return registration, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"execution_mode 非法（%s）：允许 api|browser", input.ExecutionMode)
	}
	registration.executionMode = executionMode

	browserEngine := strings.ToLower(strings.TrimSpace(input.BrowserEngine))
	if browserEngine == "" {
		browserEngine = "none"
	}
	switch browserEngine {
	case "none", "playwright", "selenium":
	default:
		return registration, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"browser_engine 非法（%s）：允许 none|playwright|selenium", input.BrowserEngine)
	}
	switch {
	case executionMode == "api" && browserEngine != "none":
		return registration, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"execution_mode=api 时 browser_engine 必须为 none（当前 %s）", browserEngine)
	case executionMode == "browser" && browserEngine == "none":
		return registration, apperr.New(apperr.CodeCommonInvalidArgument,
			"execution_mode=browser 时需指定可用浏览器引擎（playwright|selenium）")
	}
	registration.browserEngine = browserEngine

	sessionScope := strings.ToLower(strings.TrimSpace(input.SessionScope))
	if sessionScope == "" {
		sessionScope = "task"
	}
	if sessionScope != "task" && sessionScope != "run" {
		return registration, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"session_scope 非法（%s）：允许 task|run", input.SessionScope)
	}
	registration.sessionScope = sessionScope

	// output_schema：必填（asset_code + fields）。
	output := input.OutputSchema
	if strings.TrimSpace(output.AssetCode) == "" {
		return registration, apperr.New(apperr.CodeCommonInvalidArgument, "output_schema.asset_code 不能为空")
	}
	if len(output.Fields) == 0 {
		return registration, apperr.New(apperr.CodeCommonInvalidArgument, "output_schema.fields 不能为空")
	}
	normalizedFields, err := normalizeFields(output.Fields)
	if err != nil {
		return registration, err
	}

	registration.output = workflowOutputSchemaJSON{
		AssetCode:      output.AssetCode,
		AssetName:      output.AssetName,
		AssetCategory:  output.AssetCategory,
		BusinessDomain: output.BusinessDomain,
		ChangeSummary:  output.ChangeSummary,
		Fields:         output.Fields,
	}
	outputMap, err := workflowOutputSchemaMap(registration.output)
	if err != nil {
		return registration, apperr.Wrap(apperr.CodeCommonInternal, "序列化 output_schema 失败", err)
	}
	registration.outputMap = outputMap
	registration.normalizedFields = normalizedFields
	return registration, nil
}

// workflowOutputSchemaMap 把 output_schema 规范形状转为 JSON 对象（存 JSONB / 比对）。
func workflowOutputSchemaMap(payload workflowOutputSchemaJSON) (map[string]any, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	decoded := make(map[string]any)
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

// workflowOutputSchemaEqual 语义比较两份 output_schema：键顺序可忽略，数组（fields 等）顺序必须一致。
func workflowOutputSchemaEqual(stored, requested map[string]any) bool {
	storedCanonical, err := canonicalJSON(stored)
	if err != nil {
		return false
	}
	requestedCanonical, err := canonicalJSON(requested)
	if err != nil {
		return false
	}
	return bytes.Equal(storedCanonical, requestedCanonical)
}

// canonicalJSON 序列化为"键有序"的规范 JSON（encoding/json 对 map 键排序；数组顺序保留）。
func canonicalJSON(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return nil, err
	}
	return json.Marshal(generic)
}

// contractFieldsEquivalent 比较两份契约字段（均按 normalizeFields 归一化后逐字段比较）。
func contractFieldsEquivalent(stored, requested []contract.Field) bool {
	left, err := normalizeFields(stored)
	if err != nil {
		return false
	}
	right, err := normalizeFields(requested)
	if err != nil {
		return false
	}
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		a, b := left[index], right[index]
		if len(a.ValidationRules) == 0 {
			a.ValidationRules = nil
		}
		if len(b.ValidationRules) == 0 {
			b.ValidationRules = nil
		}
		if !reflect.DeepEqual(a, b) {
			return false
		}
	}
	return true
}
