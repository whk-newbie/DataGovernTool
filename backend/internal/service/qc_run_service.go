package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/qc/compiler"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/qc/lifecycle"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// QcRunService 执行质控：编译 → 只读执行 → 汇总与问题落库（02 §5、05 §六）。
type QcRunService struct {
	pool     *pgxpool.Pool
	qc       *repository.QcRepository
	assets   *repository.AssetRepository
	audit    *AuditService
	compiler *compiler.Compiler
	metrics  *metrics.Metrics
	cfg      config.QcConfig
	// config 用于写 QC 配置对象变更日志（11 §4.5）。
	config *QcConfigService
	log    *slog.Logger
}

// NewQcRunService 构造质控执行服务。
func NewQcRunService(
	pool *pgxpool.Pool,
	qc *repository.QcRepository,
	assets *repository.AssetRepository,
	audit *AuditService,
	metricsInstance *metrics.Metrics,
	cfg config.QcConfig,
	log *slog.Logger,
) *QcRunService {
	svc := &QcRunService{pool: pool, qc: qc, assets: assets, audit: audit,
		compiler: compiler.NewCompiler(), metrics: metricsInstance, cfg: cfg, log: log}
	// 变更日志写入器（11 §4.5）：与运行服务同生命周期，避免调用方额外装配。
	svc.config = NewQcConfigService(pool, repository.NewQcConfigRepository())
	return svc
}

// RunQcInput 是质控运行输入。
type RunQcInput struct {
	TemplateVersionID int64
	CaptureBatchID    int64
	AllowedOrgUnitIDs []int64
	MaxIssues         int
	TimeoutSeconds    int
	// Mode：async（正式运行）| sandbox（沙盒试跑，不落问题，仅返回样本）。
	Mode  string
	Actor Actor
}

// RunQcResult 是质控运行结果。
type RunQcResult struct {
	QcRunID     int64          `json:"qc_run_id"`
	RunNo       string         `json:"run_no"`
	Status      string         `json:"status"`
	RuleResults []QcRuleResult `json:"rule_results"`
	TotalIssues int            `json:"total_issues"`
	DurationMs  int            `json:"duration_ms"`
}

// QcRuleResult 是单条规则的执行结果。
type QcRuleResult struct {
	RuleVersionID int64  `json:"rule_version_id"`
	RuleCode      string `json:"rule_code"`
	Status        string `json:"status"` // success | failed | skipped
	IssueCount    int    `json:"issue_count"`
	TotalChecked  int    `json:"total_checked"`
	// GuardChecked 前提条件命中行数（配了 guard 时为分母；未配 guard 为 0）。
	GuardChecked int     `json:"guard_checked,omitempty"`
	PassRate     float64 `json:"pass_rate"`
	ExecutionMs  int     `json:"execution_ms"`
	Error        string  `json:"error,omitempty"`
}

