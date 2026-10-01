// Package service 的质控配置"可新增"写路径（21 §二/§三；参考实现经验）。
//
// 背景：此前质控规则/规则组/规则模板**只能靠规则包导入产生**（后端无创建接口、前端三页只读），
// 业务方无法在界面上新增。本服务补齐"新建 → 编辑草稿 → 发布"的完整可编辑闭环。
//
// 参考实现（RPA_web_manage_template/qc_rules）中值得吸收的经验：
//  1. **规则组是字段级**的：一个字段一个组、组内 AND/OR、组级扣分与统一失败提示
//     （我们补了 `target_field_code`，见迁移 000016）；
//  2. **业务编号由服务端生成**（参考实现 `G0001`/自动 rule_id）：前端不必也不该编编号，
//     避免人工编号冲突与不可读；本服务按 前缀+租户内最大序号 生成（R/C 前缀见下）；
//  3. **模板可锁定**（`is_locked`）：已上线模板防误改，写入侧硬拦而不是只靠权限点；
//  4. **模板可复制**（duplicate）：新域上线时"复制一套改改"是最常用的操作，
//     参考实现专门提供了 duplicate + 子模板组合（一层）；
//  5. **校验前置且具体**：名称唯一、类型/严重度枚举、参数与类型匹配、成员必须存在且**同租户**。
//
// 与参考实现的有意差异：我们保留**版本化 + draft/published 不可变**模型（21 §二），
// 参考实现是"行内直接改"。因此本服务只允许编辑 `draft`，发布后的修改必须走新版本。
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// 业务编号前缀（服务端生成，便于跨对象识别）。
const (
	qcRuleCodePrefix      = "R"
	qcRuleGroupCodePrefix = "G"
	qcTemplateCodePrefix  = "T"
	qcDefaultVersion      = "1.0"
	qcMaxCodeGenRetries   = 3
)

// QcConfigEditService 提供质控配置的新建/编辑/成员/复制能力。
type QcConfigEditService struct {
	pool   *pgxpool.Pool
	config *repository.QcConfigRepository
	// changes 复用既有对象变更日志（11 §4.5）：谁把规则组从 1 条改成 3 条也要可追溯。
	changes *QcConfigService
	log     *slog.Logger
}

// NewQcConfigEditService 构造服务。
func NewQcConfigEditService(pool *pgxpool.Pool, configRepo *repository.QcConfigRepository,
	changes *QcConfigService, log *slog.Logger) *QcConfigEditService {
	return &QcConfigEditService{pool: pool, config: configRepo, changes: changes, log: log}
}

// CreateRuleInput 是新建规则入参。
type CreateRuleInput struct {
	TenantID             int64
	RuleCode             string // 可空：为空则服务端生成 R0001 形式编号
	RuleName             string
	RuleType             string
	TargetFieldCode      string
	RuleConfig           map[string]any
	ErrorMessageTemplate string
	Severity             string
	Category             string
	ScoreDeduction       float64
	RemediationStrategy  string
	Actor                Actor
}

// CreateRule 新建规则草稿（参考实现：编号服务端生成 + 校验前置）。
func (s *QcConfigEditService) CreateRule(ctx context.Context, input CreateRuleInput) (*repository.RuleVersionView, error) {
	name := strings.TrimSpace(input.RuleName)
	if name == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "规则名不能为空")
	}
	ruleType, err := normalizeRuleType(input.RuleType)
	if err != nil {
		return nil, err
	}
	severity, err := normalizeSeverity(input.Severity)
	if err != nil {
		return nil, err
	}
	if input.ScoreDeduction < 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "扣分不能为负")
	}
	if len(input.RuleConfig) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument,
			"规则参数不能为空：不同规则类型需要不同参数（如 regex 需 pattern、range 需 min/max）")
	}

	var created *repository.RuleVersionView
	err = database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		item, err := s.insertWithGeneratedCode(ctx, tx, input.TenantID, input.RuleCode,
			qcRuleCodePrefix, "qc_rule_versions", "rule_code", func(code string) (any, error) {
				return s.config.InsertRuleVersion(ctx, tx, repository.QcRuleDraft{
					TenantID: input.TenantID, RuleCode: code, RuleName: name, Version: qcDefaultVersion,
					RuleType: ruleType, TargetFieldCode: strings.TrimSpace(input.TargetFieldCode),
					RuleConfig: input.RuleConfig, ErrorMessageTemplate: input.ErrorMessageTemplate,
					Severity: severity, Category: input.Category, ScoreDeduction: input.ScoreDeduction,
					RemediationStrategy: input.RemediationStrategy, UpdatedBy: input.Actor.Username,
				})
			})
		if err != nil {
			return err
		}
		created = item.(*repository.RuleVersionView)
		return s.writeChange(ctx, tx, input.TenantID, "qc_rule", item, input.Actor, "create")
	})
	if err != nil {
		return nil, wrapQcEditError(err, "新建规则失败")
	}
	s.log.Info("质控规则已新建", slog.String("rule_code", created.RuleCode),
		slog.String("by", input.Actor.Username))
	return created, nil
}

