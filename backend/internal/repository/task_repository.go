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

// TaskRepository 访问任务队列、结果、运行与发件箱（01 §3.6~§3.12、14 §4、18 §三~§六）。
type TaskRepository struct{}

// NewTaskRepository 构造仓储。
func NewTaskRepository() *TaskRepository { return &TaskRepository{} }

// DispatchContext 是下发所需的批次上下文（已存在的部分）。
type DispatchContext struct {
	BusinessBatchID  int64
	CaptureBatchID   int64
	ExecutionBatchID int64
	TaskRunID        int64
	RunNo            string
}

// FindDispatchByIdempotencyKey 按幂等键查找已存在的下发结果（18 §6.3 F7）。
//
// 批次层级：business_batches → capture_batches → execution_batches → task_runs，
// run 指针由 business_batches.task_run_id 落库（000011）。
func (r *TaskRepository) FindDispatchByIdempotencyKey(ctx context.Context, tx pgx.Tx, tenantID int64, key string) (*DispatchContext, error) {
	const query = `
		SELECT b.id, cb.id, eb.id, r.id, COALESCE(r.run_no, '')
		FROM business_batches b
		JOIN capture_batches cb ON cb.business_batch_id = b.id
		JOIN execution_batches eb ON eb.capture_batch_id = cb.id
		JOIN task_runs r ON r.execution_batch_id = eb.id AND r.id = b.task_run_id
		WHERE b.tenant_id = $1 AND b.idempotency_key = $2
		ORDER BY b.id DESC
		LIMIT 1`
	var result DispatchContext
	err := tx.QueryRow(ctx, query, tenantID, key).Scan(
		&result.BusinessBatchID, &result.CaptureBatchID, &result.ExecutionBatchID, &result.TaskRunID, &result.RunNo)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询下发幂等记录失败: %w", err)
	}
	return &result, nil
}

// FindWorkflowVersion 查询**已发布**工作流版本（下发只接受 published，06 §十六）。
//
// 注意：只返回 v.status = 'published' 的版本；若需要未过滤读取（例如注册路径
// 判断"存在但未发布"以给出明确错误），使用 FindWorkflowVersionByCodeAndVersion。
func (r *TaskRepository) FindWorkflowVersion(ctx context.Context, tx pgx.Tx, workflowCode, version string) (int64, error) {
	const query = `
		SELECT v.id
		FROM workflow_versions v
		JOIN workflow_definitions d ON d.id = v.workflow_definition_id
		WHERE d.code = $1 AND v.version = $2 AND v.status = 'published'
		LIMIT 1`
	var versionID int64
	err := tx.QueryRow(ctx, query, workflowCode, version).Scan(&versionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("查询工作流版本失败: %w", err)
	}
	return versionID, nil
}

// FindWorkflowVersionByCodeAndVersion 未过滤地按 code+version 读取工作流版本。
//
// 普通未过滤读取用本方法（FindWorkflowVersion 已带 published 约束）：
//   - 注册路径用它判断"已存在 published / draft / deprecated"；
//   - Dispatch 在 FindWorkflowVersion 未命中后用它区分"不存在(404)"与"未发布(409)"。
func (r *TaskRepository) FindWorkflowVersionByCodeAndVersion(ctx context.Context, tx pgx.Tx, workflowCode, version string) (*entity.WorkflowVersion, error) {
	const query = `
		SELECT v.id, v.workflow_definition_id, v.version, v.status, v.input_schema,
		       v.queue_payload_schema, v.output_schema, COALESCE(v.execution_mode, ''),
		       COALESCE(v.browser_engine, ''), COALESCE(v.session_scope, ''),
		       v.agent_capability, COALESCE(v.import_mode, ''), v.retry_policy, v.timeout_policy,
		       v.published_at, COALESCE(v.published_by, ''), v.created_at, v.updated_at
		FROM workflow_versions v
		JOIN workflow_definitions d ON d.id = v.workflow_definition_id
		WHERE d.code = $1 AND v.version = $2
		LIMIT 1`
	return scanWorkflowVersion(tx.QueryRow(ctx, query, workflowCode, version))
}

// FindWorkflowDefinitionByCode 按编码读取工作流定义（不存在返回 ErrNotFound）。
func (r *TaskRepository) FindWorkflowDefinitionByCode(ctx context.Context, tx pgx.Tx, code string) (*entity.WorkflowDefinition, error) {
	const query = `
		SELECT id, code, name, COALESCE(description, ''), COALESCE(category, ''), task_kind,
		       is_system, created_at, updated_at
		FROM workflow_definitions WHERE code = $1`
	var definition entity.WorkflowDefinition
	err := tx.QueryRow(ctx, query, code).Scan(&definition.ID, &definition.Code, &definition.Name,
		&definition.Description, &definition.Category, &definition.TaskKind, &definition.IsSystem,
		&definition.CreatedAt, &definition.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询工作流定义失败: %w", err)
	}
	return &definition, nil
}

// UpsertWorkflowDefinition 按编码 upsert 工作流定义元数据（name/category/task_kind/description）。
//
// 语义：本次未提供（空串）的 name/description/category 在已存在定义上保持原值，
// 避免 Agent 重注册（缺省 name=workflow_code）抹掉人工维护的展示名；新建时 name 缺省为 code。
func (r *TaskRepository) UpsertWorkflowDefinition(ctx context.Context, tx pgx.Tx, code, name, description, category, taskKind string) (*entity.WorkflowDefinition, error) {
	const query = `
		INSERT INTO workflow_definitions (code, name, description, category, task_kind)
		VALUES ($1, COALESCE(NULLIF($2, ''), $6), NULLIF($3, ''), NULLIF($4, ''), $5)
		ON CONFLICT (code) DO UPDATE SET
			name = COALESCE(NULLIF($2, ''), workflow_definitions.name),
			description = COALESCE(NULLIF($3, ''), workflow_definitions.description),
			category = COALESCE(NULLIF($4, ''), workflow_definitions.category),
			task_kind = EXCLUDED.task_kind,
			updated_at = NOW()
		RETURNING id, code, name, COALESCE(description, ''), COALESCE(category, ''), task_kind,
		          is_system, created_at, updated_at`
	var definition entity.WorkflowDefinition
	err := tx.QueryRow(ctx, query, code, name, description, category, taskKind, code).Scan(
		&definition.ID, &definition.Code, &definition.Name, &definition.Description,
		&definition.Category, &definition.TaskKind, &definition.IsSystem,
		&definition.CreatedAt, &definition.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("upsert 工作流定义失败: %w", err)
	}
	return &definition, nil
}