// RunQc 执行一次质控（05 §六 沙盒模式 + 正式运行共用同一编译链路）。
//
// 安全：
//   - 每条规则先经 05 编译器校验与编译（宏/范围/参数绑定），非法 SQL 直接拒绝；
//   - 执行在**只读事务**内，且设置 statement_timeout（05 §八 执行层）；
//   - 机构范围来自会话（服务端），用户无法扩大；空范围即查不到数据（缺省拒绝）；
//   - 问题数超过 max_issues 即截断并记录，不静默丢数据。
func (s *QcRunService) RunQc(ctx context.Context, input RunQcInput) (*RunQcResult, error) {
	if input.TemplateVersionID <= 0 || input.CaptureBatchID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "template_version_id 与 capture_batch_id 必填")
	}
	if input.Actor.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	mode := input.Mode
	if mode == "" {
		mode = "async"
	}
	if mode != "async" && mode != "sandbox" {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "mode 只能是 async 或 sandbox，实际 %s", mode)
	}

	timeoutSeconds := input.TimeoutSeconds
	if timeoutSeconds <= 0 {
		timeoutSeconds = s.cfg.DefaultTimeoutSeconds
	}
	if timeoutSeconds <= 0 {
		timeoutSeconds = 300
	}
	maxIssues := input.MaxIssues
	if maxIssues <= 0 {
		maxIssues = s.cfg.DefaultMaxIssues
	}
	if maxIssues <= 0 {
		maxIssues = 10000
	}

	// 1) 装载模板闭包（发布闸口同源，21 §三）。
	var (
		template    *entity.QcTemplateVersion
		bindings    []entity.TemplateAssetBinding
		rules       []entity.QcRuleVersion
		manifests   []repository.SnapshotAssetManifest
		batchStatus string
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(input.Actor.TenantID), func(tx pgx.Tx) error {
		loaded, err := s.qc.FindTemplateVersion(ctx, tx, input.TemplateVersionID)
		if err != nil {
			return err
		}
		template = loaded

		_, status, err := s.qc.BatchStatus(ctx, tx, input.CaptureBatchID)
		if err != nil {
			return err
		}
		batchStatus = status

		list, err := s.qc.ListTemplateAssetBindings(ctx, tx, input.TemplateVersionID)
		if err != nil {
			return err
		}
		bindings = list

		ruleList, err := s.loadClosureRules(ctx, tx, input.TemplateVersionID)
		if err != nil {
			return err
		}
		rules = ruleList

		batchManifests, err := s.qc.ListBatchAssetManifests(ctx, tx, input.CaptureBatchID)
		if err != nil {
			return err
		}
		manifests = batchManifests
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "模板版本或采集批次不存在")
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "装载质控配置失败", err)
	}

	if batchStatus == entity.BatchPending || batchStatus == entity.BatchInProgress {
		return nil, apperr.Newf(apperr.CodeCommonConflict,
			"采集批次尚未收尾（status=%s），质控需在批次封存后运行（18 §3.2）", batchStatus)
	}
	if template.TenantID != 0 && template.TenantID != input.Actor.TenantID {
		return nil, apperr.New(apperr.CodePermissionDenied, "模板不属于当前租户")
	}
	if len(rules) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "模板未绑定任何可用规则")
	}
	if len(bindings) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "模板未绑定任何资产")
	}

	// 2) 构造执行范围：alias → capture_{asset_code}，并校验资产在批次内已钉住契约。
	aliasMap, err := s.buildAliasMap(bindings, manifests, input.CaptureBatchID)
	if err != nil {
		return nil, err
	}
	// alias → asset_code 反向映射：规则 SQL 未返回 asset_code 时据引用资产补齐
	// （qc_issues.asset_code 是回填/复检的定位依据，不能为空）。
	aliasAsset := make(map[string]string, len(bindings))
	for _, binding := range bindings {
		aliasAsset[binding.AssetAlias] = binding.AssetCode
	}
	// 机构范围语义（19 §4.2 / 20 §六）：
	//   nil（未限制）→ 展开为本租户全部机构 = 全租户可见；
	//   非 nil 空切片 → 无任何机构范围 = 缺省拒绝（越权/未授权会话查不到数据）。
	orgUnitIDs := input.AllowedOrgUnitIDs
	if orgUnitIDs == nil {
		expanded, err := s.expandTenantOrgUnits(ctx, input.Actor.TenantID)
		if err != nil {
			return nil, err
		}
		orgUnitIDs = expanded
	}

	// 沙盒模式注入采样上限（05 §六）。
	sampleLimit := 0
	if mode == "sandbox" {
		sampleLimit = s.cfg.SandboxSampleLimit
	}

	scope := &compiler.QcExecutionScope{
		TenantID:           input.Actor.TenantID,
		AllowedOrgUnitIDs:  orgUnitIDs,
		CaptureBatchID:     input.CaptureBatchID,
		TemplateVersionID:  input.TemplateVersionID,
		AssetAliasMap:      aliasMap,
		InstitutionProfile: map[string]any{},
		MaxIssues:          maxIssues,
		SampleLimit:        sampleLimit,
	}

	// 3) 正式运行：先建快照与运行记录（沙盒模式不落库）。
	runNo := fmt.Sprintf("QC%s-%s", time.Now().Format("20060102150405"), uuid.NewString()[:6])
	var (
		runID      int64
		snapshotID int64
	)
	if mode == "async" {
		manifestJSON, err := json.Marshal(manifests)
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "序列化快照失败", err)
		}
		if err := database.WithTx(ctx, s.pool, database.TenantScope(input.Actor.TenantID), func(tx pgx.Tx) error {
			created, err := s.qc.InsertQcSnapshot(ctx, tx, input.Actor.TenantID, input.CaptureBatchID,
				input.TemplateVersionID, runNo+"-SNAP", manifestJSON)
			if err != nil {
				return err
			}
			snapshotID = created
			run, err := s.qc.InsertQcRun(ctx, tx, input.Actor.TenantID, created, runNo, mode,
				input.Actor.Username, timeoutSeconds, maxIssues)
			if err != nil {
				return err
			}
			runID = run
			return nil
		}); err != nil {
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "创建质控运行失败", err)
		}
	}

	// 4) 逐规则编译 → 执行 → 落库。
	result := &RunQcResult{QcRunID: runID, RunNo: runNo, Status: "completed"}
	started := time.Now()
	// 分母：批次内首个绑定资产的行数（02 §5.10 total_checked 口径）。
	totalChecked := 0
	if first := firstBinding(bindings); first != "" {
		if err := database.WithTx(ctx, s.pool, database.TenantScope(input.Actor.TenantID), func(tx pgx.Tx) error {
			count, err := s.qc.CountCaptureRows(ctx, tx, first, input.CaptureBatchID)
			if err != nil {
				return err
			}
			totalChecked = count
			return nil
		}); err != nil {
			s.log.Warn("统计采集行数失败，total_checked 记为 0", slog.Any("error", err))
		}
	}

	for _, rule := range rules {
		ruleResult := s.runSingleRule(ctx, rule, scope, input, runID, mode, maxIssues, totalChecked, aliasAsset)
		result.RuleResults = append(result.RuleResults, ruleResult)
		result.TotalIssues += ruleResult.IssueCount
		if s.metrics != nil && ruleResult.IssueCount > 0 {
			// 问题数按规则严重度归集（当前规则级严重度在 runSingleRule 内可用，此处按规则集统计）。
			s.metrics.RecordQcIssues(rule.Severity, ruleResult.IssueCount)
		}
		if ruleResult.Status == "failed" {
			result.Status = "failed"
		}
	}
	result.DurationMs = int(time.Since(started).Milliseconds())
	_ = snapshotID

	if mode == "async" {
		if err := database.WithTx(ctx, s.pool, database.TenantScope(input.Actor.TenantID), func(tx pgx.Tx) error {
			return s.qc.UpdateQcRunStatus(ctx, tx, runID, result.Status)
		}); err != nil {
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "更新质控运行状态失败", err)
		}
		s.writeRunAudit(ctx, input, template, result)
	}
	if s.metrics != nil && mode == "async" {
		s.metrics.RecordQcRun(result.Status)
	}

	s.log.Info("质控运行完成",
		slog.Int64("qc_run_id", runID),
		slog.String("mode", mode),
		slog.Int("rules", len(rules)),
		slog.Int("issues", result.TotalIssues),
		slog.String("status", result.Status),
	)
	return result, nil
}

