package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// QcConfigRepository 读取 QC 配置对象（规则/规则组/模板的版本视图；21 §二/§四）。
//
// 说明：M4/M5 已落库规则与模板版本（导入/发布路径），本仓储提供**只读**查询，
// 供前端配置页（25 §3.4）与变更历史（11 §4.5）使用；草稿编辑/发布/废弃的写路径
// 属 21 号后续实现，不在本次范围。
//
// 读取视图独立于 domain 实体（与 ImportBatch/ObjectChangeRecord 同风格）：
// 列表/详情需要 deprecated/updated 等审计列，而运行时实体只保留执行必需字段。
type QcConfigRepository struct{}

// NewQcConfigRepository 构造仓储。
func NewQcConfigRepository() *QcConfigRepository { return &QcConfigRepository{} }

// RuleVersionView 是规则版本读取视图（含生命周期审计列）。
type RuleVersionView struct {
	ID                   int64
	TenantID             int64
	RuleCode             string
	RuleName             string
	Version              string
	RuleType             string
	TargetFieldCode      string
	RuleConfig           map[string]any
	ErrorMessageTemplate string
	Severity             string
	Category             string
	ScoreDeduction       float64
	RemediationStrategy  string
	Status               string
	PublishedAt          *time.Time
	PublishedBy          string
	DeprecatedAt         *time.Time
	DeprecatedBy         string
	NeedsVerify          bool
	CreatedAt            time.Time
	UpdatedAt            time.Time
	UpdatedBy            string
	// IsEnabled 运行期启用开关（000019；与 status 正交）。
	IsEnabled bool
	// 父级链路（模板 › 规则组）：列表页要显示"这条规则属于谁"，
	// 否则改完规则不知道该去哪个模板下验证。历史数据可能为空（无父）。
	ParentGroupCode    string
	ParentGroupName    string
	ParentTemplateCode string
	ParentTemplateName string
}

// SQLTemplate 从 rule_config 取 SQL 模板（custom_sql 规则）。
func (v RuleVersionView) SQLTemplate() string {
	if v.RuleConfig == nil {
		return ""
	}
	if text, ok := v.RuleConfig["sql_template"].(string); ok {
		return text
	}
	return ""
}

// RuleVersionFilter 是规则版本列表过滤条件。
type RuleVersionFilter struct {
	Status   string
	Severity string
	Category string
	RuleType string
	// RuleCode 为精确匹配（前端"查看某编码版本历史"复用列表接口）。
	RuleCode string
	// Keyword 匹配 rule_code 或 rule_name（包含匹配）。
	Keyword string
	// Enabled 为启用状态筛选（nil=不限；true/false 精确匹配 is_enabled，000019）。
	Enabled *bool
	// RuleGroupVersionID 为所属规则组筛选（0=不限；严格父子下规则的归属是单值）。
	RuleGroupVersionID int64
	// TargetAssetCode 为目标资产筛选（空=不限）。
	TargetAssetCode string
	Page            int
	PageSize        int
}

// ruleVersionColumns 是规则版本查询列（保证列表/详情/历史三处一致）。
const ruleVersionColumns = `
	id, tenant_id, rule_code, rule_name, version, rule_type, COALESCE(target_field_code, ''),
	rule_config, COALESCE(error_message_template, ''), severity, COALESCE(category, ''),
	COALESCE(score_deduction, 0), COALESCE(remediation_strategy, ''), status,
	published_at, COALESCE(published_by, ''), deprecated_at, COALESCE(deprecated_by, ''),
	COALESCE(needs_verify, FALSE), is_enabled, created_at, updated_at, COALESCE(updated_by, '')`

