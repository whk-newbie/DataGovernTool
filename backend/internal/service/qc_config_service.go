package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// QcConfigService 提供 QC 配置对象的只读查询（21 §二；25 §3.4 配置页数据源）。
//
// 范围说明：本服务只负责**读取**规则/模板版本与状态统计；草稿编辑、发布、废弃
// 等写路径属 21 号后续实现（当前发布仅模板 publish 已接线，见 QcRunService.PublishTemplate）。
type QcConfigService struct {
	pool   *pgxpool.Pool
	config *repository.QcConfigRepository
	// audit 用于配置类变更的留痕（模板类别等；可为 nil，调用方需判空）。
	audit *AuditService
}

// SetAudit 注入审计服务（可选依赖：避免为其改动构造函数签名与装配顺序）。
func (s *QcConfigService) SetAudit(audit *AuditService) {
	s.audit = audit
}

// NewQcConfigService 构造服务。
func NewQcConfigService(pool *pgxpool.Pool, config *repository.QcConfigRepository) *QcConfigService {
	return &QcConfigService{pool: pool, config: config}
}

// ListRulesInput 是规则列表查询输入。
type ListRulesInput struct {
	TenantID int64
	Status   string
	Severity string
	Category string
	RuleType string
	// RuleCode 为精确匹配（与 Keyword 的模糊匹配互补）。
	RuleCode string
	Keyword  string
	// Enabled 启用状态（nil=不限，000019）。
	Enabled *bool
	// RuleGroupVersionID 所属规则组（0=不限）。
	RuleGroupVersionID int64
	// TargetAssetCode 目标资产（空=不限）。
	TargetAssetCode string
	Page            int
	PageSize        int
}

// ListRules 分页查询规则版本，并返回状态统计。
func (s *QcConfigService) ListRules(ctx context.Context, input ListRulesInput) ([]repository.RuleVersionView, int64, map[string]int64, error) {
	normalizePaging(&input.Page, &input.PageSize)
	var (
		versions []repository.RuleVersionView
		total    int64
		stats    map[string]int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		list, count, err := s.config.ListRuleVersions(ctx, tx, input.TenantID, repository.RuleVersionFilter{
			Status: input.Status, Severity: input.Severity, Category: input.Category,
			RuleType: input.RuleType, RuleCode: input.RuleCode, Keyword: input.Keyword,
			Enabled: input.Enabled, RuleGroupVersionID: input.RuleGroupVersionID,
			TargetAssetCode: input.TargetAssetCode,
			Page:            input.Page, PageSize: input.PageSize,
		})
		if err != nil {
			return err
		}
		versions, total = list, count

		counts, err := s.config.CountRuleVersionsByStatus(ctx, tx, input.TenantID)
		if err != nil {
			return err
		}
		stats = make(map[string]int64, len(counts))
		for _, item := range counts {
			stats[item.Status] = item.Count
		}
		return nil
	}); err != nil {
		return nil, 0, nil, apperr.Wrap(apperr.CodeCommonInternal, "查询规则列表失败", err)
	}
	return versions, total, stats, nil
}

// GetRule 读取单个规则版本。
func (s *QcConfigService) GetRule(ctx context.Context, tenantID, versionID int64) (*repository.RuleVersionView, error) {
	var version *repository.RuleVersionView
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		found, err := s.config.FindRuleVersion(ctx, tx, tenantID, versionID)
		if err != nil {
			return err
		}
		version = found
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "规则版本不存在")
		}
		return nil, err
	}
	return version, nil
}

// ListRuleVersionsByCode 读取规则编码下的全部版本（新→旧）。
func (s *QcConfigService) ListRuleVersionsByCode(ctx context.Context, tenantID int64, ruleCode string) ([]repository.RuleVersionView, error) {
	if ruleCode == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "rule_code 必填")
	}
	var versions []repository.RuleVersionView
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, err := s.config.ListRuleVersionsByCode(ctx, tx, tenantID, ruleCode)
		if err != nil {
			return err
		}
		versions = list
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询规则版本历史失败", err)
	}
	return versions, nil
}

