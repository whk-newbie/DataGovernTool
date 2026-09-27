package repository

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
)

// QcVersionRepository 承载 QC 配置对象版本的生命周期写操作（21 §二 状态机）。
//
// 状态机：draft --publish--> published --deprecate--> deprecated（21 §2.2）。
// 所有写操作要求调用方已在租户事务内（RLS + 租户校验由 service 层完成）。
type QcVersionRepository struct{}

// NewQcVersionRepository 构造仓储。
func NewQcVersionRepository() *QcVersionRepository { return &QcVersionRepository{} }

// RuleDraftUpdate 是规则草稿内容更新参数（save draft）。
type RuleDraftUpdate struct {
	ID                   int64
	RuleName             string
	RuleType             string
	TargetFieldCode      string
	RuleConfig           map[string]any
	ErrorMessageTemplate string
	Severity             string
	Category             string
	ScoreDeduction       float64
	RemediationStrategy  string
	Actor                string
}

// UpdateRuleDraft 更新草稿规则内容（仅 status='draft' 允许，21 §2.2）。
//
// 返回受影响行数：0 表示版本不存在或不是 draft（由 service 区分并给出准确错误）。
func (r *QcVersionRepository) UpdateRuleDraft(ctx context.Context, tx pgx.Tx, update RuleDraftUpdate) (int64, error) {
	const query = `
		UPDATE qc_rule_versions
		SET rule_name = $2, rule_type = $3, target_field_code = NULLIF($4, ''),
		    rule_config = $5, error_message_template = NULLIF($6, ''),
		    severity = $7, category = NULLIF($8, ''), score_deduction = $9,
		    remediation_strategy = NULLIF($10, ''), updated_at = NOW(), updated_by = $11
		WHERE id = $1 AND status = 'draft'`
	tag, err := tx.Exec(ctx, query, update.ID, update.RuleName, update.RuleType, update.TargetFieldCode,
		update.RuleConfig, update.ErrorMessageTemplate, update.Severity, update.Category,
		update.ScoreDeduction, update.RemediationStrategy, update.Actor)
	if err != nil {
		return 0, fmt.Errorf("更新规则草稿失败: %w", err)
	}
	return tag.RowsAffected(), nil
}

// PublishRuleVersion 发布规则版本（draft → published，21 §2.2）。
func (r *QcVersionRepository) PublishRuleVersion(ctx context.Context, tx pgx.Tx, versionID int64, actor string) error {
	const query = `
		UPDATE qc_rule_versions
		SET status = 'published', published_at = NOW(), published_by = $2,
		    updated_at = NOW(), updated_by = $2
		WHERE id = $1 AND status = 'draft'`
	tag, err := tx.Exec(ctx, query, versionID, actor)
	if err != nil {
		return fmt.Errorf("发布规则版本失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(apperr.CodeCommonConflict, "规则版本不存在或不是 draft 状态，无法发布")
	}
	return nil
}

// DeprecateRuleVersion 废弃规则版本（published → deprecated，21 §2.2）。
func (r *QcVersionRepository) DeprecateRuleVersion(ctx context.Context, tx pgx.Tx, versionID int64, actor string) error {
	const query = `
		UPDATE qc_rule_versions
		SET status = 'deprecated', deprecated_at = NOW(), deprecated_by = $2,
		    updated_at = NOW(), updated_by = $2
		WHERE id = $1 AND status = 'published'`
	tag, err := tx.Exec(ctx, query, versionID, actor)
	if err != nil {
		return fmt.Errorf("废弃规则版本失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(apperr.CodeCommonConflict, "规则版本不存在或不是 published 状态，无法废弃")
	}
	return nil
}

// RuleAssetAliases 返回引用该规则的模板所声明的资产别名（用于 custom_sql 编译期校验）。
//
// 规则自身不声明别名（别名由模板的资产绑定给出），因此规则级发布闸口需要从引用它的模板反查，
// 否则 `{{asset:alias}}` 宏会被误判为"未声明别名"（21 §3.1 编译校验）。
func (r *QcVersionRepository) RuleAssetAliases(ctx context.Context, tx pgx.Tx, ruleVersionID int64) ([]string, error) {
	const query = `
		SELECT DISTINCT ab.asset_alias
		FROM qc_template_rules tr
		JOIN qc_template_asset_bindings ab ON ab.template_version_id = tr.template_version_id
		WHERE tr.rule_version_id = $1 AND COALESCE(ab.asset_alias, '') <> ''
		ORDER BY 1`
	rows, err := tx.Query(ctx, query, ruleVersionID)
	if err != nil {
		return nil, fmt.Errorf("查询规则资产别名失败: %w", err)
	}
	defer rows.Close()

	aliases := make([]string, 0, 4)
	for rows.Next() {
		var alias string
		if err := rows.Scan(&alias); err != nil {
			return nil, fmt.Errorf("扫描资产别名失败: %w", err)
		}
		aliases = append(aliases, alias)
	}
	return aliases, rows.Err()
}
