package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/task"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/mq"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// TaskService 实现任务下发、领取、结果提交与 run 生命周期（14 §4、18 §三~§六）。
type TaskService struct {
	pool      *pgxpool.Pool
	tasks     *repository.TaskRepository
	agents    *repository.AgentRepository
	assets    *repository.AssetRepository
	identity  *repository.IdentityRepository
	publisher mq.Publisher
	metrics   *metrics.Metrics
	lease     config.LeaseConfig
	log       *slog.Logger
}

// NewTaskService 构造任务服务。
func NewTaskService(
	pool *pgxpool.Pool,
	tasks *repository.TaskRepository,
	agents *repository.AgentRepository,
	assets *repository.AssetRepository,
	identity *repository.IdentityRepository,
	publisher mq.Publisher,
	metricsInstance *metrics.Metrics,
	lease config.LeaseConfig,
	log *slog.Logger,
) *TaskService {
	return &TaskService{pool: pool, tasks: tasks, agents: agents, assets: assets,
		identity: identity, publisher: publisher, metrics: metricsInstance, lease: lease, log: log}
}

// TaskSpec 是单条任务的入队规格（数据源解析产物）。
type TaskSpec struct {
	TaskName string         `json:"task_name"`
	Payload  map[string]any `json:"payload"`
}

// DataSource 是下发数据源（14 §4.1）。
//
// M3 支持 query_by_range 与 file_upload 两种形态的**已解析条目**（items）；
// 文件解析流水线（03 §6 / 12 导入）在 M5 接入后填充 items，本服务接口不变。
type DataSource struct {
	Type         string         `json:"type"`
	FileID       int64          `json:"file_id,omitempty"`
	QueryParams  map[string]any `json:"query_params,omitempty"`
	SourceSystem string         `json:"source_system,omitempty"`
	Items        []TaskSpec     `json:"items"`
}

// DispatchInput 是任务下发输入（14 §4.1 DispatchTaskRequest）。
type DispatchInput struct {
	IdempotencyKey        string
	WorkflowCode          string
	WorkflowVersion       string
	AgentID               int64
	BusinessBatchName     string
	CaptureBatchName      string
	AgentExecutionConfig  task.AgentExecutionConfig
	WorkflowRuntimeConfig map[string]any
	DataSource            DataSource
	Actor                 Actor
}

// DispatchResult 是下发结果（14 §4.1 DispatchTaskResponse）。
type DispatchResult struct {
	TaskRunID        int64  `json:"task_run_id"`
	RunNo            string `json:"run_no"`
	ExecutionBatchID int64  `json:"execution_batch_id"`
	CaptureBatchID   int64  `json:"capture_batch_id"`
	TotalTasks       int    `json:"total_tasks"`
	EstimatedTime    string `json:"estimated_time"`
	IdempotencyKey   string `json:"idempotency_key"`
	// Reused 表示命中幂等键、复用首次下发结果（18 §6.3）。
	Reused bool `json:"reused"`
}

