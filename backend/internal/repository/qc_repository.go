package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/qc/lifecycle"
)

// QcRepository 访问质控规则/模板/运行/问题等表（02 §5）。
type QcRepository struct{}

// NewQcRepository 构造仓储。
func NewQcRepository() *QcRepository { return &QcRepository{} }

// FindRuleVersion 读取规则版本（含闸口所需字段）。
func (r *QcRepository) FindRuleVersion(ctx context.Context, tx pgx.Tx, ruleVersionID int64) (*entity.QcRuleVersion, error) {
	const query = `
		SELECT id, COALESCE(tenant_id, 0), rule_code, rule_name, version, rule_type,
		       COALESCE(target_field_code, ''), rule_config, COALESCE(error_message_template, ''),
		       severity, COALESCE(category, ''), COALESCE(score_deduction, 0), COALESCE(remediation_strategy, ''),
		       status, needs_verify, is_enabled, published_at, COALESCE(updated_by, '')
		FROM qc_rule_versions WHERE id = $1`
	var rule entity.QcRuleVersion
	err := tx.QueryRow(ctx, query, ruleVersionID).Scan(
		&rule.ID, &rule.TenantID, &rule.RuleCode, &rule.RuleName, &rule.Version, &rule.RuleType,
		&rule.TargetFieldCode, &rule.RuleConfig, &rule.ErrorMessageTemplate, &rule.Severity,
		&rule.Category, &rule.ScoreDeduction, &rule.RemediationStrategy, &rule.Status,
		&rule.NeedsVerify, &rule.IsEnabled, &rule.PublishedAt, &rule.UpdatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询规则版本失败: %w", err)
	}
	return &rule, nil
}

// FindTemplateVersion 读取模板版本。
func (r *QcRepository) FindTemplateVersion(ctx context.Context, tx pgx.Tx, templateVersionID int64) (*entity.QcTemplateVersion, error) {
	const query = `
		SELECT id, COALESCE(tenant_id, 0), template_code, template_name, version,
		       COALESCE(category, ''), status, needs_verify, created_at, updated_at
		FROM qc_template_versions WHERE id = $1`
	var template entity.QcTemplateVersion
	err := tx.QueryRow(ctx, query, templateVersionID).Scan(
		&template.ID, &template.TenantID, &template.TemplateCode, &template.TemplateName,
		&template.Version, &template.Category, &template.Status, &template.NeedsVerify,
		&template.CreatedAt, &template.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询模板版本失败: %w", err)
	}
	return &template, nil
}

// FindRuleGroupVersion 读取规则组版本。
func (r *QcRepository) FindRuleGroupVersion(ctx context.Context, tx pgx.Tx, groupVersionID int64) (*entity.QcRuleGroupVersion, error) {
	const query = `
		SELECT id, COALESCE(tenant_id, 0), group_code, group_name, version, status, needs_verify, is_enabled
		FROM qc_rule_group_versions WHERE id = $1`
	var group entity.QcRuleGroupVersion
	err := tx.QueryRow(ctx, query, groupVersionID).Scan(
		&group.ID, &group.TenantID, &group.GroupCode, &group.GroupName, &group.Version,
		&group.Status, &group.NeedsVerify, &group.IsEnabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询规则组版本失败: %w", err)
	}
	return &group, nil
}

// ListTemplateAssetBindings 返回模板的资产绑定（alias → asset_code）。
func (r *QcRepository) ListTemplateAssetBindings(ctx context.Context, tx pgx.Tx, templateVersionID int64) ([]entity.TemplateAssetBinding, error) {
	const query = `
		SELECT asset_code, asset_alias, required_for_run
		FROM qc_template_asset_bindings
		WHERE template_version_id = $1
		ORDER BY asset_alias`
	rows, err := tx.Query(ctx, query, templateVersionID)
	if err != nil {
		return nil, fmt.Errorf("查询模板资产绑定失败: %w", err)
	}
	defer rows.Close()

	bindings := make([]entity.TemplateAssetBinding, 0, 4)
	for rows.Next() {
		var binding entity.TemplateAssetBinding
		if err := rows.Scan(&binding.AssetCode, &binding.AssetAlias, &binding.RequiredForRun); err != nil {
			return nil, fmt.Errorf("扫描模板资产绑定失败: %w", err)
		}
		bindings = append(bindings, binding)
	}
	return bindings, rows.Err()
}

