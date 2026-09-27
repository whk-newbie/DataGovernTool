//go:build integration

// Package integration 的 M5 规则包导入导出用例（12 §四/§5）。
//
// 覆盖：导入预览（静态校验 + 字段核验 + 冲突分析 + 预览令牌）→ 确认执行（落 draft 对象）→
// 导出（已发布对象组装 YAML + 字段依赖）→ 导出的包可再次导入（往返）。
package integration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/rulespkg"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// pkgEnv 聚合规则包被测依赖。
type pkgEnv struct {
	pool   *pgxpool.Pool
	svc    *service.QcPackageService
	assetE *assetEnv
}

// newPkgEnv 装配规则包服务。
func newPkgEnv(t *testing.T) *pkgEnv {
	t.Helper()
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, envOr("DGP_TEST_DSN", "postgres://app:app@localhost:5432/rpa_governance?sslmode=disable"))
	if err != nil {
		t.Fatalf("连接 PostgreSQL 失败: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("PostgreSQL 不可用（请先 make dev-up && make migrate-up）: %v", err)
	}
	t.Cleanup(pool.Close)

	assetRepo := repository.NewAssetRepository()
	audit := service.NewAuditService(pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)

	configSvc := service.NewQcConfigService(pool, repository.NewQcConfigRepository())
	svc := service.NewQcPackageService(pool, repository.NewQcPackageRepository(), assetRepo, audit, configSvc, testLogger())
	return &pkgEnv{pool: pool, svc: svc, assetE: newAssetEnv(t, true)}
}

// buildPackageYAML 生成指向给定资产的规则包 YAML。
func buildPackageYAML(assetCode, packageName string) string {
	return fmt.Sprintf(`format_version: "1.0"
package:
  name: %s
  description: 集成测试包
  exported_by: integration
templates:
  - ref: templates.TPL_%s
    template_code: TPL_%s
    template_name: 集成测试模板
    category: test
    assets:
      - {asset_code: %s, asset_alias: archive, required_for_run: true}
    rules:
      - {ref: rules.R_%s, order: 1}
rules:
  - ref: rules.R_%s
    rule_code: R_%s
    rule_name: 姓名非空
    rule_type: custom_sql
    severity: error
    category: completeness
    target_field_code: person_name
    error_message_template: 姓名为空
    score_deduction: 2.0
    remediation_strategy: fill_candidate
    sql_template: |
      SELECT id AS record_id, 'person_name' AS field_code
      FROM {{asset:archive}} WHERE person_name IS NULL
`, packageName, assetCode, assetCode, assetCode, assetCode, assetCode, assetCode)
}

