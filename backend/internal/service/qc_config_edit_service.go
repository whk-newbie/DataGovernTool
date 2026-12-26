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
	// pendingApprovals 检查待审的规则变更申请（待审期间禁止编辑/删除规则草稿，
	// 保证审批人审的内容与最终发布的内容一致）。
	pendingApprovals pendingRuleChangeLookup
}

// NewQcConfigEditService 构造服务。
func NewQcConfigEditService(pool *pgxpool.Pool, configRepo *repository.QcConfigRepository,
	changes *QcConfigService, log *slog.Logger) *QcConfigEditService {
	return &QcConfigEditService{pool: pool, config: configRepo, changes: changes, log: log,
		pendingApprovals: repository.NewQcRuleChangeRequestRepository()}
}

// CreateRuleInput 是新建规则入参。
type CreateRuleInput struct {
	TenantID int64
	RuleCode string // 可空：为空则服务端生成 R0001 形式编号
	RuleName string
	RuleType string
	// RuleGroupVersionID 是所属规则组（业务方口径：**必选**，模板←规则组←规则 严格父子）。
	RuleGroupVersionID int64
	// TargetAssetCode 是目标数据资产（"表"这一维；capture_<asset_code>）。
	TargetAssetCode      string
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
	// 业务方口径：规则必须属于一个规则组（模板 ← 规则组 ← 规则 严格父子）。
	if input.RuleGroupVersionID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument,
			"rule_group_version_id 必填：规则必须归属于一个规则组（模板 ← 规则组 ← 规则）")
	}
	// 参数翻译：业务类型 + 结构化参数 → 规范类型 + rule_config（编译器零改动）。
	translated, err := translateRuleConfig(input.RuleType, strings.TrimSpace(input.TargetFieldCode), input.RuleConfig)
	if err != nil {
		return nil, err
	}
	// 目标字段必选：除自定义 SQL 外，规则都要绑定到具体字段（界面下拉选，不该手填）。
	// 校验顺序放在类型/参数之后：先报"类型不认识/参数缺什么"，再报"没选字段"，错误更有指向性。
	if strings.TrimSpace(input.TargetFieldCode) == "" && !isSQLOnlyRuleType(input.RuleType) {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument,
			"target_field_code 必填：请选择目标字段（界面从所选资产的已发布契约字段下拉选取）")
	}
	severity, err := normalizeSeverity(input.Severity)
	if err != nil {
		return nil, err
	}
	if input.ScoreDeduction < 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "扣分不能为负")
	}
	if len(translated.Config) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "规则参数不能为空")
	}

	var created *repository.RuleVersionView
	err = database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		// 父组必须存在且同租户；组内成员关系同时写入连接表（发布闸口读连接表）。
		group, err := s.config.FindRuleGroupVersionTx(ctx, tx, input.TenantID, input.RuleGroupVersionID)
		if err != nil {
			return err
		}
		if group.Status == "deprecated" {
			return apperr.New(apperr.CodeCommonConflict, "所属规则组已停用，不能新增规则")
		}
		item, err := s.insertWithGeneratedCode(ctx, tx, input.TenantID, input.RuleCode,
			qcRuleCodePrefix, "qc_rule_versions", "rule_code", func(code string) (any, error) {
				return s.config.InsertRuleVersion(ctx, tx, repository.QcRuleDraft{
					TenantID: input.TenantID, RuleCode: code, RuleName: name, Version: qcDefaultVersion,
					RuleType: translated.RuleType, TargetFieldCode: strings.TrimSpace(input.TargetFieldCode),
					RuleConfig: translated.Config, ErrorMessageTemplate: input.ErrorMessageTemplate,
					Severity: severity, Category: input.Category, ScoreDeduction: input.ScoreDeduction,
					RemediationStrategy: input.RemediationStrategy, UpdatedBy: input.Actor.Username,
					RuleGroupVersionID: input.RuleGroupVersionID,
					TargetAssetCode:    strings.TrimSpace(input.TargetAssetCode),
				})
			})
		if err != nil {
			return err
		}
		created = item.(*repository.RuleVersionView)
		// 同步连接表：发布闸口（21 §三 闭包检查）与既有导入路径读的是 qc_rule_group_rules。
		if err := s.config.AddRuleGroupMember(ctx, tx, input.RuleGroupVersionID, created.ID, 0); err != nil {
			return err
		}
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
		// 待审期间禁止编辑：保证审批内容与最终发布内容一致（审查发现的治理漏洞修复）。
		if err := ensureNoPendingRuleChange(ctx, tx, s.pendingApprovals, input.TenantID, before.ID); err != nil {
			return err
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
			// 待审期间禁止删除：申请单引用该规则版本，删除会让审批失去对象（治理约束）。
			if err := ensureNoPendingRuleChange(ctx, tx, s.pendingApprovals, tenantID, ruleVersionID); err != nil {
				return "", "", err
			}
			return view.RuleCode, view.RuleName, nil
		},
		func(tx pgx.Tx) error { return s.config.DeleteRuleDraft(ctx, tx, tenantID, ruleVersionID) })
}