// Dispatch 下发任务：建批次 → 建 run → 入队 → 写 outbox（run.start）（18 §6.3 F7）。
//
// 关键纪律：**先落库（含 outbox）再发 MQ**；MQ 不可用时消息留在 outbox 由 relay 补齐，
// 因此绝不会出现“有批次无消息”的孤儿批次（18 §八 用例 6）。
func (s *TaskService) Dispatch(ctx context.Context, input DispatchInput) (*DispatchResult, error) {
	if strings.TrimSpace(input.IdempotencyKey) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "idempotency_key 不能为空")
	}
	if strings.TrimSpace(input.WorkflowCode) == "" || strings.TrimSpace(input.WorkflowVersion) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "workflow_code/workflow_version 不能为空")
	}
	if input.AgentID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "agent_id 不能为空")
	}
	if len(input.DataSource.Items) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "data_source.items 不能为空（文件解析流水线见 M5）")
	}
	if input.AgentExecutionConfig.ProcessCount < 1 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "agent_execution_config.process_count 至少为 1")
	}

	tenantID := input.Actor.TenantID
	if tenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}

	result := &DispatchResult{IdempotencyKey: input.IdempotencyKey}
	var runStartPayload *task.RunStartMessage
	var agentName string

	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		// 1) 幂等：命中则直接返回首次结果。
		existing, err := s.tasks.FindDispatchByIdempotencyKey(ctx, tx, tenantID, input.IdempotencyKey)
		if err == nil {
			result.TaskRunID = existing.TaskRunID
			result.RunNo = existing.RunNo
			result.ExecutionBatchID = existing.ExecutionBatchID
			result.CaptureBatchID = existing.CaptureBatchID
			result.Reused = true
			return nil
		}
		if !errors.Is(err, repository.ErrNotFound) {
			return err
		}

		// 2) Agent 与工作流校验（服务端权威，不信任请求体）。
		agent, err := s.agents.FindAgentByID(ctx, tx, input.AgentID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return apperr.New(apperr.CodeCommonNotFound, "Agent 不存在")
			}
			return err
		}
		if agent.TenantID != tenantID {
			return apperr.New(apperr.CodePermissionDenied, "Agent 不属于当前租户")
		}
		if agent.IsRevoked() {
			return apperr.New(apperr.CodeAgentRevoked, "Agent 凭证已吊销，不能接收新任务")
		}
		if agent.Status == entity.AgentOffline {
			return apperr.Newf(apperr.CodeCommonConflict, "Agent %s 处于 offline，不能接收新任务", agent.AgentName)
		}
		agentName = agent.AgentName

		workflowVersionID, err := s.tasks.FindWorkflowVersion(ctx, tx, input.WorkflowCode, input.WorkflowVersion)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				// FindWorkflowVersion 只返回 published；未命中时区分"不存在(404)"与"存在但未发布(409)"，
				// 避免把 draft/deprecated 误报为不存在（06 §十六：下发只接受已发布版本）。
				existing, findErr := s.tasks.FindWorkflowVersionByCodeAndVersion(ctx, tx, input.WorkflowCode, input.WorkflowVersion)
				if findErr != nil && !errors.Is(findErr, repository.ErrNotFound) {
					return findErr
				}
				if existing != nil {
					return apperr.Newf(apperr.CodeCommonConflict,
						"工作流版本 %s@%s 当前状态为 %s，尚未发布：仅 published 版本可下发（请先完成契约发布并重新注册工作流）",
						input.WorkflowCode, input.WorkflowVersion, existing.Status)
				}
				return apperr.Newf(apperr.CodeCommonNotFound, "工作流版本 %s@%s 不存在", input.WorkflowCode, input.WorkflowVersion)
			}
			return err
		}

		// 3) 批次：业务批次（带幂等键）→ 采集批次 → 执行批次。
		batchNo := generateBatchNo()
		businessBatchID, err := s.tasks.InsertBusinessBatch(ctx, tx, tenantID, nil, batchNo,
			input.BusinessBatchName, input.IdempotencyKey, input.Actor.Username)
		if err != nil {
			if errors.Is(err, repository.ErrConflict) {
				// 并发同键：回退到幂等查询结果。
				existing, findErr := s.tasks.FindDispatchByIdempotencyKey(ctx, tx, tenantID, input.IdempotencyKey)
				if findErr != nil {
					return apperr.New(apperr.CodeCommonConflict, "幂等键并发冲突，请重试")
				}
				result.TaskRunID = existing.TaskRunID
				result.RunNo = existing.RunNo
				result.ExecutionBatchID = existing.ExecutionBatchID
				result.CaptureBatchID = existing.CaptureBatchID
				result.Reused = true
				return nil
			}
			return err
		}

		captureBatchID, err := s.tasks.InsertCaptureBatch(ctx, tx, tenantID, nil, businessBatchID, batchNo+"-C",
			input.CaptureBatchName, input.Actor.Username)
		if err != nil {
			return err
		}
		executionBatchID, err := s.tasks.InsertExecutionBatch(ctx, tx, tenantID, captureBatchID, workflowVersionID,
			batchNo+"-E", input.WorkflowCode, input.Actor.Username)
		if err != nil {
			return err
		}

		// 4) 批次钉住工作流绑定的生产资产契约版本；无任何绑定的历史版本回退到租户全量资产
		//    （06 §十九/§十六：QC 快照可复现）。
		if err := s.bindBatchAssets(ctx, tx, tenantID, captureBatchID, workflowVersionID); err != nil {
			return err
		}

		runID, err := s.tasks.InsertTaskRun(ctx, tx, tenantID, executionBatchID, agent.ID,
			batchNo+"-R", input.DataSource.SourceSystem)
		if err != nil {
			return err
		}
		if err := s.tasks.LinkBatchRun(ctx, tx, businessBatchID, runID); err != nil {
			return err
		}

		// 5) 入队任务（run 隔离：task_run_id 直接写入）。
		maxAttempts := s.lease.MaxAttemptsDefault
		if maxAttempts <= 0 {
			maxAttempts = 3
		}
		for index, spec := range input.DataSource.Items {
			// 来源行号仅对文件导入有意义（spreadsheet 行号）；范围查询任务靠 payload 业务键。
			var rowNumber *int
			if input.DataSource.Type == "file_upload" {
				value := index + 1
				rowNumber = &value
			}
			runIDCopy := runID
			if _, err := s.tasks.InsertTaskItem(ctx, tx, entity.TaskQueueItem{
				TenantID:        tenantID,
				CaptureBatchID:  captureBatchID,
				WorkflowCode:    input.WorkflowCode,
				WorkflowVersion: input.WorkflowVersion,
				TaskRunID:       &runIDCopy,
				Payload:         spec.Payload,
				TaskName:        taskNameOrDefault(spec, index),
				Priority:        0,
				MaxAttempts:     maxAttempts,
				SourceRowNumber: rowNumber,
			}); err != nil {
				return err
			}
		}
		result.TotalTasks = len(input.DataSource.Items)

		if err := s.tasks.UpdateCaptureBatchStatus(ctx, tx, captureBatchID, entity.BatchInProgress); err != nil {
			return err
		}
		if err := s.tasks.UpdateExecutionBatchStatus(ctx, tx, executionBatchID, entity.BatchInProgress); err != nil {
			return err
		}

		// 6) 事务发件箱：run.start 与业务同事务落库（18 §6.2）。
		message := &task.RunStartMessage{
			Command:          "run.start",
			MessageID:        uuid.NewString(),
			RunID:            runID,
			ExecutionBatchID: executionBatchID,
			CaptureBatchID:   captureBatchID,
			TenantID:         tenantID,
			AgentID:          agent.ID,
			WorkflowCode:     input.WorkflowCode,
			WorkflowVersion:  input.WorkflowVersion,
			AgentExecutionConfig: task.AgentExecutionConfig{
				ProcessCount:       input.AgentExecutionConfig.ProcessCount,
				TaskTimeoutSeconds: defaultInt(input.AgentExecutionConfig.TaskTimeoutSeconds, 300),
				MaxRetries:         input.AgentExecutionConfig.MaxRetries,
			},
			WorkflowRuntimeConfig: input.WorkflowRuntimeConfig,
			IssuedAt:              time.Now(),
		}
		if err := message.ValidateRunStart(); err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "run.start 载荷非法", err)
		}
		if err := s.tasks.InsertOutboxEvent(ctx, tx, "task_run", runID, task.EventRunStart, message); err != nil {
			return err
		}

		result.TaskRunID = runID
		result.RunNo = batchNo + "-R"
		result.ExecutionBatchID = executionBatchID
		result.CaptureBatchID = captureBatchID
		result.EstimatedTime = estimateTime(result.TotalTasks, input.AgentExecutionConfig.ProcessCount)
		runStartPayload = message
		return nil
	})
	if err != nil {
		return nil, err
	}

	if s.metrics != nil {
		s.metrics.RecordDispatch(result.Reused)
	}

	// 事务提交后再尝试即时投递（失败由 relay 兜底，不影响接口成功语义）。
	if !result.Reused && runStartPayload != nil {
		s.tryPublish(ctx, agentName, runStartPayload)
	}
	return result, nil
}