// InsertWorkflowVersion 创建新的工作流版本（若同定义同版本已存在返回 ErrConflict）。
func (r *TaskRepository) InsertWorkflowVersion(ctx context.Context, tx pgx.Tx, version entity.WorkflowVersion) (*entity.WorkflowVersion, error) {
	const query = `
		INSERT INTO workflow_versions (
			workflow_definition_id, version, status, input_schema, output_schema,
			execution_mode, browser_engine, session_scope, agent_capability,
			retry_policy, timeout_policy, published_at, published_by
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NULLIF($13, ''))
		RETURNING id, created_at, updated_at`
	inserted := version
	err := tx.QueryRow(ctx, query,
		version.WorkflowDefinitionID, version.Version, version.Status, jsonObjectOrEmpty(version.InputSchema),
		version.OutputSchema, version.ExecutionMode, version.BrowserEngine, version.SessionScope,
		nullableJSONObject(version.AgentCapability), nullableJSONObject(version.RetryPolicy),
		nullableJSONObject(version.TimeoutPolicy), version.PublishedAt, version.PublishedBy,
	).Scan(&inserted.ID, &inserted.CreatedAt, &inserted.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("创建工作流版本失败: %w", err)
	}
	return &inserted, nil
}

// UpdateWorkflowVersionDraft 按注册内容覆盖更新**草稿**版本，并在目标状态为 published 时
// 写入 published_at/published_by（06 §十六：契约发布后 Agent 重注册即升级为 published）。
//
// 调用方必须已确认该版本当前为 draft（published/deprecated 不走此路径）。
func (r *TaskRepository) UpdateWorkflowVersionDraft(ctx context.Context, tx pgx.Tx, version entity.WorkflowVersion) (*entity.WorkflowVersion, error) {
	const query = `
		UPDATE workflow_versions SET
			status = $2, input_schema = $3, output_schema = $4,
			execution_mode = $5, browser_engine = $6, session_scope = $7,
			agent_capability = $8, retry_policy = $9, timeout_policy = $10,
			published_at = CASE WHEN $13 THEN COALESCE($11::timestamptz, NOW()) ELSE NULL END,
			published_by = CASE WHEN $13 THEN NULLIF($12, '') ELSE NULL END,
			updated_at = NOW()
		WHERE id = $1 AND status = 'draft'
		RETURNING id, workflow_definition_id, version, status, input_schema, queue_payload_schema,
		          output_schema, COALESCE(execution_mode, ''), COALESCE(browser_engine, ''),
		          COALESCE(session_scope, ''), agent_capability, COALESCE(import_mode, ''),
		          retry_policy, timeout_policy, published_at, COALESCE(published_by, ''),
		          created_at, updated_at`
	published := version.Status == entity.WorkflowVersionPublished
	rows, err := tx.Query(ctx, query, version.ID, version.Status,
		jsonObjectOrEmpty(version.InputSchema), version.OutputSchema, version.ExecutionMode,
		version.BrowserEngine, version.SessionScope, nullableJSONObject(version.AgentCapability),
		nullableJSONObject(version.RetryPolicy), nullableJSONObject(version.TimeoutPolicy),
		version.PublishedAt, version.PublishedBy, published)
	if err != nil {
		return nil, fmt.Errorf("更新工作流版本失败: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("读取更新后的工作流版本失败: %w", err)
		}
		return nil, ErrConflict
	}
	updated, scanErr := scanWorkflowVersion(rows)
	if scanErr != nil {
		return nil, scanErr
	}
	if updated == nil {
		return nil, ErrConflict
	}
	return updated, nil
}

// UpsertWorkflowAssetBinding 写入/更新工作流版本的资产绑定（唯一键 version+asset+binding_type）。
func (r *TaskRepository) UpsertWorkflowAssetBinding(ctx context.Context, tx pgx.Tx, binding entity.WorkflowAssetBinding) (*entity.WorkflowAssetBinding, error) {
	const query = `
		INSERT INTO workflow_asset_bindings (workflow_version_id, data_asset_id, contract_version_id, binding_type, is_required)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (workflow_version_id, data_asset_id, binding_type) DO UPDATE SET
			contract_version_id = EXCLUDED.contract_version_id,
			is_required = EXCLUDED.is_required
		RETURNING id, workflow_version_id, data_asset_id, contract_version_id, binding_type, is_required, created_at`
	var saved entity.WorkflowAssetBinding
	if err := tx.QueryRow(ctx, query, binding.WorkflowVersionID, binding.DataAssetID,
		binding.ContractVersionID, binding.BindingType, binding.IsRequired).Scan(
		&saved.ID, &saved.WorkflowVersionID, &saved.DataAssetID, &saved.ContractVersionID,
		&saved.BindingType, &saved.IsRequired, &saved.CreatedAt); err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("写入工作流资产绑定失败: %w", err)
	}
	return &saved, nil
}

// WorkflowBindingView 是工作流绑定 + 资产编码 + 契约版本的读取视图（下发校验/注册响应共用）。
type WorkflowBindingView struct {
	ID                int64
	WorkflowVersionID int64
	DataAssetID       int64
	ContractVersionID int64
	BindingType       string
	IsRequired        bool
	AssetCode         string
	ContractVersion   string
	ContractStatus    string
}

// ListWorkflowAssetBindings 列出工作流版本的全部绑定（按 id 排序）。
func (r *TaskRepository) ListWorkflowAssetBindings(ctx context.Context, tx pgx.Tx, workflowVersionID int64) ([]WorkflowBindingView, error) {
	const query = `
		SELECT b.id, b.workflow_version_id, b.data_asset_id, b.contract_version_id,
		       b.binding_type, b.is_required, COALESCE(da.code, ''), COALESCE(cv.version, ''),
		       COALESCE(cv.status, '')
		FROM workflow_asset_bindings b
		LEFT JOIN data_assets da ON da.id = b.data_asset_id
		LEFT JOIN data_contract_versions cv ON cv.id = b.contract_version_id
		WHERE b.workflow_version_id = $1
		ORDER BY b.id`
	rows, err := tx.Query(ctx, query, workflowVersionID)
	if err != nil {
		return nil, fmt.Errorf("查询工作流资产绑定失败: %w", err)
	}
	defer rows.Close()

	bindings := make([]WorkflowBindingView, 0, 4)
	for rows.Next() {
		var binding WorkflowBindingView
		if err := rows.Scan(&binding.ID, &binding.WorkflowVersionID, &binding.DataAssetID,
			&binding.ContractVersionID, &binding.BindingType, &binding.IsRequired,
			&binding.AssetCode, &binding.ContractVersion, &binding.ContractStatus); err != nil {
			return nil, fmt.Errorf("扫描工作流资产绑定失败: %w", err)
		}
		bindings = append(bindings, binding)
	}
	return bindings, rows.Err()
}