// TemplateRuleRef 是模板成员引用（规则或规则组 + 顺序）。
type TemplateRuleRef struct {
	RuleVersionID      *int64
	RuleGroupVersionID *int64
	RuleOrder          int
}

// ListTemplateRules 返回模板成员（按顺序，仅启用项）。
func (r *QcRepository) ListTemplateRules(ctx context.Context, tx pgx.Tx, templateVersionID int64) ([]TemplateRuleRef, error) {
	const query = `
		SELECT rule_version_id, rule_group_version_id, COALESCE(rule_order, 0)
		FROM qc_template_rules
		WHERE template_version_id = $1 AND is_enabled = TRUE
		ORDER BY rule_order, id`
	rows, err := tx.Query(ctx, query, templateVersionID)
	if err != nil {
		return nil, fmt.Errorf("查询模板成员失败: %w", err)
	}
	defer rows.Close()

	refs := make([]TemplateRuleRef, 0, 8)
	for rows.Next() {
		var ref TemplateRuleRef
		if err := rows.Scan(&ref.RuleVersionID, &ref.RuleGroupVersionID, &ref.RuleOrder); err != nil {
			return nil, fmt.Errorf("扫描模板成员失败: %w", err)
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// ListRuleGroupRules 返回规则组成员规则 id（按顺序）。
func (r *QcRepository) ListRuleGroupRules(ctx context.Context, tx pgx.Tx, groupVersionID int64) ([]int64, error) {
	const query = `
		SELECT rule_version_id FROM qc_rule_group_rules
		WHERE rule_group_version_id = $1
		ORDER BY COALESCE(rule_order, 0), id`
	rows, err := tx.Query(ctx, query, groupVersionID)
	if err != nil {
		return nil, fmt.Errorf("查询规则组成员失败: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0, 8)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("扫描规则组成员失败: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// LoadClosureGraph 装配发布闸口所需的闭包对象图（21 §三）。
func (r *QcRepository) LoadClosureGraph(ctx context.Context, tx pgx.Tx, templateVersionID int64) (lifecycle.Graph, error) {
	graph := lifecycle.Graph{
		Rules:     map[int64]lifecycle.ObjectRef{},
		Groups:    map[int64]lifecycle.ObjectRef{},
		Templates: map[int64]lifecycle.ObjectRef{},
	}

	template, err := r.FindTemplateVersion(ctx, tx, templateVersionID)
	if err != nil {
		return graph, err
	}
	refs, err := r.ListTemplateRules(ctx, tx, templateVersionID)
	if err != nil {
		return graph, err
	}
	bindings, err := r.ListTemplateAssetBindings(ctx, tx, templateVersionID)
	if err != nil {
		return graph, err
	}
	assetCodes := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		assetCodes = append(assetCodes, binding.AssetCode)
	}

	target := lifecycle.ObjectRef{
		Type: lifecycle.TypeTemplate, ID: template.ID, Code: template.TemplateCode,
		Name: template.TemplateName, Version: template.Version, Status: template.Status,
		NeedsVerify: template.NeedsVerify, AssetCodes: assetCodes,
	}
	for _, ref := range refs {
		if ref.RuleVersionID != nil {
			target.RuleIDs = append(target.RuleIDs, *ref.RuleVersionID)
		}
		if ref.RuleGroupVersionID != nil {
			target.GroupIDs = append(target.GroupIDs, *ref.RuleGroupVersionID)
		}
	}
	graph.Templates[template.ID] = target

	for _, groupID := range target.GroupIDs {
		group, err := r.FindRuleGroupVersion(ctx, tx, groupID)
		if err != nil {
			continue // 交由闭包校验报告 missing_dependency
		}
		members, err := r.ListRuleGroupRules(ctx, tx, groupID)
		if err != nil {
			return graph, err
		}
		graph.Groups[group.ID] = lifecycle.ObjectRef{
			Type: lifecycle.TypeRuleGroup, ID: group.ID, Code: group.GroupCode, Name: group.GroupName,
			Version: group.Version, Status: group.Status, NeedsVerify: group.NeedsVerify, MemberIDs: members,
		}
	}

	ruleIDs := append([]int64{}, target.RuleIDs...)
	for _, group := range graph.Groups {
		ruleIDs = append(ruleIDs, group.MemberIDs...)
	}
	for _, ruleID := range ruleIDs {
		if _, exists := graph.Rules[ruleID]; exists {
			continue
		}
		rule, err := r.FindRuleVersion(ctx, tx, ruleID)
		if err != nil {
			continue // 交由闭包校验报告缺失
		}
		graph.Rules[rule.ID] = lifecycle.ObjectRef{
			Type: lifecycle.TypeRule, ID: rule.ID, Code: rule.RuleCode, Name: rule.RuleName,
			Version: rule.Version, Status: rule.Status, RuleType: rule.RuleType,
			NeedsVerify: rule.NeedsVerify, SQLTemplate: rule.SQLTemplate(),
		}
	}
	return graph, nil
}

// PublishTemplateVersion 把模板版本置为 published（闸口通过后调用）。
func (r *QcRepository) PublishTemplateVersion(ctx context.Context, tx pgx.Tx, templateVersionID int64, actor string) error {
	const query = `
		UPDATE qc_template_versions
		SET status = 'published', published_at = NOW(), published_by = NULLIF($2, ''),
		    updated_at = NOW(), updated_by = NULLIF($2, '')
		WHERE id = $1 AND status IN ('draft', 'review')`
	tag, err := tx.Exec(ctx, query, templateVersionID, actor)
	if err != nil {
		return fmt.Errorf("发布模板版本失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

// InsertQcSnapshot 创建 QC 快照（资产清单 + 契约版本钉住）。
func (r *QcRepository) InsertQcSnapshot(ctx context.Context, tx pgx.Tx, tenantID, captureBatchID, templateVersionID int64, snapshotNo string, manifests any) (int64, error) {
	const query = `
		INSERT INTO qc_snapshots (tenant_id, capture_batch_id, template_version_id, snapshot_no, asset_manifests)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, captureBatchID, templateVersionID, snapshotNo, manifests).Scan(&id); err != nil {
		return 0, fmt.Errorf("创建 QC 快照失败: %w", err)
	}
	return id, nil
}

// InsertQcRun 创建 QC 运行（初始 running）。
func (r *QcRepository) InsertQcRun(ctx context.Context, tx pgx.Tx, tenantID, snapshotID int64, runNo, mode, actor string, timeoutSeconds, maxIssues int) (int64, error) {
	const query = `
		INSERT INTO qc_runs (tenant_id, qc_snapshot_id, run_no, status, execution_mode,
		                     started_at, timeout_seconds, max_issues, created_by)
		VALUES ($1, $2, $3, 'running', $4, NOW(), $5, $6, NULLIF($7, ''))
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, snapshotID, runNo, mode, timeoutSeconds, maxIssues, actor).Scan(&id); err != nil {
		return 0, fmt.Errorf("创建 QC 运行失败: %w", err)
	}
	return id, nil
}

// UpdateQcRunStatus 更新运行状态与完成时间。
func (r *QcRepository) UpdateQcRunStatus(ctx context.Context, tx pgx.Tx, runID int64, status string) error {
	const query = `
		UPDATE qc_runs
		SET status = $2::varchar,
		    completed_at = CASE WHEN $2::text IN ('completed', 'failed', 'cancelled') THEN NOW() ELSE completed_at END,
		    updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, runID, status); err != nil {
		return fmt.Errorf("更新 QC 运行状态失败: %w", err)
	}
	return nil
}

// InsertQcSummary 写入单条规则的质控汇总。
func (r *QcRepository) InsertQcSummary(ctx context.Context, tx pgx.Tx, tenantID, runID, ruleVersionID int64, issueCount, totalChecked int, passRate, scoreDeduction float64, executionMs int) (int64, error) {
	const query = `
		INSERT INTO qc_summaries (tenant_id, qc_run_id, rule_version_id, total_checked, issue_count,
		                          pass_count, pass_rate, total_score_deduction, execution_time_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id`
	passCount := totalChecked - issueCount
	if passCount < 0 {
		passCount = 0
	}
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, runID, ruleVersionID, totalChecked, issueCount,
		passCount, passRate, scoreDeduction, executionMs).Scan(&id); err != nil {
		return 0, fmt.Errorf("写入 QC 汇总失败: %w", err)
	}
	return id, nil
}

// QcIssueRow 是待写入的问题行（02 §5.11）。
type QcIssueRow struct {
	IssueNo        string
	AssetCode      string
	RecordID       int64
	NaturalKey     string
	RuleVersionID  int64
	FieldCode      string
	FieldValue     string
	ErrorMessage   string
	Severity       string
	Category       string
	ScoreDeduction float64
}

// InsertQcIssues 批量写入问题（幂等：同 issue_no 忽略）。
func (r *QcRepository) InsertQcIssues(ctx context.Context, tx pgx.Tx, tenantID, runID, summaryID int64, rows []QcIssueRow) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	const query = `
		INSERT INTO qc_issues (tenant_id, qc_run_id, qc_summary_id, issue_no, asset_code, record_id,
		                       natural_key_value, rule_version_id, field_code, field_value,
		                       error_message, severity, category, score_deduction)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, NULLIF($9, ''), NULLIF($10, ''),
		        NULLIF($11, ''), NULLIF($12, ''), NULLIF($13, ''), $14)
		ON CONFLICT (tenant_id, issue_no) DO NOTHING`
	inserted := 0
	for _, row := range rows {
		tag, err := tx.Exec(ctx, query, tenantID, runID, summaryID, row.IssueNo, row.AssetCode, row.RecordID,
			row.NaturalKey, row.RuleVersionID, row.FieldCode, row.FieldValue, row.ErrorMessage,
			row.Severity, row.Category, row.ScoreDeduction)
		if err != nil {
			return inserted, fmt.Errorf("写入质控问题失败: %w", err)
		}
		inserted += int(tag.RowsAffected())
	}
	return inserted, nil
}

// ListQcRuns 列出质控运行。
// QcRunFilter 是质控运行列表的筛选条件（新增筛选项请同时补 service/handler 与用例）。
type QcRunFilter struct {
	Status  string // 运行状态精确匹配
	Keyword string // 运行号 / 执行人模糊匹配
}

func (r *QcRepository) ListQcRuns(ctx context.Context, tx pgx.Tx, tenantID int64, filter QcRunFilter, page, pageSize int) ([]entity.QcRun, int64, error) {
	// count 与 list 共用同一条件，避免"总数带条件、数据不带"这类不一致。
	const where = `
		WHERE tenant_id = $1
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR run_no ILIKE '%' || $3 || '%' OR COALESCE(created_by, '') ILIKE '%' || $3 || '%')`
	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM qc_runs`+where,
		tenantID, filter.Status, filter.Keyword).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计质控运行失败: %w", err)
	}

	const query = `
		SELECT id, tenant_id, qc_snapshot_id, run_no, status, COALESCE(execution_mode, ''),
		       started_at, completed_at, COALESCE(timeout_seconds, 0), COALESCE(max_issues, 0),
		       COALESCE(created_by, ''), created_at
		FROM qc_runs` + where + `
		ORDER BY id DESC LIMIT $4 OFFSET $5`
	rows, err := tx.Query(ctx, query, tenantID, filter.Status, filter.Keyword,
		pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询质控运行失败: %w", err)
	}
	defer rows.Close()

	runs := make([]entity.QcRun, 0, pageSize)
	for rows.Next() {
		var run entity.QcRun
		if err := rows.Scan(&run.ID, &run.TenantID, &run.QcSnapshotID, &run.RunNo, &run.Status,
			&run.ExecutionMode, &run.StartedAt, &run.CompletedAt, &run.TimeoutSeconds,
			&run.MaxIssues, &run.CreatedBy, &run.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("扫描质控运行失败: %w", err)
		}
		runs = append(runs, run)
	}
	return runs, total, rows.Err()
}

// FindQcRun 读取质控运行。
func (r *QcRepository) FindQcRun(ctx context.Context, tx pgx.Tx, runID int64) (*entity.QcRun, error) {
	const query = `
		SELECT id, tenant_id, qc_snapshot_id, run_no, status, COALESCE(execution_mode, ''),
		       started_at, completed_at, COALESCE(timeout_seconds, 0), COALESCE(max_issues, 0),
		       COALESCE(created_by, ''), created_at
		FROM qc_runs WHERE id = $1`
	var run entity.QcRun
	err := tx.QueryRow(ctx, query, runID).Scan(&run.ID, &run.TenantID, &run.QcSnapshotID, &run.RunNo,
		&run.Status, &run.ExecutionMode, &run.StartedAt, &run.CompletedAt, &run.TimeoutSeconds,
		&run.MaxIssues, &run.CreatedBy, &run.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询质控运行失败: %w", err)
	}
	return &run, nil
}

// ListQcSummaries 返回运行下的规则汇总。
// CountCaptureRowsWithGuard 统计"前提条件命中"的采集行数（guard 分母口径，000019/05 §四）。
//
// 为什么要单独统计：规则配了前提条件后，只有命中 guard 的行才参与判定；
// 若分母仍取整表行数，问题率会被未参与判定的行稀释（例如"有身份证号的行才校验姓名"，
// 分母却包含没身份证号的行）——两个规则的问题率将不可比。
//
// 安全性：guard 表达式由 buildRuleSQL 生成（字段名走标识符白名单、字面量已转义），
// 不是把用户输入直接拼接；表名同样走 pgx.Identifier 消毒。
func (r *QcRepository) CountCaptureRowsWithGuard(ctx context.Context, tx pgx.Tx, table string,
	captureBatchID int64, guard string) (int, error) {
	var count int
	query := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE capture_batch_id = $1 AND (%s)`,
		pgx.Identifier{table}.Sanitize(), guard)
	if err := tx.QueryRow(ctx, query, captureBatchID).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计前提条件命中行数失败: %w", err)
	}
	return count, nil
}

func (r *QcRepository) ListQcSummaries(ctx context.Context, tx pgx.Tx, runID int64) ([]entity.QcSummary, error) {
	const query = `
		SELECT s.id, s.tenant_id, s.qc_run_id, COALESCE(s.rule_version_id, 0),
		       COALESCE(r.rule_code, ''), COALESCE(r.rule_name, ''), COALESCE(r.severity, ''),
		       COALESCE(s.total_checked, 0), COALESCE(s.issue_count, 0), COALESCE(s.pass_count, 0),
		       COALESCE(s.pass_rate, 0), COALESCE(s.total_score_deduction, 0), COALESCE(s.execution_time_ms, 0)
		FROM qc_summaries s
		LEFT JOIN qc_rule_versions r ON r.id = s.rule_version_id
		WHERE s.qc_run_id = $1
		ORDER BY s.id`
	rows, err := tx.Query(ctx, query, runID)
	if err != nil {
		return nil, fmt.Errorf("查询质控汇总失败: %w", err)
	}
	defer rows.Close()

	summaries := make([]entity.QcSummary, 0, 8)
	for rows.Next() {
		var summary entity.QcSummary
		if err := rows.Scan(&summary.ID, &summary.TenantID, &summary.QcRunID, &summary.RuleVersionID,
			&summary.RuleCode, &summary.RuleName, &summary.Severity, &summary.TotalChecked,
			&summary.IssueCount, &summary.PassCount, &summary.PassRate, &summary.ScoreDeduction,
			&summary.ExecutionMs); err != nil {
			return nil, fmt.Errorf("扫描质控汇总失败: %w", err)
		}
		summaries = append(summaries, summary)
	}
	return summaries, rows.Err()
}

// QcIssueQuery 是问题检索条件。
type QcIssueQuery struct {
	RunID     int64
	AssetCode string
	Status    string
	Severity  string
	Page      int
	PageSize  int
}

// ListQcIssues 分页检索质控问题。
func (r *QcRepository) ListQcIssues(ctx context.Context, tx pgx.Tx, tenantID int64, query QcIssueQuery) ([]entity.QcIssue, int64, error) {
	const filter = `
		WHERE tenant_id = $1
		  AND ($2 = 0 OR qc_run_id = $2)
		  AND ($3 = '' OR asset_code = $3)
		  AND ($4 = '' OR status = $4)
		  AND ($5 = '' OR severity = $5)`
	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM qc_issues`+filter,
		tenantID, query.RunID, query.AssetCode, query.Status, query.Severity).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计质控问题失败: %w", err)
	}

	const listQuery = `
		SELECT id, tenant_id, qc_run_id, issue_no, asset_code, record_id,
		       COALESCE(natural_key_value, ''), COALESCE(rule_version_id, 0), COALESCE(field_code, ''),
		       COALESCE(field_value, ''), COALESCE(error_message, ''), COALESCE(severity, ''),
		       COALESCE(category, ''), COALESCE(score_deduction, 0), status, created_at
		FROM qc_issues` + filter + `
		ORDER BY id DESC LIMIT $6 OFFSET $7`
	rows, err := tx.Query(ctx, listQuery, tenantID, query.RunID, query.AssetCode, query.Status,
		query.Severity, query.PageSize, (query.Page-1)*query.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询质控问题失败: %w", err)
	}
	defer rows.Close()

	issues := make([]entity.QcIssue, 0, query.PageSize)
	for rows.Next() {
		var issue entity.QcIssue
		if err := rows.Scan(&issue.ID, &issue.TenantID, &issue.QcRunID, &issue.IssueNo, &issue.AssetCode,
			&issue.RecordID, &issue.NaturalKey, &issue.RuleVersionID, &issue.FieldCode, &issue.FieldValue,
			&issue.ErrorMessage, &issue.Severity, &issue.Category, &issue.ScoreDeduction,
			&issue.Status, &issue.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("扫描质控问题失败: %w", err)
		}
		issues = append(issues, issue)
	}
	return issues, total, rows.Err()
}

// SnapshotAssetManifest 是快照中的资产清单条目（钉住契约版本，06 §十九）。
type SnapshotAssetManifest struct {
	AssetCode         string `json:"asset_code"`
	AssetAlias        string `json:"asset_alias"`
	ContractVersionID int64  `json:"contract_version_id"`
	TableName         string `json:"table_name"`
}

// ListBatchAssetManifests 返回批次的资产清单（含契约版本与表名），用于快照。
func (r *QcRepository) ListBatchAssetManifests(ctx context.Context, tx pgx.Tx, captureBatchID int64) ([]SnapshotAssetManifest, error) {
	const query = `
		SELECT da.code, cba.contract_version_id, cv.version
		FROM capture_batch_assets cba
		JOIN data_assets da ON da.id = cba.asset_id
		JOIN data_contract_versions cv ON cv.id = cba.contract_version_id
		WHERE cba.capture_batch_id = $1
		ORDER BY da.code`
	rows, err := tx.Query(ctx, query, captureBatchID)
	if err != nil {
		return nil, fmt.Errorf("查询批次资产清单失败: %w", err)
	}
	defer rows.Close()

	manifests := make([]SnapshotAssetManifest, 0, 4)
	for rows.Next() {
		var manifest SnapshotAssetManifest
		if err := rows.Scan(&manifest.AssetCode, &manifest.ContractVersionID, &manifest.TableName); err != nil {
			return nil, fmt.Errorf("扫描批次资产清单失败: %w", err)
		}
		manifests = append(manifests, manifest)
	}
	return manifests, rows.Err()
}

// BatchStatus 读取批次状态（校验可执行性）。
func (r *QcRepository) BatchStatus(ctx context.Context, tx pgx.Tx, captureBatchID int64) (tenantID int64, status string, err error) {
	err = tx.QueryRow(ctx, `SELECT tenant_id, status FROM capture_batches WHERE id = $1`, captureBatchID).
		Scan(&tenantID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	if err != nil {
		return 0, "", fmt.Errorf("查询采集批次失败: %w", err)
	}
	return tenantID, status, nil
}

// ListOrgUnitIDs 返回租户下全部机构 id（用于把“全租户”会话展开为显式机构清单）。
func (r *QcRepository) ListOrgUnitIDs(ctx context.Context, tx pgx.Tx, tenantID int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM org_units WHERE tenant_id = $1 AND status = 'active' ORDER BY id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("查询组织单元失败: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0, 16)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("扫描组织单元失败: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// CountCaptureRows 统计批次内某资产表的行数（total_checked 口径）。
//
// table 必须来自已发布契约派生的 capture_* 表名（调用方已校验标识符）。
func (r *QcRepository) CountCaptureRows(ctx context.Context, tx pgx.Tx, table string, captureBatchID int64) (int, error) {
	var count int
	query := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE capture_batch_id = $1`, pgx.Identifier{table}.Sanitize())
	if err := tx.QueryRow(ctx, query, captureBatchID).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计采集行数失败: %w", err)
	}
	return count, nil
}