// ClaimInput 是领取输入（14 §4.4；agent 身份来自凭证）。
type ClaimInput struct {
	Agent          *entity.Agent
	RunID          int64
	CaptureBatchID int64
	WorkflowCode   string
}

// Claim 领取一条任务（每次 1 条；空队列返回 nil, nil）。
func (s *TaskService) Claim(ctx context.Context, input ClaimInput) (*entity.TaskQueueItem, error) {
	if input.Agent == nil {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
	}
	if input.Agent.IsRevoked() {
		return nil, apperr.New(apperr.CodeAgentRevoked, "Agent 凭证已吊销")
	}
	leaseTTL := s.lease.TaskTTL
	if leaseTTL <= 0 {
		leaseTTL = 5 * time.Minute
	}

	// 领取时延与结果（24 §五 SLO：领取 p95 < 10ms；空轮询同样计入，避免掩盖劣化）。
	claimStarted := time.Now()
	claimOutcome := "error"
	defer func() { s.metrics.RecordTaskClaim(claimOutcome, time.Since(claimStarted)) }()

	var claimed *entity.TaskQueueItem
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.Agent.TenantID), func(tx pgx.Tx) error {
		// run 归属校验（16 §3.3：run 必须属于该 Agent）。
		run, err := s.tasks.FindRun(ctx, tx, input.RunID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return apperr.New(apperr.CodeRunNotFound, "run 不存在")
			}
			return err
		}
		if run.AgentID != input.Agent.ID {
			return apperr.New(apperr.CodeRunNotOwned, "run 不属于该 Agent")
		}
		if run.IsTerminal() {
			return apperr.New(apperr.CodeRunAlreadyTerminated, "run 已终态，不能继续领取任务")
		}

		item, err := s.tasks.ClaimTask(ctx, tx, input.Agent.TenantID, input.RunID,
			input.CaptureBatchID, input.Agent.ID, input.WorkflowCode, leaseTTL)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				claimOutcome = "empty"
				return nil // 空队列：上层返回 200 {"task": null}
			}
			return err
		}
		claimed = item
		claimOutcome = "claimed"

		// run 首次领取即进入 running。
		if run.Status == entity.RunPending || run.Status == entity.RunAccepted {
			if err := s.tasks.UpdateRunStatus(ctx, tx, run.ID, entity.RunRunning, "", 0, 0, ""); err != nil {
				return err
			}
		}
		if err := s.agents.MarkAgentRunning(ctx, tx, input.Agent.ID, input.RunID, run.SourceSystem); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// SubmitResultInput 是结果提交输入（14 §4.5）。
type SubmitResultInput struct {
	Agent           *entity.Agent
	QueueItemID     int64
	AttemptNo       int
	LeaseToken      string
	Outcome         string
	SourceData      map[string]any
	SourceSystem    string
	SourceRecordID  string
	ErrorMessage    string
	ExecutionTimeMS int
}

// SubmitResultResult 是提交结果（14 §4.5 响应）。
type SubmitResultResult struct {
	TaskResultID int64  `json:"task_result_id"`
	Accepted     bool   `json:"accepted"`
	IsFinal      bool   `json:"is_final"`
	Reason       string `json:"reason,omitempty"`
}