// scanWorkflowVersion 扫描一行工作流版本（无行返回 ErrNotFound）。
func scanWorkflowVersion(row pgx.Row) (*entity.WorkflowVersion, error) {
	var version entity.WorkflowVersion
	err := row.Scan(&version.ID, &version.WorkflowDefinitionID, &version.Version, &version.Status,
		&version.InputSchema, &version.QueuePayloadSchema, &version.OutputSchema,
		&version.ExecutionMode, &version.BrowserEngine, &version.SessionScope,
		&version.AgentCapability, &version.ImportMode, &version.RetryPolicy, &version.TimeoutPolicy,
		&version.PublishedAt, &version.PublishedBy, &version.CreatedAt, &version.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("扫描工作流版本失败: %w", err)
	}
	return &version, nil
}

// jsonObjectOrEmpty 把 nil JSON 对象转为空对象（对应 NOT NULL DEFAULT '{}' 列）。
func jsonObjectOrEmpty(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	return value
}

// nullableJSONObject 把空 JSON 对象转为 NULL（对应可空 JSONB 列）。
func nullableJSONObject(value map[string]any) any {
	if len(value) == 0 {
		return nil
	}
	return value
}

// InsertBusinessBatch 创建业务批次（带幂等键）。
func (r *TaskRepository) InsertBusinessBatch(ctx context.Context, tx pgx.Tx, tenantID int64, orgUnitID *int64, batchNo, name, idempotencyKey, createdBy string) (int64, error) {
	const query = `
		INSERT INTO business_batches (tenant_id, org_unit_id, batch_no, name, idempotency_key, created_by)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), NULLIF($6, ''))
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, orgUnitID, batchNo, name, idempotencyKey, createdBy).Scan(&id); err != nil {
		if isUniqueViolation(err) {
			return 0, ErrConflict
		}
		return 0, fmt.Errorf("创建业务批次失败: %w", err)
	}
	return id, nil
}

// InsertCaptureBatch 创建采集批次。
func (r *TaskRepository) InsertCaptureBatch(ctx context.Context, tx pgx.Tx, tenantID int64, orgUnitID *int64, businessBatchID int64, batchNo, name, createdBy string) (int64, error) {
	const query = `
		INSERT INTO capture_batches (tenant_id, org_unit_id, business_batch_id, capture_batch_no, name, status, created_by)
		VALUES ($1, $2, $3, $4, $5, 'pending', NULLIF($6, ''))
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, orgUnitID, businessBatchID, batchNo, name, createdBy).Scan(&id); err != nil {
		return 0, fmt.Errorf("创建采集批次失败: %w", err)
	}
	return id, nil
}

// InsertCaptureBatchAsset 绑定批次的资产与契约版本（批次钉住版本，06 §十九）。
func (r *TaskRepository) InsertCaptureBatchAsset(ctx context.Context, tx pgx.Tx, captureBatchID, assetID, contractVersionID int64, required bool) error {
	const query = `
		INSERT INTO capture_batch_assets (capture_batch_id, asset_id, contract_version_id, required_for_qc)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (capture_batch_id, asset_id) DO NOTHING`
	if _, err := tx.Exec(ctx, query, captureBatchID, assetID, contractVersionID, required); err != nil {
		return fmt.Errorf("绑定批次资产失败: %w", err)
	}
	return nil
}

// InsertExecutionBatch 创建执行批次。
func (r *TaskRepository) InsertExecutionBatch(ctx context.Context, tx pgx.Tx, tenantID, captureBatchID, workflowVersionID int64, batchNo, name, createdBy string) (int64, error) {
	const query = `
		INSERT INTO execution_batches (tenant_id, capture_batch_id, workflow_version_id, batch_no, name, status, created_by)
		VALUES ($1, $2, $3, $4, $5, 'pending', NULLIF($6, ''))
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, captureBatchID, workflowVersionID, batchNo, name, createdBy).Scan(&id); err != nil {
		return 0, fmt.Errorf("创建执行批次失败: %w", err)
	}
	return id, nil
}

// InsertTaskRun 创建 run（pending）。
func (r *TaskRepository) InsertTaskRun(ctx context.Context, tx pgx.Tx, tenantID, executionBatchID, agentID int64, runNo, sourceSystem string) (int64, error) {
	const query = `
		INSERT INTO task_runs (tenant_id, execution_batch_id, agent_id, run_no, status, source_system)
		VALUES ($1, $2, $3, $4, 'pending', NULLIF($5, ''))
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, executionBatchID, agentID, runNo, sourceSystem).Scan(&id); err != nil {
		return 0, fmt.Errorf("创建 run 失败: %w", err)
	}
	return id, nil
}

// LinkBatchRun 把 run 回填到业务批次（幂等键查回时可直接取 run_id）。
func (r *TaskRepository) LinkBatchRun(ctx context.Context, tx pgx.Tx, businessBatchID, runID int64) error {
	if _, err := tx.Exec(ctx, `UPDATE business_batches SET task_run_id = $2, updated_at = NOW() WHERE id = $1`, businessBatchID, runID); err != nil {
		return fmt.Errorf("回填业务批次 run 失败: %w", err)
	}
	return nil
}