// runSingleRule 编译并执行单条规则，正式运行时落库汇总与问题。
func (s *QcRunService) runSingleRule(
	ctx context.Context,
	rule entity.QcRuleVersion,
	scope *compiler.QcExecutionScope,
	input RunQcInput,
	runID int64,
	mode string,
	maxIssues int,
	totalChecked int,
	aliasAsset map[string]string,
) QcRuleResult {
	result := QcRuleResult{RuleVersionID: rule.ID, RuleCode: rule.RuleCode, Status: "success"}

	sqlTemplate, err := ruleSQL(rule)
	if err != nil {
		result.Status = "failed"
		result.Error = err.Error()
		return result
	}

	compiled, err := s.compiler.Compile(compiler.CompileRequest{SQLTemplate: sqlTemplate, Scope: scope})
	if err != nil {
		// 编译失败（含安全拒绝）不得静默跳过：记录为 failed 并由上层汇总。
		result.Status = "failed"
		result.Error = err.Error()
		return result
	}

	rows, err := s.executeReadOnly(ctx, compiled, input.TimeoutSeconds, maxIssues)
	if err != nil {
		result.Status = "failed"
		result.Error = err.Error()
		return result
	}

	// asset_code 补齐：优先用规则返回值，缺失时按编译期引用资产推导；
	// 一个规则引用多个资产且未标注 asset_code 时取首个并告警（12 §5.3 字段依赖建议显式标注）。
	for index := range rows {
		if rows[index].AssetCode != "" {
			continue
		}
		if len(compiled.ReferencedAssets) == 1 {
			rows[index].AssetCode = aliasAsset[compiled.ReferencedAssets[0]]
		} else if len(compiled.ReferencedAssets) > 1 {
			rows[index].AssetCode = aliasAsset[compiled.ReferencedAssets[0]]
			s.log.Warn("规则引用多个资产但未返回 asset_code，已取首个引用资产",
				slog.String("rule_code", rule.RuleCode),
				slog.String("assets", strings.Join(compiled.ReferencedAssets, ",")),
			)
		}
	}
	result.IssueCount = len(rows)
	result.ExecutionMs = compiled.EstimatedTimeMs
	// 分母口径（05 §四）：规则配了前提条件时，只有命中 guard 的行参与判定，
	// 故分母取"guard 命中行数"；否则沿用整表行数。取不到时回落原值，不阻断执行。
	if guardSQL, guardErr := ruleGuardSQL(rule); guardErr == nil && guardSQL != "" {
		table := ""
		if len(compiled.ReferencedAssets) > 0 {
			if name := contract.CaptureTableName(compiled.ReferencedAssets[0]); name != "" {
				table = name
			}
		}
		if table != "" {
			counting := database.WithTx(ctx, s.pool, database.TenantScope(input.Actor.TenantID), func(tx pgx.Tx) error {
				count, err := s.qc.CountCaptureRowsWithGuard(ctx, tx, table, input.CaptureBatchID, guardSQL)
				if err != nil {
					return err
				}
				result.GuardChecked = count
				return nil
			})
			if err := counting; err != nil {
				s.log.Warn("统计前提条件命中行数失败，分母沿用整表行数",
					slog.String("rule_code", rule.RuleCode), slog.Any("error", err))
			}
		}
	}
	if result.GuardChecked > 0 {
		totalChecked = result.GuardChecked
	}
	// pass_rate = (总行数 - 问题数) / 总行数；总行数未知（0）时以问题数兜底，
	// 保证 pass_rate 与 pass_count 口径一致（02 §5.10）。
	checked := totalChecked
	if checked < result.IssueCount {
		checked = result.IssueCount
	}
	passCount := checked - result.IssueCount
	passRate := 100.0
	if checked > 0 {
		passRate = float64(passCount) / float64(checked) * 100
	}
	result.PassRate = passRate
	result.TotalChecked = checked

	if mode == "sandbox" || runID == 0 {
		return result
	}

	// 落库：汇总 + 问题（问题号含 run 与规则，保证幂等重跑不重复插入）。
	tenantID := input.Actor.TenantID
	summaryID := int64(0)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		created, err := s.qc.InsertQcSummary(ctx, tx, tenantID, runID, rule.ID,
			result.IssueCount, result.TotalChecked, passRate, float64(result.IssueCount)*rule.ScoreDeduction, result.ExecutionMs)
		if err != nil {
			return err
		}
		summaryID = created

		issueRows := make([]repository.QcIssueRow, 0, len(rows))
		for index, row := range rows {
			issueRows = append(issueRows, repository.QcIssueRow{
				IssueNo:        fmt.Sprintf("%d-%d-%d", runID, rule.ID, index+1),
				AssetCode:      row.AssetCode,
				RecordID:       row.RecordID,
				NaturalKey:     row.NaturalKey,
				RuleVersionID:  rule.ID,
				FieldCode:      row.FieldCode,
				FieldValue:     row.FieldValue,
				ErrorMessage:   renderMessage(rule.ErrorMessageTemplate, row),
				Severity:       rule.Severity,
				Category:       rule.Category,
				ScoreDeduction: rule.ScoreDeduction,
			})
		}
		_, err = s.qc.InsertQcIssues(ctx, tx, tenantID, runID, summaryID, issueRows)
		return err
	}); err != nil {
		result.Status = "failed"
		result.Error = err.Error()
	}
	return result
}