// UpdateRuleInput 是编辑规则草稿入参。
type UpdateRuleInput struct {
	TenantID             int64
	RuleVersionID        int64
	RuleName             string
	RuleType             string
	TargetFieldCode      string
	RuleConfig           map[string]any
	ErrorMessageTemplate string
	Severity             string
	Category             string
	ScoreDeduction       float64
	RemediationStrategy  string
	Actor                Actor
}

// UpdateRule 编辑规则草稿（仅 draft；已发布需新版本，21 §二 C-1）。
func (s *QcConfigEditService) UpdateRule(ctx context.Context, input UpdateRuleInput) (*repository.RuleVersionView, error) {
	if input.RuleVersionID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "rule_version_id 必填")
	}
	if strings.TrimSpace(input.RuleName) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "规则名不能为空")
	}
	ruleType, err := normalizeRuleType(input.RuleType)
	if err != nil {
		return nil, err
	}
	severity, err := normalizeSeverity(input.Severity)
	if err != nil {
		return nil, err
	}

	var updated *repository.RuleVersionView
	err = database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		before, err := s.config.FindRuleVersion(ctx, tx, input.TenantID, input.RuleVersionID)
		if err != nil {
			return err
		}
		if before.Status != "draft" {
			return apperr.Newf(apperr.CodeCommonConflict,
				"已发布/停用版本不可编辑（当前 %s）：请基于新版本修改（21 §二 C-1）", before.Status)
		}
		item, err := s.config.UpdateRuleDraft(ctx, tx, input.RuleVersionID, repository.QcRuleDraft{
			TenantID: input.TenantID, RuleName: input.RuleName, RuleType: ruleType,
			TargetFieldCode: input.TargetFieldCode, RuleConfig: input.RuleConfig,
			ErrorMessageTemplate: input.ErrorMessageTemplate, Severity: severity,
			Category: input.Category, ScoreDeduction: input.ScoreDeduction,
			RemediationStrategy: input.RemediationStrategy, UpdatedBy: input.Actor.Username,
		})
		if err != nil {
			return err
		}
		updated = item
		return s.writeChangeWithBefore(ctx, tx, input.TenantID, "qc_rule", before, item, input.Actor, "update")
	})
	if err != nil {
		return nil, wrapQcEditError(err, "编辑规则失败")
	}
	return updated, nil
}

// DeleteRule 删除规则草稿（已发布只能停用）。
func (s *QcConfigEditService) DeleteRule(ctx context.Context, tenantID, ruleVersionID int64, actor Actor) error {
	return s.deleteDraft(ctx, tenantID, ruleVersionID, actor, "qc_rule", "规则",
		func(tx pgx.Tx) (string, string, error) {
			view, err := s.config.FindRuleVersion(ctx, tx, tenantID, ruleVersionID)
			if err != nil {
				return "", "", err
			}
			return view.RuleCode, view.RuleName, nil
		},
		func(tx pgx.Tx) error { return s.config.DeleteRuleDraft(ctx, tx, tenantID, ruleVersionID) })
}

// CreateRuleGroupInput 是新建规则组入参。
type CreateRuleGroupInput struct {
	TenantID            int64
	GroupCode           string
	GroupName           string
	LogicOperator       string
	TargetFieldCode     string
	GroupScoreDeduction float64
	Actor               Actor
}

