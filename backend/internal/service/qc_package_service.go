package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/rulespkg"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// previewTokenTTL 是导入预览令牌有效期（12 §5.5：确认执行需携带预览令牌）。
const previewTokenTTL = 30 * time.Minute

// QcPackageService 实现规则包导入导出（12 §四/§5）。
type QcPackageService struct {
	pool   *pgxpool.Pool
	repo   *repository.QcPackageRepository
	assets *repository.AssetRepository
	audit  *AuditService
	// config 用于写 QC 配置对象变更日志（11 §4.5）。
	config *QcConfigService
	// recheck 支撑导入批次复核（12 §5.3.3）。
	recheck *repository.QcRecheckRepository
	log     *slog.Logger
}

// NewQcPackageService 构造服务。
func NewQcPackageService(
	pool *pgxpool.Pool,
	repo *repository.QcPackageRepository,
	assets *repository.AssetRepository,
	audit *AuditService,
	config *QcConfigService,
	log *slog.Logger,
) *QcPackageService {
	return &QcPackageService{pool: pool, repo: repo, assets: assets, audit: audit, config: config,
		recheck: repository.NewQcRecheckRepository(), log: log}
}

// ImportPreviewInput 是导入预览输入。
type ImportPreviewInput struct {
	TenantID int64
	Format   string // yaml | xlsx（12 §3.1 单一内部模型，两种格式同流程）
	FileName string
	Content  []byte
	Actor    Actor
	// StrictFieldCheck 为真时字段核验不通过即整包拒绝（12 §5.3）。
	StrictFieldCheck bool
}

// ImportPreviewResult 是导入预览结果（12 §5.3/§5.4）。
type ImportPreviewResult struct {
	ImportBatchID     int64                     `json:"import_batch_id"`
	PackageName       string                    `json:"package_name"`
	FormatVersion     string                    `json:"format_version"`
	TotalRules        int                       `json:"total_rules"`
	TotalRuleGroups   int                       `json:"total_rule_groups"`
	TotalTemplates    int                       `json:"total_templates"`
	ReferencedAssets  []string                  `json:"referenced_asset_codes"`
	StaticCheckStatus string                    `json:"static_check_status"`
	FieldCheckStatus  string                    `json:"field_check_status"`
	FieldCheckReport  map[string][]string       `json:"field_check_report,omitempty"`
	Conflicts         []rulespkg.ObjectConflict `json:"conflict_analysis"`
	PreviewToken      string                    `json:"preview_token"`
	PreviewExpiresAt  time.Time                 `json:"preview_expires_at"`
}