// ListRuleVersions 分页查询规则版本（按 id 倒序，最新在前）。
func (r *QcConfigRepository) ListRuleVersions(ctx context.Context, tx pgx.Tx, tenantID int64, filter RuleVersionFilter) ([]RuleVersionView, int64, error) {
	const where = `
		WHERE tenant_id = $1
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR severity = $3)
		  AND ($4 = '' OR category = $4)
		  AND ($5 = '' OR rule_type = $5)
		  AND ($6 = '' OR rule_code = $6)
		  AND ($7 = '' OR rule_code ILIKE '%' || $7 || '%' OR rule_name ILIKE '%' || $7 || '%')
		  AND ($8::bool IS NULL OR is_enabled = $8)
		  AND ($9 = 0 OR rule_group_version_id = $9)
		  AND ($10 = '' OR target_asset_code = $10)`

	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM qc_rule_versions`+where,
		tenantID, filter.Status, filter.Severity, filter.Category, filter.RuleType,
		filter.RuleCode, filter.Keyword, filter.Enabled, filter.RuleGroupVersionID,
		filter.TargetAssetCode).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计规则版本失败: %w", err)
	}

	// 父级链路（模板 › 规则组）用**标量关联子查询**取：
	// ruleVersionColumns 是无别名列常量且被多处查询共用，改成 JOIN 会引入列名歧义、
	// 而要整体加前缀就得动所有调用点（风险大于收益）。
	const listQuery = `SELECT ` + ruleVersionColumns + `,
		       COALESCE((SELECT g.group_code FROM qc_rule_group_versions g
		                  WHERE g.id = qc_rule_versions.rule_group_version_id), ''),
		       COALESCE((SELECT g.group_name FROM qc_rule_group_versions g
		                  WHERE g.id = qc_rule_versions.rule_group_version_id), ''),
		       COALESCE((SELECT tpl.template_code FROM qc_template_versions tpl
		                  WHERE tpl.id = (SELECT g2.template_version_id FROM qc_rule_group_versions g2
		                                   WHERE g2.id = qc_rule_versions.rule_group_version_id)), ''),
		       COALESCE((SELECT tpl.template_name FROM qc_template_versions tpl
		                  WHERE tpl.id = (SELECT g2.template_version_id FROM qc_rule_group_versions g2
		                                   WHERE g2.id = qc_rule_versions.rule_group_version_id)), '')
		FROM qc_rule_versions` + where + `
		ORDER BY id DESC LIMIT $11 OFFSET $12`
	rows, err := tx.Query(ctx, listQuery,
		tenantID, filter.Status, filter.Severity, filter.Category, filter.RuleType,
		filter.RuleCode, filter.Keyword, filter.Enabled, filter.RuleGroupVersionID,
		filter.TargetAssetCode, filter.PageSize, (filter.Page-1)*filter.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询规则版本失败: %w", err)
	}
	defer rows.Close()

	versions := make([]RuleVersionView, 0, filter.PageSize)
	for rows.Next() {
		version, err := scanRuleVersionWithParent(rows)
		if err != nil {
			return nil, 0, err
		}
		versions = append(versions, version)
	}
	return versions, total, rows.Err()
}

// scanRuleVersionWithParent 扫描"规则版本 + 父级链路"（列表专用）。
func scanRuleVersionWithParent(row pgx.Row) (RuleVersionView, error) {
	var version RuleVersionView
	err := row.Scan(&version.ID, &version.TenantID, &version.RuleCode, &version.RuleName, &version.Version,
		&version.RuleType, &version.TargetFieldCode, &version.RuleConfig, &version.ErrorMessageTemplate,
		&version.Severity, &version.Category, &version.ScoreDeduction, &version.RemediationStrategy,
		&version.Status, &version.PublishedAt, &version.PublishedBy, &version.DeprecatedAt,
		&version.DeprecatedBy, &version.NeedsVerify, &version.IsEnabled, &version.CreatedAt, &version.UpdatedAt, &version.UpdatedBy,
		&version.ParentGroupCode, &version.ParentGroupName,
		&version.ParentTemplateCode, &version.ParentTemplateName)
	if errors.Is(err, pgx.ErrNoRows) {
		return RuleVersionView{}, ErrNotFound
	}
	if err != nil {
		return RuleVersionView{}, fmt.Errorf("查询规则版本（含父级）失败: %w", err)
	}
	return version, nil
}

// FindRuleVersion 读取单个规则版本（含租户校验）。
func (r *QcConfigRepository) FindRuleVersion(ctx context.Context, tx pgx.Tx, tenantID, versionID int64) (*RuleVersionView, error) {
	version, err := scanRuleVersionView(tx.QueryRow(ctx,
		`SELECT `+ruleVersionColumns+` FROM qc_rule_versions WHERE tenant_id = $1 AND id = $2`, tenantID, versionID))
	if err != nil {
		return nil, err
	}
	return &version, nil
}

// ListRuleVersionsByCode 读取同一 rule_code 的版本历史（新→旧，用于变更历史时间线）。
func (r *QcConfigRepository) ListRuleVersionsByCode(ctx context.Context, tx pgx.Tx, tenantID int64, ruleCode string) ([]RuleVersionView, error) {
	rows, err := tx.Query(ctx, `SELECT `+ruleVersionColumns+` FROM qc_rule_versions
		WHERE tenant_id = $1 AND rule_code = $2 ORDER BY id DESC`, tenantID, ruleCode)
	if err != nil {
		return nil, fmt.Errorf("查询规则版本历史失败: %w", err)
	}
	defer rows.Close()

	versions := make([]RuleVersionView, 0, 8)
	for rows.Next() {
		version, err := scanRuleVersionView(rows)
		if err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	return versions, rows.Err()
}

// RuleVersionStats 是规则版本状态统计。
type RuleVersionStats struct {
	Status string
	Count  int64
}

// CountRuleVersionsByStatus 统计各状态的规则版本数量（配置页概览）。
func (r *QcConfigRepository) CountRuleVersionsByStatus(ctx context.Context, tx pgx.Tx, tenantID int64) ([]RuleVersionStats, error) {
	rows, err := tx.Query(ctx, `SELECT status, COUNT(*) FROM qc_rule_versions
		WHERE tenant_id = $1 GROUP BY status ORDER BY status`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("统计规则状态失败: %w", err)
	}
	defer rows.Close()

	stats := make([]RuleVersionStats, 0, 4)
	for rows.Next() {
		var item RuleVersionStats
		if err := rows.Scan(&item.Status, &item.Count); err != nil {
			return nil, fmt.Errorf("扫描规则状态统计失败: %w", err)
		}
		stats = append(stats, item)
	}
	return stats, rows.Err()
}

// TemplateVersionView 是模板版本读取视图。
type TemplateVersionView struct {
	ID           int64
	TenantID     int64
	TemplateCode string
	TemplateName string
	Version      string
	Category     string
	Description  string
	Status       string
	// IsLocked 表示模板已锁定（000016 新增；锁定后不可编辑/增删成员）。
	IsLocked bool
	// IsEnabled 运行期启用开关（000019）。
	IsEnabled    bool
	PublishedAt  *time.Time
	PublishedBy  string
	DeprecatedAt *time.Time
	DeprecatedBy string
	NeedsVerify  bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
	UpdatedBy    string
	// RuleCount 是模板绑定的规则数（列表页展示，避免 N+1 查询）。
	RuleCount int
	// AssetCodes 是模板绑定的资产编码。
	AssetCodes []string
}

// TemplateVersionFilter 是模板版本列表过滤条件。
type TemplateVersionFilter struct {
	Status   string
	Category string
	Keyword  string
	// Enabled 启用状态（nil=不限，000019）。
	Enabled *bool
	// Locked 锁定状态（nil=不限，000016）。
	Locked *bool
	// AssetCode 绑定资产（空=不限；模板可绑定多个资产）。
	AssetCode string
	Page      int
	PageSize  int
}

// ListTemplateVersions 分页查询模板版本（含绑定规则数与资产，按 id 倒序）。
func (r *QcConfigRepository) ListTemplateVersions(ctx context.Context, tx pgx.Tx, tenantID int64, filter TemplateVersionFilter) ([]TemplateVersionView, int64, error) {
	const where = `
		WHERE tenant_id = $1
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR category = $3)
		  AND ($4 = '' OR template_code ILIKE '%' || $4 || '%' OR template_name ILIKE '%' || $4 || '%')
		  AND ($5::bool IS NULL OR is_enabled = $5)
		  AND ($6::bool IS NULL OR COALESCE(is_locked, FALSE) = $6)
		  AND ($7 = '' OR EXISTS (
		        SELECT 1 FROM qc_template_asset_bindings ab
		        WHERE ab.template_version_id = t.id AND ab.asset_code = $7
		  ))`

	var total int64
	// 注意：where 里引用了表别名 t（资产绑定子查询），故 count 也必须带同一别名，
	// 否则报 missing FROM-clause entry for table "t"（实测踩过）。
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM qc_template_versions t`+where,
		tenantID, filter.Status, filter.Category, filter.Keyword, filter.Enabled,
		filter.Locked, filter.AssetCode).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计模板版本失败: %w", err)
	}

	// 绑定关系用聚合子查询一次取回，避免逐行查询。
	const query = `
		SELECT t.id, t.tenant_id, t.template_code, t.template_name, t.version, COALESCE(t.category, ''),
		       COALESCE(t.description, ''), COALESCE(t.is_locked, FALSE), t.is_enabled,
		       t.status, t.published_at, COALESCE(t.published_by, ''), t.deprecated_at,
		       COALESCE(t.deprecated_by, ''), COALESCE(t.needs_verify, FALSE),
		       t.created_at, t.updated_at, COALESCE(t.updated_by, ''),
		       (SELECT COUNT(*) FROM qc_template_rules tr WHERE tr.template_version_id = t.id),
		       COALESCE((
		           SELECT array_agg(ab.asset_code ORDER BY ab.asset_code)
		           FROM qc_template_asset_bindings ab
		           WHERE ab.template_version_id = t.id
		       ), ARRAY[]::varchar[])
		FROM qc_template_versions t` + where + `
		ORDER BY t.id DESC LIMIT $8 OFFSET $9`
	rows, err := tx.Query(ctx, query, tenantID, filter.Status, filter.Category, filter.Keyword,
		filter.Enabled, filter.Locked, filter.AssetCode,
		filter.PageSize, (filter.Page-1)*filter.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询模板版本失败: %w", err)
	}
	defer rows.Close()

	versions := make([]TemplateVersionView, 0, filter.PageSize)
	for rows.Next() {
		var version TemplateVersionView
		if err := rows.Scan(&version.ID, &version.TenantID, &version.TemplateCode, &version.TemplateName,
			&version.Version, &version.Category, &version.Description, &version.IsLocked, &version.IsEnabled,
			&version.Status, &version.PublishedAt, &version.PublishedBy,
			&version.DeprecatedAt, &version.DeprecatedBy, &version.NeedsVerify, &version.CreatedAt,
			&version.UpdatedAt, &version.UpdatedBy, &version.RuleCount, &version.AssetCodes); err != nil {
			return nil, 0, fmt.Errorf("扫描模板版本失败: %w", err)
		}
		versions = append(versions, version)
	}
	return versions, total, rows.Err()
}