// ruleRow 是规则查询返回的单条问题样本。
type ruleRow struct {
	AssetCode  string
	RecordID   int64
	NaturalKey string
	FieldCode  string
	FieldValue string
	Message    string
}

// executeReadOnly 在只读事务内执行编译后的 SQL（05 §八 执行层：超时 + 限量）。
func (s *QcRunService) executeReadOnly(ctx context.Context, compiled *compiler.CompileResult, timeoutSeconds, maxIssues int) ([]ruleRow, error) {
	if timeoutSeconds <= 0 {
		timeoutSeconds = 300
	}
	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSeconds)*time.Second)
	defer cancel()

	tx, err := s.pool.BeginTx(execCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("开启只读事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback(execCtx) }()

	if _, err := tx.Exec(execCtx, fmt.Sprintf("SET LOCAL statement_timeout = %d", timeoutSeconds*1000)); err != nil {
		return nil, fmt.Errorf("设置语句超时失败: %w", err)
	}

	rows, err := tx.Query(execCtx, compiled.FinalSQL, compiled.BoundParameters...)
	if err != nil {
		return nil, fmt.Errorf("执行质控 SQL 失败: %w", err)
	}
	defer rows.Close()

	fields := rows.FieldDescriptions()
	recordIndex := -1
	columnIndex := map[string]int{}
	for index, field := range fields {
		name := strings.ToLower(string(field.Name))
		columnIndex[name] = index
		if name == "record_id" {
			recordIndex = index
		}
	}
	if recordIndex < 0 {
		return nil, fmt.Errorf("规则结果必须包含 record_id 列（用于关联采集记录）")
	}

	samples := make([]ruleRow, 0, 16)
	for rows.Next() {
		if len(samples) >= maxIssues {
			s.log.Warn("质控问题数达到上限，已截断",
				slog.Int("max_issues", maxIssues),
			)
			break
		}
		values, err := rows.Values()
		if err != nil {
			return nil, fmt.Errorf("读取质控结果失败: %w", err)
		}
		sample := ruleRow{RecordID: 0}
		if id, ok := values[recordIndex].(int64); ok {
			sample.RecordID = id
		} else if id, ok := values[recordIndex].(int32); ok {
			sample.RecordID = int64(id)
		}
		sample.AssetCode = readStringColumn(values, columnIndex, "asset_code")
		sample.NaturalKey = readStringColumn(values, columnIndex, "natural_key")
		sample.FieldCode = readStringColumn(values, columnIndex, "field_code")
		sample.FieldValue = readStringColumn(values, columnIndex, "field_value")
		sample.Message = readStringColumn(values, columnIndex, "row_msg")
		samples = append(samples, sample)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历质控结果失败: %w", err)
	}
	return samples, nil
}

// buildAliasMap 构造 alias → capture_{asset_code} 映射，并要求资产已在批次内钉住契约。
func (s *QcRunService) buildAliasMap(bindings []entity.TemplateAssetBinding, manifests []repository.SnapshotAssetManifest, captureBatchID int64) (map[string]string, error) {
	available := make(map[string]struct{}, len(manifests))
	for _, manifest := range manifests {
		available[manifest.AssetCode] = struct{}{}
	}

	aliasMap := make(map[string]string, len(bindings))
	for _, binding := range bindings {
		if err := contract.ValidateAssetCode(strings.ToLower(binding.AssetCode)); err != nil {
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "模板绑定的资产码非法", err)
		}
		if _, ok := available[binding.AssetCode]; !ok {
			return nil, apperr.Newf(apperr.CodeCommonConflict,
				"资产 %s 未在采集批次 %d 中绑定契约（12 字段核验：asset_missing）", binding.AssetCode, captureBatchID)
		}
		aliasMap[binding.AssetAlias] = contract.CaptureTableName(binding.AssetCode)
	}
	return aliasMap, nil
}