// SubmitResult 处理结果提交：租约校验 → 幂等写结果 → 任务/run 收敛 → capture 落库。
func (s *TaskService) SubmitResult(ctx context.Context, input SubmitResultInput) (*SubmitResultResult, error) {
	if input.Agent == nil {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
	}
	if !task.IsValidOutcome(input.Outcome) || input.Outcome == task.OutcomeSkipped {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "outcome 只能是 succeeded 或 failed，实际 %s", input.Outcome)
	}
	if input.QueueItemID <= 0 || input.AttemptNo <= 0 || input.LeaseToken == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "queue_item_id/attempt_no/lease_token 必填")
	}

	response := &SubmitResultResult{Accepted: true}
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.Agent.TenantID), func(tx pgx.Tx) error {
		item, err := s.tasks.FindTaskItem(ctx, tx, input.QueueItemID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return apperr.New(apperr.CodeCommonNotFound, "任务不存在")
			}
			return err
		}
		if item.TenantID != input.Agent.TenantID {
			return apperr.New(apperr.CodeRunNotOwned, "任务不属于该 Agent 所在租户")
		}

		// 重复提交短路（18 §八 用例 2）：同 (queue_item_id, attempt_no) 已有结果时，
		// 直接返回既有结论——网络重投/Agent 重试都应幂等确认，而不是因租约已回收被拒。
		if existingID, existingFinal, err := s.tasks.FindTaskResultByAttempt(ctx, tx, item.ID, input.AttemptNo); err != nil {
			return err
		} else if existingID > 0 {
			response.TaskResultID = existingID
			response.IsFinal = existingFinal
			response.Reason = "duplicate_submission"
			return nil
		}

		// 租约校验（14 §4.5）：token 匹配、归属匹配、未过期；attempt 必须为当前尝试。
		// 已终态任务或过期/不匹配租约 → accepted=false（Agent 应停止重试，不得报错重投）。
		if item.LeaseToken == nil || *item.LeaseToken != input.LeaseToken ||
			item.LeaseAgentID == nil || *item.LeaseAgentID != input.Agent.ID {
			response.Accepted = false
			response.Reason = "lease_mismatch"
			return nil
		}
		if item.LeaseExpiresAt != nil && time.Now().After(*item.LeaseExpiresAt) {
			response.Accepted = false
			response.Reason = "lease_expired"
			return nil
		}
		if item.Status == entity.TaskSucceeded || item.Status == entity.TaskFailed {
			response.Accepted = false
			response.Reason = "already_final"
			response.IsFinal = true
			return nil
		}

		isFinal := task.IsFinalOutcome(input.Outcome, input.AttemptNo, item.MaxAttempts)

		// run 归属与 source_system 派生（18 §5.1：服务端强制非空）。
		var run *entity.TaskRun
		if item.TaskRunID != nil {
			found, err := s.tasks.FindRun(ctx, tx, *item.TaskRunID)
			if err != nil && !errors.Is(err, repository.ErrNotFound) {
				return err
			}
			run = found
		}
		sourceSystem := ""
		if run != nil {
			sourceSystem = run.SourceSystem
		}
		derivedSystem, derivedRecord, deriveErr := task.DeriveCaptureKeys(
			input.SourceSystem, input.SourceRecordID, sourceSystem, item.Payload, item.SourceRowNumber)
		if deriveErr != nil && input.Outcome == task.OutcomeSucceeded {
			return apperr.Wrap(apperr.CodeCommonInvalidArgument, "capture 去重键派生失败", deriveErr)
		}
		if derivedSystem != "" {
			sourceSystem = derivedSystem
		}

		// capture_* 落库（仅成功结果且派生到键时）。
		capturedRefs, err := s.persistCapture(ctx, tx, item, run, input, sourceSystem, derivedRecord)
		if err != nil {
			return err
		}

		resultID, err := s.tasks.InsertTaskResult(ctx, tx, entity.TaskResult{
			TenantID:           item.TenantID,
			CaptureBatchID:     item.CaptureBatchID,
			QueueItemID:        item.ID,
			RunID:              item.TaskRunID,
			AgentID:            &input.Agent.ID,
			AttemptNo:          input.AttemptNo,
			IsFinal:            isFinal,
			Outcome:            input.Outcome,
			ExecutionDetail:    map[string]any{"execution_time_ms": input.ExecutionTimeMS, "source_data": input.SourceData},
			ErrorMessage:       input.ErrorMessage,
			CapturedRecordRefs: capturedRefs,
		})
		if err != nil {
			return err
		}
		response.TaskResultID = resultID
		response.IsFinal = isFinal

		// 任务状态收敛：终态成功/失败 vs 回 pending 重试。
		switch {
		case isFinal && input.Outcome == task.OutcomeSucceeded:
			if err := s.tasks.MarkTaskTerminal(ctx, tx, item.ID, entity.TaskSucceeded, ""); err != nil {
				return err
			}
		case isFinal:
			if err := s.tasks.MarkTaskTerminal(ctx, tx, item.ID, entity.TaskFailed, input.ErrorMessage); err != nil {
				return err
			}
		default:
			if err := s.tasks.RequeueTask(ctx, tx, item.ID); err != nil {
				return err
			}
		}

		// run 计数与状态收尾（18 §3.2 收尾检查）。
		if run != nil && isFinal {
			remaining, failed, err := s.tasks.CountRunRemainingTasks(ctx, tx, run.ID)
			if err != nil {
				return err
			}
			completedCount := run.CompletedCount
			if input.Outcome == task.OutcomeSucceeded {
				completedCount++
			}
			nextStatus := entity.RunRunning
			if remaining == 0 {
				nextStatus = task.NextRunStatusAfterResult(remaining, failed)
			}
			if err := s.tasks.UpdateRunStatus(ctx, tx, run.ID, nextStatus, input.ErrorMessage,
				completedCount, failed, ""); err != nil {
				return err
			}
			if nextStatus == entity.RunCompleted || nextStatus == entity.RunFailed {
				if err := s.agents.ReleaseAgentRun(ctx, tx, input.Agent.ID); err != nil {
					return err
				}
				if err := s.tasks.UpdateExecutionBatchStatus(ctx, tx, run.ExecutionBatchID, nextStatus); err != nil {
					return err
				}
			}
		}

		// task.completed 事件（供批次收尾/QC 触发消费，18 §6.2）。
		if isFinal {
			if err := s.tasks.InsertOutboxEvent(ctx, tx, "task_run", runIDOrZero(item.TaskRunID), "task.completed", map[string]any{
				"queue_item_id": item.ID,
				"task_name":     item.TaskName,
				"outcome":       input.Outcome,
				"attempt_no":    input.AttemptNo,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !response.Accepted {
		s.log.Warn("结果提交被拒绝", slog.Int64("queue_item_id", input.QueueItemID), slog.String("reason", response.Reason))
	}
	return response, nil
}

// RunLifecycleAction 是 run 生命周期动作（14 §4.3）。
type RunLifecycleAction string

const (
	RunAccept   RunLifecycleAction = "accept"
	RunReject   RunLifecycleAction = "reject"
	RunComplete RunLifecycleAction = "complete"
	RunFailed   RunLifecycleAction = "failed"
)

// RunLifecycleInput 是生命周期回调输入。
type RunLifecycleInput struct {
	Agent          *entity.Agent
	RunID          int64
	Action         RunLifecycleAction
	Reason         string
	CompletedCount int
	FailedCount    int
}

// HandleRunLifecycle 处理 accept/reject/complete/failed（幂等，14 §4.3 / 18 §6.1）。
func (s *TaskService) HandleRunLifecycle(ctx context.Context, input RunLifecycleInput) (*entity.TaskRun, error) {
	if input.Agent == nil {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
	}
	if input.Action == RunReject || input.Action == RunFailed {
		if strings.TrimSpace(input.Reason) == "" {
			return nil, apperr.New(apperr.CodeCommonInvalidArgument, "reject/failed 必须提供 reason")
		}
	}

	var updated *entity.TaskRun
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.Agent.TenantID), func(tx pgx.Tx) error {
		run, err := s.tasks.FindRun(ctx, tx, input.RunID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return apperr.New(apperr.CodeRunNotFound, "run 不存在")
			}
			return err
		}
		if run.AgentID != input.Agent.ID {
			return apperr.New(apperr.CodeRunNotOwned, "run 不属于该 Agent")
		}

		switch input.Action {
		case RunAccept:
			// 幂等：已接受/运行中重复调用返回当前状态。
			if run.Status == entity.RunAccepted || run.Status == entity.RunRunning {
				updated = run
				return nil
			}
			if run.IsTerminal() {
				return apperr.New(apperr.CodeRunAlreadyTerminated, "run 已终态")
			}
			if err := s.tasks.UpdateRunStatus(ctx, tx, run.ID, entity.RunAccepted, "", run.CompletedCount, run.FailedCount, ""); err != nil {
				return err
			}
			if err := s.agents.MarkAgentRunning(ctx, tx, input.Agent.ID, run.ID, run.SourceSystem); err != nil {
				return err
			}

		case RunReject:
			if run.IsTerminal() {
				updated = run
				return nil // 幂等
			}
			if err := s.tasks.UpdateRunStatus(ctx, tx, run.ID, entity.RunFailed, input.Reason, 0, 0, "agent_rejected"); err != nil {
				return err
			}
			if err := s.releaseRunTasks(ctx, tx, run.ID); err != nil {
				return err
			}
			if err := s.agents.ReleaseAgentRun(ctx, tx, input.Agent.ID); err != nil {
				return err
			}
			if err := s.tasks.UpdateExecutionBatchStatus(ctx, tx, run.ExecutionBatchID, entity.BatchFailed); err != nil {
				return err
			}

		case RunComplete, RunFailed:
			if run.IsTerminal() {
				updated = run
				return nil // 幂等：终态后重复回调返回当前状态
			}
			// 收尾校验（18 §3.2 第 1 步）：仍有未终态任务时不得置 completed。
			pending, err := s.tasks.CountPendingTasks(ctx, tx, run.ID)
			if err != nil {
				return err
			}
			if input.Action == RunComplete && pending > 0 {
				return apperr.Newf(apperr.CodeCommonConflict,
					"run 仍有 %d 个未终态任务，不能置为 completed（请先排空）", pending)
			}
			targetStatus := entity.RunCompleted
			note := ""
			if input.Action == RunFailed {
				targetStatus = entity.RunFailed
				note = "agent_reported_failed"
			}
			remaining, failedCount, err := s.tasks.CountRunRemainingTasks(ctx, tx, run.ID)
			if err != nil {
				return err
			}
			if input.Action == RunComplete {
				failedCount = run.FailedCount + input.FailedCount
			}
			if err := s.tasks.UpdateRunStatus(ctx, tx, run.ID, targetStatus, input.Reason,
				input.CompletedCount, failedCount, note); err != nil {
				return err
			}
			_ = remaining
			if err := s.agents.ReleaseAgentRun(ctx, tx, input.Agent.ID); err != nil {
				return err
			}
			if err := s.tasks.UpdateExecutionBatchStatus(ctx, tx, run.ExecutionBatchID, targetStatus); err != nil {
				return err
			}
		default:
			return apperr.Newf(apperr.CodeCommonInvalidArgument, "不支持的生命周期动作 %s", input.Action)
		}

		latest, err := s.tasks.FindRun(ctx, tx, input.RunID)
		if err != nil {
			return err
		}
		updated = latest
		return nil
	})
	if err != nil {
		return nil, err
	}
	// run 终态计数（24 §五：run 成功率/失败率可用 rpa_run_total 计算）。
	if updated != nil && input.Action != RunAccept {
		if updated.IsTerminal() {
			s.metrics.RecordRunResult(updated.Status)
		}
	}
	return updated, nil
}