// scanRuleVersionView 统一扫描规则版本行。
func scanRuleVersionView(row pgx.Row) (RuleVersionView, error) {
	var version RuleVersionView
	err := row.Scan(&version.ID, &version.TenantID, &version.RuleCode, &version.RuleName, &version.Version,
		&version.RuleType, &version.TargetFieldCode, &version.RuleConfig, &version.ErrorMessageTemplate,
		&version.Severity, &version.Category, &version.ScoreDeduction, &version.RemediationStrategy,
		&version.Status, &version.PublishedAt, &version.PublishedBy, &version.DeprecatedAt,
		&version.DeprecatedBy, &version.NeedsVerify, &version.IsEnabled, &version.CreatedAt,
		&version.UpdatedAt, &version.UpdatedBy)
	if err == pgx.ErrNoRows {
		return RuleVersionView{}, ErrNotFound
	}
	if err != nil {
		return RuleVersionView{}, fmt.Errorf("查询规则版本失败: %w", err)
	}
	return version, nil
}

// RuleGroupVersionView 是规则组版本读取视图。
type RuleGroupVersionView struct {
	ID            int64
	TenantID      int64
	GroupCode     string
	GroupName     string
	Version       string
	LogicOperator string
	// TargetFieldCode 是字段级规则组的目标字段（000016 新增；为空表示跨字段组合规则）。
	TargetFieldCode string
	// TemplateVersionID 是所属模板（000017 严格父子）。
	TemplateVersionID int64
	// TargetAssetCode 是目标资产（"表"维度）。
	TargetAssetCode string
	// IsEnabled 运行期启用开关（000019）。
	IsEnabled           bool
	GroupScoreDeduction float64
	Status              string
	NeedsVerify         bool
	PublishedAt         *time.Time
	PublishedBy         string
	DeprecatedAt        *time.Time
	DeprecatedBy        string
	CreatedAt           time.Time
	UpdatedAt           time.Time
	UpdatedBy           string
	// RuleCount 是组内成员规则数（qc_rule_group_rules）。
	RuleCount int
	// EnabledRuleCount 是启用成员数（便于前端区分"含停用成员"）。
	EnabledRuleCount int
}

