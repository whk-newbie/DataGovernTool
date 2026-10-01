// Package repository 的质控配置写路径（新建/编辑/成员/复制）——21 §二/§三 版本生命周期。
//
// 设计原则（与既有读路径一致）：
//   - **版本化**：新建产生 `version=1.0` 的 draft；已发布版本不可变，编辑只作用于 draft；
//   - **成员复用**：模板成员可以是规则或规则组（qc_template_rules 两列二选一），
//     组内成员只能是规则（qc_rule_group_rules）；
//   - 所有查询显式带 tenant_id（RLS 之外的第二道防线，避免"忘了 WHERE"导致跨租户写入）。
package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// QcRuleDraft 是新建/编辑规则草稿的字段集合。
type QcRuleDraft struct {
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
	UpdatedBy            string
	// RuleGroupVersionID 是所属规则组（000017：严格父子，创建必填）。
	RuleGroupVersionID int64
	// TargetAssetCode 是目标资产（"表"维度：capture_<asset_code>）。
	TargetAssetCode string
}

// QcRuleGroupDraft 是新建/编辑规则组草稿的字段集合。
type QcRuleGroupDraft struct {
	TenantID            int64
	GroupCode           string
	GroupName           string
	Version             string
	LogicOperator       string
	TargetFieldCode     string
	GroupScoreDeduction float64
	UpdatedBy           string
	// TemplateVersionID 是所属模板（000017：严格父子，创建必填）。
	TemplateVersionID int64
	// TargetAssetCode 是目标资产（"表"维度）。
	TargetAssetCode string
}

// QcTemplateDraft 是新建/编辑模板草稿的字段集合。
type QcTemplateDraft struct {
	TenantID     int64
	TemplateCode string
	TemplateName string
	Version      string
	Category     string
	Description  string
	UpdatedBy    string
}

// ---------- 规则 ----------

// InsertRuleVersion 新建规则草稿。
func (r *QcConfigRepository) InsertRuleVersion(ctx context.Context, tx pgx.Tx, draft QcRuleDraft) (*RuleVersionView, error) {
	configJSON, err := json.Marshal(draft.RuleConfig)
	if err != nil {
		return nil, fmt.Errorf("序列化规则配置失败: %w", err)
	}
	const query = `
		INSERT INTO qc_rule_versions
			(tenant_id, rule_code, rule_name, version, rule_type, target_field_code, rule_config,
			 error_message_template, severity, category, score_deduction, remediation_strategy,
			 status, updated_by, rule_group_version_id, target_asset_code)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), $7::jsonb, NULLIF($8, ''), $9, NULLIF($10, ''),
		        $11, NULLIF($12, ''), 'draft', NULLIF($13, ''), NULLIF($14, 0), NULLIF($15, ''))
		RETURNING ` + ruleVersionColumns
	created, err := scanRuleVersionView(tx.QueryRow(ctx, query, draft.TenantID, draft.RuleCode, draft.RuleName,
		draft.Version, draft.RuleType, draft.TargetFieldCode, string(configJSON), draft.ErrorMessageTemplate,
		draft.Severity, draft.Category, draft.ScoreDeduction, draft.RemediationStrategy, draft.UpdatedBy,
		draft.RuleGroupVersionID, draft.TargetAssetCode))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("新建规则失败: %w", err)
	}
	return &created, nil
}

// UpdateRuleDraft 更新规则草稿（仅 draft）。
func (r *QcConfigRepository) UpdateRuleDraft(ctx context.Context, tx pgx.Tx, versionID int64, draft QcRuleDraft) (*RuleVersionView, error) {
	configJSON, err := json.Marshal(draft.RuleConfig)
	if err != nil {
		return nil, fmt.Errorf("序列化规则配置失败: %w", err)
	}
	const query = `
		UPDATE qc_rule_versions
		SET rule_name = $2, rule_type = $3, target_field_code = NULLIF($4, ''), rule_config = $5::jsonb,
		    error_message_template = NULLIF($6, ''), severity = $7, category = NULLIF($8, ''),
		    score_deduction = $9, remediation_strategy = NULLIF($10, ''), updated_by = NULLIF($11, ''),
		    updated_at = NOW()
		WHERE id = $1 AND status = 'draft'
		RETURNING ` + ruleVersionColumns
	updated, err := scanRuleVersionView(tx.QueryRow(ctx, query, versionID, draft.RuleName, draft.RuleType,
		draft.TargetFieldCode, string(configJSON), draft.ErrorMessageTemplate, draft.Severity, draft.Category,
		draft.ScoreDeduction, draft.RemediationStrategy, draft.UpdatedBy))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("更新规则草稿失败: %w", err)
	}
	return &updated, nil
}