// CancelRun 取消 run：标记取消意图并通过 outbox 下发 run.cancel（14 §4.3 命令面）。
func (s *TaskService) CancelRun(ctx context.Context, runID int64, reason string, actor Actor) (*entity.TaskRun, error) {
	var updated *entity.TaskRun
	err := database.WithTx(ctx, s.pool, database.TenantScope(actor.TenantID), func(tx pgx.Tx) error {
		run, err := s.tasks.FindRun(ctx, tx, runID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return apperr.New(apperr.CodeRunNotFound, "run 不存在")
			}
			return err
		}
		if run.TenantID != actor.TenantID {
			return apperr.New(apperr.CodePermissionDenied, "run 不属于当前租户")
		}
		if run.IsTerminal() {
			return apperr.New(apperr.CodeRunAlreadyTerminated, "run 已终态，无需取消")
		}
		agent, err := s.agents.FindAgentByID(ctx, tx, run.AgentID)
		if err != nil {
			return err
		}
		if err := s.tasks.InsertOutboxEvent(ctx, tx, "task_run", run.ID, task.EventRunCancel, map[string]any{
			"command":   "run.cancel",
			"run_id":    run.ID,
			"agent_id":  run.AgentID,
			"tenant_id": run.TenantID,
			"reason":    reason,
			"issued_at": time.Now(),
		}); err != nil {
			return err
		}
		latest, err := s.tasks.FindRun(ctx, tx, run.ID)
		if err != nil {
			return err
		}
		updated = latest
		s.log.Info("已登记 run 取消命令",
			slog.Int64("run_id", run.ID),
			slog.String("agent", agent.AgentName),
			slog.String("by", actor.Username),
		)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// 24 §五 的 run_cancel_total 映射为 rpa_run_total{status="cancelled"}（同一语义不重复建指标）。
	s.metrics.RecordRunResult(entity.RunCancelled)
	return updated, nil
}

// ListWorkflows 列出工作流版本（下发页/Agent 选择工作流；14 §4.1）。
func (s *TaskService) ListWorkflows(ctx context.Context, scope database.Scope, status, keyword string,
	page, pageSize int) ([]repository.WorkflowVersionView, int64, error) {
	normalizePaging(&page, &pageSize)
	var (
		versions []repository.WorkflowVersionView
		total    int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(scope.TenantID), func(tx pgx.Tx) error {
		list, count, err := s.tasks.ListWorkflowVersions(ctx, tx, status, keyword, page, pageSize)
		if err != nil {
			return err
		}
		versions, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询工作流版本失败", err)
	}
	return versions, total, nil
}

// ListRuns 列出 run（前端监控）。
func (s *TaskService) ListRuns(ctx context.Context, scope database.Scope, status string, page, pageSize int) ([]entity.TaskRun, int64, error) {
	normalizePaging(&page, &pageSize)
	tenantID := scope.TenantID
	if tenantID == 0 {
		return nil, 0, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	var (
		runs  []entity.TaskRun
		total int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, count, err := s.tasks.ListRuns(ctx, tx, tenantID, status, page, pageSize)
		if err != nil {
			return err
		}
		runs, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询 run 列表失败", err)
	}
	return runs, total, nil
}

// GetRun 读取 run 详情。
func (s *TaskService) GetRun(ctx context.Context, tenantID, runID int64) (*entity.TaskRun, error) {
	var run *entity.TaskRun
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		found, err := s.tasks.FindRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		if found.TenantID != tenantID {
			return apperr.New(apperr.CodePermissionDenied, "run 不属于当前租户")
		}
		run = found
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeRunNotFound, "run 不存在")
		}
		return nil, err
	}
	return run, nil
}