// CreateRuleGroup 新建规则组草稿（字段级规则组：建议填 target_field_code）。
func (s *QcConfigEditService) CreateRuleGroup(ctx context.Context, input CreateRuleGroupInput) (*repository.RuleGroupVersionView, error) {
	name := strings.TrimSpace(input.GroupName)
	if name == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "规则组名称不能为空")
	}
	logic, err := normalizeLogic(input.LogicOperator)
	if err != nil {
		return nil, err
	}
	if input.GroupScoreDeduction < 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "组扣分不能为负")
	}

	var created *repository.RuleGroupVersionView
	err = database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		item, err := s.insertWithGeneratedCode(ctx, tx, input.TenantID, input.GroupCode,
			qcRuleGroupCodePrefix, "qc_rule_group_versions", "group_code", func(code string) (any, error) {
				return s.config.InsertRuleGroupVersion(ctx, tx, repository.QcRuleGroupDraft{
					TenantID: input.TenantID, GroupCode: code, GroupName: name, Version: qcDefaultVersion,
					LogicOperator: logic, TargetFieldCode: strings.TrimSpace(input.TargetFieldCode),
					GroupScoreDeduction: input.GroupScoreDeduction, UpdatedBy: input.Actor.Username,
				})
			})
		if err != nil {
			return err
		}
		created = item.(*repository.RuleGroupVersionView)
		return s.writeChange(ctx, tx, input.TenantID, "qc_rule_group", item, input.Actor, "create")
	})
	if err != nil {
		return nil, wrapQcEditError(err, "新建规则组失败")
	}
	s.log.Info("规则组已新建", slog.String("group_code", created.GroupCode), slog.String("by", input.Actor.Username))
	return created, nil
}

// UpdateRuleGroupInput 是编辑规则组草稿入参。
type UpdateRuleGroupInput struct {
	TenantID            int64
	GroupVersionID      int64
	GroupName           string
	LogicOperator       string
	TargetFieldCode     string
	GroupScoreDeduction float64
	Actor               Actor
}

// UpdateRuleGroup 编辑规则组草稿（仅 draft）。
func (s *QcConfigEditService) UpdateRuleGroup(ctx context.Context, input UpdateRuleGroupInput) (*repository.RuleGroupVersionView, error) {
	if input.GroupVersionID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "group_version_id 必填")
	}
	if strings.TrimSpace(input.GroupName) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "规则组名称不能为空")
	}
	logic, err := normalizeLogic(input.LogicOperator)
	if err != nil {
		return nil, err
	}

	var updated *repository.RuleGroupVersionView
	err = database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		before, err := s.config.FindRuleGroupVersionTx(ctx, tx, input.TenantID, input.GroupVersionID)
		if err != nil {
			return err
		}
		if before.Status != "draft" {
			return apperr.Newf(apperr.CodeCommonConflict, "已发布规则组不可编辑（当前 %s）", before.Status)
		}
		item, err := s.config.UpdateRuleGroupDraft(ctx, tx, input.GroupVersionID, repository.QcRuleGroupDraft{
			TenantID: input.TenantID, GroupName: input.GroupName, LogicOperator: logic,
			TargetFieldCode:     strings.TrimSpace(input.TargetFieldCode),
			GroupScoreDeduction: input.GroupScoreDeduction, UpdatedBy: input.Actor.Username,
		})
		if err != nil {
			return err
		}
		updated = item
		return s.writeChangeWithBefore(ctx, tx, input.TenantID, "qc_rule_group", before, item, input.Actor, "update")
	})
	if err != nil {
		return nil, wrapQcEditError(err, "编辑规则组失败")
	}
	return updated, nil
}

// DeleteRuleGroup 删除规则组草稿。
func (s *QcConfigEditService) DeleteRuleGroup(ctx context.Context, tenantID, groupVersionID int64, actor Actor) error {
	return s.deleteDraft(ctx, tenantID, groupVersionID, actor, "qc_rule_group", "规则组",
		func(tx pgx.Tx) (string, string, error) {
			view, err := s.config.FindRuleGroupVersionTx(ctx, tx, tenantID, groupVersionID)
			if err != nil {
				return "", "", err
			}
			return view.GroupCode, view.GroupName, nil
		},
		func(tx pgx.Tx) error { return s.config.DeleteRuleGroupDraft(ctx, tx, tenantID, groupVersionID) })
}

