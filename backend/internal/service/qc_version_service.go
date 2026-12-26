package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/qc/compiler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// QcVersionService 实现 QC 配置对象的版本生命周期写路径（21 §二 状态机、§三 发布闸口）。
//
// 本次落地范围（最小闭环）：
//   - SaveRuleDraft：编辑草稿内容（draft → draft），写对象变更历史（11 §4.5）；
//   - PublishRule：单规则发布闸口（字段合法性 / needs_verify / custom_sql 编译校验）+ 状态迁移 + 变更历史；
//   - DeprecateRule：停用已发布版本（published → deprecated）+ 变更历史。
//
// 明确未实现（后续）：CloneAsDraft（编辑已发布 = +patch 克隆）、Reactivate、DeleteDraft、
// 沙盒试跑（05 §六）、组/模板的原子闭包发布（AtomicClosure）。发布模板已由
// QcRunService.PublishTemplate 覆盖"闭包内成员必须已发布"的校验。
type QcVersionService struct {
	pool     *pgxpool.Pool
	versions *repository.QcVersionRepository
	config   *repository.QcConfigRepository
	changes  *QcConfigService
	log      interface {
		Warn(msg string, args ...any)
		Info(msg string, args ...any)
	}
	// settings 是平台配置服务（approval.qc_rule_change.required 等策略的唯一读取入口）。
	settings *SettingService
	// policiesFn 允许单测注入策略读取，避免单测依赖数据库。
	policiesFn func(ctx context.Context, tenantID int64) Policies
	// pendingApprovals 检查待审的规则变更申请（待审期间禁止编辑草稿）。
	pendingApprovals pendingRuleChangeLookup
}

// NewQcVersionService 构造版本服务。
func NewQcVersionService(pool *pgxpool.Pool, versions *repository.QcVersionRepository,
	config *repository.QcConfigRepository, changes *QcConfigService, log interface {
		Warn(msg string, args ...any)
		Info(msg string, args ...any)
	}) *QcVersionService {
	return &QcVersionService{pool: pool, versions: versions, config: config, changes: changes, log: log,
		pendingApprovals: repository.NewQcRuleChangeRequestRepository()}
}

// SetSettings 注入平台配置服务（装配顺序解耦；未注入时按默认策略：规则变更免审批）。
func (s *QcVersionService) SetSettings(settings *SettingService) { s.settings = settings }

// policies 读取当前策略（单测可注入 policiesFn；配置缺失时回落到默认值）。
func (s *QcVersionService) policies(ctx context.Context, tenantID int64) Policies {
	if s.policiesFn != nil {
		return s.policiesFn(ctx, tenantID)
	}
	if s.settings == nil {
		return defaultPolicies()
	}
	return s.settings.Policies(ctx, tenantID)
}

// directPublishApprovalError 判断直接发布是否被规则变更审批策略拦截。
//
// 关闭（默认）→ nil：PublishRule 保持既有行为；
// 开启 → 明确拒绝并提示提交审批（审批通过后由 QcRuleApprovalService 复用发布闸口自动发布）。
func directPublishApprovalError(policies Policies) error {
	if !policies.ApprovalQCRuleChangeRequired {
		return nil
	}
	return apperr.New(apperr.CodeQCRuleApprovalRequired,
		"已开启质控规则变更审批：请先提交规则变更申请，审批通过后将自动发布（不能再直接发布）")
}