// bindBatchAssets 把采集批次钉住生产资产的契约版本（06 §十六 T3、§十九）。
//
// 语义（task-10）：
//   - 优先读取该工作流版本的 produce 绑定；同一资产/契约必须同时在当前租户
//     tenant_asset_bindings 中精确启用（contract_version_id 完全一致）且契约 published
//     才会纳入批次；is_required 的 produce 绑定未满足时返回明确 409（不静默遗漏、不回退全量）；
//   - 非 produce 绑定（consume）不纳入 capture 批次；版本仅有 consume 绑定时不回退全量
//     （批次无资产，由持久化层按"无绑定资产跳过"处理）；
//   - 该版本**没有任何绑定**时保持历史兼容行为：纳入当前租户全部 enabled 且 published 的资产。
//
// 注意：必须先把查询结果读完并关闭游标，再执行 INSERT —— pgx 单连接不允许
// 在上一个 Rows 未关闭时发起新语句（否则报 "conn busy"）。
func (s *TaskService) bindBatchAssets(ctx context.Context, tx pgx.Tx, tenantID, captureBatchID, workflowVersionID int64) error {
	bindings, err := s.tasks.ListWorkflowAssetBindings(ctx, tx, workflowVersionID)
	if err != nil {
		return err
	}
	if len(bindings) > 0 {
		return s.bindWorkflowBoundAssets(ctx, tx, tenantID, captureBatchID, workflowVersionID, bindings)
	}
	// 历史兼容回退：该版本没有任何绑定 → 租户全部 enabled 且 published 的资产。
	const query = `
		SELECT b.data_asset_id, b.contract_version_id
		FROM tenant_asset_bindings b
		JOIN data_contract_versions cv ON cv.id = b.contract_version_id AND cv.status = 'published'
		WHERE b.tenant_id = $1 AND b.is_enabled = TRUE
		ORDER BY b.data_asset_id`
	rows, err := tx.Query(ctx, query, tenantID)
	if err != nil {
		return fmt.Errorf("查询租户资产绑定失败: %w", err)
	}

	type binding struct{ assetID, contractVersionID int64 }
	tenantBindings := make([]binding, 0, 8)
	for rows.Next() {
		var item binding
		if err := rows.Scan(&item.assetID, &item.contractVersionID); err != nil {
			rows.Close()
			return fmt.Errorf("扫描租户资产绑定失败: %w", err)
		}
		tenantBindings = append(tenantBindings, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("读取租户资产绑定失败: %w", err)
	}

	for _, item := range tenantBindings {
		if err := s.tasks.InsertCaptureBatchAsset(ctx, tx, captureBatchID, item.assetID, item.contractVersionID, true); err != nil {
			return err
		}
	}
	return nil
}

// bindWorkflowBoundAssets 按工作流版本绑定钉住批次资产（存在绑定时不再回退全量）。
func (s *TaskService) bindWorkflowBoundAssets(ctx context.Context, tx pgx.Tx, tenantID, captureBatchID,
	workflowVersionID int64, bindings []repository.WorkflowBindingView) error {
	produce := make([]repository.WorkflowBindingView, 0, len(bindings))
	for _, binding := range bindings {
		if binding.BindingType == entity.WorkflowBindingProduce {
			produce = append(produce, binding)
		}
	}
	if len(produce) == 0 {
		// 仅有 consume 等非生产绑定：不纳入 capture 批次，也不回退到租户全量资产。
		s.log.Warn("工作流版本仅有非生产绑定，采集批次不绑定任何资产",
			slog.Int64("workflow_version_id", workflowVersionID))
		return nil
	}

	// 读取当前租户启用的资产绑定（含 contract_version_id，用于精确匹配）。
	const query = `
		SELECT data_asset_id, contract_version_id
		FROM tenant_asset_bindings
		WHERE tenant_id = $1 AND is_enabled = TRUE`
	rows, err := tx.Query(ctx, query, tenantID)
	if err != nil {
		return fmt.Errorf("查询租户资产绑定失败: %w", err)
	}
	enabled := make(map[int64]int64, 8)
	for rows.Next() {
		var assetID, contractVersionID int64
		if err := rows.Scan(&assetID, &contractVersionID); err != nil {
			rows.Close()
			return fmt.Errorf("扫描租户资产绑定失败: %w", err)
		}
		enabled[assetID] = contractVersionID
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("读取租户资产绑定失败: %w", err)
	}

	for _, binding := range produce {
		boundContractVersionID, tenantEnabled := enabled[binding.DataAssetID]
		contractPublished := binding.ContractStatus == entity.ContractPublished
		satisfied := tenantEnabled && boundContractVersionID == binding.ContractVersionID && contractPublished
		if !satisfied {
			if binding.IsRequired {
				reason := "租户未启用该资产"
				switch {
				case tenantEnabled && boundContractVersionID != binding.ContractVersionID:
					reason = fmt.Sprintf("租户当前绑定的契约版本为 #%d，与工作流绑定不一致", boundContractVersionID)
				case tenantEnabled && !contractPublished:
					reason = fmt.Sprintf("该契约当前状态为 %s（非 published）", binding.ContractStatus)
				}
				return apperr.Newf(apperr.CodeCommonConflict,
					"工作流版本的生产资产 %s（契约版本 %s，contract_version_id=%d）要求在当前租户精确启用，但未满足：%s；"+
						"请先在租户资产绑定中启用该契约版本后再下发",
					binding.AssetCode, binding.ContractVersion, binding.ContractVersionID, reason)
			}
			// 非必需的生产绑定未在租户精确启用：不纳入批次（不静默回退全量）。
			continue
		}
		if err := s.tasks.InsertCaptureBatchAsset(ctx, tx, captureBatchID,
			binding.DataAssetID, binding.ContractVersionID, binding.IsRequired); err != nil {
			return err
		}
	}
	return nil
}

// persistCapture 把结果写入 capture_* 表（18 §5：去重键由服务端强制）。
//
// 返回 captured_record_refs（供审计与 QC 关联）。无绑定资产或非成功结果时返回 nil。
func (s *TaskService) persistCapture(
	ctx context.Context,
	tx pgx.Tx,
	item *entity.TaskQueueItem,
	run *entity.TaskRun,
	input SubmitResultInput,
	sourceSystem, sourceRecordID string,
) ([]map[string]any, error) {
	if input.Outcome != task.OutcomeSucceeded {
		return nil, nil
	}
	assets, err := s.tasks.ListCaptureBatchAssets(ctx, tx, item.CaptureBatchID)
	if err != nil {
		return nil, err
	}
	if len(assets) == 0 {
		s.log.Warn("批次未绑定任何资产契约，跳过 capture 落库",
			slog.Int64("capture_batch_id", item.CaptureBatchID),
			slog.Int64("queue_item_id", item.ID),
		)
		return nil, nil
	}
	if sourceSystem == "" || sourceRecordID == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "capture 去重键缺失（source_system/source_record_id）")
	}

	refs := make([]map[string]any, 0, len(assets))
	for _, asset := range assets {
		fields, err := s.assets.ListContractFields(ctx, tx, asset.ContractVersionID)
		if err != nil {
			return nil, err
		}
		recordID, err := s.insertCaptureRow(ctx, tx, asset.AssetCode, fields, captureRow{
			TenantID:        item.TenantID,
			CaptureBatchID:  item.CaptureBatchID,
			SourceSystem:    sourceSystem,
			SourceRecordID:  sourceRecordID,
			ContractVersion: contractVersionOf(run, ""),
			TaskResultID:    nil,
			CapturedAt:      time.Now(),
			Payload:         input.SourceData,
		})
		if err != nil {
			return nil, err
		}
		refs = append(refs, map[string]any{"asset_code": asset.AssetCode, "record_id": recordID})
	}
	return refs, nil
}