// PreviewImport 解析并预览规则包：静态校验 → 字段核验 → 冲突分析 → 预览令牌（12 §5）。
//
// 落库状态：解析成功与否都写入 qc_config_import_batches（parse_status/static_check_status/...），
// 便于前端展示逐对象结论与后续确认执行。
func (s *QcPackageService) PreviewImport(ctx context.Context, input ImportPreviewInput) (*ImportPreviewResult, error) {
	if input.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	// 未显式指定格式时默认 yaml（保持既有调用方兼容）；显式给了不认识的格式则明确报错。
	format := rulespkg.NormalizeFormat(input.Format)
	if strings.TrimSpace(input.Format) == "" {
		format = rulespkg.FormatYAML
	}
	if format == "" {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"不支持的规则包格式 %q（支持：yaml、xlsx）", strings.TrimSpace(input.Format))
	}
	if len(input.Content) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "规则包内容为空")
	}

	result := &ImportPreviewResult{}
	var (
		pkg      *rulespkg.RulesPackage
		parseErr error
		batchID  int64
	)
	pkg, parseErr = rulespkg.ParseAs(format, input.Content)

	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		packageName := ""
		if pkg != nil {
			packageName = pkg.Package.Name
		}
		artifactID, err := s.repo.InsertArtifact(ctx, tx, input.TenantID, input.FileName,
			int64(len(input.Content)), checksumOf(input.Content), input.Actor.Username)
		if err != nil {
			return err
		}
		created, err := s.repo.InsertImportBatch(ctx, tx, input.TenantID, artifactID, input.Actor.Username, format,
			packageName, int64(len(input.Content)))
		if err != nil {
			return err
		}
		batchID = created
		result.ImportBatchID = created

		update := repository.ImportPreviewUpdate{ParseStatus: "parsed"}
		if parseErr != nil {
			update.ParseStatus = "parse_failed"
			update.ParseError = parseErr.Error()
			update.StaticCheckStatus = "failed"
			update.FieldCheckStatus = rulespkg.FieldNotRun
			update.ReferencedAssets = []string{}
			update.FieldDependencies = map[string][]string{}
			return s.repo.UpdateImportPreview(ctx, tx, created, update)
		}

		// 静态校验通过：统计与字段核验。
		dependencies := pkg.ExtractFieldDependencies()
		referenced := make([]string, 0, len(dependencies))
		for assetCode := range dependencies {
			referenced = append(referenced, assetCode)
		}

		fieldStatus, report, err := s.checkFields(ctx, tx, input.TenantID, dependencies)
		if err != nil {
			return err
		}
		if input.StrictFieldCheck && fieldStatus != rulespkg.FieldVerified {
			// 硬校验：整包拒绝（12 §5.3 可选项）。
			update.ParseStatus = "parsed"
			update.StaticCheckStatus = "passed"
			update.FieldCheckStatus = fieldStatus
			update.FieldCheckReport = report
			update.StrictFieldCheckPending = true
			update.FormatVersion = pkg.FormatVersion
			update.PackageName = pkg.Package.Name
			update.TotalRules = len(pkg.Rules)
			update.TotalRuleGroups = len(pkg.RuleGroups)
			update.TotalTemplates = len(pkg.Templates)
			update.ReferencedAssets = referenced
			update.FieldDependencies = dependencies
			if err := s.repo.UpdateImportPreview(ctx, tx, created, update); err != nil {
				return err
			}
			return apperr.Newf(apperr.CodeCommonConflict,
				"字段核验未通过（%s）且启用了硬校验，整包拒绝导入", fieldStatus)
		}

		// 冲突分析。
		ruleCodes := make([]string, 0, len(pkg.Rules))
		for _, rule := range pkg.Rules {
			ruleCodes = append(ruleCodes, rule.RuleCode)
		}
		templateCodes := make([]string, 0, len(pkg.Templates))
		for _, template := range pkg.Templates {
			templateCodes = append(templateCodes, template.TemplateCode)
		}
		existingRules, err := s.repo.LoadExistingRuleObjects(ctx, tx, input.TenantID, ruleCodes)
		if err != nil {
			return err
		}
		existingTemplates, err := s.repo.LoadExistingTemplateObjects(ctx, tx, input.TenantID, templateCodes)
		if err != nil {
			return err
		}
		conflicts := pkg.AnalyzeConflicts(existingRules, existingTemplates)

		previewToken := uuid.NewString()
		expiresAt := time.Now().Add(previewTokenTTL)

		update.FormatVersion = pkg.FormatVersion
		update.PackageName = pkg.Package.Name
		update.TotalRules = len(pkg.Rules)
		update.TotalRuleGroups = len(pkg.RuleGroups)
		update.TotalTemplates = len(pkg.Templates)
		update.ReferencedAssets = referenced
		update.FieldDependencies = dependencies
		update.StaticCheckStatus = "passed"
		update.FieldCheckStatus = fieldStatus
		update.FieldCheckReport = report
		update.ConflictAnalysis = conflicts
		update.PreviewToken = previewToken
		update.PreviewExpiresAt = &expiresAt
		if err := s.repo.UpdateImportPreview(ctx, tx, created, update); err != nil {
			return err
		}

		result.PackageName = pkg.Package.Name
		result.FormatVersion = pkg.FormatVersion
		result.TotalRules = len(pkg.Rules)
		result.TotalRuleGroups = len(pkg.RuleGroups)
		result.TotalTemplates = len(pkg.Templates)
		result.ReferencedAssets = referenced
		result.StaticCheckStatus = "passed"
		result.FieldCheckStatus = fieldStatus
		result.FieldCheckReport = report
		result.Conflicts = conflicts
		result.PreviewToken = previewToken
		result.PreviewExpiresAt = expiresAt
		return nil
	}); err != nil {
		return nil, err
	}

	// 解析/静态校验失败：批次已留痕（parse_failed），同时向调用方返回明确错误。
	if parseErr != nil {
		return nil, apperr.Wrap(apperr.CodePkgParseFailed, "规则包解析或静态校验失败", parseErr).
			WithDetails(map[string]any{"import_batch_id": batchID})
	}

	s.writeAudit(ctx, input.Actor, input.TenantID, "qc.package.import_preview", batchID,
		result.PackageName, "success", fmt.Sprintf("field_check=%s", result.FieldCheckStatus))
	s.log.Info("规则包导入预览完成",
		slog.Int64("import_batch_id", batchID),
		slog.String("package", result.PackageName),
		slog.String("field_check", result.FieldCheckStatus),
		slog.Int("rules", result.TotalRules),
	)
	return result, nil
}