// loadClosureRules 展开模板闭包内的全部规则（含规则组成员）。
func (s *QcRunService) loadClosureRules(ctx context.Context, tx pgx.Tx, templateVersionID int64) ([]entity.QcRuleVersion, error) {
	refs, err := s.qc.ListTemplateRules(ctx, tx, templateVersionID)
	if err != nil {
		return nil, err
	}
	seen := map[int64]struct{}{}
	rules := make([]entity.QcRuleVersion, 0, len(refs))

	// add 收集单条规则；**未启用（000019）的规则直接跳过**——启用开关必须真正影响执行，
	// 否则界面上"已停用"只是标记，运行结果里仍会出现它（会让人以为开关没生效）。
	add := func(ruleID int64) error {
		if _, ok := seen[ruleID]; ok {
			return nil
		}
		rule, err := s.qc.FindRuleVersion(ctx, tx, ruleID)
		if err != nil {
			return err
		}
		seen[ruleID] = struct{}{}
		if !rule.IsEnabled {
			return nil
		}
		rules = append(rules, *rule)
		return nil
	}

	for _, ref := range refs {
		if ref.RuleVersionID != nil {
			if err := add(*ref.RuleVersionID); err != nil {
				return nil, err
			}
		}
		if ref.RuleGroupVersionID != nil {
			// 规则组级停用（000019）：父级停用 → 组内规则整体不参与执行。
			group, err := s.qc.FindRuleGroupVersion(ctx, tx, *ref.RuleGroupVersionID)
			if err != nil {
				return nil, err
			}
			if group != nil && !group.IsEnabled {
				continue
			}
			members, err := s.qc.ListRuleGroupRules(ctx, tx, *ref.RuleGroupVersionID)
			if err != nil {
				return nil, err
			}
			for _, memberID := range members {
				if err := add(memberID); err != nil {
					return nil, err
				}
			}
		}
	}
	return rules, nil
}