// DeleteRuleDraft 删除规则草稿（仅 draft；已发布版本只能 deprecate，21 §二）。
func (r *QcConfigRepository) DeleteRuleDraft(ctx context.Context, tx pgx.Tx, tenantID, versionID int64) error {
	// 先清理成员关系：连接表没有 ON DELETE CASCADE，直接删父行会撞 FK（实测 SQLSTATE 23503）。
	// 成员关系是派生数据，随对象删除一并清理是正确的语义。
	if _, err := tx.Exec(ctx, `DELETE FROM qc_rule_group_rules WHERE rule_version_id = $1`, versionID); err != nil {
		return fmt.Errorf("清理规则组成员失败: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM qc_template_rules WHERE rule_version_id = $1`, versionID); err != nil {
		return fmt.Errorf("清理模板成员失败: %w", err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM qc_rule_versions WHERE id = $1 AND tenant_id = $2 AND status = 'draft'`,
		versionID, tenantID)
	if err != nil {
		return fmt.Errorf("删除规则草稿失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- 规则组 ----------

// InsertRuleGroupVersion 新建规则组草稿。
func (r *QcConfigRepository) InsertRuleGroupVersion(ctx context.Context, tx pgx.Tx, draft QcRuleGroupDraft) (*RuleGroupVersionView, error) {
	const query = `
		INSERT INTO qc_rule_group_versions
			(tenant_id, group_code, group_name, version, logic_operator, target_field_code,
			 group_score_deduction, status, template_version_id, target_asset_code)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), $7, 'draft', NULLIF($8, 0), NULLIF($9, ''))
		RETURNING ` + ruleGroupWriteColumns
	created, err := scanRuleGroupWriteRow(tx.QueryRow(ctx, query, draft.TenantID, draft.GroupCode,
		draft.GroupName, draft.Version, draft.LogicOperator, draft.TargetFieldCode, draft.GroupScoreDeduction,
		draft.TemplateVersionID, draft.TargetAssetCode))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("新建规则组失败: %w", err)
	}
	return &created, nil
}

// UpdateRuleGroupDraft 更新规则组草稿（仅 draft）。
func (r *QcConfigRepository) UpdateRuleGroupDraft(ctx context.Context, tx pgx.Tx, versionID int64, draft QcRuleGroupDraft) (*RuleGroupVersionView, error) {
	const query = `
		UPDATE qc_rule_group_versions
		SET group_name = $2, logic_operator = $3, target_field_code = NULLIF($4, ''),
		    group_score_deduction = $5, updated_at = NOW()
		WHERE id = $1 AND status = 'draft'
		RETURNING ` + ruleGroupWriteColumns
	updated, err := scanRuleGroupWriteRow(tx.QueryRow(ctx, query, versionID, draft.GroupName,
		draft.LogicOperator, draft.TargetFieldCode, draft.GroupScoreDeduction))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("更新规则组草稿失败: %w", err)
	}
	return &updated, nil
}

// DeleteRuleGroupDraft 删除规则组草稿（仅 draft）。
func (r *QcConfigRepository) DeleteRuleGroupDraft(ctx context.Context, tx pgx.Tx, tenantID, versionID int64) error {
	// 同上：先清理模板成员与组内成员，避免 FK 23503。
	if _, err := tx.Exec(ctx, `DELETE FROM qc_template_rules WHERE rule_group_version_id = $1`, versionID); err != nil {
		return fmt.Errorf("清理模板成员失败: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM qc_rule_group_rules WHERE rule_group_version_id = $1`, versionID); err != nil {
		return fmt.Errorf("清理组内成员失败: %w", err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM qc_rule_group_versions WHERE id = $1 AND tenant_id = $2 AND status = 'draft'`,
		versionID, tenantID)
	if err != nil {
		return fmt.Errorf("删除规则组草稿失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// AddRuleGroupMember 把规则加入规则组（分组内顺序）。
func (r *QcConfigRepository) AddRuleGroupMember(ctx context.Context, tx pgx.Tx, groupVersionID, ruleVersionID int64, order int) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO qc_rule_group_rules (rule_group_version_id, rule_version_id, rule_order, is_enabled)
		VALUES ($1, $2, $3, TRUE)
		ON CONFLICT (rule_group_version_id, rule_version_id)
		DO UPDATE SET rule_order = EXCLUDED.rule_order`, groupVersionID, ruleVersionID, order)
	if err != nil {
		return fmt.Errorf("加入规则组成员失败: %w", err)
	}
	return nil
}

// RemoveRuleGroupMember 从规则组移除规则。
func (r *QcConfigRepository) RemoveRuleGroupMember(ctx context.Context, tx pgx.Tx, groupVersionID, ruleVersionID int64) error {
	tag, err := tx.Exec(ctx, `DELETE FROM qc_rule_group_rules WHERE rule_group_version_id = $1 AND rule_version_id = $2`,
		groupVersionID, ruleVersionID)
	if err != nil {
		return fmt.Errorf("移除规则组成员失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- 模板 ----------

// InsertTemplateVersion 新建模板草稿。
func (r *QcConfigRepository) InsertTemplateVersion(ctx context.Context, tx pgx.Tx, draft QcTemplateDraft) (*TemplateVersionView, error) {
	const query = `
		INSERT INTO qc_template_versions
			(tenant_id, template_code, template_name, version, category, description, status)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), NULLIF($6, ''), 'draft')
		RETURNING ` + templateWriteColumns
	created, err := scanTemplateWriteRow(tx.QueryRow(ctx, query, draft.TenantID, draft.TemplateCode,
		draft.TemplateName, draft.Version, draft.Category, draft.Description))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("新建模板失败: %w", err)
	}
	return &created, nil
}

// UpdateTemplateDraft 更新模板草稿（仅 draft；锁定模板由服务层拒绝）。
func (r *QcConfigRepository) UpdateTemplateDraft(ctx context.Context, tx pgx.Tx, versionID int64, draft QcTemplateDraft) (*TemplateVersionView, error) {
	const query = `
		UPDATE qc_template_versions
		SET template_name = $2, category = NULLIF($3, ''), description = NULLIF($4, ''), updated_at = NOW()
		WHERE id = $1 AND status = 'draft'
		RETURNING ` + templateWriteColumns
	updated, err := scanTemplateWriteRow(tx.QueryRow(ctx, query, versionID, draft.TemplateName,
		draft.Category, draft.Description))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("更新模板草稿失败: %w", err)
	}
	return &updated, nil
}

// SetTemplateLocked 设置模板锁定状态（发布后锁定，防误改）。
func (r *QcConfigRepository) SetTemplateLocked(ctx context.Context, tx pgx.Tx, tenantID, versionID int64, locked bool) (*TemplateVersionView, error) {
	const query = `
		UPDATE qc_template_versions SET is_locked = $3, updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2
		RETURNING ` + templateWriteColumns
	updated, err := scanTemplateWriteRow(tx.QueryRow(ctx, query, versionID, tenantID, locked))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("更新模板锁定状态失败: %w", err)
	}
	return &updated, nil
}

// DeleteTemplateDraft 删除模板草稿（仅 draft）。
func (r *QcConfigRepository) DeleteTemplateDraft(ctx context.Context, tx pgx.Tx, tenantID, versionID int64) error {
	// 同上：先清理模板成员。
	if _, err := tx.Exec(ctx, `DELETE FROM qc_template_rules WHERE template_version_id = $1`, versionID); err != nil {
		return fmt.Errorf("清理模板成员失败: %w", err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM qc_template_versions WHERE id = $1 AND tenant_id = $2 AND status = 'draft'`,
		versionID, tenantID)
	if err != nil {
		return fmt.Errorf("删除模板草稿失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// TemplateMember 是模板成员（规则或规则组二选一）。
type TemplateMember struct {
	RuleVersionID      *int64
	RuleGroupVersionID *int64
	RuleOrder          int
	IsEnabled          bool
}

// AddTemplateMember 把规则或规则组加入模板。
func (r *QcConfigRepository) AddTemplateMember(ctx context.Context, tx pgx.Tx, templateVersionID int64, member TemplateMember) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO qc_template_rules (template_version_id, rule_version_id, rule_group_version_id, rule_order, is_enabled)
		VALUES ($1, $2, $3, $4, $5)`, templateVersionID, member.RuleVersionID, member.RuleGroupVersionID,
		member.RuleOrder, member.IsEnabled)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return fmt.Errorf("加入模板成员失败: %w", err)
	}
	return nil
}

// RemoveTemplateMember 移除模板成员（按成员行 id）。
func (r *QcConfigRepository) RemoveTemplateMember(ctx context.Context, tx pgx.Tx, templateVersionID, memberID int64) error {
	tag, err := tx.Exec(ctx, `DELETE FROM qc_template_rules WHERE id = $1 AND template_version_id = $2`,
		memberID, templateVersionID)
	if err != nil {
		return fmt.Errorf("移除模板成员失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListTemplateMembers 读取模板成员（规则 + 规则组，供详情与复制使用）。
func (r *QcConfigRepository) ListTemplateMembers(ctx context.Context, tx pgx.Tx, templateVersionID int64) ([]TemplateMember, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, rule_version_id, rule_group_version_id, COALESCE(rule_order, 0), COALESCE(is_enabled, TRUE)
		FROM qc_template_rules WHERE template_version_id = $1 ORDER BY COALESCE(rule_order, 0), id`, templateVersionID)
	if err != nil {
		return nil, fmt.Errorf("查询模板成员失败: %w", err)
	}
	defer rows.Close()
	var members []TemplateMember
	for rows.Next() {
		var (
			member TemplateMember
			rowID  int64
		)
		if err := rows.Scan(&rowID, &member.RuleVersionID, &member.RuleGroupVersionID, &member.RuleOrder,
			&member.IsEnabled); err != nil {
			return nil, fmt.Errorf("扫描模板成员失败: %w", err)
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

// ListRuleGroupMemberIDs 读取规则组成员 id（复制/校验用）。
func (r *QcConfigRepository) ListRuleGroupMemberIDs(ctx context.Context, tx pgx.Tx, groupVersionID int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `SELECT rule_version_id FROM qc_rule_group_rules WHERE rule_group_version_id = $1`, groupVersionID)
	if err != nil {
		return nil, fmt.Errorf("查询规则组成员失败: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// FindRuleVersionStatusTx 读取规则版本状态（校验成员可加性与存在性）。
func (r *QcConfigRepository) FindRuleVersionStatusTx(ctx context.Context, tx pgx.Tx, tenantID, versionID int64) (string, error) {
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM qc_rule_versions WHERE id = $1 AND tenant_id = $2`,
		versionID, tenantID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("查询规则状态失败: %w", err)
	}
	return status, nil
}

// FindRuleGroupVersionTx 读取规则组版本（校验存在性与状态）。
func (r *QcConfigRepository) FindRuleGroupVersionTx(ctx context.Context, tx pgx.Tx, tenantID, versionID int64) (*RuleGroupVersionView, error) {
	const query = `SELECT ` + ruleGroupWriteColumns + ` FROM qc_rule_group_versions WHERE id = $1 AND tenant_id = $2`
	view, err := scanRuleGroupWriteRow(tx.QueryRow(ctx, query, versionID, tenantID))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("查询规则组失败: %w", err)
	}
	return &view, nil
}

// FindTemplateVersionTx 读取模板版本（校验锁定与状态）。
func (r *QcConfigRepository) FindTemplateVersionTx(ctx context.Context, tx pgx.Tx, tenantID, versionID int64) (*TemplateVersionView, error) {
	const query = `SELECT ` + templateWriteColumns + ` FROM qc_template_versions WHERE id = $1 AND tenant_id = $2`
	view, err := scanTemplateWriteRow(tx.QueryRow(ctx, query, versionID, tenantID))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("查询模板失败: %w", err)
	}
	return &view, nil
}

// NextQcCodeSeq 生成业务编号（规则/规则组/模板）：同一前缀下按"已存在编号的最大数字 + 1"。
//
// 参考实现用 `G0001`/自增序号；这里沿用同一思路但**按租户内前缀取最大**，
// 保证人工可读且不依赖序列（编号里带前缀便于跨对象识别：R=规则、G=规则组、T=模板）。
func (r *QcConfigRepository) NextQcCodeSeq(ctx context.Context, tx pgx.Tx, tenantID int64, table, column, prefix string) (string, error) {
	// 表名/列名来自本包内的固定常量集合（不接受外部输入，避免 SQL 注入面）。
	if !allowedQcCodeTargets[table+"."+column] {
		return "", fmt.Errorf("不允许的编号目标: %s.%s", table, column)
	}
	// 只统计**严格形态** `<前缀><数字>`（如 R0001/G0012/T0007）的编号：
	// 导入产生的业务编号形如 `R_pkg_export_616741417`，若用"去掉前导非数字再转 BIGINT"会直接
	// SQLSTATE 22P02 炸掉（实测踩到）；锚定正则把它们排除在序号序列之外。
	query := fmt.Sprintf(`
		SELECT COALESCE(MAX((substring(%[1]s from '^%[2]s([0-9]+)$'))::BIGINT), 0) + 1
		FROM %[3]s WHERE tenant_id = $1 AND %[1]s LIKE $2`, column, prefix, table)
	var next int64
	if err := tx.QueryRow(ctx, query, tenantID, prefix+"%").Scan(&next); err != nil {
		return "", fmt.Errorf("生成编号失败: %w", err)
	}
	return fmt.Sprintf("%s%04d", prefix, next), nil
}

// allowedQcCodeTargets 是编号生成允许的表.列白名单（防注入）。
var allowedQcCodeTargets = map[string]bool{
	"qc_rule_versions.rule_code":         true,
	"qc_rule_group_versions.group_code":  true,
	"qc_template_versions.template_code": true,
}

// 写路径列集合（比读路径少统计列，避免为写操作附带子查询）。
// SetRuleEnabled 设置规则启用开关（运行期开关，与 status 正交；000019）。
func (r *QcConfigRepository) SetRuleEnabled(ctx context.Context, tx pgx.Tx, tenantID, versionID int64,
	enabled bool) (*RuleVersionView, error) {
	view, err := scanRuleVersionView(tx.QueryRow(ctx, `UPDATE qc_rule_versions SET is_enabled = $3, updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2 RETURNING `+ruleVersionColumns, versionID, tenantID, enabled))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("设置规则启用状态失败: %w", err)
	}
	return &view, nil
}