// checksumOf 计算上传包的内容哈希（供 artifacts.checksum 与去重比对）。
func checksumOf(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// checkFields 以目标租户已发布契约做字段核验（12 §5.3）。
func (s *QcPackageService) checkFields(ctx context.Context, tx pgx.Tx, tenantID int64, dependencies map[string][]string) (string, map[string][]string, error) {
	report := map[string][]string{}
	if len(dependencies) == 0 {
		return rulespkg.FieldVerified, report, nil
	}

	assetMissing := false
	overall := rulespkg.FieldVerified
	for assetCode, required := range dependencies {
		asset, err := s.assets.FindAssetByCode(ctx, tx, assetCode)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				assetMissing = true
				report[assetCode] = required
				continue
			}
			return "", nil, err
		}
		bound, err := s.assets.FindBoundContract(ctx, tx, tenantID, asset.ID)
		if err != nil {
			assetMissing = true
			report[assetCode] = required
			continue
		}
		fields, err := s.assets.ListContractFields(ctx, tx, bound.ID)
		if err != nil {
			return "", nil, err
		}
		available := map[string]struct{}{}
		for _, field := range fields {
			available[field.FieldCode] = struct{}{}
			available[field.PhysicalColumnName] = struct{}{}
		}
		missing := make([]string, 0, len(required))
		for _, field := range required {
			if _, ok := available[field]; !ok {
				missing = append(missing, field)
			}
		}
		if len(missing) > 0 {
			report[assetCode] = missing
			overall = rulespkg.FieldMissing
		}
	}
	if overall == rulespkg.FieldVerified && assetMissing {
		overall = rulespkg.FieldAssetMiss
	}
	return overall, report, nil
}

// ApplyImportInput 是确认执行输入（12 §5.5）。
type ApplyImportInput struct {
	TenantID      int64
	ImportBatchID int64
	PreviewToken  string
	// AllowPartial 为真时忽略冲突对象，仅导入可导入项（12 §5.5 冲突策略）。
	AllowPartial bool
	Content      []byte
	Actor        Actor
}

// ApplyImportResult 是执行结果。
type ApplyImportResult struct {
	ImportBatchID int64          `json:"import_batch_id"`
	ApplyStatus   string         `json:"apply_status"`
	Stats         map[string]int `json:"apply_stats"`
}

// ApplyImport 把预览通过的包落为 draft 对象（版本由导入侧分配，不改动已发布版本）。
func (s *QcPackageService) ApplyImport(ctx context.Context, input ApplyImportInput) (*ApplyImportResult, error) {
	if input.ImportBatchID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "import_batch_id 必填")
	}
	if strings.TrimSpace(input.PreviewToken) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "preview_token 必填（确认执行需携带预览令牌）")
	}

	result := &ApplyImportResult{ImportBatchID: input.ImportBatchID, Stats: map[string]int{}}
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		batch, err := s.repo.FindImportBatch(ctx, tx, input.ImportBatchID)
		if err != nil {
			return err
		}
		if batch.TenantID != input.TenantID {
			return apperr.New(apperr.CodePermissionDenied, "导入批次不属于当前租户")
		}
		if batch.ParseStatus != "parsed" || batch.StaticCheckStatus != "passed" {
			return apperr.Newf(apperr.CodeCommonConflict, "导入批次未通过静态校验（parse=%s static=%s）",
				batch.ParseStatus, batch.StaticCheckStatus)
		}
		if batch.ApplyStatus == "applied" {
			return apperr.New(apperr.CodeCommonConflict, "该导入批次已执行过，请勿重复导入")
		}
		if batch.PreviewToken != input.PreviewToken {
			return apperr.New(apperr.CodePermissionDenied, "预览令牌不匹配")
		}
		if batch.PreviewExpiresAt == nil || time.Now().After(*batch.PreviewExpiresAt) {
			return apperr.New(apperr.CodePkgPreviewExpired, "预览令牌已过期，请重新上传预览")
		}
		if len(input.Content) == 0 {
			return apperr.New(apperr.CodeCommonInvalidArgument, "缺少规则包内容（确认执行需重新提交包体）")
		}

		// 按预览时记录的格式重新解析（12 §5.5：确认执行必须与预览同格式同内容）。
		parseFormat := rulespkg.NormalizeFormat(batch.SourceFormat)
		if parseFormat == "" {
			parseFormat = rulespkg.FormatYAML
		}
		pkg, err := rulespkg.ParseAs(parseFormat, input.Content)
		if err != nil {
			return apperr.Wrap(apperr.CodePkgParseFailed, "确认执行时重新解析失败", err)
		}

		ruleIDs := map[string]int64{}
		groupIDs := map[string]int64{}
		batchID := input.ImportBatchID

		// 1) 规则草稿（并写对象变更日志：11 §4.5 规则变更历史的数据源）。
		for _, rule := range pkg.Rules {
			version, err := s.repo.NextRuleVersion(ctx, tx, input.TenantID, rule.RuleCode)
			if err != nil {
				return err
			}
			id, err := s.repo.InsertDraftRule(ctx, tx, input.TenantID, rule, version, input.Actor.Username)
			if err != nil {
				return err
			}
			ruleIDs[rule.Ref] = id
			result.Stats["rules_created"]++
			s.writeRuleChange(ctx, tx, input, id, rule, version, &batchID)
		}

		// 2) 规则组草稿（成员按 ref 解析）。
		for _, group := range pkg.RuleGroups {
			version, err := s.repo.NextRuleGroupVersion(ctx, tx, input.TenantID, group.GroupCode)
			if err != nil {
				return err
			}
			id, err := s.repo.InsertDraftRuleGroup(ctx, tx, input.TenantID, group, version, input.Actor.Username, ruleIDs)
			if err != nil {
				return err
			}
			groupIDs[group.Ref] = id
			result.Stats["rule_groups_created"]++
			s.writeRuleGroupChange(ctx, tx, input.TenantID, id, group.GroupCode,
				ruleGroupName(group), version, &batchID)
		}

		// 3) 模板草稿（资产绑定 + 成员）。
		for _, template := range pkg.Templates {
			version, err := s.repo.NextTemplateVersion(ctx, tx, input.TenantID, template.TemplateCode)
			if err != nil {
				return err
			}
			templateID, err := s.repo.InsertDraftTemplate(ctx, tx, input.TenantID, template, version,
				input.Actor.Username, ruleIDs, groupIDs)
			if err != nil {
				return err
			}
			result.Stats["templates_created"]++
			s.writeTemplateChange(ctx, tx, input.TenantID, templateID, template.TemplateCode,
				template.TemplateName, version, &batchID)
		}

		result.ApplyStatus = "applied"
		return s.repo.UpdateImportApply(ctx, tx, input.ImportBatchID, "applied", result.Stats)
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "导入批次不存在")
		}
		return nil, err
	}

	s.writeAudit(ctx, input.Actor, input.TenantID, "qc.package.import_apply", input.ImportBatchID, "",
		"success", fmt.Sprintf("rules=%d groups=%d templates=%d",
			result.Stats["rules_created"], result.Stats["rule_groups_created"], result.Stats["templates_created"]))
	s.log.Info("规则包导入执行完成", slog.Int64("import_batch_id", input.ImportBatchID),
		slog.Int("rules", result.Stats["rules_created"]),
		slog.Int("templates", result.Stats["templates_created"]))
	return result, nil
}

