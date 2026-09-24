package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/rulespkg"
)

// QcPackageRepository 访问质控规则包导入批次与导出作业（12 §四/§5，表见 000005）。
type QcPackageRepository struct{}

// NewQcPackageRepository 构造仓储。
func NewQcPackageRepository() *QcPackageRepository { return &QcPackageRepository{} }

// ImportBatch 是导入批次读取视图。
type ImportBatch struct {
	ID                int64
	TenantID          int64
	CreatedBy         string
	SourceFormat      string
	FormatVersion     string
	PackageName       string
	FileSizeBytes     int64
	ParseStatus       string
	ParseError        string
	TotalRules        int
	TotalTemplates    int
	ReferencedAssets  []string
	FieldDependencies map[string][]string
	StaticCheckStatus string
	FieldCheckStatus  string
	FieldCheckReport  map[string]any
	ConflictAnalysis  []map[string]any
	ApplyStatus       string
	ApplyStats        map[string]any
	StrictFieldCheck  bool
	PreviewToken      string
	PreviewExpiresAt  *time.Time
	// BackgroundJobID 是异步执行作业 id（12 §5.5 异步导入；同步执行时为 nil）。
	BackgroundJobID *int64
	CreatedAt       time.Time
}

// InsertArtifact 记录上传文件产物（03 §7.3；12 §5.1 artifact_id 必填的来源）。
//
// 说明：M5 未接对象存储，storage_uri 使用 `pending://` 占位（内容以请求体传入，
// 后续接入 MinIO 时改为真实 s3:// 路径并只存 artifact_id）。
func (r *QcPackageRepository) InsertArtifact(ctx context.Context, tx pgx.Tx, tenantID int64, fileName string, size int64, checksum, uploadedBy string) (int64, error) {
	const query = `
		INSERT INTO artifacts (tenant_id, artifact_type, file_name, original_name, file_size, mime_type,
		    storage_uri, checksum, uploaded_by)
		VALUES ($1, 'import_file', $2, $2, $3, 'application/x-yaml', 'pending://qc-package', NULLIF($4, ''), NULLIF($5, ''))
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, defaultString(fileName, "rules-package.yaml"), size, checksum, uploadedBy).Scan(&id); err != nil {
		return 0, fmt.Errorf("记录上传产物失败: %w", err)
	}
	return id, nil
}

// InsertImportBatch 写入导入批次（解析前置：先落文件元信息）。
func (r *QcPackageRepository) InsertImportBatch(ctx context.Context, tx pgx.Tx, tenantID, artifactID int64, actor, sourceFormat, packageName string, fileSize int64) (int64, error) {
	const query = `
		INSERT INTO qc_config_import_batches (tenant_id, artifact_id, created_by, source_format, package_name, file_size_bytes,
		    parse_status, apply_status)
		VALUES ($1, $2, NULLIF($3, ''), $4, NULLIF($5, ''), $6, 'parsing', 'pending')
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, artifactID, actor, sourceFormat, packageName, fileSize).Scan(&id); err != nil {
		return 0, fmt.Errorf("创建导入批次失败: %w", err)
	}
	return id, nil
}

// UpdateImportPreview 回写解析与校验结果（预览阶段）。
func (r *QcPackageRepository) UpdateImportPreview(ctx context.Context, tx pgx.Tx, batchID int64, update ImportPreviewUpdate) error {
	const query = `
		UPDATE qc_config_import_batches
		SET format_version = NULLIF($2, ''), package_name = COALESCE(NULLIF($3, ''), package_name),
		    parse_status = $4::varchar, parse_error = NULLIF($5, ''),
		    total_rules = $6, total_rule_groups = $7, total_templates = $8,
		    referenced_asset_codes = $9, field_dependencies = $10,
		    static_check_status = NULLIF($11, ''), field_check_status = NULLIF($12, ''),
		    field_check_report = $13, conflict_analysis = $14,
		    preview_token = NULLIF($15, ''), preview_expires_at = $16,
		    updated_at = NOW()
		WHERE id = $1`
	_, err := tx.Exec(ctx, query, batchID, update.FormatVersion, update.PackageName, update.ParseStatus,
		update.ParseError, update.TotalRules, update.TotalRuleGroups, update.TotalTemplates,
		update.ReferencedAssets, update.FieldDependencies, update.StaticCheckStatus,
		update.FieldCheckStatus, update.FieldCheckReport, update.ConflictAnalysis,
		update.PreviewToken, update.PreviewExpiresAt)
	if err != nil {
		return fmt.Errorf("回写导入预览结果失败: %w", err)
	}
	return nil
}