// TestPkgImportRecheck 覆盖 12 §5.3.3：复核 = 按当前契约重新核验，通过才清 needs_verify。
//
// 场景：导入一个引用"不存在资产"的包（草稿带 needs_verify）→ 复核仍未通过（不清位、返回缺失清单）
// → 同步该资产契约 → 再次复核通过（清位 + 写复核变更历史 + 批次核验结论回写为 verified）。
func TestPkgImportRecheck(t *testing.T) {
	env := newPkgEnv(t)
	ctx := context.Background()

	// 1) 导入一个引用未注册资产的包：字段核验应为 asset_missing，草稿携带 needs_verify。
	missingAsset := uniqueCode("recheck_missing")
	content := []byte(buildPackageYAML(missingAsset, uniqueCode("recheck_pkg")))
	preview, err := env.svc.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: content, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("导入预览失败: %v", err)
	}
	if preview.FieldCheckStatus == rulespkg.FieldVerified {
		t.Fatalf("引用未注册资产时应为 asset_missing，实际 %s", preview.FieldCheckStatus)
	}
	if _, err := env.svc.ApplyImport(ctx, service.ApplyImportInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, PreviewToken: preview.PreviewToken,
		Content: content, Actor: testActor(),
	}); err != nil {
		t.Fatalf("确认执行失败: %v", err)
	}

	ruleCode := "R_" + missingAsset
	var ruleID int64
	var needsVerify bool
	if err := env.pool.QueryRow(ctx, `
		SELECT id, COALESCE(needs_verify, FALSE) FROM qc_rule_versions
		WHERE tenant_id = 1 AND rule_code = $1 ORDER BY id DESC LIMIT 1`, ruleCode).
		Scan(&ruleID, &needsVerify); err != nil {
		t.Fatalf("查询导入草稿失败: %v", err)
	}

	// 2) 首次复核：资产仍未同步 → 不通过、不清位、返回缺失清单。
	result, err := env.svc.RecheckImport(ctx, service.RecheckInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("复核失败: %v", err)
	}
	if result.Verified {
		t.Fatal("资产未同步时复核不应通过")
	}
	if len(result.MissingFields) == 0 {
		t.Fatal("复核应返回缺失字段/资产清单")
	}
	if result.ClearedRules != 0 {
		t.Fatalf("未通过复核不应清位，实际清理 %d 条", result.ClearedRules)
	}
	if err := env.pool.QueryRow(ctx, `SELECT COALESCE(needs_verify, FALSE) FROM qc_rule_versions WHERE id = $1`, ruleID).
		Scan(&needsVerify); err != nil {
		t.Fatalf("读取待复核标记失败: %v", err)
	}
	if !needsVerify {
		t.Fatal("复核未通过时草稿应保持 needs_verify=true")
	}

	// 3) 同步资产契约后再复核：通过、清位、批次结论回写 verified。
	if _, err := env.assetE.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: missingAsset,
		AssetName: "复核用例资产",
		Fields: []contract.Field{
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("同步资产契约失败: %v", err)
	}
	result, err = env.svc.RecheckImport(ctx, service.RecheckInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("复核失败: %v", err)
	}
	if !result.Verified || result.FieldCheckStatus != rulespkg.FieldVerified {
		t.Fatalf("资产同步后复核应通过，实际 %+v", result)
	}
	if result.ClearedRules == 0 {
		t.Fatal("复核通过应清除 needs_verify")
	}
	if err := env.pool.QueryRow(ctx, `SELECT COALESCE(needs_verify, FALSE) FROM qc_rule_versions WHERE id = $1`, ruleID).
		Scan(&needsVerify); err != nil {
		t.Fatalf("读取待复核标记失败: %v", err)
	}
	if needsVerify {
		t.Fatal("复核通过后 needs_verify 应为 false（发布闸口放行）")
	}

	// 4) 批次核验结论与复核变更历史。
	batch, err := env.svc.GetImportBatch(ctx, 1, preview.ImportBatchID)
	if err != nil {
		t.Fatalf("读取批次失败: %v", err)
	}
	if batch.FieldCheckStatus != rulespkg.FieldVerified {
		t.Fatalf("批次字段核验结论应回写为 verified，实际 %s", batch.FieldCheckStatus)
	}
	var recheckLogs int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM object_change_logs
		WHERE import_batch_id = $1 AND action = 'qc_rule.recheck'`, preview.ImportBatchID).Scan(&recheckLogs); err != nil {
		t.Fatalf("查询复核变更日志失败: %v", err)
	}
	if recheckLogs == 0 {
		t.Fatal("复核通过应写逐对象复核变更历史（11 §4.5）")
	}

	// 5) 幂等：再次复核通过但无待清位对象。
	again, err := env.svc.RecheckImport(ctx, service.RecheckInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("二次复核失败: %v", err)
	}
	if !again.Verified || again.ClearedRules != 0 {
		t.Fatalf("二次复核应为通过且无清位，实际 %+v", again)
	}

	// 6) 未执行导入的批次不可复核。
	fresh, err := env.svc.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: content, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("再次预览失败: %v", err)
	}
	if _, err := env.svc.RecheckImport(ctx, service.RecheckInput{
		TenantID: 1, ImportBatchID: fresh.ImportBatchID, Actor: testActor(),
	}); err == nil {
		t.Fatal("尚未执行导入的批次不应可复核")
	}
}

// TestPkgImportAsyncApplyValidatesToken 覆盖 12 §5.5 确认执行校验 + 03 §7.1 异步入队语义：
//
// 异步执行（apply?async=true）必须在**入队前**同步给出校验结论——否则携带错误/缺失预览令牌的
// 请求会拿到 200 + job_id 的假成功，失败只能等作业执行时才暴露（实测缺陷）。
func TestPkgImportAsyncApplyValidatesToken(t *testing.T) {
	env := newPkgEnv(t)
	ctx := context.Background()

	assetCode := uniqueCode("async_asset")
	if _, err := env.assetE.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "异步入队校验用例资产",
		Fields: []contract.Field{
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}

	content := []byte(buildPackageYAML(assetCode, uniqueCode("async_validate")))
	preview, err := env.svc.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: content, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("导入预览失败: %v", err)
	}

	// 1) 错误令牌：拒绝并返回 PERMISSION_DENIED（且不产生作业副作用）。
	err = env.svc.ValidateApply(ctx, service.ValidateApplyInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, PreviewToken: "wrong-token", HasContent: true,
	})
	if err == nil {
		t.Fatal("错误令牌应被拒绝")
	}
	var apiErr *apperr.Error
	if !errors.As(err, &apiErr) || apiErr.Code != apperr.CodePermissionDenied {
		t.Fatalf("错误令牌应返回 PERMISSION_DENIED，实际 %v", err)
	}

	// 2) 缺令牌：拒绝。
	if err := env.svc.ValidateApply(ctx, service.ValidateApplyInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, HasContent: true,
	}); err == nil {
		t.Fatal("缺少预览令牌应被拒绝")
	}

	// 3) 缺包体：拒绝。
	if err := env.svc.ValidateApply(ctx, service.ValidateApplyInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, PreviewToken: preview.PreviewToken,
	}); err == nil {
		t.Fatal("缺少包体应被拒绝")
	}

	// 4) 正确令牌 + 包体：通过校验（可入队执行）。
	if err := env.svc.ValidateApply(ctx, service.ValidateApplyInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, PreviewToken: preview.PreviewToken, HasContent: true,
	}); err != nil {
		t.Fatalf("合法请求应通过校验: %v", err)
	}

	// 5) 执行并确认批次落 applied（校验通过后异步作业才能成功）。
	if _, err := env.svc.ApplyImport(ctx, service.ApplyImportInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, PreviewToken: preview.PreviewToken,
		Content: content, Actor: testActor(),
	}); err != nil {
		t.Fatalf("确认执行失败: %v", err)
	}
	batch, err := env.svc.GetImportBatch(ctx, 1, preview.ImportBatchID)
	if err != nil {
		t.Fatalf("读取批次失败: %v", err)
	}
	if batch.ApplyStatus != "applied" {
		t.Fatalf("批次应为 applied，实际 %s", batch.ApplyStatus)
	}

	// 6) 已执行批次再次校验：拒绝（幂等保护）。
	if err := env.svc.ValidateApply(ctx, service.ValidateApplyInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, PreviewToken: preview.PreviewToken, HasContent: true,
	}); err == nil {
		t.Fatal("已执行批次应被拒绝")
	}
}

// TestPackageImportPreviewAndApply 覆盖 12 §十七：预览（字段核验/冲突分析）→ 确认执行落 draft。
func TestPackageImportPreviewAndApply(t *testing.T) {
	env := newPkgEnv(t)
	ctx := context.Background()

	assetCode := uniqueCode("pkg_asset")
	// 建资产 + 发布契约（字段 person_name/id_card）。
	if _, err := env.assetE.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "规则包用例资产",
		Fields: []contract.Field{
			{FieldCode: "id_card", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}

	content := []byte(buildPackageYAML(assetCode, uniqueCode("pkg")))

	// 1) 预览：静态校验通过 + 字段核验 verified + 冲突分析 will_create（首次导入）。
	preview, err := env.svc.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: content, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("导入预览失败: %v", err)
	}
	if preview.StaticCheckStatus != "passed" {
		t.Fatalf("静态校验应通过，实际 %s", preview.StaticCheckStatus)
	}
	if preview.FieldCheckStatus != rulespkg.FieldVerified {
		t.Fatalf("字段核验应为 verified，实际 %s（报告 %+v）", preview.FieldCheckStatus, preview.FieldCheckReport)
	}
	if preview.TotalRules != 1 || preview.TotalTemplates != 1 {
		t.Fatalf("包统计不正确: rules=%d templates=%d", preview.TotalRules, preview.TotalTemplates)
	}
	if preview.PreviewToken == "" {
		t.Fatal("应返回预览令牌")
	}
	for _, conflict := range preview.Conflicts {
		if conflict.Status != rulespkg.ConflictWillCreate {
			t.Fatalf("首次导入应全部 will_create，实际 %+v", conflict)
		}
	}

	// 2) 确认执行：落 draft 规则与模板（不发布）。
	apply, err := env.svc.ApplyImport(ctx, service.ApplyImportInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, PreviewToken: preview.PreviewToken,
		Content: content, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("确认执行失败: %v", err)
	}
	if apply.Stats["rules_created"] != 1 || apply.Stats["templates_created"] != 1 {
		t.Fatalf("执行统计不正确: %+v", apply.Stats)
	}

	var draftRules, draftTemplates int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM qc_rule_versions WHERE tenant_id = 1 AND rule_code = $1 AND status = 'draft'`,
		"R_"+assetCode).Scan(&draftRules); err != nil {
		t.Fatalf("查询规则草稿失败: %v", err)
	}
	if draftRules != 1 {
		t.Fatalf("应生成 1 条规则草稿，实际 %d", draftRules)
	}
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM qc_template_versions WHERE tenant_id = 1 AND template_code = $1 AND status = 'draft'`,
		"TPL_"+assetCode).Scan(&draftTemplates); err != nil {
		t.Fatalf("查询模板草稿失败: %v", err)
	}
	if draftTemplates != 1 {
		t.Fatalf("应生成 1 个模板草稿，实际 %d", draftTemplates)
	}

	// 模板成员与资产绑定已建立。
	var members, bindings int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM qc_template_rules m
		JOIN qc_template_versions t ON t.id = m.template_version_id
		WHERE t.template_code = $1`, "TPL_"+assetCode).Scan(&members); err != nil {
		t.Fatalf("查询模板成员失败: %v", err)
	}
	if members != 1 {
		t.Fatalf("模板应含 1 个成员，实际 %d", members)
	}
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM qc_template_asset_bindings b
		JOIN qc_template_versions t ON t.id = b.template_version_id
		WHERE t.template_code = $1`, "TPL_"+assetCode).Scan(&bindings); err != nil {
		t.Fatalf("查询资产绑定失败: %v", err)
	}
	if bindings != 1 {
		t.Fatalf("模板应含 1 个资产绑定，实际 %d", bindings)
	}

	// 3) 重复执行被拒（幂等保护）。
	if _, err := env.svc.ApplyImport(ctx, service.ApplyImportInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, PreviewToken: preview.PreviewToken,
		Content: content, Actor: testActor(),
	}); err == nil {
		t.Fatal("同一批次重复执行应被拒绝")
	}

	// 4) 再次预览：同编码对象已存在 → conflict_analysis 为 new_version。
	second, err := env.svc.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: content, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("二次预览失败: %v", err)
	}
	foundNewVersion := false
	for _, conflict := range second.Conflicts {
		if conflict.Status == rulespkg.ConflictNewVersion {
			foundNewVersion = true
		}
	}
	if !foundNewVersion {
		t.Fatalf("目标已存在对象时应报告 new_version，实际 %+v", second.Conflicts)
	}
}

// TestPackageImportFieldCheckMissing 验证字段核验失败（契约缺字段 → missing_fields）。
func TestPackageImportFieldCheckMissing(t *testing.T) {
	env := newPkgEnv(t)
	ctx := context.Background()

	assetCode := uniqueCode("pkg_missing")
	if _, err := env.assetE.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "字段缺失用例",
		// 契约只有 id_card：包内规则依赖 person_name → missing_fields。
		Fields: []contract.Field{
			{FieldCode: "id_card", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}

	content := []byte(buildPackageYAML(assetCode, uniqueCode("pkg_missing_name")))
	preview, err := env.svc.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: content, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("导入预览失败: %v", err)
	}
	if preview.FieldCheckStatus != rulespkg.FieldMissing {
		t.Fatalf("应判定 missing_fields，实际 %s", preview.FieldCheckStatus)
	}

	// 硬校验开关：整包拒绝。
	if _, err := env.svc.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: content, Actor: testActor(), StrictFieldCheck: true,
	}); err == nil {
		t.Fatal("启用硬校验时字段缺失应整包拒绝")
	} else if apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("期望 COMMON_CONFLICT，实际 %s", apperr.CodeOf(err))
	}

	// 未知资产 → asset_missing。
	unknown := []byte(buildPackageYAML(uniqueCode("no_such_asset"), uniqueCode("pkg_asset_missing")))
	missing, err := env.svc.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: unknown, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("导入预览失败: %v", err)
	}
	if missing.FieldCheckStatus != rulespkg.FieldAssetMiss {
		t.Fatalf("应判定 asset_missing，实际 %s", missing.FieldCheckStatus)
	}
}

// TestPackageImportRejectsInvalid 验证非法包在预览阶段被拒并记录 parse_failed。
func TestPackageImportRejectsInvalid(t *testing.T) {
	env := newPkgEnv(t)
	ctx := context.Background()

	cases := map[string]string{
		"缺 format_version": `package: {name: x}