// AddRuleGroupMember 把规则加入规则组（校验同租户 + 组为 draft）。
func (s *QcConfigEditService) AddRuleGroupMember(ctx context.Context, tenantID, groupVersionID, ruleVersionID int64,
	order int, actor Actor) error {
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		group, err := s.config.FindRuleGroupVersionTx(ctx, tx, tenantID, groupVersionID)
		if err != nil {
			return err
		}
		if group.Status != "draft" {
			return apperr.Newf(apperr.CodeCommonConflict, "已发布规则组不可增删成员（当前 %s）", group.Status)
		}
		if _, err := s.config.FindRuleVersionStatusTx(ctx, tx, tenantID, ruleVersionID); err != nil {
			return err
		}
		return s.config.AddRuleGroupMember(ctx, tx, groupVersionID, ruleVersionID, order)
	})
	if err != nil {
		return wrapQcEditError(err, "加入规则组成员失败")
	}
	return nil
}

// RemoveRuleGroupMember 从规则组移除规则。
func (s *QcConfigEditService) RemoveRuleGroupMember(ctx context.Context, tenantID, groupVersionID, ruleVersionID int64, actor Actor) error {
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		group, err := s.config.FindRuleGroupVersionTx(ctx, tx, tenantID, groupVersionID)
		if err != nil {
			return err
		}
		if group.Status != "draft" {
			return apperr.Newf(apperr.CodeCommonConflict, "已发布规则组不可增删成员（当前 %s）", group.Status)
		}
		return s.config.RemoveRuleGroupMember(ctx, tx, groupVersionID, ruleVersionID)
	})
	if err != nil {
		return wrapQcEditError(err, "移除规则组成员失败")
	}
	return nil
}

// CreateTemplateInput 是新建模板入参。
type CreateTemplateInput struct {
	TenantID     int64
	TemplateCode string
	TemplateName string
	Category     string
	Description  string
	Actor        Actor
}

// CreateTemplate 新建模板草稿。
func (s *QcConfigEditService) CreateTemplate(ctx context.Context, input CreateTemplateInput) (*repository.TemplateVersionView, error) {
	name := strings.TrimSpace(input.TemplateName)
	if name == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "模板名称不能为空")
	}
	var created *repository.TemplateVersionView
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		item, err := s.insertWithGeneratedCode(ctx, tx, input.TenantID, input.TemplateCode,
			qcTemplateCodePrefix, "qc_template_versions", "template_code", func(code string) (any, error) {
				return s.config.InsertTemplateVersion(ctx, tx, repository.QcTemplateDraft{
					TenantID: input.TenantID, TemplateCode: code, TemplateName: name,
					Version: qcDefaultVersion, Category: input.Category, Description: input.Description,
					UpdatedBy: input.Actor.Username,
				})
			})
		if err != nil {
			return err
		}
		created = item.(*repository.TemplateVersionView)
		return s.writeChange(ctx, tx, input.TenantID, "qc_template", item, input.Actor, "create")
	})
	if err != nil {
		return nil, wrapQcEditError(err, "新建模板失败")
	}
	s.log.Info("规则模板已新建", slog.String("template_code", created.TemplateCode))
	return created, nil
}

// UpdateTemplateInput 是编辑模板草稿入参。
type UpdateTemplateInput struct {
	TenantID          int64
	TemplateVersionID int64
	TemplateName      string
	Category          string
	Description       string
	Actor             Actor
}

// UpdateTemplate 编辑模板草稿（锁定或非 draft 拒绝）。
func (s *QcConfigEditService) UpdateTemplate(ctx context.Context, input UpdateTemplateInput) (*repository.TemplateVersionView, error) {
	if input.TemplateVersionID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "template_version_id 必填")
	}
	if strings.TrimSpace(input.TemplateName) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "模板名称不能为空")
	}
	var updated *repository.TemplateVersionView
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		before, err := s.config.FindTemplateVersionTx(ctx, tx, input.TenantID, input.TemplateVersionID)
		if err != nil {
			return err
		}
		if before.IsLocked {
			return apperr.New(apperr.CodeCommonConflict, "模板已锁定，请先解锁再编辑（参考实现 is_locked 经验）")
		}
		if before.Status != "draft" {
			return apperr.Newf(apperr.CodeCommonConflict, "已发布模板不可编辑（当前 %s）", before.Status)
		}
		item, err := s.config.UpdateTemplateDraft(ctx, tx, input.TemplateVersionID, repository.QcTemplateDraft{
			TenantID: input.TenantID, TemplateName: input.TemplateName, Category: input.Category,
			Description: input.Description, UpdatedBy: input.Actor.Username,
		})
		if err != nil {
			return err
		}
		updated = item
		return s.writeChangeWithBefore(ctx, tx, input.TenantID, "qc_template", before, item, input.Actor, "update")
	})
	if err != nil {
		return nil, wrapQcEditError(err, "编辑模板失败")
	}
	return updated, nil
}