// InsertTaskItem 入队单条任务。
func (r *TaskRepository) InsertTaskItem(ctx context.Context, tx pgx.Tx, item entity.TaskQueueItem) (int64, error) {
	const query = `
		INSERT INTO task_queue (
			tenant_id, org_unit_id, capture_batch_id, workflow_code, workflow_version, task_run_id,
			payload, source_file_id, source_row_number, task_name, status, priority, max_attempts
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, ''), 'pending', $11, $12)
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, item.TenantID, nil, item.CaptureBatchID, item.WorkflowCode,
		item.WorkflowVersion, item.TaskRunID, item.Payload, nil, item.SourceRowNumber, item.TaskName,
		item.Priority, item.MaxAttempts).Scan(&id); err != nil {
		return 0, fmt.Errorf("任务入队失败: %w", err)
	}
	return id, nil
}

// ClaimTask 原子领取一条任务（14 §4.4 / 18 §4.1 的 SQL 契约）。
//
// run 隔离 + attempt 自增 + SKIP LOCKED 在同一语句完成；
// lease 过期任务不在此回收（由 ConvergenceExecutor 统一处置，避免双写）。
func (r *TaskRepository) ClaimTask(ctx context.Context, tx pgx.Tx, tenantID, runID, captureBatchID, agentID int64, workflowCode string, leaseTTL time.Duration) (*entity.TaskQueueItem, error) {
	const query = `
		UPDATE task_queue
		SET status = 'leased',
		    attempt_count = attempt_count + 1,
		    lease_token = $1,
		    lease_agent_id = $2,
		    lease_run_id = $3,
		    lease_expires_at = NOW() + $4::interval,
		    updated_at = NOW()
		WHERE id = (
		    SELECT id FROM task_queue
		    WHERE tenant_id = $5
		      AND capture_batch_id = $6
		      AND workflow_code = $7
		      AND task_run_id = $3
		      AND status = 'pending'
		    ORDER BY priority DESC, id ASC
		    LIMIT 1
		    FOR UPDATE SKIP LOCKED
		)
		RETURNING id, tenant_id, capture_batch_id, workflow_code, workflow_version, task_run_id,
		          payload, COALESCE(task_name, ''), status, attempt_count, max_attempts,
		          source_row_number, lease_token, lease_agent_id, lease_expires_at`
	var item entity.TaskQueueItem
	err := tx.QueryRow(ctx, query, uuid.NewString(), agentID, runID,
		fmt.Sprintf("%d seconds", int(leaseTTL.Seconds())), tenantID, captureBatchID, workflowCode).
		Scan(&item.ID, &item.TenantID, &item.CaptureBatchID, &item.WorkflowCode, &item.WorkflowVersion,
			&item.TaskRunID, &item.Payload, &item.TaskName, &item.Status, &item.AttemptCount, &item.MaxAttempts,
			&item.SourceRowNumber, &item.LeaseToken, &item.LeaseAgentID, &item.LeaseExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound // 空队列：上层返回 200 {"task": null}
	}
	if err != nil {
		return nil, fmt.Errorf("领取任务失败: %w", err)
	}
	return &item, nil
}

// FindTaskItem 按主键读取任务（提交结果时校验租约）。
func (r *TaskRepository) FindTaskItem(ctx context.Context, tx pgx.Tx, taskID int64) (*entity.TaskQueueItem, error) {
	const query = `
		SELECT id, tenant_id, capture_batch_id, workflow_code, workflow_version, task_run_id,
		       payload, COALESCE(task_name, ''), status, attempt_count, max_attempts,
		       source_row_number, lease_token, lease_agent_id, lease_expires_at
		FROM task_queue WHERE id = $1`
	var item entity.TaskQueueItem
	err := tx.QueryRow(ctx, query, taskID).Scan(&item.ID, &item.TenantID, &item.CaptureBatchID,
		&item.WorkflowCode, &item.WorkflowVersion, &item.TaskRunID, &item.Payload, &item.TaskName,
		&item.Status, &item.AttemptCount, &item.MaxAttempts, &item.SourceRowNumber,
		&item.LeaseToken, &item.LeaseAgentID, &item.LeaseExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询任务失败: %w", err)
	}
	return &item, nil
}

// InsertTaskResult 幂等写入任务结果（18 §4.2：ON CONFLICT 覆盖同 attempt）。
func (r *TaskRepository) InsertTaskResult(ctx context.Context, tx pgx.Tx, result entity.TaskResult) (int64, error) {
	const query = `
		INSERT INTO task_results (
			tenant_id, org_unit_id, capture_batch_id, queue_item_id, run_id, agent_id, attempt_no,
			is_final, outcome, execution_detail, error_code, error_message, artifact_ids,
			captured_record_refs, persist_source, started_at, finished_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NULLIF($11, ''), NULLIF($12, ''),
		          $13, $14, 'api', $15, NOW())
		ON CONFLICT (queue_item_id, attempt_no) DO UPDATE
		SET is_final = EXCLUDED.is_final,
		    outcome = EXCLUDED.outcome,
		    execution_detail = EXCLUDED.execution_detail,
		    error_message = EXCLUDED.error_message,
		    captured_record_refs = EXCLUDED.captured_record_refs,
		    finished_at = NOW()
		RETURNING id`
	var id int64
	err := tx.QueryRow(ctx, query, result.TenantID, result.OrgUnitID, result.CaptureBatchID, result.QueueItemID,
		result.RunID, result.AgentID, result.AttemptNo, result.IsFinal, result.Outcome,
		result.ExecutionDetail, result.ErrorCode, result.ErrorMessage, result.ArtifactIDs,
		result.CapturedRecordRefs, result.StartedAt).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("写入任务结果失败: %w", err)
	}
	return id, nil
}

// FindTaskResultByAttempt 查询某次尝试的已有结果（重复提交幂等短路，18 §4.2）。
func (r *TaskRepository) FindTaskResultByAttempt(ctx context.Context, tx pgx.Tx, queueItemID int64, attemptNo int) (int64, bool, error) {
	const query = `
		SELECT id, is_final FROM task_results
		WHERE queue_item_id = $1 AND attempt_no = $2`
	var (
		id      int64
		isFinal bool
	)
	err := tx.QueryRow(ctx, query, queueItemID, attemptNo).Scan(&id, &isFinal)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("查询任务结果失败: %w", err)
	}
	return id, isFinal, nil
}

// MarkTaskTerminal 把任务置为终态（succeeded/failed）。
func (r *TaskRepository) MarkTaskTerminal(ctx context.Context, tx pgx.Tx, taskID int64, status, errorMessage string) error {
	const query = `
		UPDATE task_queue
		SET status = $2::varchar, error_message = NULLIF($3, ''),
		    lease_token = NULL, lease_agent_id = NULL, lease_run_id = NULL, lease_expires_at = NULL,
		    updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, taskID, status, errorMessage); err != nil {
		return fmt.Errorf("更新任务状态失败: %w", err)
	}
	return nil
}

