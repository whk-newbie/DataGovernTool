// 规则模板类别服务（25 §三；迁移 000022）。
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// ListQcTemplateCategories 列出模板类别（enabledOnly 供新建/编辑模板的下拉使用）。
func (s *QcConfigService) ListQcTemplateCategories(ctx context.Context, tenantID int64,
	enabledOnly bool) ([]repository.QcTemplateCategory, error) {
	var items []repository.QcTemplateCategory
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, err := s.config.ListQcTemplateCategories(ctx, tx, tenantID, enabledOnly)
		if err != nil {
			return err
		}
		items = list
		return nil
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询模板类别失败", err)
	}
	return items, nil
}

// SaveQcTemplateCategoryInput 新建/更新类别入参。
type SaveQcTemplateCategoryInput struct {
	TenantID    int64
	ID          int64 // 0=新建
	Code        string
	Name        string
	Description string
	SortOrder   int
	IsEnabled   bool
	Actor       Actor
}

// auditCategory 记录类别变更（新建/更新/删除）。
//
// 审计覆盖核查（2026-10-02）发现该服务此前未写审计：类别会被模板引用并影响筛选口径，
// 属"改了就影响他人"的配置，必须能追溯是谁改的（19 §4.3）。
func (s *QcConfigService) auditCategory(ctx context.Context, tenantID int64, actor Actor,
	action, code string, detail map[string]any) {
	if s.audit == nil {
		return
	}
	enc, _ := json.Marshal(detail)
	_ = s.audit.Record(ctx, repository.AuditEntry{
		TenantID: &tenantID, Username: actor.Username, Action: action,
		ResourceType: "qc_template_category", ResourceName: code, ActionResult: "success",
		RequestIP: actor.RequestIP, RequestUserAgent: actor.UserAgent, RequestPayload: enc,
	})
}

// SaveQcTemplateCategory 新建或更新类别。
//
// 校验口径：名称必填；新建时编码必填且租户内唯一（**编码不可改** —— 导入导出靠它稳定引用）。
func (s *QcConfigService) SaveQcTemplateCategory(ctx context.Context,
	input SaveQcTemplateCategoryInput) (*repository.QcTemplateCategory, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "类别名称必填")
	}
	var saved *repository.QcTemplateCategory
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		if input.ID > 0 {
			updated, err := s.config.UpdateQcTemplateCategory(ctx, tx, input.TenantID, input.ID,
				name, strings.TrimSpace(input.Description), input.SortOrder, input.IsEnabled)
			if err != nil {
				return err
			}
			saved = updated
			return nil
		}
		code := strings.ToUpper(strings.TrimSpace(input.Code))
		if code == "" {
			// 未填编码时自动生成 CAT###（与规则/模板编码同一套体验：能自动就别让用户填）
			generated, err := s.nextCategoryCode(ctx, tx, input.TenantID)
			if err != nil {
				return err
			}
			code = generated
		}
		created, err := s.config.CreateQcTemplateCategory(ctx, tx, repository.QcTemplateCategory{
			TenantID: input.TenantID, Code: code, Name: name,
			Description: strings.TrimSpace(input.Description), SortOrder: input.SortOrder,
			IsEnabled: input.IsEnabled, CreatedBy: input.Actor.Username,
		})
		if err != nil {
			return err
		}
		saved = created
		return nil
	})
	if err != nil {
		return nil, wrapCategoryError(err, "保存模板类别失败")
	}
	action := "qc_template_category.update"
	if input.ID == 0 {
		action = "qc_template_category.create"
	}
	s.auditCategory(ctx, input.TenantID, input.Actor, action, saved.Code,
		map[string]any{"name": saved.Name, "is_enabled": saved.IsEnabled})
	return saved, nil
}

// DeleteQcTemplateCategory 删除类别（被模板引用时拒绝，提示先停用）。
func (s *QcConfigService) DeleteQcTemplateCategory(ctx context.Context, tenantID, id int64,
	actor Actor) error {
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		return s.config.DeleteQcTemplateCategory(ctx, tx, tenantID, id)
	})
	if err != nil {
		return wrapCategoryError(err, "删除模板类别失败")
	}
	s.auditCategory(ctx, tenantID, actor, "qc_template_category.delete", strconv.FormatInt(id, 10), nil)
	return nil
}

// nextCategoryCode 生成下一个类别编码（CAT001 形式；同租户内取最大值 +1）。
func (s *QcConfigService) nextCategoryCode(ctx context.Context, tx pgx.Tx, tenantID int64) (string, error) {
	var maxSeq int
	const query = `
		SELECT COALESCE(MAX(NULLIF(regexp_replace(code, '^CAT', ''), '')::int), 0)
		FROM qc_template_categories
		WHERE tenant_id = $1 AND code ~ '^CAT[0-9]+$'`
	if err := tx.QueryRow(ctx, query, tenantID).Scan(&maxSeq); err != nil {
		return "", fmt.Errorf("生成类别编码失败: %w", err)
	}
	return fmt.Sprintf("CAT%03d", maxSeq+1), nil
}

// wrapCategoryError 把仓储错误翻译成业务语义（冲突/不存在给明确提示）。
func wrapCategoryError(err error, message string) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, repository.ErrConflict):
		return apperr.New(apperr.CodeCommonConflict,
			"类别编码已存在，或该类别仍被模板引用（请先停用或修改引用它的模板）")
	case errors.Is(err, repository.ErrNotFound):
		return apperr.New(apperr.CodeCommonNotFound, "类别不存在")
	}
	if code := apperr.CodeOf(err); code != apperr.CodeCommonInternal {
		return err
	}
	return apperr.Wrap(apperr.CodeCommonInternal, message, err)
}