// RuleGroupVersionFilter 是规则组列表过滤条件。
type RuleGroupVersionFilter struct {
	Status  string
	Keyword string
	// Enabled 启用状态（nil=不限，000019）。
	Enabled *bool
	// TemplateVersionID 所属模板（0=不限；严格父子下组归属为单值）。
	TemplateVersionID int64
	// TargetAssetCode 目标资产（空=不限）。
	TargetAssetCode string
	// LogicOperator 组内逻辑（AND/OR，空=不限）。
	LogicOperator string
	Page          int
	PageSize      int
}

// ListRuleGroupVersions 分页查询规则组版本（含成员数，按 id 倒序）。
func (r *QcConfigRepository) ListRuleGroupVersions(ctx context.Context, tx pgx.Tx, tenantID int64, filter RuleGroupVersionFilter) ([]RuleGroupVersionView, int64, error) {
	const where = `
		WHERE tenant_id = $1
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR group_code ILIKE '%' || $3 || '%' OR group_name ILIKE '%' || $3 || '%')
		  AND ($4::bool IS NULL OR is_enabled = $4)
		  AND ($5 = 0 OR template_version_id = $5)
		  AND ($6 = '' OR target_asset_code = $6)
		  AND ($7 = '' OR logic_operator = $7)`

	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM qc_rule_group_versions`+where,
		tenantID, filter.Status, filter.Keyword, filter.Enabled, filter.TemplateVersionID,
		filter.TargetAssetCode, filter.LogicOperator).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计规则组版本失败: %w", err)
	}

	const query = `
		SELECT g.id, g.tenant_id, g.group_code, g.group_name, g.version,
		       COALESCE(g.logic_operator, ''), COALESCE(g.target_field_code, ''),
		       COALESCE(g.template_version_id, 0), COALESCE(g.target_asset_code, ''),
		       COALESCE(g.group_score_deduction, 0), g.is_enabled, g.status,
		       COALESCE(g.needs_verify, FALSE), g.published_at, COALESCE(g.published_by, ''),
		       g.deprecated_at, COALESCE(g.deprecated_by, ''), g.created_at, g.updated_at,
		       COALESCE(g.updated_by, ''),
		       (SELECT COUNT(*) FROM qc_rule_group_rules gr WHERE gr.rule_group_version_id = g.id),
		       (SELECT COUNT(*) FROM qc_rule_group_rules gr
		         WHERE gr.rule_group_version_id = g.id AND COALESCE(gr.is_enabled, TRUE))
		FROM qc_rule_group_versions g` + where + `
		ORDER BY g.id DESC LIMIT $8 OFFSET $9`
	rows, err := tx.Query(ctx, query, tenantID, filter.Status, filter.Keyword, filter.Enabled,
		filter.TemplateVersionID, filter.TargetAssetCode, filter.LogicOperator,
		filter.PageSize, (filter.Page-1)*filter.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询规则组版本失败: %w", err)
	}
	defer rows.Close()

	groups := make([]RuleGroupVersionView, 0, filter.PageSize)
	for rows.Next() {
		var group RuleGroupVersionView
		if err := rows.Scan(&group.ID, &group.TenantID, &group.GroupCode, &group.GroupName,
			&group.Version, &group.LogicOperator, &group.TargetFieldCode, &group.TemplateVersionID,
			&group.TargetAssetCode, &group.GroupScoreDeduction, &group.IsEnabled, &group.Status,
			&group.NeedsVerify, &group.PublishedAt, &group.PublishedBy, &group.DeprecatedAt,
			&group.DeprecatedBy, &group.CreatedAt, &group.UpdatedAt, &group.UpdatedBy,
			&group.RuleCount, &group.EnabledRuleCount); err != nil {
			return nil, 0, fmt.Errorf("扫描规则组版本失败: %w", err)
		}
		groups = append(groups, group)
	}
	return groups, total, rows.Err()
}

// ListRuleGroupMembers 读取规则组成员（含规则编码/名称/状态，供组详情展示）。
func (r *QcConfigRepository) ListRuleGroupMembers(ctx context.Context, tx pgx.Tx, groupVersionID int64) ([]RuleVersionView, error) {
	// 用 CTE 承载"组内顺序"，主查询只面对 qc_rule_versions 一张表：
	// 直接 JOIN 会让 ruleVersionColumns 里的裸列（id/tenant_id/...）产生歧义（42702）。
	const query = `
		WITH ordered AS (
		    SELECT gr.rule_version_id, COALESCE(gr.rule_order, 0) AS rule_order
		    FROM qc_rule_group_rules gr
		    WHERE gr.rule_group_version_id = $1
		)
		SELECT ` + ruleVersionColumns + `
		FROM qc_rule_versions
		JOIN ordered ON ordered.rule_version_id = qc_rule_versions.id
		ORDER BY ordered.rule_order, qc_rule_versions.rule_code`
	rows, err := tx.Query(ctx, query, groupVersionID)
	if err != nil {
		return nil, fmt.Errorf("查询规则组成员失败: %w", err)
	}
	defer rows.Close()

	members := make([]RuleVersionView, 0, 8)
	for rows.Next() {
		member, err := scanRuleVersionView(rows)
		if err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, rows.Err()
}