// RequeueTask 把任务置回 pending（未达 attempt 上限的失败重试，18 §4.2）。
func (r *TaskRepository) RequeueTask(ctx context.Context, tx pgx.Tx, taskID int64) error {
	const query = `
		UPDATE task_queue
		SET status = 'pending', lease_token = NULL, lease_agent_id = NULL,
		    lease_run_id = NULL, lease_expires_at = NULL, updated_at = NOW()
		WHERE id = $1 AND status IN ('leased', 'running')`
	if _, err := tx.Exec(ctx, query, taskID); err != nil {
		return fmt.Errorf("任务置回 pending 失败: %w", err)
	}
	return nil
}

// CountRunRemainingTasks 统计 run 下未终态任务数。
func (r *TaskRepository) CountRunRemainingTasks(ctx context.Context, tx pgx.Tx, runID int64) (remaining int, failed int, err error) {
	const query = `
		SELECT
		    COUNT(*) FILTER (WHERE status IN ('pending', 'leased', 'running')),
		    COUNT(*) FILTER (WHERE status = 'failed')
		FROM task_queue WHERE task_run_id = $1`
	if err := tx.QueryRow(ctx, query, runID).Scan(&remaining, &failed); err != nil {
		return 0, 0, fmt.Errorf("统计 run 任务失败: %w", err)
	}
	return remaining, failed, nil
}

// UpdateRunStatus 更新 run 状态与计数（幂等：终态后不再变更）。
func (r *TaskRepository) UpdateRunStatus(ctx context.Context, tx pgx.Tx, runID int64, status, errorMessage string, completedCount, failedCount int, note string) error {
	const query = `
		UPDATE task_runs
		SET status = $2::varchar,
		    error_message = COALESCE(NULLIF($3, ''), error_message),
		    completed_count = GREATEST(completed_count, $4),
		    failed_count = GREATEST(failed_count, $5),
		    convergence_note = COALESCE(NULLIF($6, ''), convergence_note),
		    accepted_at = CASE WHEN $2::text = 'accepted' THEN COALESCE(accepted_at, NOW()) ELSE accepted_at END,
		    started_at = CASE WHEN $2::text = 'running' THEN COALESCE(started_at, NOW()) ELSE started_at END,
		    completed_at = CASE WHEN $2::text IN ('completed', 'failed') THEN NOW() ELSE completed_at END,
		    updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, runID, status, errorMessage, completedCount, failedCount, note); err != nil {
		return fmt.Errorf("更新 run 状态失败: %w", err)
	}
	return nil
}

// FindRun 读取 run。
func (r *TaskRepository) FindRun(ctx context.Context, tx pgx.Tx, runID int64) (*entity.TaskRun, error) {
	const query = `
		SELECT id, tenant_id, execution_batch_id, agent_id, run_no, status,
		       COALESCE(source_system, ''), COALESCE(error_message, ''),
		       COALESCE(completed_count, 0), COALESCE(failed_count, 0),
		       accepted_at, started_at, completed_at, created_at, updated_at
		FROM task_runs WHERE id = $1`
	var run entity.TaskRun
	err := tx.QueryRow(ctx, query, runID).Scan(&run.ID, &run.TenantID, &run.ExecutionBatchID, &run.AgentID,
		&run.RunNo, &run.Status, &run.SourceSystem, &run.ErrorMessage, &run.CompletedCount, &run.FailedCount,
		&run.AcceptedAt, &run.StartedAt, &run.CompletedAt, &run.CreatedAt, &run.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询 run 失败: %w", err)
	}
	return &run, nil
}

// ListRuns 按租户列出 run（前端监控用）。
func (r *TaskRepository) ListRuns(ctx context.Context, tx pgx.Tx, tenantID int64, status string, page, pageSize int) ([]entity.TaskRun, int64, error) {
	const countQuery = `
		SELECT COUNT(*) FROM task_runs
		WHERE tenant_id = $1 AND ($2 = '' OR status = $2)`
	var total int64
	if err := tx.QueryRow(ctx, countQuery, tenantID, status).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计 run 失败: %w", err)
	}

	const query = `
		SELECT id, tenant_id, execution_batch_id, agent_id, run_no, status,
		       COALESCE(source_system, ''), COALESCE(error_message, ''),
		       COALESCE(completed_count, 0), COALESCE(failed_count, 0),
		       accepted_at, started_at, completed_at, created_at, updated_at
		FROM task_runs
		WHERE tenant_id = $1 AND ($2 = '' OR status = $2)
		ORDER BY id DESC
		LIMIT $3 OFFSET $4`
	rows, err := tx.Query(ctx, query, tenantID, status, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询 run 列表失败: %w", err)
	}
	defer rows.Close()

	runs := make([]entity.TaskRun, 0, pageSize)
	for rows.Next() {
		var run entity.TaskRun
		if err := rows.Scan(&run.ID, &run.TenantID, &run.ExecutionBatchID, &run.AgentID, &run.RunNo,
			&run.Status, &run.SourceSystem, &run.ErrorMessage, &run.CompletedCount, &run.FailedCount,
			&run.AcceptedAt, &run.StartedAt, &run.CompletedAt, &run.CreatedAt, &run.UpdatedAt); err != nil {
			return nil, 0, fmt.Errorf("扫描 run 失败: %w", err)
		}
		runs = append(runs, run)
	}
	return runs, total, rows.Err()
}

// InsertOutboxEvent 写入发件箱事件（与业务同事务，18 §6.2）。
func (r *TaskRepository) InsertOutboxEvent(ctx context.Context, tx pgx.Tx, aggregateType string, aggregateID int64, eventType string, payload any) error {
	const query = `
		INSERT INTO outbox_events (aggregate_type, aggregate_id, event_type, payload, status, next_retry_at)
		VALUES ($1, $2, $3, $4, 'pending', NOW())`
	if _, err := tx.Exec(ctx, query, aggregateType, aggregateID, eventType, payload); err != nil {
		return fmt.Errorf("写入发件箱事件失败: %w", err)
	}
	return nil
}

// FetchPendingOutbox 取待发送事件（SKIP LOCKED，多实例安全）。
func (r *TaskRepository) FetchPendingOutbox(ctx context.Context, tx pgx.Tx, limit int) ([]entity.OutboxEvent, error) {
	const query = `
		SELECT id, aggregate_type, aggregate_id, event_type, payload, status, COALESCE(retry_count, 0),
		       COALESCE(last_error, ''), published_at, next_retry_at, created_at
		FROM outbox_events
		WHERE status IN ('pending', 'failed')
		  AND (next_retry_at IS NULL OR next_retry_at <= NOW())
		-- 饥饿避免：pending（新事件）优先于 failed（重试事件）。
		-- 否则历史重试积压会占满 LIMIT，使新事件长期不被投递（18 §6.2）。
		ORDER BY (status = 'pending') DESC, id
		LIMIT $1
		FOR UPDATE SKIP LOCKED`
	rows, err := tx.Query(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("读取发件箱失败: %w", err)
	}
	defer rows.Close()

	events := make([]entity.OutboxEvent, 0, limit)
	for rows.Next() {
		var event entity.OutboxEvent
		if err := rows.Scan(&event.ID, &event.AggregateType, &event.AggregateID, &event.EventType,
			&event.Payload, &event.Status, &event.RetryCount, &event.LastError,
			&event.PublishedAt, &event.NextRetryAt, &event.CreatedAt); err != nil {
			return nil, fmt.Errorf("扫描发件箱失败: %w", err)
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

// MarkOutboxPublished 标记事件已发布。
func (r *TaskRepository) MarkOutboxPublished(ctx context.Context, tx pgx.Tx, eventID int64) error {
	const query = `
		UPDATE outbox_events
		SET status = 'published', published_at = NOW(), retry_count = retry_count + 1,
		    last_error = NULL, next_retry_at = NULL, updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, eventID); err != nil {
		return fmt.Errorf("标记发件箱已发布失败: %w", err)
	}
	return nil
}

