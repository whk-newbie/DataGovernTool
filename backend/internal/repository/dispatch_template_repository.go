// Package repository 的任务下发模板仓储（08 §六）。
//
// 表 `task_dispatch_templates`：把"常用下发配置"存成模板复用——
//   workflow_code           目标工作流
//   agent_execution_config  统一执行配置（process_count / task_timeout_seconds / max_retries，14 §4.1 R-4）
//   workflow_runtime_config 运行时配置（Agent 按 runtime_config_schema 消费）
//   data_source_type        数据源类型（文件/查询等）
//
// 租户隔离由 RLS 保证（tenant_isolation 策略）：调用方必须以租户范围开启事务。
package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// DispatchTemplate 是下发模板记录。
type DispatchTemplate struct {
	ID                    int64          `json:"template_id"`
	TenantID              int64          `json:"tenant_id"`
	TemplateName          string         `json:"template_name"`
	WorkflowCode          string         `json:"workflow_code"`
	AgentExecutionConfig  map[string]any `json:"agent_execution_config"`
	WorkflowRuntimeConfig map[string]any `json:"workflow_runtime_config"`
	DataSourceType        string         `json:"data_source_type,omitempty"`
	CreatedBy             string         `json:"created_by,omitempty"`
	CreatedAt             time.Time      `json:"created_at"`
	UpdatedAt             time.Time      `json:"updated_at"`
}

// DispatchTemplateRepository 提供下发模板 CRUD。
type DispatchTemplateRepository struct{}

// NewDispatchTemplateRepository 构造仓储。
func NewDispatchTemplateRepository() *DispatchTemplateRepository {
	return &DispatchTemplateRepository{}
}

const dispatchTemplateColumns = `
	id, tenant_id, template_name, workflow_code,
	COALESCE(agent_execution_config, '{}'::jsonb), COALESCE(workflow_runtime_config, '{}'::jsonb),
	COALESCE(data_source_type, ''), COALESCE(created_by, ''), created_at, updated_at`