// RuleDraftInput 是规则草稿保存输入（21 §四 DraftRequest 的子集）。
type RuleDraftInput struct {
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

// SaveRuleDraft 保存规则草稿（仅 draft 可编辑；已发布对象需克隆为新草稿，属后续实现）。
func (s *QcVersionService) SaveRuleDraft(ctx context.Context, input RuleDraftInput) (*repository.RuleVersionView, error) {
	if input.RuleVersionID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "rule_version_id 必填")
	}
	if strings.TrimSpace(input.RuleName) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "规则名不能为空")
	}
	if !validRuleType(input.RuleType) {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "规则类型非法：%s", input.RuleType)
	}
	if !validSeverity(input.Severity) {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "严重度非法：%s", input.Severity)
	}
	if input.ScoreDeduction < 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "扣分不能为负")
	}

	var (
		before  *repository.RuleVersionView
		updated *repository.RuleVersionView
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		current, err := s.config.FindRuleVersion(ctx, tx, input.TenantID, input.RuleVersionID)
		if err != nil {
			return err
		}
		if current.Status != "draft" {
			return apperr.Newf(apperr.CodeCommonConflict,
				"仅 draft 可编辑（当前 %s）：编辑已发布版本需克隆为新草稿（21 §2.2）", current.Status)
		}
		// 待审期间禁止编辑：保证审批内容与最终发布内容一致（审查发现的治理漏洞修复）。
		if err := ensureNoPendingRuleChange(ctx, tx, s.pendingApprovals, input.TenantID, current.ID); err != nil {
			return err
		}
		before = current

		affected, err := s.versions.UpdateRuleDraft(ctx, tx, repository.RuleDraftUpdate{
			ID: input.RuleVersionID, RuleName: input.RuleName, RuleType: input.RuleType,
			TargetFieldCode: input.TargetFieldCode, RuleConfig: input.RuleConfig,
			ErrorMessageTemplate: input.ErrorMessageTemplate, Severity: input.Severity,
			Category: input.Category, ScoreDeduction: input.ScoreDeduction,
			RemediationStrategy: input.RemediationStrategy, Actor: input.Actor.Username,
		})
		if err != nil {
			return err
		}
		if affected == 0 {
			return apperr.New(apperr.CodeCommonConflict, "草稿更新未生效（可能已被并发修改或状态已变更）")
		}
		after, err := s.config.FindRuleVersion(ctx, tx, input.TenantID, input.RuleVersionID)
		if err != nil {
			return err
		}
		updated = after

		// 11 §4.5：草稿保存必须留痕（before/after 快照 + 字段级 diff）。
		if err := s.changes.WriteQcObjectChange(ctx, tx, QcChangeEntry{
			TenantID: input.TenantID, ObjType: "qc_rule", ObjCode: after.RuleCode,
			ObjVersionID: after.ID, ObjVersion: after.Version, ObjName: after.RuleName,
			Action: "qc_rule.save_draft", BeforeSnapshot: before, AfterSnapshot: after,
			Diff: RuleEditDiff(*before, *after), Source: "ui",
			ChangeReason: "保存草稿", Actor: input.Actor,
		}); err != nil {
			s.log.Warn("写规则草稿变更日志失败", "rule_code", after.RuleCode, "error", err)
		}
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "规则版本不存在")
		}
		return nil, err
	}
	return updated, nil
}

// PublishRuleInput 是规则发布输入。
type PublishRuleInput struct {
	TenantID      int64
	RuleVersionID int64
	Reason        string
	Actor         Actor
}

// PublishGateItem 是发布闸口的单项检查结果（21 §3.1：返回逐对象错误清单）。
type PublishGateItem struct {
	Check   string `json:"check"`
	Passed  bool   `json:"passed"`
	Message string `json:"message,omitempty"`
	Skipped bool   `json:"skipped,omitempty"`
}

// PublishRuleResult 是规则发布结果（含闸口明细）。
type PublishRuleResult struct {
	Passed  bool                        `json:"passed"`
	Items   []PublishGateItem           `json:"items"`
	Version *repository.RuleVersionView `json:"version,omitempty"`
}

// PublishRule 执行单规则发布闸口并迁移状态（draft → published）。
//
// 闸口（21 §3.1 Rule 粒度）：
//  1. 状态必须是 draft；
//  2. 自身字段合法（类型/严重度/扣分）；
//  3. needs_verify=false（12 §5.6 复核未清位则拒绝）；
//  4. custom_sql 规则经 05 编译器 Validate（别名取自引用该规则的模板绑定；无引用时该项标记为 skipped
//     并说明原因——规则可能尚未被任何模板引用）。
//
// 审批策略（19 §二 setting:manage；approval.qc_rule_change.required）：
//   - 关闭（默认）→ 保持既有行为：具备 qc_rule:publish 即可直接发布；
//   - 开启 → 直接发布被明确拒绝（QC_RULE_APPROVAL_REQUIRED），必须走
//     "提交变更申请 → 审批通过 → 审批流程复用本闸口自动发布"（QcRuleApprovalService）。
//
// 未通过时**不改变状态**，返回逐项明细；通过则状态迁移并写变更历史（qc_rule.publish）。
func (s *QcVersionService) PublishRule(ctx context.Context, input PublishRuleInput) (*PublishRuleResult, error) {
	if err := directPublishApprovalError(s.policies(ctx, input.TenantID)); err != nil {
		return nil, err
	}
	var result *PublishRuleResult
	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		published, err := s.publishRuleInTx(ctx, tx, input.TenantID, input.RuleVersionID, input.Reason, input.Actor)
		if err != nil {
			return err
		}
		result = published
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "规则版本不存在")
		}
		return nil, err
	}
	return result, nil
}