rules:
  - {ref: r1, rule_code: R1, rule_name: n, rule_type: not_null}
`,
		"引用不存在": `format_version: "1.0"
package: {name: x}
rules:
  - {ref: r1, rule_code: R1, rule_name: n, rule_type: not_null}
templates:
  - {ref: t1, template_code: T1, template_name: T, assets: [{asset_code: a, asset_alias: a}], rules: [{ref: r9, order: 1}]}
`,
		"非法 YAML": "format_version: [1.0\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			result, err := env.svc.PreviewImport(ctx, service.ImportPreviewInput{
				TenantID: 1, Format: "yaml", Content: []byte(content), Actor: testActor(),
			})
			if err == nil {
				t.Fatalf("非法包应被拒绝（结果 %+v）", result)
			}
			// 失败也必须留痕：解析批次记录 parse_failed。
			var status string
			if err := env.pool.QueryRow(ctx, `
				SELECT parse_status FROM qc_config_import_batches
				WHERE tenant_id = 1 ORDER BY id DESC LIMIT 1`).Scan(&status); err != nil {
				t.Fatalf("查询导入批次失败: %v", err)
			}
			if status != "parse_failed" {
				t.Fatalf("解析失败应记录 parse_failed，实际 %s", status)
			}
		})
	}
}

// TestPackageExportRoundTrip 覆盖导出：已发布对象 → YAML 包 → 可再次导入（往返一致）。
func TestPackageExportRoundTrip(t *testing.T) {
	env := newPkgEnv(t)
	ctx := context.Background()

	assetCode := uniqueCode("pkg_export")
	assetEnv := env.assetE
	if _, err := assetEnv.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "导出用例资产",
		Fields: []contract.Field{
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}

	// 造一条已发布规则与模板（模拟既有配置）。
	var ruleID int64
	sqlTemplate := `SELECT id AS record_id, 'person_name' AS field_code FROM {{asset:archive}} WHERE person_name IS NULL`
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO qc_rule_versions (tenant_id, rule_code, rule_name, version, rule_type, target_field_code,
		    rule_config, error_message_template, severity, category, score_deduction, remediation_strategy, status)
		VALUES (1, $1, '姓名非空', '1.0.0', 'custom_sql', 'person_name', $2::jsonb, '姓名为空', 'error', 'completeness', 2.0, 'fill_candidate', 'published')
		RETURNING id`, "R_"+assetCode, fmt.Sprintf(`{"sql_template": %q}`, sqlTemplate)).Scan(&ruleID); err != nil {
		t.Fatalf("插入已发布规则失败: %v", err)
	}
	var templateID int64
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO qc_template_versions (tenant_id, template_code, template_name, version, status)
		VALUES (1, $1, '导出用例模板', '1.0.0', 'published') RETURNING id`, "TPL_"+assetCode).Scan(&templateID); err != nil {
		t.Fatalf("插入已发布模板失败: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO qc_template_asset_bindings (template_version_id, asset_code, asset_alias, required_for_run)
		VALUES ($1, $2, 'archive', TRUE)`, templateID, assetCode); err != nil {
		t.Fatalf("插入资产绑定失败: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO qc_template_rules (template_version_id, rule_version_id, rule_order) VALUES ($1, $2, 1)`,
		templateID, ruleID); err != nil {
		t.Fatalf("插入模板成员失败: %v", err)
	}

	// 导出（指定模板编码）。
	exported, err := env.svc.ExportPackage(ctx, service.ExportInput{
		TenantID: 1, TemplateCodes: []string{"TPL_" + assetCode}, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	if exported.TotalRules != 1 || exported.TotalTemplates != 1 {
		t.Fatalf("导出统计不正确: rules=%d templates=%d", exported.TotalRules, exported.TotalTemplates)
	}
	if !strings.Contains(exported.Content, "{{asset:archive}}") {
		t.Fatal("导出应保留 sql_template 宏文本（不编译）")
	}
	if !strings.Contains(exported.Content, "field_dependencies") {
		t.Fatal("导出应包含字段依赖节")
	}

	// 导出内容可直接解析并再次预览（往返）。
	pkg, err := rulespkg.Parse([]byte(exported.Content))
	if err != nil {
		t.Fatalf("导出的包应可被解析: %v", err)
	}
	if len(*&pkg.FieldDependencies) == 0 {
		t.Fatal("导出的包应带字段依赖")
	}
	reimport, err := env.svc.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: []byte(exported.Content), Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("导出包再次预览失败: %v", err)
	}
	if reimport.FieldCheckStatus != rulespkg.FieldVerified {
		t.Fatalf("导出包字段核验应为 verified，实际 %s（%+v）", reimport.FieldCheckStatus, reimport.FieldCheckReport)
	}
	if reimport.TotalRules != 1 {
		t.Fatalf("导出包规则数不正确: %d", reimport.TotalRules)
	}
}