// PublishTemplate 走 21 号发布闸口后发布模板版本。
func (s *QcRunService) PublishTemplate(ctx context.Context, templateVersionID int64, actor Actor) (*lifecycle.PublishGateReport, error) {
	report := &lifecycle.PublishGateReport{Passed: false}
	err := database.WithTx(ctx, s.pool, database.TenantScope(actor.TenantID), func(tx pgx.Tx) error {
		graph, err := s.qc.LoadClosureGraph(ctx, tx, templateVersionID)
		if err != nil {
			return err
		}
		target, ok := graph.Templates[templateVersionID]
		if !ok {
			return repository.ErrNotFound
		}
		closure := lifecycle.ExpandClosure(target, graph)

		available := map[string]struct{}{}
		for _, assetCode := range target.AssetCodes {
			var contractVersionID int64
			row := tx.QueryRow(ctx, `
				SELECT b.contract_version_id FROM tenant_asset_bindings b
				JOIN data_assets da ON da.id = b.data_asset_id
				JOIN data_contract_versions cv ON cv.id = b.contract_version_id AND cv.status = 'published'
				WHERE b.tenant_id = $1 AND da.code = $2 AND b.is_enabled = TRUE`, actor.TenantID, assetCode)
			if err := row.Scan(&contractVersionID); err == nil {
				available[assetCode] = struct{}{}
			}
		}

		*report = lifecycle.ValidatePublish(closure, lifecycle.PublishContext{
			AvailableContracts: available,
			RequireSandbox:     false, // 沙盒接线由 M4 后续版本接入（21 §3.2）
		})
		if !report.Passed {
			return nil
		}
		if err := s.qc.PublishTemplateVersion(ctx, tx, templateVersionID, actor.Username); err != nil {
			return err
		}
		// 11 §4.5：模板发布同样要留对象变更历史（谁在何时把哪个版本发布出去）。
		if err := s.writeTemplatePublishChange(ctx, tx, target, actor); err != nil {
			s.log.Warn("写模板发布变更日志失败", slog.Int64("template_version_id", templateVersionID),
				slog.Any("error", err))
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "模板版本不存在")
		}
		if errors.Is(err, repository.ErrConflict) {
			return nil, apperr.New(apperr.CodeCommonConflict, "模板版本不处于可发布状态")
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "发布模板失败", err)
	}
	return report, nil
}

// writeTemplatePublishChange 写模板发布的对象变更日志（obj_type=qc_template，action=qc_template.publish）。
func (s *QcRunService) writeTemplatePublishChange(ctx context.Context, tx pgx.Tx,
	target lifecycle.ObjectRef, actor Actor) error {
	if s.config == nil {
		return nil
	}
	tenantID := actor.TenantID
	payload := map[string]any{
		"template_code": target.Code,
		"template_name": target.Name,
		"status":        "published",
	}
	return s.config.WriteQcObjectChange(ctx, tx, QcChangeEntry{
		TenantID: tenantID, ObjType: "qc_template", ObjCode: target.Code,
		ObjVersionID: target.ID, ObjVersion: target.Version,
		ObjName: target.Name, Action: "qc_template.publish",
		AfterSnapshot: payload,
		Diff:          []FieldDiff{{Field: "status", Before: "draft", After: "published"}},
		Source:        "ui", ChangeReason: "模板发布", Actor: actor,
	})
}

// ListRuns 列出质控运行。
func (s *QcRunService) ListRuns(ctx context.Context, tenantID int64, filter repository.QcRunFilter, page, pageSize int) ([]entity.QcRun, int64, error) {
	normalizePaging(&page, &pageSize)
	var (
		runs  []entity.QcRun
		total int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, count, err := s.qc.ListQcRuns(ctx, tx, tenantID, filter, page, pageSize)
		if err != nil {
			return err
		}
		runs, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询质控运行失败", err)
	}
	return runs, total, nil
}