// writeRuleChange 写规则草稿的对象变更日志（obj_type=qc_rule，11 §4.5）。
func (s *QcPackageService) writeRuleChange(ctx context.Context, tx pgx.Tx, input ApplyImportInput,
	versionID int64, rule rulespkg.RuleExport, version string, batchID *int64) {
	view := repository.RuleVersionView{
		ID: versionID, TenantID: input.TenantID, RuleCode: rule.RuleCode, RuleName: rule.RuleName,
		Version: version, RuleType: rule.RuleType, TargetFieldCode: rule.TargetFieldCode,
		Severity: rule.Severity, Category: rule.Category, ScoreDeduction: rule.ScoreDeduction,
		RemediationStrategy: rule.RemediationStrategy, Status: "draft",
	}
	diff := RuleDraftDiff(view)
	if err := s.config.WriteQcObjectChange(ctx, tx, QcChangeEntry{
		TenantID: input.TenantID, ObjType: "qc_rule", ObjCode: rule.RuleCode, ObjVersionID: versionID,
		ObjVersion: version, ObjName: rule.RuleName, Action: "qc_rule.import_draft",
		AfterSnapshot: view, Diff: diff, Source: "import", ImportBatchID: batchID,
		ChangeReason: "规则包导入", Actor: input.Actor,
	}); err != nil {
		s.log.Warn("写规则变更日志失败", slog.String("rule_code", rule.RuleCode), slog.Any("error", err))
	}
}

// writeRuleGroupChange 写规则组草稿的变更日志。
func (s *QcPackageService) writeRuleGroupChange(ctx context.Context, tx pgx.Tx, tenantID, versionID int64,
	groupCode, groupName, version string, batchID *int64) {
	if err := s.config.WriteQcObjectChange(ctx, tx, QcChangeEntry{
		TenantID: tenantID, ObjType: "qc_rule_group", ObjCode: groupCode, ObjVersionID: versionID,
		ObjVersion: version, ObjName: groupName, Action: "qc_rule_group.import_draft",
		AfterSnapshot: map[string]any{"group_code": groupCode, "group_name": groupName,
			"version": version, "status": "draft"},
		Diff:   []FieldDiff{{Field: "group_code", After: groupCode}, {Field: "version", After: version}},
		Source: "import", ImportBatchID: batchID, ChangeReason: "规则包导入",
	}); err != nil {
		s.log.Warn("写规则组变更日志失败", slog.String("group_code", groupCode), slog.Any("error", err))
	}
}