// ListTemplatesInput 是模板列表查询输入。
type ListTemplatesInput struct {
	TenantID int64
	Status   string
	Category string
	Keyword  string
	// Enabled 启用状态（nil=不限）；Locked 锁定状态（nil=不限）；AssetCode 绑定资产。
	Enabled   *bool
	Locked    *bool
	AssetCode string
	Page      int
	PageSize  int
}

// ListTemplates 分页查询模板版本（含绑定规则数与资产）。
func (s *QcConfigService) ListTemplates(ctx context.Context, input ListTemplatesInput) ([]repository.TemplateVersionView, int64, error) {
	normalizePaging(&input.Page, &input.PageSize)
	var (
		versions []repository.TemplateVersionView
		total    int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		list, count, err := s.config.ListTemplateVersions(ctx, tx, input.TenantID, repository.TemplateVersionFilter{
			Status: input.Status, Category: input.Category, Keyword: input.Keyword,
			Page: input.Page, PageSize: input.PageSize,
			Enabled:   input.Enabled,
			Locked:    input.Locked,
			AssetCode: input.AssetCode,
		})
		if err != nil {
			return err
		}
		versions, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询模板列表失败", err)
	}
	return versions, total, nil
}

// QcChangeEntry 是 QC 配置对象变更日志写入参数（11 §4.5：规则/模板变更历史）。
type QcChangeEntry struct {
	TenantID     int64
	ObjType      string
	ObjCode      string
	ObjVersionID int64
	ObjVersion   string
	ObjName      string
	Action       string
	// BeforeSnapshot 为变更前快照（新建类动作留空；编辑/发布/废弃写版本行快照）。
	BeforeSnapshot any
	AfterSnapshot  any
	Diff           any
	Source         string
	ImportBatchID  *int64
	ChangeReason   string
	Actor          Actor
}

// WriteQcObjectChange 写入 QC 配置对象变更日志（11 §4.5）。
//
// 为什么必须写：设计明确要求规则/模板变更可回溯（"谁在何时改了什么"），而 M4/M5 的
// 导入与发布路径只写了 HTTP 级 audit_logs，object_change_logs 里没有任何 qc_* 记录
// （实测：object_change_logs 仅有 data_contract 条目），导致规则编辑器的"变更历史"
// 时间线与字段级 diff（11 §4.3）无数据源。
//
// 失败语义：写变更日志失败只记日志、不阻断主流程（与审计写入的一贯取舍一致，
// 见 asset_service.writeObjectChange），但会以 error 级别输出便于告警。
func (s *QcConfigService) WriteQcObjectChange(ctx context.Context, tx pgx.Tx, entry QcChangeEntry) error {
	auditRepo := repository.NewAssetRepository()
	tenantID := entry.TenantID
	payload := repository.ObjectChangeEntry{
		TenantID:       &tenantID,
		Username:       entry.Actor.Username,
		UserAgent:      entry.Actor.UserAgent,
		RequestIP:      entry.Actor.RequestIP,
		ObjType:        entry.ObjType,
		ObjCode:        entry.ObjCode,
		ObjVersion:     entry.ObjVersion,
		ObjName:        entry.ObjName,
		Action:         entry.Action,
		ActionResult:   "success",
		BeforeSnapshot: entry.BeforeSnapshot,
		AfterSnapshot:  entry.AfterSnapshot,
		Diff:           entry.Diff,
		ChangeReason:   entry.ChangeReason,
		Source:         entry.Source,
		TraceID:        entry.Actor.TraceID,
		ImportBatchID:  entry.ImportBatchID,
	}
	if entry.ObjVersionID > 0 {
		versionID := entry.ObjVersionID
		payload.ObjVersionID = &versionID
	}
	if entry.Actor.UserID > 0 {
		userID := entry.Actor.UserID
		payload.UserID = &userID
	}
	if entry.Source == "" {
		payload.Source = "import"
	}
	return auditRepo.InsertObjectChangeLog(ctx, tx, payload)
}