// SetTemplateLock 锁定/解锁模板（锁定后在用模板不会被误改）。
func (s *QcConfigEditService) SetTemplateLock(ctx context.Context, tenantID, templateVersionID int64,
	locked bool, actor Actor) (*repository.TemplateVersionView, error) {
	var updated *repository.TemplateVersionView
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		item, err := s.config.SetTemplateLocked(ctx, tx, tenantID, templateVersionID, locked)
		if err != nil {
			return err
		}
		updated = item
		action := "unlock"
		if locked {
			action = "lock"
		}
		return s.writeChange(ctx, tx, tenantID, "qc_template", item, actor, action)
	})
	if err != nil {
		return nil, wrapQcEditError(err, "设置模板锁定状态失败")
	}
	return updated, nil
}

// DeleteTemplate 删除模板草稿（锁定或已发布拒绝）。
func (s *QcConfigEditService) DeleteTemplate(ctx context.Context, tenantID, templateVersionID int64, actor Actor) error {
	return database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		before, err := s.config.FindTemplateVersionTx(ctx, tx, tenantID, templateVersionID)
		if err != nil {
			return err
		}
		if before.IsLocked {
			return apperr.New(apperr.CodeCommonConflict, "模板已锁定，请先解锁再删除")
		}
		if before.Status != "draft" {
			return apperr.Newf(apperr.CodeCommonConflict, "已发布模板不可删除（请改用停用，21 §二）")
		}
		if err := s.config.DeleteTemplateDraft(ctx, tx, tenantID, templateVersionID); err != nil {
			return err
		}
		return s.changes.WriteQcObjectChange(ctx, tx, QcChangeEntry{
			TenantID: tenantID, ObjType: "qc_template", ObjVersionID: before.ID,
			ObjCode: before.TemplateCode, ObjName: before.TemplateName,
			Action: "delete", AfterSnapshot: map[string]any{"id": before.ID}, Source: "manual",
		})
	})
}

// AddTemplateMember 把规则或规则组加入模板（二选一；锁定/非 draft 拒绝）。
func (s *QcConfigEditService) AddTemplateMember(ctx context.Context, tenantID, templateVersionID int64,
	ruleVersionID, groupVersionID *int64, order int, actor Actor) error {
	if (ruleVersionID == nil) == (groupVersionID == nil) {
		return apperr.New(apperr.CodeCommonInvalidArgument, "成员二选一：要么是规则，要么是规则组")
	}
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		template, err := s.config.FindTemplateVersionTx(ctx, tx, tenantID, templateVersionID)
		if err != nil {
			return err
		}
		if template.IsLocked {
			return apperr.New(apperr.CodeCommonConflict, "模板已锁定，不可增删成员")
		}
		if template.Status != "draft" {
			return apperr.Newf(apperr.CodeCommonConflict, "已发布模板不可增删成员（当前 %s）", template.Status)
		}
		if ruleVersionID != nil {
			if _, err := s.config.FindRuleVersionStatusTx(ctx, tx, tenantID, *ruleVersionID); err != nil {
				return err
			}
		}
		if groupVersionID != nil {
			if _, err := s.config.FindRuleGroupVersionTx(ctx, tx, tenantID, *groupVersionID); err != nil {
				return err
			}
		}
		if err := s.config.AddTemplateMember(ctx, tx, templateVersionID, repository.TemplateMember{
			RuleVersionID: ruleVersionID, RuleGroupVersionID: groupVersionID,
			RuleOrder: order, IsEnabled: true,
		}); err != nil {
			return err
		}
		return s.writeChange(ctx, tx, tenantID, "qc_template", template, actor, "add_member")
	})
	if err != nil {
		return wrapQcEditError(err, "加入模板成员失败")
	}
	return nil
}