// CreateRuleGroupInput 是新建规则组入参。
type CreateRuleGroupInput struct {
	TenantID  int64
	GroupCode string
	GroupName string
	// TemplateVersionID 是所属模板（业务方口径：**必选**，模板←规则组←规则 严格父子）。
	TemplateVersionID   int64
	LogicOperator       string
	TargetAssetCode     string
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
	// 业务方口径：规则组必须属于一个模板（模板 ← 规则组 ← 规则 严格父子）。
	if input.TemplateVersionID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument,
			"template_version_id 必填：规则组必须归属于一个模板（模板 ← 规则组 ← 规则）")
	}

	var created *repository.RuleGroupVersionView
	err = database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		template, err := s.config.FindTemplateVersionTx(ctx, tx, input.TenantID, input.TemplateVersionID)
		if err != nil {
			return err
		}
		if template.IsLocked {
			return apperr.New(apperr.CodeCommonConflict, "所属模板已锁定，不能新增规则组")
		}
		item, err := s.insertWithGeneratedCode(ctx, tx, input.TenantID, input.GroupCode,
			qcRuleGroupCodePrefix, "qc_rule_group_versions", "group_code", func(code string) (any, error) {
				return s.config.InsertRuleGroupVersion(ctx, tx, repository.QcRuleGroupDraft{
					TenantID: input.TenantID, GroupCode: code, GroupName: name, Version: qcDefaultVersion,
					LogicOperator: logic, TargetFieldCode: strings.TrimSpace(input.TargetFieldCode),
					GroupScoreDeduction: input.GroupScoreDeduction, UpdatedBy: input.Actor.Username,
					TemplateVersionID: input.TemplateVersionID,
					TargetAssetCode:   strings.TrimSpace(input.TargetAssetCode),
				})
			})
		if err != nil {
			return err
		}
		created = item.(*repository.RuleGroupVersionView)
		// 同步连接表：模板发布闸口读 qc_template_rules。
		if err := s.config.AddTemplateMember(ctx, tx, input.TemplateVersionID, repository.TemplateMember{
			RuleGroupVersionID: &created.ID, RuleOrder: 0, IsEnabled: true,
		}); err != nil {
			return err
		}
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
		if err := s.config.AddRuleGroupMember(ctx, tx, groupVersionID, ruleVersionID, order); err != nil {
			return err
		}
		// 成员关系改变会直接影响执行结果，必须留痕（此前遗漏，2026-10-02 审计覆盖核查补上）。
		return s.writeMemberChange(ctx, tx, tenantID, "qc_rule_group", groupVersionID,
			"member_add", map[string]any{"rule_version_id": ruleVersionID, "rule_order": order})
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
		if err := s.config.RemoveRuleGroupMember(ctx, tx, groupVersionID, ruleVersionID); err != nil {
			return err
		}
		return s.writeMemberChange(ctx, tx, tenantID, "qc_rule_group", groupVersionID,
			"member_remove", map[string]any{"rule_version_id": ruleVersionID})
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

// SetRuleEnabled 启用/停用规则（运行期开关，与 status 正交；000019）。
//
// 语义：停用**不改版本状态**（仍是 published），只是不参与执行——这样"临时停掉一条规则"
// 可以随时恢复，且保留"曾经发布过"的事实（与废弃是两回事）。
func (s *QcConfigEditService) SetRuleEnabled(ctx context.Context, tenantID, ruleVersionID int64,
	enabled bool, actor Actor) (*repository.RuleVersionView, error) {
	var updated *repository.RuleVersionView
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		item, err := s.config.SetRuleEnabled(ctx, tx, tenantID, ruleVersionID, enabled)
		if err != nil {
			return err
		}
		updated = item
		action := "disable"
		if enabled {
			action = "enable"
		}
		return s.writeChange(ctx, tx, tenantID, "qc_rule", item, actor, action)
	})
	if err != nil {
		return nil, wrapQcEditError(err, "设置规则启用状态失败")
	}
	return updated, nil
}