// ImportPreviewUpdate 是预览结果更新参数。
type ImportPreviewUpdate struct {
	FormatVersion     string
	PackageName       string
	ParseStatus       string
	ParseError        string
	TotalRules        int
	TotalRuleGroups   int
	TotalTemplates    int
	ReferencedAssets  []string
	FieldDependencies map[string][]string
	StaticCheckStatus string
	FieldCheckStatus  string
	FieldCheckReport  any
	ConflictAnalysis  any
	PreviewToken      string
	PreviewExpiresAt  *time.Time
	// StrictFieldCheckPending 占位：硬校验拒绝时记录（便于前端展示“已拒绝”原因）。
	StrictFieldCheckPending bool
}

// FindImportBatch 读取导入批次。
func (r *QcPackageRepository) FindImportBatch(ctx context.Context, tx pgx.Tx, batchID int64) (*ImportBatch, error) {
	const query = `
		SELECT id, tenant_id, COALESCE(created_by, ''), source_format, COALESCE(format_version, ''),
		       COALESCE(package_name, ''), COALESCE(file_size_bytes, 0), parse_status, COALESCE(parse_error, ''),
		       COALESCE(total_rules, 0), COALESCE(total_templates, 0), referenced_asset_codes,
		       field_dependencies, COALESCE(static_check_status, ''), COALESCE(field_check_status, ''),
		       field_check_report, conflict_analysis, apply_status, apply_stats,
		       COALESCE(strict_field_check, FALSE), COALESCE(preview_token, ''), preview_expires_at,
		       background_job_id, created_at
		FROM qc_config_import_batches WHERE id = $1`
	var batch ImportBatch
	err := tx.QueryRow(ctx, query, batchID).Scan(&batch.ID, &batch.TenantID, &batch.CreatedBy,
		&batch.SourceFormat, &batch.FormatVersion, &batch.PackageName, &batch.FileSizeBytes,
		&batch.ParseStatus, &batch.ParseError, &batch.TotalRules, &batch.TotalTemplates,
		&batch.ReferencedAssets, &batch.FieldDependencies, &batch.StaticCheckStatus,
		&batch.FieldCheckStatus, &batch.FieldCheckReport, &batch.ConflictAnalysis,
		&batch.ApplyStatus, &batch.ApplyStats, &batch.StrictFieldCheck,
		&batch.PreviewToken, &batch.PreviewExpiresAt, &batch.BackgroundJobID, &batch.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询导入批次失败: %w", err)
	}
	return &batch, nil
}

// UpdateImportApply 回写执行结果。
func (r *QcPackageRepository) UpdateImportApply(ctx context.Context, tx pgx.Tx, batchID int64, status string, stats any) error {
	const query = `
		UPDATE qc_config_import_batches
		SET apply_status = $2::varchar, apply_stats = $3, updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, batchID, status, stats); err != nil {
		return fmt.Errorf("回写导入执行结果失败: %w", err)
	}
	return nil
}

// BindImportBackgroundJob 把导入批次关联到异步执行作业（03 §7.1 承载表关联字段）。
func (r *QcPackageRepository) BindImportBackgroundJob(ctx context.Context, tx pgx.Tx, batchID, jobID int64) error {
	const query = `
		UPDATE qc_config_import_batches
		SET background_job_id = $2, updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, batchID, jobID); err != nil {
		return fmt.Errorf("关联导入作业失败: %w", err)
	}
	return nil
}