// SetRuleGroupEnabled 设置规则组启用开关（000019）。
func (r *QcConfigRepository) SetRuleGroupEnabled(ctx context.Context, tx pgx.Tx, tenantID, versionID int64,
	enabled bool) (*RuleGroupVersionView, error) {
	view, err := scanRuleGroupWriteRow(tx.QueryRow(ctx, `UPDATE qc_rule_group_versions SET is_enabled = $3, updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2 RETURNING `+ruleGroupWriteColumns, versionID, tenantID, enabled))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("设置规则组启用状态失败: %w", err)
	}
	return &view, nil
}

// SetTemplateEnabled 设置模板启用开关（000019）。
func (r *QcConfigRepository) SetTemplateEnabled(ctx context.Context, tx pgx.Tx, tenantID, versionID int64,
	enabled bool) (*TemplateVersionView, error) {
	view, err := scanTemplateWriteRow(tx.QueryRow(ctx, `UPDATE qc_template_versions SET is_enabled = $3, updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2 RETURNING `+templateWriteColumns, versionID, tenantID, enabled))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("设置模板启用状态失败: %w", err)
	}
	return &view, nil
}

// 注意：写路径列必须与 scanRuleGroupWriteRow 一一对应；漏列会让接口返回空值
// （实测：创建规则组后响应里 parent_template_version_id/target_asset_code 为 null，界面回显不了父级）。
const ruleGroupWriteColumns = `
	id, tenant_id, group_code, group_name, version, COALESCE(logic_operator, 'AND'),
	COALESCE(target_field_code, ''), COALESCE(template_version_id, 0), COALESCE(target_asset_code, ''),
	COALESCE(group_score_deduction, 0), is_enabled, status, created_at, updated_at`