// ListTemplateMembers 读取模板成员（复制后的校验与界面展示用）。
func (s *QcConfigEditService) ListTemplateMembers(ctx context.Context, tenantID, templateVersionID int64) ([]repository.TemplateMember, error) {
	var members []repository.TemplateMember
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		if _, err := s.config.FindTemplateVersionTx(ctx, tx, tenantID, templateVersionID); err != nil {
			return err
		}
		list, err := s.config.ListTemplateMembers(ctx, tx, templateVersionID)
		if err != nil {
			return err
		}
		members = list
		return nil
	})
	if err != nil {
		return nil, wrapQcEditError(err, "查询模板成员失败")
	}
	return members, nil
}

// RemoveTemplateMember 移除模板成员。
func (s *QcConfigEditService) RemoveTemplateMember(ctx context.Context, tenantID, templateVersionID, memberID int64, actor Actor) error {
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		template, err := s.config.FindTemplateVersionTx(ctx, tx, tenantID, templateVersionID)
		if err != nil {
			return err
		}
		if template.IsLocked {
			return apperr.New(apperr.CodeCommonConflict, "模板已锁定，不可增删成员")
		}
		if template.Status != "draft" {
			return apperr.Newf(apperr.CodeCommonConflict, "已发布模板不可增删成员（当前 %s）", template.Status)
		}
		if err := s.config.RemoveTemplateMember(ctx, tx, templateVersionID, memberID); err != nil {
			return err
		}
		return s.writeChange(ctx, tx, tenantID, "qc_template", template, actor, "remove_member")
	})
	if err != nil {
		return wrapQcEditError(err, "移除模板成员失败")
	}
	return nil
}

// DuplicateTemplate 复制模板（含成员）为新草稿版本。
//
// 参考实现经验：新域上线时"复制一套改改"是最常用操作；这里复制**成员关系**而不是规则本体
// （规则本体仍指向原版本，避免无意中产生大量重复规则；需要独立演进时再逐个另存新版本）。
func (s *QcConfigEditService) DuplicateTemplate(ctx context.Context, tenantID, templateVersionID int64,
	newName, newVersion string, actor Actor) (*repository.TemplateVersionView, error) {
	var created *repository.TemplateVersionView
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		source, err := s.config.FindTemplateVersionTx(ctx, tx, tenantID, templateVersionID)
		if err != nil {
			return err
		}
		name := strings.TrimSpace(newName)
		if name == "" {
			name = source.TemplateName + "（副本）"
		}
		version := strings.TrimSpace(newVersion)
		if version == "" {
			version = qcDefaultVersion
		}
		item, err := s.insertWithGeneratedCode(ctx, tx, tenantID, "",
			qcTemplateCodePrefix, "qc_template_versions", "template_code", func(code string) (any, error) {
				return s.config.InsertTemplateVersion(ctx, tx, repository.QcTemplateDraft{
					TenantID: tenantID, TemplateCode: code, TemplateName: name, Version: version,
					Category: source.Category, Description: source.Description, UpdatedBy: actor.Username,
				})
			})
		if err != nil {
			return err
		}
		copied := item.(*repository.TemplateVersionView)

		members, err := s.config.ListTemplateMembers(ctx, tx, templateVersionID)
		if err != nil {
			return err
		}
		for _, member := range members {
			if err := s.config.AddTemplateMember(ctx, tx, copied.ID, member); err != nil {
				return err
			}
		}
		created = copied
		if err := s.writeChange(ctx, tx, tenantID, "qc_template", copied, actor, "duplicate"); err != nil {
			return err
		}
		s.log.Info("模板已复制", slog.Int64("source", templateVersionID), slog.Int64("new", copied.ID),
			slog.Int("members", len(members)))
		return nil
	})
	if err != nil {
		return nil, wrapQcEditError(err, "复制模板失败")
	}
	return created, nil
}

// ---------- 内部工具 ----------