// ListImportBatches 列出导入批次。
func (r *QcPackageRepository) ListImportBatches(ctx context.Context, tx pgx.Tx, tenantID int64, page, pageSize int) ([]ImportBatch, int64, error) {
	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM qc_config_import_batches WHERE tenant_id = $1`, tenantID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计导入批次失败: %w", err)
	}

	const query = `
		SELECT id, tenant_id, COALESCE(created_by, ''), source_format, COALESCE(format_version, ''),
		       COALESCE(package_name, ''), COALESCE(file_size_bytes, 0), parse_status, COALESCE(parse_error, ''),
		       COALESCE(total_rules, 0), COALESCE(total_templates, 0), referenced_asset_codes,
		       field_dependencies, COALESCE(static_check_status, ''), COALESCE(field_check_status, ''),
		       field_check_report, conflict_analysis, apply_status, apply_stats,
		       COALESCE(strict_field_check, FALSE), COALESCE(preview_token, ''), preview_expires_at, created_at
		FROM qc_config_import_batches WHERE tenant_id = $1
		ORDER BY id DESC LIMIT $2 OFFSET $3`
	rows, err := tx.Query(ctx, query, tenantID, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询导入批次失败: %w", err)
	}
	defer rows.Close()

	batches := make([]ImportBatch, 0, pageSize)
	for rows.Next() {
		var batch ImportBatch
		if err := rows.Scan(&batch.ID, &batch.TenantID, &batch.CreatedBy, &batch.SourceFormat,
			&batch.FormatVersion, &batch.PackageName, &batch.FileSizeBytes, &batch.ParseStatus,
			&batch.ParseError, &batch.TotalRules, &batch.TotalTemplates, &batch.ReferencedAssets,
			&batch.FieldDependencies, &batch.StaticCheckStatus, &batch.FieldCheckStatus,
			&batch.FieldCheckReport, &batch.ConflictAnalysis, &batch.ApplyStatus, &batch.ApplyStats,
			&batch.StrictFieldCheck, &batch.PreviewToken, &batch.PreviewExpiresAt, &batch.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("扫描导入批次失败: %w", err)
		}
		batches = append(batches, batch)
	}
	return batches, total, rows.Err()
}

// LoadExistingRuleObjects 加载目标租户已存在的规则编码与版本（冲突分析）。
func (r *QcPackageRepository) LoadExistingRuleObjects(ctx context.Context, tx pgx.Tx, tenantID int64, codes []string) (map[string]rulespkg.ExistingObject, error) {
	if len(codes) == 0 {
		return map[string]rulespkg.ExistingObject{}, nil
	}
	const query = `
		SELECT DISTINCT ON (rule_code) rule_code, version, status
		FROM qc_rule_versions
		WHERE (tenant_id = $1 OR tenant_id IS NULL) AND rule_code = ANY($2)
		ORDER BY rule_code, id DESC`
	rows, err := tx.Query(ctx, query, tenantID, codes)
	if err != nil {
		return nil, fmt.Errorf("查询既有规则失败: %w", err)
	}
	defer rows.Close()

	result := map[string]rulespkg.ExistingObject{}
	for rows.Next() {
		var object rulespkg.ExistingObject
		if err := rows.Scan(&object.Code, &object.Version, &object.Status); err != nil {
			return nil, fmt.Errorf("扫描既有规则失败: %w", err)
		}
		result[object.Code] = object
	}
	return result, rows.Err()
}

// LoadExistingTemplateObjects 加载目标租户已存在的模板编码与版本。
func (r *QcPackageRepository) LoadExistingTemplateObjects(ctx context.Context, tx pgx.Tx, tenantID int64, codes []string) (map[string]rulespkg.ExistingObject, error) {
	if len(codes) == 0 {
		return map[string]rulespkg.ExistingObject{}, nil
	}
	const query = `
		SELECT DISTINCT ON (template_code) template_code, version, status
		FROM qc_template_versions
		WHERE (tenant_id = $1 OR tenant_id IS NULL) AND template_code = ANY($2)
		ORDER BY template_code, id DESC`
	rows, err := tx.Query(ctx, query, tenantID, codes)
	if err != nil {
		return nil, fmt.Errorf("查询既有模板失败: %w", err)
	}
	defer rows.Close()

	result := map[string]rulespkg.ExistingObject{}
	for rows.Next() {
		var object rulespkg.ExistingObject
		if err := rows.Scan(&object.Code, &object.Version, &object.Status); err != nil {
			return nil, fmt.Errorf("扫描既有模板失败: %w", err)
		}
		result[object.Code] = object
	}
	return result, rows.Err()
}

// NextRuleVersion 计算导入时新分配的规则版本（现有最新版本 +1 patch，简化策略）。
func (r *QcPackageRepository) NextRuleVersion(ctx context.Context, tx pgx.Tx, tenantID int64, ruleCode string) (string, error) {
	const query = `
		SELECT version FROM qc_rule_versions
		WHERE (tenant_id = $1 OR tenant_id IS NULL) AND rule_code = $2
		ORDER BY id DESC LIMIT 1`
	var current string
	err := tx.QueryRow(ctx, query, tenantID, ruleCode).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return "1.0.0", nil
	}
	if err != nil {
		return "", fmt.Errorf("查询规则版本失败: %w", err)
	}
	return bumpPatch(current), nil
}

// NextTemplateVersion 计算导入时新分配的模板版本。
func (r *QcPackageRepository) NextTemplateVersion(ctx context.Context, tx pgx.Tx, tenantID int64, templateCode string) (string, error) {
	const query = `
		SELECT version FROM qc_template_versions
		WHERE (tenant_id = $1 OR tenant_id IS NULL) AND template_code = $2
		ORDER BY id DESC LIMIT 1`
	var current string
	err := tx.QueryRow(ctx, query, tenantID, templateCode).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return "1.0.0", nil
	}
	if err != nil {
		return "", fmt.Errorf("查询模板版本失败: %w", err)
	}
	return bumpPatch(current), nil
}

// NextRuleGroupVersion 计算导入时新分配的规则组版本。
func (r *QcPackageRepository) NextRuleGroupVersion(ctx context.Context, tx pgx.Tx, tenantID int64, groupCode string) (string, error) {
	const query = `
		SELECT version FROM qc_rule_group_versions
		WHERE (tenant_id = $1 OR tenant_id IS NULL) AND group_code = $2
		ORDER BY id DESC LIMIT 1`
	var current string
	err := tx.QueryRow(ctx, query, tenantID, groupCode).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return "1.0.0", nil
	}
	if err != nil {
		return "", fmt.Errorf("查询规则组版本失败: %w", err)
	}
	return bumpPatch(current), nil
}

// UpdateExportJobStatus 更新导出作业状态。
func (r *QcPackageRepository) UpdateExportJobStatus(ctx context.Context, tx pgx.Tx, jobID int64, status, errorMessage string) error {
	const query = `
		UPDATE qc_config_export_jobs
		SET status = $2::varchar, error_message = NULLIF($3, ''), updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, jobID, status, errorMessage); err != nil {
		return fmt.Errorf("更新导出作业状态失败: %w", err)
	}
	return nil
}

