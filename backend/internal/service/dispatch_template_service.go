// Package service 的任务下发模板服务（08 §六）。
//
// 定位：把"常用下发配置"（工作流 + 执行配置 + 运行时配置 + 数据源类型）保存为模板，
// 下发时一键复用，减少人工填错（14 §4.1 的下发请求体字段与模板字段一一对应）。
//
// 约束：
//   - 租户隔离：模板属租户私有（RLS + 显式租户校验），同名模板返回 409 并给出可操作提示；
//   - 执行配置做**数值范围校验**（与 dto 的 binding 同口径）：模板是复用件，
//     一旦存进越界值，后续每次下发都会踩坑，故在写入侧就拦住；
//   - 所有写操作落审计（动作 `tasks.template.*`），便于追责"谁改了模板"。
package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// DispatchTemplateService 提供下发模板 CRUD。
type DispatchTemplateService struct {
	pool  *pgxpool.Pool
	repo  *repository.DispatchTemplateRepository
	audit *AuditService
	log   *slog.Logger
}

// NewDispatchTemplateService 构造服务。
func NewDispatchTemplateService(pool *pgxpool.Pool, repo *repository.DispatchTemplateRepository,
	audit *AuditService, log *slog.Logger) *DispatchTemplateService {
	return &DispatchTemplateService{pool: pool, repo: repo, audit: audit, log: log}
}

// DispatchTemplateInput 是模板创建/更新入参。
type DispatchTemplateInput struct {
	TenantID              int64
	TemplateID            int64 // 更新时必填
	TemplateName          string
	WorkflowCode          string
	AgentExecutionConfig  map[string]any
	WorkflowRuntimeConfig map[string]any
	DataSourceType        string
	Actor                 Actor
}

// normalizePaging 兜底分页（与其它服务同口径）。
func normalizeDispatchPaging(page, pageSize *int) {
	if *page <= 0 {
		*page = 1
	}
	if *pageSize <= 0 {
		*pageSize = 20
	}
	if *pageSize > 200 {
		*pageSize = 200
	}
}

// ListDispatchTemplates 列出模板（分页）。
func (s *DispatchTemplateService) ListDispatchTemplates(ctx context.Context, tenantID int64, page, pageSize int) ([]repository.DispatchTemplate, int64, error) {
	if tenantID <= 0 {
		return nil, 0, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	normalizeDispatchPaging(&page, &pageSize)
	var (
		list  []repository.DispatchTemplate
		total int64
	)
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		items, count, err := s.repo.ListDispatchTemplates(ctx, tx, page, pageSize)
		if err != nil {
			return err
		}
		list, total = items, count
		return nil
	})
	if err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询下发模板失败", err)
	}
	return list, total, nil
}

// GetDispatchTemplate 读取单个模板。
func (s *DispatchTemplateService) GetDispatchTemplate(ctx context.Context, tenantID, templateID int64) (*repository.DispatchTemplate, error) {
	var found *repository.DispatchTemplate
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		item, err := s.repo.FindDispatchTemplate(ctx, tx, templateID)
		if err != nil {
			return err
		}
		found = item
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "下发模板不存在")
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询下发模板失败", err)
	}
	return found, nil
}

// CreateDispatchTemplate 新建模板。
func (s *DispatchTemplateService) CreateDispatchTemplate(ctx context.Context, input DispatchTemplateInput) (*repository.DispatchTemplate, error) {
	if err := validateDispatchTemplateInput(input); err != nil {
		return nil, err
	}
	var created *repository.DispatchTemplate
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		item, err := s.repo.InsertDispatchTemplate(ctx, tx, repository.DispatchTemplate{
			TenantID:              input.TenantID,
			TemplateName:          strings.TrimSpace(input.TemplateName),
			WorkflowCode:          strings.TrimSpace(input.WorkflowCode),
			AgentExecutionConfig:  input.AgentExecutionConfig,
			WorkflowRuntimeConfig: input.WorkflowRuntimeConfig,
			DataSourceType:        strings.TrimSpace(input.DataSourceType),
			CreatedBy:             input.Actor.Username,
		})
		if err != nil {
			return err
		}
		created = item
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrConflict) {
			return nil, apperr.Newf(apperr.CodeCommonConflict,
				"已存在同名下发模板 %q：请换个名称，或先编辑已有模板", strings.TrimSpace(input.TemplateName))
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "创建下发模板失败", err)
	}
	s.writeTemplateAudit(ctx, input, created.ID, "tasks.template.create", created.TemplateName)
	s.log.Info("下发模板已创建", slog.Int64("template_id", created.ID), slog.String("name", created.TemplateName))
	return created, nil
}