// writeTemplateChange 写模板草稿的变更日志（obj_type=qc_template）。
func (s *QcPackageService) writeTemplateChange(ctx context.Context, tx pgx.Tx, tenantID, versionID int64,
	templateCode, templateName, version string, batchID *int64) {
	if err := s.config.WriteQcObjectChange(ctx, tx, QcChangeEntry{
		TenantID: tenantID, ObjType: "qc_template", ObjCode: templateCode, ObjVersionID: versionID,
		ObjVersion: version, ObjName: templateName, Action: "qc_template.import_draft",
		AfterSnapshot: map[string]any{"template_code": templateCode, "template_name": templateName,
			"version": version, "status": "draft"},
		Diff:   []FieldDiff{{Field: "template_code", After: templateCode}, {Field: "version", After: version}},
		Source: "import", ImportBatchID: batchID, ChangeReason: "规则包导入",
	}); err != nil {
		s.log.Warn("写模板变更日志失败", slog.String("template_code", templateCode), slog.Any("error", err))
	}
}

// ruleGroupName 取规则组名（缺省用编码）。
func ruleGroupName(group rulespkg.RuleGroupExport) string {
	if strings.TrimSpace(group.GroupName) != "" {
		return group.GroupName
	}
	return group.GroupCode
}

// RecheckInput 是导入批次复核输入（12 §5.3.3）。
type RecheckInput struct {
	TenantID      int64
	ImportBatchID int64
	Actor         Actor
}

// ImportRecheckResult 是导入批次复核结果（与回填复检的 RecheckResult 区分）。
type ImportRecheckResult struct {
	ImportBatchID    int64               `json:"import_batch_id"`
	FieldCheckStatus string              `json:"field_check_status"`
	FieldCheckReport map[string][]string `json:"field_check_report,omitempty"`
	MissingFields    map[string][]string `json:"missing_fields,omitempty"`
	// Verified 表示本次复核是否通过（通过才清 needs_verify）。
	Verified         bool  `json:"verified"`
	ClearedRules     int64 `json:"cleared_rules"`
	ClearedGroups    int64 `json:"cleared_groups"`
	ClearedTemplates int64 `json:"cleared_templates"`
	// ImportedObjects 是批次创建的草稿对象总数（便于前端提示"待复核对象数"）。
	ImportedObjects int `json:"imported_objects"`
}

// RecheckImport 复核导入批次：**按当前已发布契约重新核验**字段依赖，通过则清除 needs_verify。
//
// 与"只清标志位"的区别（设计 12 §5.3.3）：复核是重新核验——资产契约同步/字段补齐后再跑一次
// 字段核验，只有结论为 verified 时才清位；仍缺字段/资产时返回缺失清单且**不清位**，
// 保持发布闸口（21 §3.1）的有效性。
func (s *QcPackageService) RecheckImport(ctx context.Context, input RecheckInput) (*ImportRecheckResult, error) {
	if input.ImportBatchID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "import_batch_id 必填")
	}

	result := &ImportRecheckResult{ImportBatchID: input.ImportBatchID}
	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		batch, err := s.repo.FindImportBatch(ctx, tx, input.ImportBatchID)
		if err != nil {
			return err
		}
		if batch.TenantID != input.TenantID {
			return apperr.New(apperr.CodePermissionDenied, "导入批次不属于当前租户")
		}
		if batch.ApplyStatus != "applied" {
			return apperr.Newf(apperr.CodeCommonConflict,
				"批次尚未执行导入（apply_status=%s），无可复核的草稿", batch.ApplyStatus)
		}

		// 1) 重新核验（按当前已发布契约）。
		status, report, err := s.checkFields(ctx, tx, input.TenantID, batch.FieldDependencies)
		if err != nil {
			return err
		}
		result.FieldCheckStatus = status
		result.FieldCheckReport = report
		if status != rulespkg.FieldVerified {
			result.MissingFields = report
			result.Verified = false
		} else {
			result.Verified = true
		}

		// 2) 批次核验结论回写（无论通过与否，都记录最新结论，供页面展示）。
		if err := s.repo.UpdateImportPreview(ctx, tx, input.ImportBatchID, repository.ImportPreviewUpdate{
			FormatVersion: batch.FormatVersion, PackageName: batch.PackageName,
			ParseStatus: batch.ParseStatus, ParseError: batch.ParseError,
			TotalRules:     batch.TotalRules,
			TotalTemplates: batch.TotalTemplates, ReferencedAssets: batch.ReferencedAssets,
			FieldDependencies: batch.FieldDependencies, StaticCheckStatus: batch.StaticCheckStatus,
			FieldCheckStatus: status, FieldCheckReport: report,
			ConflictAnalysis: batch.ConflictAnalysis, PreviewToken: batch.PreviewToken,
		}); err != nil {
			return err
		}

		// 3) 取批次创建的草稿对象（经变更日志反查，12 §11.1）。
		objects, err := s.recheck.ListImportedObjects(ctx, tx, input.ImportBatchID)
		if err != nil {
			return err
		}
		result.ImportedObjects = len(objects)

		rules := make([]int64, 0, len(objects))
		groups := make([]int64, 0, len(objects))
		templates := make([]int64, 0, len(objects))
		for _, object := range objects {
			switch object.ObjType {
			case "qc_rule":
				rules = append(rules, object.ObjVersionID)
			case "qc_rule_group":
				groups = append(groups, object.ObjVersionID)
			case "qc_template":
				templates = append(templates, object.ObjVersionID)
			}
		}

		// 4) 核验未通过：确保对象仍标记待复核（导入时可能已标记，此处幂等），并返回缺失清单。
		if !result.Verified {
			if err := s.recheck.MarkImportedObjectsForVerify(ctx, tx, rules, groups, templates); err != nil {
				return err
			}
			return nil
		}

		// 5) 核验通过：清位 + 逐对象写复核变更历史（11 §4.5）。
		if result.ClearedRules, err = s.recheck.ClearRuleNeedsVerify(ctx, tx, rules); err != nil {
			return err
		}
		if result.ClearedGroups, err = s.recheck.ClearRuleGroupNeedsVerify(ctx, tx, groups); err != nil {
			return err
		}
		if result.ClearedTemplates, err = s.recheck.ClearTemplateNeedsVerify(ctx, tx, templates); err != nil {
			return err
		}
		for _, object := range objects {
			if err := s.config.WriteQcObjectChange(ctx, tx, QcChangeEntry{
				TenantID: input.TenantID, ObjType: object.ObjType, ObjCode: object.ObjCode,
				ObjVersionID: object.ObjVersionID, Action: object.ObjType + ".recheck",
				// 复核也是对象状态变更：按 11 §4.5 同样落 after_snapshot，
				// 使变更历史时间线（与规则编辑器的 diff 视图）对任意 action 都能显示变更后状态。
				AfterSnapshot: map[string]any{"obj_type": object.ObjType, "obj_code": object.ObjCode,
					"status": "verified", "needs_verify": false},
				Diff:   RuleDraftDiff(repository.RuleVersionView{RuleCode: object.ObjCode, Status: "verified"}),
				Source: "ui", ImportBatchID: &input.ImportBatchID,
				ChangeReason: "导入批次复核通过（needs_verify 清位）", Actor: input.Actor,
			}); err != nil {
				s.log.Warn("写复核变更日志失败", slog.String("obj_code", object.ObjCode), slog.Any("error", err))
			}
		}
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "导入批次不存在")
		}
		return nil, err
	}
	return result, nil
}