/** 规则变更后的 diff 描述（字段级 before/after，11 §4.3）。 */
type FieldDiff struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// RuleDraftDiff 生成"新建草稿"的字段级 diff（before 全为 nil）。
func RuleDraftDiff(rule repository.RuleVersionView) []FieldDiff {
	return []FieldDiff{
		{Field: "rule_code", Before: nil, After: rule.RuleCode},
		{Field: "rule_name", Before: nil, After: rule.RuleName},
		{Field: "version", Before: nil, After: rule.Version},
		{Field: "rule_type", Before: nil, After: rule.RuleType},
		{Field: "target_field_code", Before: nil, After: rule.TargetFieldCode},
		{Field: "severity", Before: nil, After: rule.Severity},
		{Field: "category", Before: nil, After: rule.Category},
		{Field: "score_deduction", Before: nil, After: rule.ScoreDeduction},
		{Field: "remediation_strategy", Before: nil, After: rule.RemediationStrategy},
		{Field: "status", Before: nil, After: rule.Status},
	}
}

// TemplateDraftDiff 生成模板"新建草稿"的字段级 diff。
func TemplateDraftDiff(template repository.TemplateVersionView) []FieldDiff {
	return []FieldDiff{
		{Field: "template_code", Before: nil, After: template.TemplateCode},
		{Field: "template_name", Before: nil, After: template.TemplateName},
		{Field: "version", Before: nil, After: template.Version},
		{Field: "category", Before: nil, After: template.Category},
		{Field: "status", Before: nil, After: template.Status},
	}
}

// PublishDiff 生成发布动作的 diff（status 迁移）。
func PublishDiff(before, after string) []FieldDiff {
	return []FieldDiff{{Field: "status", Before: before, After: after}}
}

// DescribeDiff 生成人类可读的变更摘要（审计列表展示）。
func DescribeDiff(diff []FieldDiff) string {
	if len(diff) == 0 {
		return ""
	}
	return fmt.Sprintf("变更 %d 个字段", len(diff))
}

// ListRuleGroupsInput 是规则组列表查询输入。
type ListRuleGroupsInput struct {
	TenantID int64
	Status   string
	Keyword  string
	// Enabled 启用状态（nil=不限）；TemplateVersionID 所属模板；TargetAssetCode 目标资产；
	// LogicOperator 组内逻辑（AND/OR）。
	Enabled           *bool
	TemplateVersionID int64
	TargetAssetCode   string
	LogicOperator     string
	Page              int
	PageSize          int
}

// ListRuleGroups 分页查询规则组版本（含成员数）。
func (s *QcConfigService) ListRuleGroups(ctx context.Context, input ListRuleGroupsInput) ([]repository.RuleGroupVersionView, int64, error) {
	normalizePaging(&input.Page, &input.PageSize)
	var (
		groups []repository.RuleGroupVersionView
		total  int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		list, count, err := s.config.ListRuleGroupVersions(ctx, tx, input.TenantID, repository.RuleGroupVersionFilter{
			Status: input.Status, Keyword: input.Keyword, Page: input.Page, PageSize: input.PageSize,
			Enabled:           input.Enabled,
			TemplateVersionID: input.TemplateVersionID,
			TargetAssetCode:   input.TargetAssetCode,
			LogicOperator:     input.LogicOperator,
		})
		if err != nil {
			return err
		}
		groups, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询规则组列表失败", err)
	}
	return groups, total, nil
}

// ListRuleGroupMembers 读取规则组成员规则（组详情/成员核对）。
func (s *QcConfigService) ListRuleGroupMembers(ctx context.Context, tenantID, groupVersionID int64) ([]repository.RuleVersionView, error) {
	if groupVersionID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "group_version_id 必填")
	}
	var members []repository.RuleVersionView
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, err := s.config.ListRuleGroupMembers(ctx, tx, groupVersionID)
		if err != nil {
			return err
		}
		members = list
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询规则组成员失败", err)
	}
	return members, nil
}