// releaseRunTasks 把 run 下未终态任务置回 pending（拒绝/失败时的处置）。
func (s *TaskService) releaseRunTasks(ctx context.Context, tx pgx.Tx, runID int64) error {
	const query = `
		UPDATE task_queue
		SET status = 'pending', lease_token = NULL, lease_agent_id = NULL,
		    lease_run_id = NULL, lease_expires_at = NULL, updated_at = NOW()
		WHERE task_run_id = $1 AND status IN ('leased', 'running')`
	if _, err := tx.Exec(ctx, query, runID); err != nil {
		return fmt.Errorf("释放 run 任务失败: %w", err)
	}
	return nil
}

// tryPublish 尝试即时投递消息（失败仅告警，由 outbox relay 重试）。
func (s *TaskService) tryPublish(ctx context.Context, agentName string, message any) {
	if s.publisher == nil {
		return
	}
	if err := s.publisher.Publish(ctx, "", task.RoutingKey(agentName), message); err != nil {
		s.log.Warn("消息即时投递失败，将由 outbox relay 重试",
			slog.String("agent", agentName),
			slog.Any("error", err),
		)
	}
}

// taskNameOrDefault 生成任务名（11 §5.1：入队时按业务键生成）。
func taskNameOrDefault(spec TaskSpec, index int) string {
	if strings.TrimSpace(spec.TaskName) != "" {
		return spec.TaskName
	}
	for _, key := range []string{"task_name", "id_card", "person_id", "source_record_id", "record_id"} {
		if value, ok := spec.Payload[key]; ok {
			if text := strings.TrimSpace(fmt.Sprintf("%v", value)); text != "" && text != "<nil>" {
				return text
			}
		}
	}
	return fmt.Sprintf("task-%d", index+1)
}

// generateBatchNo 生成批次号（时间戳 + 短随机，便于人工识别与排序）。
func generateBatchNo() string {
	return fmt.Sprintf("B%s-%s", time.Now().Format("20060102150405"), uuid.NewString()[:6])
}

// estimateTime 粗略估算耗时（总任务数 / 并发进程数 × 单任务均值）。
func estimateTime(total, processCount int) string {
	if processCount <= 0 {
		processCount = 1
	}
	seconds := total / processCount * 15
	if seconds < 15 {
		seconds = 15
	}
	return fmt.Sprintf("%d 分钟", (seconds+59)/60)
}

// defaultInt 返回非零值或默认值。
func defaultInt(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}

// runIDOrZero 解引用 run id（NULL 安全）。
func runIDOrZero(runID *int64) int64 {
	if runID == nil {
		return 0
	}
	return *runID
}