// publishRuleInTx 在调用方事务内执行规则发布闸口与状态迁移（审批通过时复用的入口）。
//
// 注意：这里**不做审批策略校验**——审批流程本身已经通过审批，不能再被"需先提交申请"拦截；
// 状态机、闸口与变更历史与直接发布完全一致（21 §三）。
func (s *QcVersionService) publishRuleInTx(ctx context.Context, tx pgx.Tx, tenantID, ruleVersionID int64,
	reason string, actor Actor) (*PublishRuleResult, error) {
	current, err := s.config.FindRuleVersion(ctx, tx, tenantID, ruleVersionID)
	if err != nil {
		return nil, err
	}
	return s.publishRuleLocked(ctx, tx, tenantID, current, reason, actor)
}

// publishRuleLocked 在既有事务内执行发布闸口与状态迁移（调用方须已完成规则读取与策略判断）。
func (s *QcVersionService) publishRuleLocked(ctx context.Context, tx pgx.Tx, tenantID int64,
	current *repository.RuleVersionView, reason string, actor Actor) (*PublishRuleResult, error) {
	result := &PublishRuleResult{Items: make([]PublishGateItem, 0, 4)}

	// 闸口 1：状态。
	statusOK := current.Status == "draft"
	result.Items = append(result.Items, PublishGateItem{
		Check: "状态为草稿", Passed: statusOK,
		Message: ternary(statusOK, "", fmt.Sprintf("当前状态 %s，仅 draft 可发布", current.Status)),
	})

	// 闸口 2：字段合法性。
	fieldProblem := ""
	if strings.TrimSpace(current.RuleName) == "" {
		fieldProblem = "规则名不能为空"
	} else if !validRuleType(current.RuleType) {
		fieldProblem = "规则类型非法：" + current.RuleType
	} else if !validSeverity(current.Severity) {
		fieldProblem = "严重度非法：" + current.Severity
	} else if current.ScoreDeduction < 0 {
		fieldProblem = "扣分不能为负"
	}
	result.Items = append(result.Items, PublishGateItem{
		Check: "字段合法性", Passed: fieldProblem == "", Message: fieldProblem,
	})

	// 闸口 3：字段核验清位。
	result.Items = append(result.Items, PublishGateItem{
		Check: "字段核验已清位（needs_verify=false）", Passed: !current.NeedsVerify,
		Message: ternary(current.NeedsVerify, "该版本仍待复核（12 §5.6 复核清位后方可发布）", ""),
	})

	// 闸口 4：custom_sql 编译校验。
	if current.RuleType == "custom_sql" {
		aliases, err := s.versions.RuleAssetAliases(ctx, tx, current.ID)
		if err != nil {
			return nil, err
		}
		if len(aliases) == 0 {
			result.Items = append(result.Items, PublishGateItem{
				Check: "custom_sql 编译校验", Passed: true, Skipped: true,
				Message: "该规则尚未被任何模板引用，无资产别名上下文，编译校验推迟到模板发布（21 §3.1）",
			})
		} else {
			declared := make(map[string]struct{}, len(aliases))
			for _, alias := range aliases {
				declared[alias] = struct{}{}
			}
			// 注意：Validate 的返回值是**引用到的资产别名列表**（不是错误清单），
			// 校验失败通过 error 返回（05 §四：词法/语法/黑名单/白名单/数据源/注入特征）。
			referenced, err := compiler.NewCompiler().Validate(current.SQLTemplate(), declared)
			passed := err == nil
			message := fmt.Sprintf("引用别名：%s", strings.Join(referenced, ", "))
			if err != nil {
				message = err.Error()
			} else {
				// 别名闭包校验：SQL 只允许引用引用方模板已声明的别名（否则编译期无法注入 scope CTE）。
				undeclared := make([]string, 0, len(referenced))
				for _, alias := range referenced {
					if _, ok := declared[alias]; !ok {
						undeclared = append(undeclared, alias)
					}
				}
				if len(undeclared) > 0 {
					passed = false
					message = "引用了模板未声明的资产别名：" + strings.Join(undeclared, ", ")
				}
			}
			result.Items = append(result.Items, PublishGateItem{
				Check: "custom_sql 编译校验", Passed: passed, Message: message,
			})
		}
	}

	for _, item := range result.Items {
		if !item.Passed {
			result.Passed = false
			return result, nil
		}
	}
	result.Passed = true

	if err := s.versions.PublishRuleVersion(ctx, tx, current.ID, actor.Username); err != nil {
		return nil, err
	}
	published, err := s.config.FindRuleVersion(ctx, tx, tenantID, current.ID)
	if err != nil {
		return nil, err
	}
	result.Version = published

	if err := s.changes.WriteQcObjectChange(ctx, tx, QcChangeEntry{
		TenantID: tenantID, ObjType: "qc_rule", ObjCode: published.RuleCode,
		ObjVersionID: published.ID, ObjVersion: published.Version, ObjName: published.RuleName,
		Action: "qc_rule.publish", BeforeSnapshot: current, AfterSnapshot: published,
		Diff: PublishDiff("draft", "published"), Source: "ui",
		ChangeReason: ternary(reason == "", "规则发布", reason), Actor: actor,
	}); err != nil {
		s.log.Warn("写规则发布变更日志失败", "rule_code", published.RuleCode, "error", err)
	}
	s.log.Info("规则版本已发布", "rule_code", published.RuleCode, "version", published.Version)
	return result, nil
}