// ValidateApplyInput 是「确认执行」前置校验输入（12 §5.5）。
type ValidateApplyInput struct {
	TenantID      int64
	ImportBatchID int64
	PreviewToken  string
	// HasContent 表示本次请求是否携带包体（异步入队与同步执行都必须带）。
	HasContent bool
}

// ValidateApply 校验确认执行的前置条件（租户归属/静态校验结论/重复执行/预览令牌/有效期/包体）。
//
// 为什么单独抽出：异步执行路径（apply?async=true）在**入队前**就必须给出同步结论——
// 否则携带错误/缺失令牌的请求会拿到 200 + job_id 的"假成功"，失败只能等作业跑起来才暴露
// （实测缺陷：wrong token 会入队并在执行时以 PERMISSION_DENIED 失败重试）。
// 同步执行路径仍在自己的事务内重复校验（纵深防御）。
func (s *QcPackageService) ValidateApply(ctx context.Context, input ValidateApplyInput) error {
	if input.ImportBatchID <= 0 {
		return apperr.New(apperr.CodeCommonInvalidArgument, "import_batch_id 必填")
	}
	if strings.TrimSpace(input.PreviewToken) == "" {
		return apperr.New(apperr.CodeCommonInvalidArgument, "preview_token 必填（确认执行需携带预览令牌）")
	}
	if !input.HasContent {
		return apperr.New(apperr.CodeCommonInvalidArgument, "缺少规则包内容（确认执行需重新提交包体）")
	}
	return database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		batch, err := s.repo.FindImportBatch(ctx, tx, input.ImportBatchID)
		if err != nil {
			return err
		}
		if batch.TenantID != input.TenantID {
			return apperr.New(apperr.CodePermissionDenied, "导入批次不属于当前租户")
		}
		if batch.ParseStatus != "parsed" || batch.StaticCheckStatus != "passed" {
			return apperr.Newf(apperr.CodeCommonConflict, "导入批次未通过静态校验（parse=%s static=%s）",
				batch.ParseStatus, batch.StaticCheckStatus)
		}
		if batch.ApplyStatus == "applied" {
			return apperr.New(apperr.CodeCommonConflict, "该导入批次已执行过，请勿重复导入")
		}
		if batch.PreviewToken != input.PreviewToken {
			return apperr.New(apperr.CodePermissionDenied, "预览令牌不匹配")
		}
		if batch.PreviewExpiresAt == nil || time.Now().After(*batch.PreviewExpiresAt) {
			return apperr.New(apperr.CodePkgPreviewExpired, "预览令牌已过期，请重新上传预览")
		}
		return nil
	})
}