// MarkOutboxFailed 记录发送失败并设置下次重试时间（指数退避）。
func (r *TaskRepository) MarkOutboxFailed(ctx context.Context, tx pgx.Tx, eventID int64, cause string, nextRetry time.Time, deadLetter bool) error {
	status := "failed"
	if deadLetter {
		status = "dead_letter"
	}
	const query = `
		UPDATE outbox_events
		SET status = $2, retry_count = retry_count + 1, last_error = $3, next_retry_at = $4, updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, eventID, status, cause, nextRetry); err != nil {
		return fmt.Errorf("标记发件箱失败状态失败: %w", err)
	}
	return nil
}

// RecoverExpiredLeases 回收过期租约（18 §3.1）：
//   - 未达 attempt 上限 → 置回 pending；
//   - 达到上限 → 置 failed（终态原因 attempt_exhausted）。
//
// 返回 (requeued, exhausted) 数量。
func (r *TaskRepository) RecoverExpiredLeases(ctx context.Context, tx pgx.Tx, limit int) (int, int, error) {
	const requeueQuery = `
		WITH expired AS (
		    SELECT id FROM task_queue
		    WHERE status IN ('leased', 'running')
		      AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW()
		      AND attempt_count < max_attempts
		    ORDER BY lease_expires_at
		    LIMIT $1
		    FOR UPDATE SKIP LOCKED
		)
		UPDATE task_queue q
		SET status = 'pending', lease_token = NULL, lease_agent_id = NULL,
		    lease_run_id = NULL, lease_expires_at = NULL, updated_at = NOW()
		FROM expired
		WHERE q.id = expired.id`
	requeuedTag, err := tx.Exec(ctx, requeueQuery, limit)
	if err != nil {
		return 0, 0, fmt.Errorf("回收过期租约（重派）失败: %w", err)
	}

	const exhaustQuery = `
		WITH expired AS (
		    SELECT id FROM task_queue
		    WHERE status IN ('leased', 'running')
		      AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW()
		      AND attempt_count >= max_attempts
		    ORDER BY lease_expires_at
		    LIMIT $1
		    FOR UPDATE SKIP LOCKED
		)
		UPDATE task_queue q
		SET status = 'failed', error_message = COALESCE(q.error_message, 'attempt_exhausted'),
		    lease_token = NULL, lease_agent_id = NULL, lease_run_id = NULL,
		    lease_expires_at = NULL, updated_at = NOW()
		FROM expired
		WHERE q.id = expired.id`
	exhaustedTag, err := tx.Exec(ctx, exhaustQuery, limit)
	if err != nil {
		return 0, 0, fmt.Errorf("回收过期租约（耗尽）失败: %w", err)
	}
	return int(requeuedTag.RowsAffected()), int(exhaustedTag.RowsAffected()), nil
}

// FailRunTasks 把 run 下未终态任务置为 failed（孤儿 run 收敛，18 §3.1）。
func (r *TaskRepository) FailRunTasks(ctx context.Context, tx pgx.Tx, runID int64, reason string) error {
	const query = `
		UPDATE task_queue
		SET status = 'failed', error_message = COALESCE(error_message, $2),
		    lease_token = NULL, lease_agent_id = NULL, lease_run_id = NULL,
		    lease_expires_at = NULL, updated_at = NOW()
		WHERE task_run_id = $1 AND status IN ('pending', 'leased', 'running')`
	if _, err := tx.Exec(ctx, query, runID, reason); err != nil {
		return fmt.Errorf("收敛 run 任务失败: %w", err)
	}
	return nil
}

// ListOrphanRuns 返回“运行中但无可存活 Agent”的 run（18 §3.1 convergeOrphanRuns）。
func (r *TaskRepository) ListOrphanRuns(ctx context.Context, tx pgx.Tx, limit int) ([]entity.TaskRun, error) {
	const query = `
		SELECT r.id, r.tenant_id, r.execution_batch_id, r.agent_id, r.run_no, r.status,
		       COALESCE(r.source_system, ''), COALESCE(r.error_message, ''),
		       COALESCE(r.completed_count, 0), COALESCE(r.failed_count, 0),
		       r.accepted_at, r.started_at, r.completed_at, r.created_at, r.updated_at
		FROM task_runs r
		JOIN agents a ON a.id = r.agent_id
		WHERE r.status IN ('accepted', 'running')
		  AND (a.status = 'offline' OR a.revoked_at IS NOT NULL)
		  AND EXISTS (SELECT 1 FROM task_queue q WHERE q.task_run_id = r.id AND q.status IN ('pending', 'leased', 'running'))
		ORDER BY r.id
		LIMIT $1`
	rows, err := tx.Query(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("查询孤儿 run 失败: %w", err)
	}
	defer rows.Close()

	runs := make([]entity.TaskRun, 0, limit)
	for rows.Next() {
		var run entity.TaskRun
		if err := rows.Scan(&run.ID, &run.TenantID, &run.ExecutionBatchID, &run.AgentID, &run.RunNo,
			&run.Status, &run.SourceSystem, &run.ErrorMessage, &run.CompletedCount, &run.FailedCount,
			&run.AcceptedAt, &run.StartedAt, &run.CompletedAt, &run.CreatedAt, &run.UpdatedAt); err != nil {
			return nil, fmt.Errorf("扫描孤儿 run 失败: %w", err)
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// ReassignRunTasks 把孤儿 run 的未终态任务改派给新 run（可重派路径）。
func (r *TaskRepository) ReassignRunTasks(ctx context.Context, tx pgx.Tx, fromRunID, toRunID int64) (int, error) {
	const query = `
		UPDATE task_queue
		SET task_run_id = $2, status = 'pending', lease_token = NULL, lease_agent_id = NULL,
		    lease_run_id = NULL, lease_expires_at = NULL, updated_at = NOW()
		WHERE task_run_id = $1 AND status IN ('pending', 'leased', 'running')`
	tag, err := tx.Exec(ctx, query, fromRunID, toRunID)
	if err != nil {
		return 0, fmt.Errorf("改派任务失败: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// ListFinalizableCaptureBatches 返回“所有 run 终态但批次未收尾”的采集批次（18 §3.2）。
func (r *TaskRepository) ListFinalizableCaptureBatches(ctx context.Context, tx pgx.Tx, limit int) ([]int64, error) {
	const query = `
		SELECT b.id
		FROM capture_batches b
		WHERE b.status IN ('pending', 'in_progress')
		  AND EXISTS (SELECT 1 FROM execution_batches e WHERE e.capture_batch_id = b.id)
		  AND NOT EXISTS (
		      SELECT 1 FROM execution_batches e
		      JOIN task_runs r ON r.execution_batch_id = e.id
		      WHERE e.capture_batch_id = b.id AND r.status NOT IN ('completed', 'failed')
		  )
		  AND NOT EXISTS (
		      SELECT 1 FROM task_queue q
		      WHERE q.capture_batch_id = b.id AND q.status IN ('pending', 'leased', 'running')
		  )
		ORDER BY b.id
		LIMIT $1`
	rows, err := tx.Query(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("查询待收尾批次失败: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("扫描批次 id 失败: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// FinalizeCaptureBatch 收尾采集批次（状态 + 计数 + 内容 hash 占位）。
func (r *TaskRepository) FinalizeCaptureBatch(ctx context.Context, tx pgx.Tx, captureBatchID int64, status string) error {
	const query = `
		UPDATE capture_batches
		SET status = $2::varchar,
		    capture_completed_at = CASE WHEN $2::text = 'capture_completed' THEN NOW() ELSE capture_completed_at END,
		    updated_at = NOW()
		WHERE id = $1 AND status IN ('pending', 'in_progress')`
	if _, err := tx.Exec(ctx, query, captureBatchID, status); err != nil {
		return fmt.Errorf("收尾采集批次失败: %w", err)
	}
	return nil
}

// UpdateCaptureBatchStatus 把批次置为进行中（dispatch 后）。
func (r *TaskRepository) UpdateCaptureBatchStatus(ctx context.Context, tx pgx.Tx, captureBatchID int64, status string) error {
	const query = `
		UPDATE capture_batches SET status = $2::varchar, started_at = COALESCE(started_at, NOW()), updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, captureBatchID, status); err != nil {
		return fmt.Errorf("更新采集批次状态失败: %w", err)
	}
	return nil
}