// ListDispatchTemplates 按创建时间倒序列出模板（分页）。
func (r *DispatchTemplateRepository) ListDispatchTemplates(ctx context.Context, tx pgx.Tx, page, pageSize int) ([]DispatchTemplate, int64, error) {
	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM task_dispatch_templates`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计下发模板失败: %w", err)
	}
	const query = `SELECT ` + dispatchTemplateColumns + `
		FROM task_dispatch_templates
		ORDER BY created_at DESC, id DESC
		LIMIT $1 OFFSET $2`
	rows, err := tx.Query(ctx, query, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询下发模板失败: %w", err)
	}
	defer rows.Close()

	list := make([]DispatchTemplate, 0, pageSize)
	for rows.Next() {
		item, err := scanDispatchTemplate(rows)
		if err != nil {
			return nil, 0, err
		}
		list = append(list, *item)
	}
	return list, total, rows.Err()
}

// FindDispatchTemplate 按 id 读取模板。
func (r *DispatchTemplateRepository) FindDispatchTemplate(ctx context.Context, tx pgx.Tx, templateID int64) (*DispatchTemplate, error) {
	const query = `SELECT ` + dispatchTemplateColumns + ` FROM task_dispatch_templates WHERE id = $1`
	item, err := scanDispatchTemplate(tx.QueryRow(ctx, query, templateID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return item, nil
}

// FindDispatchTemplateByName 按名称读取模板（用于保存时给出"已存在"的可操作提示）。
func (r *DispatchTemplateRepository) FindDispatchTemplateByName(ctx context.Context, tx pgx.Tx, name string) (*DispatchTemplate, error) {
	const query = `SELECT ` + dispatchTemplateColumns + ` FROM task_dispatch_templates WHERE template_name = $1`
	item, err := scanDispatchTemplate(tx.QueryRow(ctx, query, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return item, nil
}

// InsertDispatchTemplate 新建模板（同名冲突返回 ErrConflict）。
func (r *DispatchTemplateRepository) InsertDispatchTemplate(ctx context.Context, tx pgx.Tx, item DispatchTemplate) (*DispatchTemplate, error) {
	execJSON, err := json.Marshal(item.AgentExecutionConfig)
	if err != nil {
		return nil, fmt.Errorf("序列化执行配置失败: %w", err)
	}
	runtimeJSON, err := json.Marshal(item.WorkflowRuntimeConfig)
	if err != nil {
		return nil, fmt.Errorf("序列化运行时配置失败: %w", err)
	}
	const query = `
		INSERT INTO task_dispatch_templates
			(tenant_id, template_name, workflow_code, agent_execution_config, workflow_runtime_config,
			 data_source_type, created_by)
		VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, NULLIF($6, ''), NULLIF($7, ''))
		RETURNING ` + dispatchTemplateColumns
	created, err := scanDispatchTemplate(tx.QueryRow(ctx, query, item.TenantID, item.TemplateName,
		item.WorkflowCode, string(execJSON), string(runtimeJSON), item.DataSourceType, item.CreatedBy))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("创建下发模板失败: %w", err)
	}
	return created, nil
}

// UpdateDispatchTemplate 更新模板（同名冲突返回 ErrConflict；不存在返回 ErrNotFound）。
func (r *DispatchTemplateRepository) UpdateDispatchTemplate(ctx context.Context, tx pgx.Tx, item DispatchTemplate) (*DispatchTemplate, error) {
	execJSON, err := json.Marshal(item.AgentExecutionConfig)
	if err != nil {
		return nil, fmt.Errorf("序列化执行配置失败: %w", err)
	}
	runtimeJSON, err := json.Marshal(item.WorkflowRuntimeConfig)
	if err != nil {
		return nil, fmt.Errorf("序列化运行时配置失败: %w", err)
	}
	const query = `
		UPDATE task_dispatch_templates
		SET template_name = $2, workflow_code = $3, agent_execution_config = $4::jsonb,
		    workflow_runtime_config = $5::jsonb, data_source_type = NULLIF($6, ''), updated_at = NOW()
		WHERE id = $1
		RETURNING ` + dispatchTemplateColumns
	updated, err := scanDispatchTemplate(tx.QueryRow(ctx, query, item.ID, item.TemplateName,
		item.WorkflowCode, string(execJSON), string(runtimeJSON), item.DataSourceType))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("更新下发模板失败: %w", err)
	}
	return updated, nil
}

// DeleteDispatchTemplate 删除模板（不存在返回 ErrNotFound）。
func (r *DispatchTemplateRepository) DeleteDispatchTemplate(ctx context.Context, tx pgx.Tx, templateID int64) error {
	tag, err := tx.Exec(ctx, `DELETE FROM task_dispatch_templates WHERE id = $1`, templateID)
	if err != nil {
		return fmt.Errorf("删除下发模板失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// scanDispatchTemplate 扫描一行模板。
func scanDispatchTemplate(row pgx.Row) (*DispatchTemplate, error) {
	var (
		item        DispatchTemplate
		execRaw     []byte
		runtimeRaw  []byte
		createdAt   time.Time
		updatedAt   time.Time
		dataSource  string
		createdBy   string
		tenantIDRaw int64
	)
	if err := row.Scan(&item.ID, &tenantIDRaw, &item.TemplateName, &item.WorkflowCode,
		&execRaw, &runtimeRaw, &dataSource, &createdBy, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	item.TenantID = tenantIDRaw
	item.DataSourceType = dataSource
	item.CreatedBy = createdBy
	item.CreatedAt = createdAt
	item.UpdatedAt = updatedAt
	if len(execRaw) > 0 {
		if err := json.Unmarshal(execRaw, &item.AgentExecutionConfig); err != nil {
			return nil, fmt.Errorf("解析执行配置失败: %w", err)
		}
	}
	if item.AgentExecutionConfig == nil {
		item.AgentExecutionConfig = map[string]any{}
	}
	if len(runtimeRaw) > 0 {
		if err := json.Unmarshal(runtimeRaw, &item.WorkflowRuntimeConfig); err != nil {
			return nil, fmt.Errorf("解析运行时配置失败: %w", err)
		}
	}
	if item.WorkflowRuntimeConfig == nil {
		item.WorkflowRuntimeConfig = map[string]any{}
	}
	return &item, nil
}