// BindImportJob 记录导入批次的异步执行作业 id（12 §5.5 异步执行可追溯）。
func (s *QcPackageService) BindImportJob(ctx context.Context, tenantID, batchID, jobID int64) error {
	if batchID <= 0 || jobID <= 0 {
		return apperr.New(apperr.CodeCommonInvalidArgument, "batch_id/job_id 必填")
	}
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		return s.repo.BindImportBackgroundJob(ctx, tx, batchID, jobID)
	}); err != nil {
		return apperr.Wrap(apperr.CodeCommonInternal, "关联导入作业失败", err)
	}
	return nil
}

// GetImportBatch 读取导入批次详情。
func (s *QcPackageService) GetImportBatch(ctx context.Context, tenantID, batchID int64) (*repository.ImportBatch, error) {
	var batch *repository.ImportBatch
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		found, err := s.repo.FindImportBatch(ctx, tx, batchID)
		if err != nil {
			return err
		}
		if found.TenantID != tenantID {
			return apperr.New(apperr.CodePermissionDenied, "导入批次不属于当前租户")
		}
		batch = found
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "导入批次不存在")
		}
		return nil, err
	}
	return batch, nil
}

// ListImportBatches 列出导入批次。
func (s *QcPackageService) ListImportBatches(ctx context.Context, tenantID int64, page, pageSize int) ([]repository.ImportBatch, int64, error) {
	normalizePaging(&page, &pageSize)
	var (
		batches []repository.ImportBatch
		total   int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, count, err := s.repo.ListImportBatches(ctx, tx, tenantID, page, pageSize)
		if err != nil {
			return err
		}
		batches, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询导入批次失败", err)
	}
	return batches, total, nil
}

// ExportInput 是导出输入（12 §4.1）。
type ExportInput struct {
	TenantID      int64
	TemplateCodes []string
	IncludeDicts  bool
	// Format 是导出格式：yaml（系统间交换，默认）| xlsx（业务人员整理核对，12 §3.3）。
	Format string
	Actor  Actor
}

// ExportResult 是导出结果。
//
// 内容承载方式（实现期补正）：YAML 是文本，放 `content`；XLSX 是**二进制**，
// Go 的 encoding/json 会把 string 中的非法 UTF-8 字节替换成 U+FFFD，直接放 `content` 会损坏文件，
// 因此二进制格式统一走 `content_base64`（前端按 format 决定解码方式），`content` 保持为空。
type ExportResult struct {
	ExportJobID    int64  `json:"export_job_id"`
	PackageName    string `json:"package_name"`
	Format         string `json:"format"`
	Content        string `json:"content"`
	ContentBase64  string `json:"content_base64,omitempty"`
	FileSizeBytes  int    `json:"file_size_bytes"`
	TotalRules     int    `json:"total_rules"`
	TotalGroups    int    `json:"total_rule_groups"`
	TotalTemplates int    `json:"total_templates"`
}