// LoadPublishedRuleExport 按编码读取最新已发布规则为导出结构。
func (r *QcPackageRepository) LoadPublishedRuleExport(ctx context.Context, tx pgx.Tx, tenantID int64, ruleCode string) (*rulespkg.RuleExport, error) {
	const query = `
		SELECT id FROM qc_rule_versions
		WHERE (tenant_id = $1 OR tenant_id IS NULL) AND rule_code = $2 AND status = 'published'
		ORDER BY id DESC LIMIT 1`
	var ruleVersionID int64
	err := tx.QueryRow(ctx, query, tenantID, ruleCode).Scan(&ruleVersionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询已发布规则失败: %w", err)
	}
	return r.LoadRuleExport(ctx, tx, ruleVersionID)
}

// LoadPublishedRuleGroupExport 按编码读取最新已发布规则组为导出结构。
func (r *QcPackageRepository) LoadPublishedRuleGroupExport(ctx context.Context, tx pgx.Tx, tenantID int64, groupCode string) (*rulespkg.RuleGroupExport, error) {
	const query = `
		SELECT id FROM qc_rule_group_versions
		WHERE (tenant_id = $1 OR tenant_id IS NULL) AND group_code = $2 AND status = 'published'
		ORDER BY id DESC LIMIT 1`
	var groupVersionID int64
	err := tx.QueryRow(ctx, query, tenantID, groupCode).Scan(&groupVersionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询已发布规则组失败: %w", err)
	}
	return r.LoadRuleGroupExport(ctx, tx, groupVersionID)
}