// SetRuleGroupEnabled 启用/停用规则组（000019）。父级停用即组内规则整体不参与执行。
func (s *QcConfigEditService) SetRuleGroupEnabled(ctx context.Context, tenantID, groupVersionID int64,
	enabled bool, actor Actor) (*repository.RuleGroupVersionView, error) {
	var updated *repository.RuleGroupVersionView
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		item, err := s.config.SetRuleGroupEnabled(ctx, tx, tenantID, groupVersionID, enabled)
		if err != nil {
			return err
		}
		updated = item
		action := "disable"
		if enabled {
			action = "enable"
		}
		return s.writeChange(ctx, tx, tenantID, "qc_rule_group", item, actor, action)
	})
	if err != nil {
		return nil, wrapQcEditError(err, "设置规则组启用状态失败")
	}
	return updated, nil
}

// SetTemplateEnabled 启用/停用模板（000019）。停用的模板不参与下发与执行。
func (s *QcConfigEditService) SetTemplateEnabled(ctx context.Context, tenantID, templateVersionID int64,
	enabled bool, actor Actor) (*repository.TemplateVersionView, error) {
	var updated *repository.TemplateVersionView
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		item, err := s.config.SetTemplateEnabled(ctx, tx, tenantID, templateVersionID, enabled)
		if err != nil {
			return err
		}
		updated = item
		action := "disable"
		if enabled {
			action = "enable"
		}
		return s.writeChange(ctx, tx, tenantID, "qc_template", item, actor, action)
	})
	if err != nil {
		return nil, wrapQcEditError(err, "设置模板启用状态失败")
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
		// 业务冲突（如"存在待审变更申请，不可删除"）原样返回，避免被包装成 500 内部错误。
		if code := apperr.CodeOf(err); code != apperr.CodeCommonInternal && code != "" {
			return err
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

// canonicalRuleConfig 是"业务规则类型 + 结构化参数"翻译后的规范配置。
type canonicalRuleConfig struct {
	RuleType string
	Config   map[string]any
}

// translateRuleConfig 把业务类型与结构化参数翻译为**编译器认识的规范类型 + rule_config**。
//
// 为什么需要翻译层：参考实现（Django）用业务叫法（required/regex/range/enum/not_in/compare…）
// 并把人填的参数摊平进规则对象；本平台编译器（05 号）只认 6 种规范类型。
// 若让界面直接写规范类型与 JSON，业务方就得记住编译器内部结构——这正是本次要改掉的东西。
// 翻译后**落库仍是规范形态**，编译器与既有执行链路零改动。
//
// 暂不支持的业务类型**显式拒绝**并说明原因，绝不"猜一个近似语义"——
// 静默降级会让界面说的和实际跑的不一致（比直接不支持更危险）。
func translateRuleConfig(businessType, field string, params map[string]any) (canonicalRuleConfig, error) {
	kind := strings.ToLower(strings.TrimSpace(businessType))
	config := map[string]any{}
	if field != "" {
		config["field"] = field
	}
	boolParam := func(key string) bool {
		value, _ := params[key].(bool)
		return value
	}
	stringParam := func(key string) string {
		if value, ok := params[key].(string); ok {
			return strings.TrimSpace(value)
		}
		return ""
	}
	listParam := func(key string) []string {
		raw, ok := params[key].([]any)
		if !ok {
			if typed, isTyped := params[key].([]string); isTyped {
				return typed
			}
			return nil
		}
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, strings.TrimSpace(text))
			}
		}
		return out
	}

	// 前提条件（guard）：所有内置类型通用，原样透传到 rule_config.guard，
	// 由编译器生成 WHERE 前置条件（不满足的行不参与判定，见 qc_rule_sql.go 文件头）。
	// 这里只做结构校验，避免"界面填了但没生效"。
	if raw, ok := params["guard"]; ok && raw != nil {
		guardMap, isMap := raw.(map[string]any)
		if !isMap {
			return canonicalRuleConfig{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"guard（前提条件）必须是对象：{field, operator, values}")
		}
		guardField := strings.TrimSpace(fmt.Sprintf("%v", guardMap["field"]))
		if guardField == "" || guardField == "<nil>" {
			return canonicalRuleConfig{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"guard 需指定触发字段 field")
		}
		delete(params, "guard") // 避免下面各分支把它当普通参数处理
		config["guard"] = guardMap
	}

	switch kind {
	case "required", "not_empty", "not_null":
		config["allow_empty"] = boolParam("allow_empty")
		return canonicalRuleConfig{RuleType: "not_null", Config: config}, nil
	case "is_empty":
		config["negate"] = true
		return canonicalRuleConfig{RuleType: "not_null", Config: config}, nil
	case "eq", "ne":
		value := stringParam("value")
		if value == "" {
			return canonicalRuleConfig{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"等于/不等于固定值必须提供 value")
		}
		if kind == "eq" {
			config["allowed_values"] = []string{value}
		} else {
			config["forbidden_values"] = []string{value}
		}
		return canonicalRuleConfig{RuleType: "enum", Config: config}, nil
	case "range", "date_range", "number_range":
		minValue, maxValue := stringParam("min"), stringParam("max")
		if minValue == "" && maxValue == "" {
			return canonicalRuleConfig{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"范围检查至少需要 min 或 max 之一")
		}
		if minValue != "" {
			config["min"] = minValue
		}
		if maxValue != "" {
			config["max"] = maxValue
		}
		config["allow_empty"] = boolParam("allow_empty")
		if kind == "date_range" {
			config["value_kind"] = "date"
		}
		return canonicalRuleConfig{RuleType: "field_range", Config: config}, nil
	case "regex", "format", "field_format":
		pattern := stringParam("pattern")
		if pattern == "" {
			return canonicalRuleConfig{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"格式检查必须提供 pattern（正则表达式）")
		}
		config["pattern"] = pattern
		config["allow_empty"] = boolParam("allow_empty")
		config["negate"] = boolParam("negate")
		return canonicalRuleConfig{RuleType: "field_regex", Config: config}, nil
	case "enum":
		allowed := listParam("allowed_values")
		if len(allowed) == 0 {
			return canonicalRuleConfig{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"枚举检查必须提供 allowed_values（至少一个允许值）")
		}
		config["allowed_values"] = allowed
		return canonicalRuleConfig{RuleType: "enum", Config: config}, nil
	case "not_in":
		forbidden := listParam("forbidden_values")
		if len(forbidden) == 0 {
			return canonicalRuleConfig{}, apperr.New(apperr.CodeCommonInvalidArgument,
				"禁止值检查必须提供 forbidden_values（至少一个禁止值）")
		}
		config["forbidden_values"] = forbidden
		return canonicalRuleConfig{RuleType: "enum", Config: config}, nil
	case "unique", "uniqueness":
		return canonicalRuleConfig{RuleType: "uniqueness", Config: config}, nil
	case "custom_sql", "sql":
		sql := stringParam("sql")
		if sql == "" {
			return canonicalRuleConfig{}, apperr.New(apperr.CodeCommonInvalidArgument, "自定义 SQL 规则必须提供 sql")
		}
		config["sql"] = sql
		return canonicalRuleConfig{RuleType: "custom_sql", Config: config}, nil
	case "compare", "contains", "not_contains", "conditional", "field_dependency", "custom":
		// 明确不支持：这些语义（字段间比较、文本包含、条件树、依赖触发、自定义校验器）
		// 05 号编译器尚未实现，硬塞成近似类型会"界面说一套、实际跑一套"。
		return canonicalRuleConfig{}, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"规则类型 %s 暂未支持：编译器（05 号）当前只支持 非空/格式/范围/枚举/唯一/自定义SQL 六类，"+
				"该类型的参数翻译需先扩展编译能力（已登记为缺口）", kind)
	default:
		return canonicalRuleConfig{}, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"未知规则类型：%s（可用：required/is_empty/eq/ne/range/date_range/regex/enum/not_in/unique/custom_sql）", kind)
	}
}

// isSQLOnlyRuleType 判断该类型是否无需目标字段（自定义 SQL 自身描述校验范围）。
func isSQLOnlyRuleType(raw string) bool {
	kind := strings.ToLower(strings.TrimSpace(raw))
	return kind == "custom_sql" || kind == "sql"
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

// writeMemberChange 记录"成员关系"变更（规则进/出规则组、组进/出模板）。
//
// 为什么单独提出来：成员关系改动**不改变对象本身**，但会改变"下一次运行会执行哪些规则"，
// 属必须留痕的写操作；审计覆盖核查（2026-10-02）发现成员增删此前未写审计，故补齐。
func (s *QcConfigEditService) writeMemberChange(ctx context.Context, tx pgx.Tx, tenantID int64,
	objType string, objVersionID int64, action string, detail map[string]any) error {
	if s.changes == nil {
		return nil
	}
	return s.changes.WriteQcObjectChange(ctx, tx, QcChangeEntry{
		TenantID: tenantID, ObjType: objType, ObjVersionID: objVersionID,
		Action: action, AfterSnapshot: detail, Source: "manual",
	})
}