// insertWithGeneratedCode 生成业务编号并插入；编号冲突时重试（并发新建同前缀对象）。
//
// 编号生成用"前缀 + 租户内最大序号 + 1"：与参考实现一致（人工可读），
// 并在唯一键冲突时重试，避免并发下直接失败。
func (s *QcConfigEditService) insertWithGeneratedCode(ctx context.Context, tx pgx.Tx, tenantID int64,
	explicitCode, prefix, table, column string, insert func(code string) (any, error)) (any, error) {
	code := strings.ToUpper(strings.TrimSpace(explicitCode))
	if code == "" {
		generated, err := s.config.NextQcCodeSeq(ctx, tx, tenantID, table, column, prefix)
		if err != nil {
			return nil, err
		}
		code = generated
	}
	var lastErr error
	for attempt := 0; attempt < qcMaxCodeGenRetries; attempt++ {
		item, err := insert(code)
		if err == nil {
			return item, nil
		}
		if !errors.Is(err, repository.ErrConflict) {
			return nil, err
		}
		lastErr = err
		if strings.TrimSpace(explicitCode) != "" {
			// 显式编号冲突是用户错误，直接报清楚。
			return nil, apperr.Newf(apperr.CodeCommonConflict, "编号 %s 已存在，请换一个编号", code)
		}
		next, genErr := s.config.NextQcCodeSeq(ctx, tx, tenantID, table, column, prefix)
		if genErr != nil {
			return nil, genErr
		}
		code = next
	}
	return nil, lastErr
}

// deleteDraft 删除草稿的公共流程（存在性/状态校验 + 变更日志）。
func (s *QcConfigEditService) deleteDraft(ctx context.Context, tenantID, versionID int64, actor Actor,
	objectType, label string, describe func(tx pgx.Tx) (string, string, error), remove func(tx pgx.Tx) error) error {
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		// 先取编号/名称再删：删除类变更日志若不带对象标识，审计时间线会显示空条目（实测被联调用例抓到）。
		code, name, describeErr := describe(tx)
		if describeErr != nil {
			return describeErr
		}
		if err := remove(tx); err != nil {
			return err
		}
		return s.changes.WriteQcObjectChange(ctx, tx, QcChangeEntry{
			TenantID: tenantID, ObjType: objectType, ObjVersionID: versionID, ObjCode: code, ObjName: name,
			Action: "delete", AfterSnapshot: map[string]any{"id": versionID, "code": code, "name": name},
			Source: "manual",
		})
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return apperr.Newf(apperr.CodeCommonNotFound, "%s不存在或非草稿状态（仅草稿可删除）", label)
		}
		return apperr.Wrap(apperr.CodeCommonInternal, "删除"+label+"失败", err)
	}
	s.log.Info("质控配置已删除", slog.String("object", objectType), slog.Int64("id", versionID),
		slog.String("by", actor.Username))
	return nil
}

// writeChange 写对象变更日志（11 §4.5）。
func (s *QcConfigEditService) writeChange(ctx context.Context, tx pgx.Tx, tenantID int64, objectType string,
	item any, actor Actor, action string) error {
	if s.changes == nil {
		return nil
	}
	return s.changes.WriteQcObjectChange(ctx, tx, QcChangeEntry{
		TenantID: tenantID, ObjType: objectType, ObjVersionID: objectIDOf(item),
		ObjCode: objectCodeOf(item), ObjName: objectNameOf(item),
		Action: action, AfterSnapshot: item, Source: "manual",
	})
}

// writeChangeWithBefore 写含变更前快照的日志。
func (s *QcConfigEditService) writeChangeWithBefore(ctx context.Context, tx pgx.Tx, tenantID int64,
	objectType string, before, after any, actor Actor, action string) error {
	if s.changes == nil {
		return nil
	}
	return s.changes.WriteQcObjectChange(ctx, tx, QcChangeEntry{
		TenantID: tenantID, ObjType: objectType, ObjVersionID: objectIDOf(after),
		ObjCode: objectCodeOf(after), ObjName: objectNameOf(after),
		Action: action, BeforeSnapshot: before, AfterSnapshot: after, Source: "manual",
	})
}

// objectIDOf 从各类视图/映射中取对象 id（写变更日志用）。
func objectIDOf(item any) int64 {
	switch typed := item.(type) {
	case *repository.RuleVersionView:
		return typed.ID
	case *repository.RuleGroupVersionView:
		return typed.ID
	case *repository.TemplateVersionView:
		return typed.ID
	case map[string]any:
		if id, ok := typed["id"].(int64); ok {
			return id
		}
		if id, ok := typed["id"].(int); ok {
			return int64(id)
		}
	}
	return 0
}