// contractVersionOf 返回 run 关联的契约版本（无则返回 fallback）。
func contractVersionOf(run *entity.TaskRun, fallback string) string {
	if run == nil {
		return fallback
	}
	// run 不直接持有契约版本：批次资产绑定决定，此处用于审计展示，缺省用 fallback。
	return fallback
}

// captureRow 是 capture_* 写入参数。
type captureRow struct {
	TenantID        int64
	OrgUnitID       *int64
	CaptureBatchID  int64
	SourceSystem    string
	SourceRecordID  string
	ContractVersion string
	TaskResultID    *int64
	CapturedAt      time.Time
	Payload         map[string]any
}

// captureGovernanceColumns 是 capture_* 的治理列（15 §3.4，与 DDL 生成器保持一致）。
var captureGovernanceColumns = []string{
	"tenant_id", "capture_batch_id", "source_system", "source_record_id",
	"data_contract_version", "captured_at",
}

// insertCaptureRow 写入一行采集数据（ON CONFLICT 按唯一键 upsert，18 §5.2 补采生效）。
//
// 安全：表名与列名均来自「已发布契约」与已校验资产码（建表时已通过标识符白名单），
// 此处再做一次正则校验（防御纵深），业务值一律走参数绑定。
func (s *TaskService) insertCaptureRow(ctx context.Context, tx pgx.Tx, assetCode string, fields []contract.Field, row captureRow) (int64, error) {
	if err := contract.ValidateAssetCode(assetCode); err != nil {
		return 0, apperr.Wrap(apperr.CodeCommonInternal, "资产码非法", err)
	}
	table := contract.CaptureTableName(assetCode)

	columns := append([]string{}, captureGovernanceColumns...)
	values := []any{row.TenantID, row.CaptureBatchID, row.SourceSystem, row.SourceRecordID, row.ContractVersion, row.CapturedAt}
	placeholders := []string{"$1", "$2", "$3", "$4", "$5", "$6"}

	// 业务列：仅写入 payload 中命中契约字段的键（防越权写列）。
	for _, field := range fields {
		if err := contract.ValidateIdentifier("物理列名", field.PhysicalColumnName); err != nil {
			return 0, apperr.Wrap(apperr.CodeCommonInternal, "契约列名非法", err)
		}
		value, ok := row.Payload[field.PhysicalColumnName]
		if !ok {
			value, ok = row.Payload[field.FieldCode]
		}
		if !ok || value == nil {
			continue
		}
		text := fmt.Sprintf("%v", value)
		if text == "" {
			continue
		}
		columns = append(columns, field.PhysicalColumnName)
		if field.FieldType == contract.TypeJSON {
			values = append(values, text)
			placeholders = append(placeholders, fmt.Sprintf("$%d::jsonb", len(values)))
			continue
		}
		values = append(values, text)
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(values)))
	}

	quoted := make([]string, 0, len(columns))
	for _, column := range columns {
		quoted = append(quoted, `"`+column+`"`)
	}

	// SET 子句必须由这里统一拼装：buildUpdateAssignments 在没有业务列时返回空串，
	// 若调用方再固定追加 ", updated_at = NOW()"，就会出现
	// `SET updated_at = NOW(), updated_at = NOW()` —— PostgreSQL 直接报
	// "multiple assignments to same column"（SQLSTATE 42601，实测缺陷：
	// 任何"仅治理列"的结果回传都会 500，被 M3 用例里"总有命中字段"的载荷掩盖）。
	setClause := "updated_at = NOW()"
	if assignments := buildUpdateAssignments(columns, len(captureGovernanceColumns)); assignments != "" {
		setClause = assignments + ", updated_at = NOW()"
	}
	query := fmt.Sprintf(`
		INSERT INTO %s (%s)
		VALUES (%s)
		ON CONFLICT (tenant_id, capture_batch_id, source_system, source_record_id)
		DO UPDATE SET %s
		RETURNING id`,
		table, strings.Join(quoted, ", "), strings.Join(placeholders, ", "), setClause)

	var id int64
	if err := tx.QueryRow(ctx, query, values...).Scan(&id); err != nil {
		// 带上资产码与物理表名：一次结果回传可能涉及多个资产，没有这两项无法定位是哪张表/哪条约束
		//（实测：批量绑定数百资产的批次里，单张表缺唯一索引会让整次提交 500，而原错误信息无从下手）。
		// 明细错误（SQLSTATE 等）必须进服务端日志：仅靠响应 message 无法定位约束/分区问题，
		// 而把底层错误直接回给 Agent 又会泄漏库结构细节（实测教训）。
		s.log.Error("写入采集数据失败",
			slog.String("asset_code", assetCode), slog.String("table", table),
			slog.String("columns", strings.Join(columns, ",")), slog.Any("error", err))
		return 0, apperr.Wrap(apperr.CodeCommonInternal,
			fmt.Sprintf("写入采集数据失败（asset=%s table=%s）", assetCode, table), err)
	}
	return id, nil
}

// buildUpdateAssignments 生成 ON CONFLICT DO UPDATE 的赋值片段。
//
// 18 §5.2：补采/二次抓取必须能修正业务字段（不再只刷 updated_at）。
// 治理列（前 governanceCount 个）不参与覆盖，避免改写归属与去重键。
func buildUpdateAssignments(columns []string, governanceCount int) string {
	assignments := make([]string, 0, len(columns))
	for index, column := range columns {
		if index < governanceCount {
			continue
		}
		assignments = append(assignments, fmt.Sprintf(`"%s" = EXCLUDED."%s"`, column, column))
	}
	// 无业务列时返回空串，由调用方统一追加 `updated_at = NOW()`：
	// 本函数**不能**自己兜底返回 updated_at，否则调用方再拼一次就变成
	// `SET updated_at = NOW(), updated_at = NOW()` —— SQLSTATE 42601
	// （实测缺陷：仅治理列的采集结果回传全量 500）。
	return strings.Join(assignments, ", ")
}