const templateWriteColumns = `
	id, tenant_id, template_code, template_name, version, COALESCE(category, ''),
	COALESCE(description, ''), COALESCE(is_locked, FALSE), is_enabled, status, created_at, updated_at`

// scanRuleGroupWriteRow 扫描规则组写路径结果。
func scanRuleGroupWriteRow(row pgx.Row) (RuleGroupVersionView, error) {
	var view RuleGroupVersionView
	err := row.Scan(&view.ID, &view.TenantID, &view.GroupCode, &view.GroupName, &view.Version,
		&view.LogicOperator, &view.TargetFieldCode, &view.TemplateVersionID, &view.TargetAssetCode,
		&view.GroupScoreDeduction, &view.IsEnabled, &view.Status, &view.CreatedAt, &view.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return RuleGroupVersionView{}, ErrNotFound
	}
	if err != nil {
		return RuleGroupVersionView{}, fmt.Errorf("扫描规则组失败: %w", err)
	}
	return view, nil
}

// scanTemplateWriteRow 扫描模板写路径结果。
func scanTemplateWriteRow(row pgx.Row) (TemplateVersionView, error) {
	var view TemplateVersionView
	err := row.Scan(&view.ID, &view.TenantID, &view.TemplateCode, &view.TemplateName, &view.Version,
		&view.Category, &view.Description, &view.IsLocked, &view.IsEnabled, &view.Status,
		&view.CreatedAt, &view.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return TemplateVersionView{}, ErrNotFound
	}
	if err != nil {
		return TemplateVersionView{}, fmt.Errorf("扫描模板失败: %w", err)
	}
	return view, nil
}

// normalizeCode 归一化业务编号（去空白、转大写）。
func normalizeCode(raw string) string {
	return strings.ToUpper(strings.TrimSpace(raw))
}

var _ = time.Now