// InsertDraftRule 以 draft 状态写入规则（导入落草稿，不直接发布，12 §5.5）。
func (r *QcPackageRepository) InsertDraftRule(ctx context.Context, tx pgx.Tx, tenantID int64, rule rulespkg.RuleExport, version, actor string) (int64, error) {
	config := rule.RuleConfig
	if config == nil {
		config = map[string]any{}
	}
	if rule.RuleType == "custom_sql" && rule.SQLTemplate != "" {
		config["sql_template"] = rule.SQLTemplate
	}
	const query = `
		INSERT INTO qc_rule_versions (tenant_id, rule_code, rule_name, version, rule_type, target_field_code,
		    rule_config, error_message_template, severity, category, score_deduction, remediation_strategy,
		    status, updated_by)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), $7, NULLIF($8, ''), $9, NULLIF($10, ''),
		        $11, NULLIF($12, ''), 'draft', NULLIF($13, ''))
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, rule.RuleCode, rule.RuleName, version, rule.RuleType,
		rule.TargetFieldCode, config, rule.ErrorMessageTemplate, defaultString(rule.Severity, "error"),
		rule.Category, rule.ScoreDeduction, rule.RemediationStrategy, actor).Scan(&id); err != nil {
		return 0, fmt.Errorf("写入规则草稿失败: %w", err)
	}
	return id, nil
}

// InsertDraftRuleGroup 写入规则组草稿及其成员。
func (r *QcPackageRepository) InsertDraftRuleGroup(ctx context.Context, tx pgx.Tx, tenantID int64, group rulespkg.RuleGroupExport, version, actor string, ruleIDs map[string]int64) (int64, error) {
	const query = `
		INSERT INTO qc_rule_group_versions (tenant_id, group_code, group_name, version, logic_operator, status)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), 'draft')
		RETURNING id`
	var groupID int64
	if err := tx.QueryRow(ctx, query, tenantID, group.GroupCode, group.GroupName, version,
		defaultString(group.LogicOperator, "AND")).Scan(&groupID); err != nil {
		return 0, fmt.Errorf("写入规则组草稿失败: %w", err)
	}
	for index, ref := range group.RuleRefs {
		ruleID, ok := ruleIDs[ref.Ref]
		if !ok {
			return 0, fmt.Errorf("规则组成员引用未解析: %s", ref.Ref)
		}
		order := ref.Order
		if order == 0 {
			order = index + 1
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO qc_rule_group_rules (rule_group_version_id, rule_version_id, rule_order)
			VALUES ($1, $2, $3)`, groupID, ruleID, order); err != nil {
			return 0, fmt.Errorf("写入规则组成员失败: %w", err)
		}
	}
	return groupID, nil
}

// InsertDraftTemplate 写入模板草稿 + 资产绑定 + 成员引用（规则/规则组）。
func (r *QcPackageRepository) InsertDraftTemplate(
	ctx context.Context, tx pgx.Tx, tenantID int64, template rulespkg.TemplateExport, version, actor string,
	ruleIDs, groupIDs map[string]int64,
) (int64, error) {
	const query = `
		INSERT INTO qc_template_versions (tenant_id, template_code, template_name, version, category, description, status, updated_by)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), NULLIF($6, ''), 'draft', NULLIF($7, ''))
		RETURNING id`
	var templateID int64
	if err := tx.QueryRow(ctx, query, tenantID, template.TemplateCode, template.TemplateName, version,
		template.Category, template.Description, actor).Scan(&templateID); err != nil {
		return 0, fmt.Errorf("写入模板草稿失败: %w", err)
	}
	for _, asset := range template.Assets {
		if _, err := tx.Exec(ctx, `
			INSERT INTO qc_template_asset_bindings (template_version_id, asset_code, asset_alias, required_for_run)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (template_version_id, asset_alias) DO NOTHING`,
			templateID, asset.AssetCode, asset.AssetAlias, asset.RequiredForRun); err != nil {
			return 0, fmt.Errorf("写入模板资产绑定失败: %w", err)
		}
	}
	for index, ref := range template.Rules {
		order := ref.Order
		if order == 0 {
			order = index + 1
		}
		if ruleID, ok := ruleIDs[ref.Ref]; ok {
			if _, err := tx.Exec(ctx, `
				INSERT INTO qc_template_rules (template_version_id, rule_version_id, rule_order)
				VALUES ($1, $2, $3)`, templateID, ruleID, order); err != nil {
				return 0, fmt.Errorf("写入模板成员（规则）失败: %w", err)
			}
			continue
		}
		if groupID, ok := groupIDs[ref.Ref]; ok {
			if _, err := tx.Exec(ctx, `
				INSERT INTO qc_template_rules (template_version_id, rule_group_version_id, rule_order)
				VALUES ($1, $2, $3)`, templateID, groupID, order); err != nil {
				return 0, fmt.Errorf("写入模板成员（规则组）失败: %w", err)
			}
			continue
		}
		return 0, fmt.Errorf("模板成员引用未解析: %s", ref.Ref)
	}
	return templateID, nil
}