// ExportPackage 导出规则包（YAML/XLSX）：按已发布版本组装 + 提取字段依赖（12 §4.2）。
//
// 说明：产物直接返回内容（M5 未接对象存储）；qc_config_export_jobs 记录作业状态与范围，
// 后续接入 artifacts/MinIO 时只需补 output_artifact_id。
func (s *QcPackageService) ExportPackage(ctx context.Context, input ExportInput) (*ExportResult, error) {
	// 未显式指定格式时默认 yaml（12 §4.1 默认口径）；显式给了不认识的格式则明确报错。
	format := rulespkg.NormalizeFormat(input.Format)
	if strings.TrimSpace(input.Format) == "" {
		format = rulespkg.FormatYAML
	}
	if format == "" {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"不支持的导出格式 %q（支持：yaml、xlsx）", strings.TrimSpace(input.Format))
	}
	result := &ExportResult{Format: format}
	var (
		pkg       *rulespkg.RulesPackage
		exportJob int64
	)

	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		jobID, err := s.repo.InsertExportJob(ctx, tx, input.TenantID, input.Actor.Username, "by_template",
			input.TemplateCodes, input.IncludeDicts, "published_only", format, "running", "")
		if err != nil {
			return err
		}
		exportJob = jobID

		templates, _, _, err := s.repo.LoadPublishedTemplatesForExport(ctx, tx, input.TenantID, input.TemplateCodes)
		if err != nil {
			return err
		}
		if len(templates) == 0 {
			return apperr.New(apperr.CodeCommonNotFound, "没有可导出的已发布模板")
		}

		ruleCodes := map[string]struct{}{}
		groupCodes := map[string]struct{}{}
		for _, template := range templates {
			for _, ref := range template.Rules {
				if strings.HasPrefix(ref.Ref, "rules.") {
					ruleCodes[strings.TrimPrefix(ref.Ref, "rules.")] = struct{}{}
				}
				if strings.HasPrefix(ref.Ref, "groups.") {
					groupCodes[strings.TrimPrefix(ref.Ref, "groups.")] = struct{}{}
				}
			}
		}

		// 编码排序后再加载：导出产物（YAML/XLSX）字节级可预期，便于人工比对与存档
		// （原先直接遍历 map，同一份数据两次导出顺序可能不同）。
		sortedRuleCodes := make([]string, 0, len(ruleCodes))
		for code := range ruleCodes {
			sortedRuleCodes = append(sortedRuleCodes, code)
		}
		sort.Strings(sortedRuleCodes)
		sortedGroupCodes := make([]string, 0, len(groupCodes))
		for code := range groupCodes {
			sortedGroupCodes = append(sortedGroupCodes, code)
		}
		sort.Strings(sortedGroupCodes)

		rules := make([]rulespkg.RuleExport, 0, len(sortedRuleCodes))
		for _, code := range sortedRuleCodes {
			rule, err := s.repo.LoadPublishedRuleExport(ctx, tx, input.TenantID, code)
			if err != nil {
				if errors.Is(err, repository.ErrNotFound) {
					continue
				}
				return err
			}
			rules = append(rules, *rule)
		}

		groups := make([]rulespkg.RuleGroupExport, 0, len(sortedGroupCodes))
		for _, code := range sortedGroupCodes {
			group, err := s.repo.LoadPublishedRuleGroupExport(ctx, tx, input.TenantID, code)
			if err != nil {
				if errors.Is(err, repository.ErrNotFound) {
					continue
				}
				return err
			}
			groups = append(groups, *group)
		}

		pkg = &rulespkg.RulesPackage{
			FormatVersion: rulespkg.SupportedFormatVersion,
			Package: rulespkg.PackageMeta{
				Name:        fmt.Sprintf("质控规则包-%s", time.Now().Format("20060102")),
				Description: fmt.Sprintf("导出自租户 %d", input.TenantID),
				ExportedBy:  input.Actor.Username,
				ExportedAt:  time.Now().Format(time.RFC3339),
			},
			Templates:  templates,
			RuleGroups: groups,
			Rules:      rules,
		}
		pkg.FieldDependencies = pkg.ExtractFieldDependencies()

		result.TotalRules = len(rules)
		result.TotalGroups = len(groups)
		result.TotalTemplates = len(templates)
		result.PackageName = pkg.Package.Name
		return s.repo.UpdateExportJobStatus(ctx, tx, jobID, "completed", "")
	})
	if err != nil {
		if exportJob > 0 {
			_ = database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
				return s.repo.UpdateExportJobStatus(ctx, tx, exportJob, "failed", err.Error())
			})
		}
		return nil, err
	}

	content, err := rulespkg.RenderAs(format, pkg)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "渲染规则包失败", err)
	}
	result.ExportJobID = exportJob
	result.FileSizeBytes = len(content)
	if format == rulespkg.FormatXLSX {
		result.ContentBase64 = base64.StdEncoding.EncodeToString(content)
	} else {
		result.Content = string(content)
	}

	s.writeAudit(ctx, input.Actor, input.TenantID, "qc.config.export", exportJob, result.PackageName, "success",
		fmt.Sprintf("format=%s rules=%d groups=%d templates=%d", format, result.TotalRules, result.TotalGroups,
			result.TotalTemplates))
	s.log.Info("规则包导出完成", slog.Int64("export_job_id", exportJob),
		slog.Int("rules", result.TotalRules), slog.Int("templates", result.TotalTemplates))
	return result, nil
}

// ListExportJobs 列出导出作业。
func (s *QcPackageService) ListExportJobs(ctx context.Context, tenantID int64, page, pageSize int) ([]map[string]any, int64, error) {
	normalizePaging(&page, &pageSize)
	var (
		jobs  []map[string]any
		total int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, count, err := s.repo.ListExportJobs(ctx, tx, tenantID, page, pageSize)
		if err != nil {
			return err
		}
		jobs, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询导出作业失败", err)
	}
	return jobs, total, nil
}

// writeAudit 写规则包审计（11 §4.4 + 12 §4.2 包级审计）。
func (s *QcPackageService) writeAudit(ctx context.Context, actor Actor, tenantID int64, action string, resourceID int64, resourceName, result, detail string) {
	if s.audit == nil {
		return
	}
	userID := actor.UserID
	payload := []byte(nil)
	if detail != "" {
		payload, _ = json.Marshal(map[string]string{"detail": detail})
	}
	s.audit.RecordAsync(ctx, repository.AuditEntry{
		TenantID: &tenantID, UserID: &userID, Username: actor.Username, Action: action,
		ResourceType: "qc_package", ResourceID: &resourceID, ResourceName: resourceName,
		ActionResult: result, RequestIP: actor.RequestIP, RequestUserAgent: actor.UserAgent,
		TraceID: actor.TraceID, RequestPayload: payload,
	})
}

// 编译期断言：contract 包在字段核验路径中使用。
var _ = contract.Field{}