// UpdateExecutionBatchStatus 更新执行批次状态。
func (r *TaskRepository) UpdateExecutionBatchStatus(ctx context.Context, tx pgx.Tx, executionBatchID int64, status string) error {
	const query = `
		UPDATE execution_batches
		SET status = $2::varchar, started_at = COALESCE(started_at, NOW()),
		    completed_at = CASE WHEN $2::text IN ('completed', 'failed') THEN NOW() ELSE completed_at END,
		    updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, executionBatchID, status); err != nil {
		return fmt.Errorf("更新执行批次状态失败: %w", err)
	}
	return nil
}

// ListCaptureBatchAssets 返回批次绑定的资产与契约版本（capture 写入与字段核验的基准）。
func (r *TaskRepository) ListCaptureBatchAssets(ctx context.Context, tx pgx.Tx, captureBatchID int64) ([]CaptureBatchAsset, error) {
	const query = `
		SELECT cba.asset_id, cba.contract_version_id, da.code, da.name
		FROM capture_batch_assets cba
		JOIN data_assets da ON da.id = cba.asset_id
		WHERE cba.capture_batch_id = $1
		ORDER BY da.code`
	rows, err := tx.Query(ctx, query, captureBatchID)
	if err != nil {
		return nil, fmt.Errorf("查询批次资产失败: %w", err)
	}
	defer rows.Close()

	assets := make([]CaptureBatchAsset, 0, 4)
	for rows.Next() {
		var asset CaptureBatchAsset
		if err := rows.Scan(&asset.AssetID, &asset.ContractVersionID, &asset.AssetCode, &asset.AssetName); err != nil {
			return nil, fmt.Errorf("扫描批次资产失败: %w", err)
		}
		assets = append(assets, asset)
	}
	return assets, rows.Err()
}

// CaptureBatchAsset 是批次绑定的资产与契约版本。
type CaptureBatchAsset struct {
	AssetID           int64
	ContractVersionID int64
	AssetCode         string
	AssetName         string
}

// CountPendingTasks 统计 run 下的 pending 任务数（收尾检查用）。
func (r *TaskRepository) CountPendingTasks(ctx context.Context, tx pgx.Tx, runID int64) (int, error) {
	var count int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM task_queue WHERE task_run_id = $1 AND status IN ('pending','leased','running')`, runID).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计待办任务失败: %w", err)
	}
	return count, nil
}