// objectCodeOf 取对象业务编号（变更日志展示用）。
func objectCodeOf(item any) string {
	switch typed := item.(type) {
	case *repository.RuleVersionView:
		return typed.RuleCode
	case *repository.RuleGroupVersionView:
		return typed.GroupCode
	case *repository.TemplateVersionView:
		return typed.TemplateCode
	}
	return ""
}

// objectNameOf 取对象名称（变更日志展示用）。
func objectNameOf(item any) string {
	switch typed := item.(type) {
	case *repository.RuleVersionView:
		return typed.RuleName
	case *repository.RuleGroupVersionView:
		return typed.GroupName
	case *repository.TemplateVersionView:
		return typed.TemplateName
	}
	return ""
}

// ruleTypeAliases 是"业务习惯叫法 → 本平台规范规则类型"的映射。
//
// 参考实现（RPA_web_manage_template/qc_rules）用 15 种业务化类型（required/regex/range/enum/compare…），
// 业务方在界面上按那套叫法描述需求；本平台编译器（05 号）只认 6 种规范类型。
// 折中做法：**在 API 边界接受业务别名并归一化**，落库仍是规范类型——
// 既不把业务术语强加给编译器，也不要求业务方记住编译器的内部命名。
var ruleTypeAliases = map[string]string{
	"required":     "not_null",
	"not_empty":    "not_null",
	"is_empty":     "not_null", // 空检查同样归入非空族（编译器按 not_null + 取反参数处理）
	"regex":        "field_regex",
	"format":       "field_regex",
	"field_format": "field_regex",
	"range":        "field_range",
	"date_range":   "field_range",
	"number_range": "field_range",
	"enum":         "enum",
	"in_list":      "enum",
	"unique":       "uniqueness",
	"field_unique": "uniqueness",
}

// normalizeRuleType 归一化规则类型：接受业务别名，校验失败给出可选值提示。
func normalizeRuleType(raw string) (string, error) {
	ruleType := strings.ToLower(strings.TrimSpace(raw))
	if canonical, ok := ruleTypeAliases[ruleType]; ok {
		ruleType = canonical
	}
	if !validRuleType(ruleType) {
		return "", apperr.Newf(apperr.CodeCommonInvalidArgument,
			"规则类型非法：%s（可用：%s；也接受业务别名如 required/regex/range/unique）",
			raw, strings.Join(canonicalRuleTypes(), "/"))
	}
	return ruleType, nil
}

// canonicalRuleTypes 返回规范规则类型（错误提示用）。
func canonicalRuleTypes() []string {
	return []string{"not_null", "field_regex", "field_range", "enum", "uniqueness", "custom_sql"}
}

// normalizeSeverity 归一化严重度：空 → error（02 §5 默认值），非法 → 明确报错。
//
// 参考实现同样给 severity 默认值（error）：让调用方只填必填项，
// 而不是"忘了填严重度就 400"——后者在批量建规则时非常烦人。
func normalizeSeverity(raw string) (string, error) {
	severity := strings.ToLower(strings.TrimSpace(raw))
	if severity == "" {
		return "error", nil
	}
	if !validSeverity(severity) {
		return "", apperr.Newf(apperr.CodeCommonInvalidArgument,
			"严重度非法：%s（可选：error/warning/info，留空默认 error）", raw)
	}
	return severity, nil
}

// normalizeLogic 归一化并校验组内逻辑（AND/OR）。
func normalizeLogic(raw string) (string, error) {
	logic := strings.ToUpper(strings.TrimSpace(raw))
	if logic == "" {
		return "AND", nil
	}
	if logic != "AND" && logic != "OR" {
		return "", apperr.Newf(apperr.CodeCommonInvalidArgument, "组内逻辑只能是 AND 或 OR，实际 %s", raw)
	}
	return logic, nil
}

// wrapQcEditError 归一化错误（业务错误透传，其余包成内部错误并提供上下文）。
func wrapQcEditError(err error, message string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, repository.ErrNotFound):
		return apperr.New(apperr.CodeCommonNotFound, "对象不存在或状态不允许该操作")
	case errors.Is(err, repository.ErrConflict):
		return apperr.New(apperr.CodeCommonConflict, "对象已存在或状态冲突")
	case apperr.CodeOf(err) != apperr.CodeCommonInternal && apperr.CodeOf(err) != "":
		return err
	default:
		return apperr.Wrap(apperr.CodeCommonInternal, message, err)
	}
}

var _ = fmt.Sprintf