// GetRun 读取质控运行详情（含汇总）。
func (s *QcRunService) GetRun(ctx context.Context, tenantID, runID int64) (*entity.QcRun, []entity.QcSummary, error) {
	var (
		run       *entity.QcRun
		summaries []entity.QcSummary
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		found, err := s.qc.FindQcRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		if found.TenantID != tenantID {
			return apperr.New(apperr.CodePermissionDenied, "质控运行不属于当前租户")
		}
		run = found
		list, err := s.qc.ListQcSummaries(ctx, tx, runID)
		if err != nil {
			return err
		}
		summaries = list
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, nil, apperr.New(apperr.CodeCommonNotFound, "质控运行不存在")
		}
		return nil, nil, err
	}
	return run, summaries, nil
}

// ListIssues 检索质控问题（qc_issue:view）。
func (s *QcRunService) ListIssues(ctx context.Context, tenantID int64, query repository.QcIssueQuery) ([]entity.QcIssue, int64, error) {
	normalizePaging(&query.Page, &query.PageSize)
	var (
		issues []entity.QcIssue
		total  int64
	)
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, count, err := s.qc.ListQcIssues(ctx, tx, tenantID, query)
		if err != nil {
			return err
		}
		issues, total = list, count
		return nil
	}); err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询质控问题失败", err)
	}
	return issues, total, nil
}

// writeRunAudit 写质控运行审计（11 §4.4）。
func (s *QcRunService) writeRunAudit(ctx context.Context, input RunQcInput, template *entity.QcTemplateVersion, result *RunQcResult) {
	if s.audit == nil {
		return
	}
	tenantID := input.Actor.TenantID
	userID := input.Actor.UserID
	entry := repository.AuditEntry{
		TenantID:         &tenantID,
		UserID:           &userID,
		Username:         input.Actor.Username,
		Action:           "qc.run.execute",
		ResourceType:     "qc_run",
		ResourceID:       &result.QcRunID,
		ResourceName:     template.TemplateCode,
		ActionResult:     result.Status,
		RequestIP:        input.Actor.RequestIP,
		RequestUserAgent: input.Actor.UserAgent,
		TraceID:          input.Actor.TraceID,
	}
	s.audit.RecordAsync(ctx, entry)
}

// ruleSQL 返回规则的可编译 SQL（05 §四；实现见 qc_rule_sql.go）。
func ruleSQL(rule entity.QcRuleVersion) (string, error) {
	return buildRuleSQL(rule)
}

// renderMessage 渲染错误信息模板（{field} / {value} 占位）。
func renderMessage(template string, row ruleRow) string {
	message := template
	if message == "" {
		message = row.Message
	}
	if message == "" {
		message = "质控规则命中"
	}
	message = strings.ReplaceAll(message, "{field}", row.FieldCode)
	message = strings.ReplaceAll(message, "{value}", row.FieldValue)
	if len(message) > 500 {
		message = message[:500]
	}
	return message
}

// readStringColumn 读取字符串列（不存在或非字符串返回空串）。
func readStringColumn(values []any, index map[string]int, column string) string {
	position, ok := index[column]
	if !ok || position >= len(values) {
		return ""
	}
	if values[position] == nil {
		return ""
	}
	return fmt.Sprintf("%v", values[position])
}

// firstBinding 返回首个绑定的采集表名（total_checked 分母口径）。
func firstBinding(bindings []entity.TemplateAssetBinding) string {
	if len(bindings) == 0 {
		return ""
	}
	if err := contract.ValidateAssetCode(strings.ToLower(bindings[0].AssetCode)); err != nil {
		return ""
	}
	return contract.CaptureTableName(bindings[0].AssetCode)
}

// expandTenantOrgUnits 把“全租户”会话展开为该租户的显式机构清单。
//
// 保持下游 SQL 始终使用显式机构数组（可审计、可复现），而不是省略过滤条件；
// 租户无机构时返回空清单 → 仍为缺省拒绝（不放大权限）。
func (s *QcRunService) expandTenantOrgUnits(ctx context.Context, tenantID int64) ([]int64, error) {
	var ids []int64
	if err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, err := s.qc.ListOrgUnitIDs(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		ids = list
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "展开租户机构范围失败", err)
	}
	return ids, nil
}