// CloneRunForReassign 为改派创建新 run（同一 execution_batch 下的新 run）。
func (r *TaskRepository) CloneRunForReassign(ctx context.Context, tx pgx.Tx, source entity.TaskRun, agentID int64) (int64, error) {
	runNo := fmt.Sprintf("%s-r%d", source.RunNo, time.Now().Unix()%100000)
	const query = `
		INSERT INTO task_runs (tenant_id, execution_batch_id, agent_id, run_no, status, source_system)
		VALUES ($1, $2, $3, $4, 'pending', NULLIF($5, ''))
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, source.TenantID, source.ExecutionBatchID, agentID, runNo, source.SourceSystem).Scan(&id); err != nil {
		return 0, fmt.Errorf("创建改派 run 失败: %w", err)
	}
	return id, nil
}

// Ping 检查仓储可用（供巡检健康检查）。
func (r *TaskRepository) Ping(ctx context.Context, tx pgx.Tx) error {
	var one int
	return tx.QueryRow(ctx, `SELECT 1`).Scan(&one)
}

// WorkflowVersionView 是工作流版本读取视图（14 §4.1 下发前选择工作流；25 §3.2 下发页数据源）。
type WorkflowVersionView struct {
	WorkflowCode  string
	WorkflowName  string
	Version       string
	Status        string
	ExecutionMode string
	PublishedAt   *time.Time
}

// ListWorkflowVersions 列出工作流版本（可按状态/关键字过滤）。
//
// 说明：下发任务需要「已发布的工作流版本」，此前没有任何读取入口——Agent/前端都只能靠约定写死
// 编码（实测：M8 冒烟下发时只能猜 `capture_basic@1.0.0`，直接 404）。此处补齐只读查询。
func (r *TaskRepository) ListWorkflowVersions(ctx context.Context, tx pgx.Tx, status, keyword string,
	page, pageSize int) ([]WorkflowVersionView, int64, error) {
	const where = `
		WHERE ($1 = '' OR wv.status = $1)
		  AND ($2 = '' OR wd.code ILIKE '%' || $2 || '%' OR wd.name ILIKE '%' || $2 || '%')`

	var total int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM workflow_versions wv
		JOIN workflow_definitions wd ON wd.id = wv.workflow_definition_id`+where,
		status, keyword).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计工作流版本失败: %w", err)
	}

	rows, err := tx.Query(ctx, `
		SELECT wd.code, wd.name, wv.version, wv.status, COALESCE(wv.execution_mode, ''), wv.published_at
		FROM workflow_versions wv
		JOIN workflow_definitions wd ON wd.id = wv.workflow_definition_id`+where+`
		ORDER BY wv.id DESC LIMIT $3 OFFSET $4`, status, keyword, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询工作流版本失败: %w", err)
	}
	defer rows.Close()

	versions := make([]WorkflowVersionView, 0, pageSize)
	for rows.Next() {
		var version WorkflowVersionView
		if err := rows.Scan(&version.WorkflowCode, &version.WorkflowName, &version.Version,
			&version.Status, &version.ExecutionMode, &version.PublishedAt); err != nil {
			return nil, 0, fmt.Errorf("扫描工作流版本失败: %w", err)
		}
		versions = append(versions, version)
	}
	return versions, total, rows.Err()
}

// QueueSampleRow 是队列积压采样行（按批次聚合）。
type QueueSampleRow struct {
	CaptureBatchID int64
	Pending        int
	MaxAgeSeconds  float64
}

// SamplePendingQueue 采样待领取任务积压（按批次，积压多的在前，limit 控制标签基数）。
//
// 用途：24 §五 的 `task_pending_by_batch` / `task_pending_age` 指标——积压与等待龄是
// 10 号文档"队列堵塞"的主要可观测信号（SLO：积压龄 < 5min）。
func (r *TaskRepository) SamplePendingQueue(ctx context.Context, tx pgx.Tx, tenantID int64, limit int) ([]QueueSampleRow, int, float64, error) {
	const query = `
		SELECT capture_batch_id, COUNT(*) AS pending,
		       COALESCE(MAX(EXTRACT(EPOCH FROM (NOW() - created_at))), 0) AS max_age
		FROM task_queue
		WHERE status = 'pending' AND ($1 = 0 OR tenant_id = $1)
		GROUP BY capture_batch_id
		ORDER BY pending DESC, capture_batch_id
		LIMIT $2`
	rows, err := tx.Query(ctx, query, tenantID, limit)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("采样待领取队列失败: %w", err)
	}
	defer rows.Close()

	samples := make([]QueueSampleRow, 0, limit)
	for rows.Next() {
		var row QueueSampleRow
		if err := rows.Scan(&row.CaptureBatchID, &row.Pending, &row.MaxAgeSeconds); err != nil {
			return nil, 0, 0, fmt.Errorf("扫描队列采样失败: %w", err)
		}
		samples = append(samples, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, err
	}

	// 全局总量与全局最老等待（不受 limit 影响）。
	var total int
	var maxAge float64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(MAX(EXTRACT(EPOCH FROM (NOW() - created_at))), 0)
		FROM task_queue WHERE status = 'pending' AND ($1 = 0 OR tenant_id = $1)`, tenantID).
		Scan(&total, &maxAge); err != nil {
		return nil, 0, 0, fmt.Errorf("统计待领取队列失败: %w", err)
	}
	return samples, total, maxAge, nil
}

// OldestExpiredLeaseLag 返回当前过期租约中"最久已过期"的秒数（无过期租约返回 0）。
//
// 用于租约回收延迟指标：回收动作发生时，以该值近似"从过期到被回收"的延迟。
func (r *TaskRepository) OldestExpiredLeaseLag(ctx context.Context, tx pgx.Tx, tenantID int64) (float64, error) {
	var lag float64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(MAX(EXTRACT(EPOCH FROM (NOW() - lease_expires_at))), 0)
		FROM task_queue
		WHERE status IN ('leased', 'running')
		  AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW()
		  AND ($1 = 0 OR tenant_id = $1)`, tenantID).Scan(&lag); err != nil {
		return 0, fmt.Errorf("统计过期租约延迟失败: %w", err)
	}
	return lag, nil
}