// UpdateDispatchTemplate 更新模板。
func (s *DispatchTemplateService) UpdateDispatchTemplate(ctx context.Context, input DispatchTemplateInput) (*repository.DispatchTemplate, error) {
	if input.TemplateID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少 template_id")
	}
	if err := validateDispatchTemplateInput(input); err != nil {
		return nil, err
	}
	var updated *repository.DispatchTemplate
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		item, err := s.repo.UpdateDispatchTemplate(ctx, tx, repository.DispatchTemplate{
			ID:                    input.TemplateID,
			TemplateName:          strings.TrimSpace(input.TemplateName),
			WorkflowCode:          strings.TrimSpace(input.WorkflowCode),
			AgentExecutionConfig:  input.AgentExecutionConfig,
			WorkflowRuntimeConfig: input.WorkflowRuntimeConfig,
			DataSourceType:        strings.TrimSpace(input.DataSourceType),
		})
		if err != nil {
			return err
		}
		updated = item
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrNotFound):
			return nil, apperr.New(apperr.CodeCommonNotFound, "下发模板不存在")
		case errors.Is(err, repository.ErrConflict):
			return nil, apperr.Newf(apperr.CodeCommonConflict,
				"已存在同名下发模板 %q：请换个名称", strings.TrimSpace(input.TemplateName))
		default:
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "更新下发模板失败", err)
		}
	}
	s.writeTemplateAudit(ctx, input, updated.ID, "tasks.template.update", updated.TemplateName)
	return updated, nil
}

// DeleteDispatchTemplate 删除模板。
func (s *DispatchTemplateService) DeleteDispatchTemplate(ctx context.Context, tenantID, templateID int64, actor Actor) error {
	if tenantID <= 0 || templateID <= 0 {
		return apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文或 template_id")
	}
	var name string
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		item, err := s.repo.FindDispatchTemplate(ctx, tx, templateID)
		if err != nil {
			return err
		}
		name = item.TemplateName
		return s.repo.DeleteDispatchTemplate(ctx, tx, templateID)
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return apperr.New(apperr.CodeCommonNotFound, "下发模板不存在")
		}
		return apperr.Wrap(apperr.CodeCommonInternal, "删除下发模板失败", err)
	}
	s.writeTemplateAudit(ctx, DispatchTemplateInput{TenantID: tenantID, Actor: actor}, templateID,
		"tasks.template.delete", name)
	return nil
}

// validateDispatchTemplateInput 校验模板入参（与 dto binding 同口径，写入侧再拦一次）。
func validateDispatchTemplateInput(input DispatchTemplateInput) error {
	if input.TenantID <= 0 {
		return apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	if strings.TrimSpace(input.TemplateName) == "" {
		return apperr.New(apperr.CodeCommonInvalidArgument, "模板名称必填")
	}
	if len([]rune(input.TemplateName)) > 200 {
		return apperr.New(apperr.CodeCommonInvalidArgument, "模板名称过长（≤200 字符）")
	}
	if strings.TrimSpace(input.WorkflowCode) == "" {
		return apperr.New(apperr.CodeCommonInvalidArgument, "目标工作流必填")
	}
	config := input.AgentExecutionConfig
	if len(config) == 0 {
		return apperr.New(apperr.CodeCommonInvalidArgument, "执行配置必填（process_count/task_timeout_seconds）")
	}
	processCount, ok := numberValue(config["process_count"])
	if !ok || processCount < 1 || processCount > 32 {
		return apperr.New(apperr.CodeCommonInvalidArgument, "process_count 需为 1~32 的整数（14 §4.1 R-4）")
	}
	timeout, ok := numberValue(config["task_timeout_seconds"])
	if !ok || timeout < 30 {
		return apperr.New(apperr.CodeCommonInvalidArgument, "task_timeout_seconds 需 ≥30（14 §4.1 R-4）")
	}
	if raw, exists := config["max_retries"]; exists {
		retries, ok := numberValue(raw)
		if !ok || retries < 0 || retries > 10 {
			return apperr.New(apperr.CodeCommonInvalidArgument, "max_retries 需为 0~10 的整数")
		}
	}
	return nil
}

// numberValue 把 JSON 解出的数值（float64/json.Number/整型）统一成 float64。
func numberValue(raw any) (float64, bool) {
	switch typed := raw.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		value, err := typed.Float64()
		return value, err == nil
	default:
		return 0, false
	}
}

// writeTemplateAudit 写模板操作审计（11 §4.4）。
func (s *DispatchTemplateService) writeTemplateAudit(ctx context.Context, input DispatchTemplateInput,
	templateID int64, action, resourceName string) {
	if s.audit == nil {
		return
	}
	tenantID := input.TenantID
	userID := input.Actor.UserID
	s.audit.RecordAsync(ctx, repository.AuditEntry{
		TenantID: &tenantID, UserID: &userID, Username: input.Actor.Username, Action: action,
		ResourceType: "task_dispatch_template", ResourceID: &templateID, ResourceName: resourceName,
		ActionResult: "success", RequestIP: input.Actor.RequestIP, RequestUserAgent: input.Actor.UserAgent,
		TraceID: input.Actor.TraceID,
	})
}