// DeprecateRuleInput 是规则废弃输入。
type DeprecateRuleInput struct {
	TenantID      int64
	RuleVersionID int64
	Reason        string
	Actor         Actor
}

// DeprecateRule 停用已发布规则版本（published → deprecated）。
//
// 语义：停用后不再参与新的 QC run，存量 run 结果照旧（21 §2.2）。
func (s *QcVersionService) DeprecateRule(ctx context.Context, input DeprecateRuleInput) (*repository.RuleVersionView, error) {
	if strings.TrimSpace(input.Reason) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "废弃原因必填（11 §4.5 变更理由）")
	}
	var deprecated *repository.RuleVersionView
	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		current, err := s.config.FindRuleVersion(ctx, tx, input.TenantID, input.RuleVersionID)
		if err != nil {
			return err
		}
		if err := s.versions.DeprecateRuleVersion(ctx, tx, current.ID, input.Actor.Username); err != nil {
			return err
		}
		after, err := s.config.FindRuleVersion(ctx, tx, input.TenantID, current.ID)
		if err != nil {
			return err
		}
		deprecated = after

		if err := s.changes.WriteQcObjectChange(ctx, tx, QcChangeEntry{
			TenantID: input.TenantID, ObjType: "qc_rule", ObjCode: after.RuleCode,
			ObjVersionID: after.ID, ObjVersion: after.Version, ObjName: after.RuleName,
			Action: "qc_rule.deprecate", BeforeSnapshot: current, AfterSnapshot: after,
			Diff: PublishDiff("published", "deprecated"), Source: "ui",
			ChangeReason: input.Reason, Actor: input.Actor,
		}); err != nil {
			s.log.Warn("写规则废弃变更日志失败", "rule_code", after.RuleCode, "error", err)
		}
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "规则版本不存在")
		}
		return nil, err
	}
	return deprecated, nil
}

// RuleEditDiff 生成草稿编辑的字段级 diff（只列出实际变化的字段）。
func RuleEditDiff(before, after repository.RuleVersionView) []FieldDiff {
	changes := make([]FieldDiff, 0, 8)
	appendIfChanged := func(field string, oldValue, newValue any) {
		if fmt.Sprintf("%v", oldValue) != fmt.Sprintf("%v", newValue) {
			changes = append(changes, FieldDiff{Field: field, Before: oldValue, After: newValue})
		}
	}
	appendIfChanged("rule_name", before.RuleName, after.RuleName)
	appendIfChanged("rule_type", before.RuleType, after.RuleType)
	appendIfChanged("target_field_code", before.TargetFieldCode, after.TargetFieldCode)
	appendIfChanged("error_message_template", before.ErrorMessageTemplate, after.ErrorMessageTemplate)
	appendIfChanged("severity", before.Severity, after.Severity)
	appendIfChanged("category", before.Category, after.Category)
	appendIfChanged("score_deduction", before.ScoreDeduction, after.ScoreDeduction)
	appendIfChanged("remediation_strategy", before.RemediationStrategy, after.RemediationStrategy)
	appendIfChanged("sql_template", before.SQLTemplate(), after.SQLTemplate())
	return changes
}

// validRuleType 校验规则类型枚举（05 编译器支持的类型）。
func validRuleType(ruleType string) bool {
	switch ruleType {
	case "custom_sql", "field_regex", "field_range", "uniqueness", "not_null", "enum":
		return true
	default:
		return false
	}
}

// validSeverity 校验严重度枚举（02 §5）。
func validSeverity(severity string) bool {
	switch severity {
	case "error", "warning", "info":
		return true
	default:
		return false
	}
}

// ternary 简单三元表达式（避免为布尔文案写 if 分支）。
func ternary(condition bool, whenTrue, whenFalse string) string {
	if condition {
		return whenTrue
	}
	return whenFalse
}