// InsertExportJob 记录导出作业（12 §4.2 第 5 步）。
func (r *QcPackageRepository) InsertExportJob(ctx context.Context, tx pgx.Tx, tenantID int64, actor, scope string, templateCodes []string, includeDicts bool, versionStrategy, format string, status string, errorMessage string) (int64, error) {
	const query = `
		INSERT INTO qc_config_export_jobs (tenant_id, created_by, scope, template_codes, include_dicts,
		    version_strategy, format, include_field_dependencies, status, error_message, updated_at)
		VALUES ($1, NULLIF($2, ''), $3, $4, $5, $6, $7, TRUE, $8::varchar, NULLIF($9, ''), NOW())
		RETURNING id`
	var id int64
	if err := tx.QueryRow(ctx, query, tenantID, actor, scope, templateCodes, includeDicts,
		versionStrategy, format, status, errorMessage).Scan(&id); err != nil {
		return 0, fmt.Errorf("创建导出作业失败: %w", err)
	}
	return id, nil
}

// ListExportJobs 列出导出作业。
func (r *QcPackageRepository) ListExportJobs(ctx context.Context, tx pgx.Tx, tenantID int64, page, pageSize int) ([]map[string]any, int64, error) {
	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM qc_config_export_jobs WHERE tenant_id = $1`, tenantID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计导出作业失败: %w", err)
	}
	const query = `
		SELECT id, scope, template_codes, format, status, COALESCE(error_message, ''), created_at
		FROM qc_config_export_jobs WHERE tenant_id = $1
		ORDER BY id DESC LIMIT $2 OFFSET $3`
	rows, err := tx.Query(ctx, query, tenantID, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询导出作业失败: %w", err)
	}
	defer rows.Close()

	jobs := make([]map[string]any, 0, pageSize)
	for rows.Next() {
		var (
			id      int64
			scope   string
			codes   []string
			format  string
			status  string
			errMsg  string
			created time.Time
		)
		if err := rows.Scan(&id, &scope, &codes, &format, &status, &errMsg, &created); err != nil {
			return nil, 0, fmt.Errorf("扫描导出作业失败: %w", err)
		}
		jobs = append(jobs, map[string]any{
			"export_job_id": id, "scope": scope, "template_codes": codes, "format": format,
			"status": status, "error_message": errMsg, "created_at": created,
		})
	}
	return jobs, total, rows.Err()
}

// LoadPublishedTemplatesForExport 加载导出范围内的已发布模板（含资产绑定与成员 ref）。
func (r *QcPackageRepository) LoadPublishedTemplatesForExport(ctx context.Context, tx pgx.Tx, tenantID int64, templateCodes []string) ([]rulespkg.TemplateExport, map[int64]string, map[int64]string, error) {
	const query = `
		SELECT id, template_code, template_name, COALESCE(category, ''), COALESCE(description, '')
		FROM qc_template_versions
		WHERE tenant_id = $1 AND status = 'published'
		  AND (COALESCE(array_length($2::text[], 1), 0) = 0 OR template_code = ANY($2))
		ORDER BY template_code, id DESC`
	rows, err := tx.Query(ctx, query, tenantID, templateCodes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("查询已发布模板失败: %w", err)
	}

	type templateRow struct {
		id          int64
		code        string
		name        string
		category    string
		description string
	}
	latest := map[string]templateRow{}
	for rows.Next() {
		var row templateRow
		if err := rows.Scan(&row.id, &row.code, &row.name, &row.category, &row.description); err != nil {
			rows.Close()
			return nil, nil, nil, fmt.Errorf("扫描已发布模板失败: %w", err)
		}
		if _, exists := latest[row.code]; !exists { // 每个编码取最新已发布版本
			latest[row.code] = row
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}

	templates := make([]rulespkg.TemplateExport, 0, len(latest))
	ruleIDToRef := map[int64]string{}
	groupIDToRef := map[int64]string{}

	for _, row := range latest {
		template := rulespkg.TemplateExport{
			Ref: "templates." + row.code, TemplateCode: row.code, TemplateName: row.name,
			Category: row.category, Description: row.description,
		}

		// 资产绑定。
		assetRows, err := tx.Query(ctx, `
			SELECT asset_code, asset_alias, required_for_run
			FROM qc_template_asset_bindings WHERE template_version_id = $1 ORDER BY asset_alias`, row.id)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("查询模板资产绑定失败: %w", err)
		}
		for assetRows.Next() {
			var asset rulespkg.TemplateAssetExport
			if err := assetRows.Scan(&asset.AssetCode, &asset.AssetAlias, &asset.RequiredForRun); err != nil {
				assetRows.Close()
				return nil, nil, nil, fmt.Errorf("扫描模板资产绑定失败: %w", err)
			}
			template.Assets = append(template.Assets, asset)
		}
		assetRows.Close()

		// 成员（规则/规则组）。
		memberRows, err := tx.Query(ctx, `
			SELECT COALESCE(rule_version_id, 0), COALESCE(rule_group_version_id, 0), COALESCE(rule_order, 0)
			FROM qc_template_rules WHERE template_version_id = $1 ORDER BY rule_order, id`, row.id)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("查询模板成员失败: %w", err)
		}
		// 先读完成员游标再解析 ref：pgx 单连接不允许在 Rows 未关闭时发起新查询（conn busy）。
		type memberRow struct {
			ruleID, groupID int64
			order           int
		}
		members := make([]memberRow, 0, 4)
		for memberRows.Next() {
			var member memberRow
			if err := memberRows.Scan(&member.ruleID, &member.groupID, &member.order); err != nil {
				memberRows.Close()
				return nil, nil, nil, fmt.Errorf("扫描模板成员失败: %w", err)
			}
			members = append(members, member)
		}
		memberRows.Close()

		for _, member := range members {
			if member.ruleID > 0 {
				ref, err := r.ruleRef(ctx, tx, member.ruleID)
				if err != nil {
					return nil, nil, nil, err
				}
				ruleIDToRef[member.ruleID] = ref
				template.Rules = append(template.Rules, rulespkg.RefOrder{Ref: ref, Order: member.order})
			}
			if member.groupID > 0 {
				ref, code, err := r.groupRef(ctx, tx, member.groupID)
				if err != nil {
					return nil, nil, nil, err
				}
				groupIDToRef[member.groupID] = code
				template.Rules = append(template.Rules, rulespkg.RefOrder{Ref: ref, Order: member.order})
			}
		}
		templates = append(templates, template)
	}
	return templates, ruleIDToRef, groupIDToRef, nil
}

// ruleRef 返回规则版本对应的包内 ref。
func (r *QcPackageRepository) ruleRef(ctx context.Context, tx pgx.Tx, ruleVersionID int64) (string, error) {
	var code string
	if err := tx.QueryRow(ctx, `SELECT rule_code FROM qc_rule_versions WHERE id = $1`, ruleVersionID).Scan(&code); err != nil {
		return "", fmt.Errorf("查询规则编码失败: %w", err)
	}
	return "rules." + code, nil
}

// groupRef 返回规则组版本对应的包内 ref 与编码。
func (r *QcPackageRepository) groupRef(ctx context.Context, tx pgx.Tx, groupVersionID int64) (string, string, error) {
	var code string
	if err := tx.QueryRow(ctx, `SELECT group_code FROM qc_rule_group_versions WHERE id = $1`, groupVersionID).Scan(&code); err != nil {
		return "", "", fmt.Errorf("查询规则组编码失败: %w", err)
	}
	return "groups." + code, code, nil
}

// LoadRuleExport 读取规则版本为导出结构。
func (r *QcPackageRepository) LoadRuleExport(ctx context.Context, tx pgx.Tx, ruleVersionID int64) (*rulespkg.RuleExport, error) {
	const query = `
		SELECT rule_code, rule_name, rule_type, COALESCE(severity, 'error'), COALESCE(category, ''),
		       COALESCE(target_field_code, ''), COALESCE(error_message_template, ''),
		       COALESCE(score_deduction, 0), COALESCE(remediation_strategy, ''), rule_config
		FROM qc_rule_versions WHERE id = $1`
	var rule rulespkg.RuleExport
	err := tx.QueryRow(ctx, query, ruleVersionID).Scan(&rule.RuleCode, &rule.RuleName, &rule.RuleType,
		&rule.Severity, &rule.Category, &rule.TargetFieldCode, &rule.ErrorMessageTemplate,
		&rule.ScoreDeduction, &rule.RemediationStrategy, &rule.RuleConfig)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询规则导出信息失败: %w", err)
	}
	rule.Ref = "rules." + rule.RuleCode
	if rule.RuleConfig != nil {
		if sqlTemplate, ok := rule.RuleConfig["sql_template"].(string); ok {
			rule.SQLTemplate = sqlTemplate
		}
	}
	return &rule, nil
}

// LoadRuleGroupExport 读取规则组版本为导出结构（含成员 ref）。
func (r *QcPackageRepository) LoadRuleGroupExport(ctx context.Context, tx pgx.Tx, groupVersionID int64) (*rulespkg.RuleGroupExport, error) {
	const query = `
		SELECT group_code, group_name, COALESCE(logic_operator, 'AND')
		FROM qc_rule_group_versions WHERE id = $1`
	var group rulespkg.RuleGroupExport
	if err := tx.QueryRow(ctx, query, groupVersionID).Scan(&group.GroupCode, &group.GroupName, &group.LogicOperator); err != nil {
		return nil, fmt.Errorf("查询规则组导出信息失败: %w", err)
	}
	group.Ref = "groups." + group.GroupCode

	rows, err := tx.Query(ctx, `
		SELECT r.rule_code, COALESCE(m.rule_order, 0)
		FROM qc_rule_group_rules m JOIN qc_rule_versions r ON r.id = m.rule_version_id
		WHERE m.rule_group_version_id = $1 ORDER BY m.rule_order, m.id`, groupVersionID)
	if err != nil {
		return nil, fmt.Errorf("查询规则组成员失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var code string
		var order int
		if err := rows.Scan(&code, &order); err != nil {
			return nil, fmt.Errorf("扫描规则组成员失败: %w", err)
		}
		group.RuleRefs = append(group.RuleRefs, rulespkg.RefOrder{Ref: "rules." + code, Order: order})
	}
	return &group, rows.Err()
}

// bumpPatch 递增 patch 版本（导入侧版本分配策略：不动已发布版本）。
func bumpPatch(current string) string {
	parts := []int{0, 0, 0}
	segments := splitVersion(current)
	for index := 0; index < len(segments) && index < 3; index++ {
		parts[index] = segments[index]
	}
	parts[2]++
	return fmt.Sprintf("%d.%d.%d", parts[0], parts[1], parts[2])
}

// splitVersion 解析语义化版本为数字段。
func splitVersion(version string) []int {
	fields := []int{}
	current := 0
	hasDigit := false
	for _, ch := range version {
		if ch >= '0' && ch <= '9' {
			current = current*10 + int(ch-'0')
			hasDigit = true
			continue
		}
		if hasDigit {
			fields = append(fields, current)
			current, hasDigit = 0, false
		}
	}
	if hasDigit {
		fields = append(fields, current)
	}
	return fields
}

// defaultString 返回非空值或默认值。
func defaultString(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
