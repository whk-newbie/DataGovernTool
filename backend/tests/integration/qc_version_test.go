//go:build integration

// Package integration 的 M7 QC 版本写路径用例（21 §二 状态机、§三 发布闸口）。
//
// 覆盖：草稿保存（字段校验 + 变更历史 diff）→ 发布闸口（needs_verify 拒绝 / 非草稿拒绝 / 通过并迁移状态）
// → 废弃（原因必填 / 状态迁移 / 变更历史）。
package integration

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// versionEnv 聚合版本写路径被测依赖。
type versionEnv struct {
	pool     *pgxpool.Pool
	versions *service.QcVersionService
	config   *service.QcConfigService
	assets   *assetEnv
}

// newVersionEnv 装配版本服务。
func newVersionEnv(t *testing.T) *versionEnv {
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

	configSvc := service.NewQcConfigService(pool, repository.NewQcConfigRepository())
	versions := service.NewQcVersionService(pool, repository.NewQcVersionRepository(),
		repository.NewQcConfigRepository(), configSvc, testLogger())
	return &versionEnv{pool: pool, versions: versions, config: configSvc, assets: newAssetEnv(t, true)}
}

// draftRuleID 造一条草稿规则并返回其 id（通过导入路径落草稿，保证与真实数据同构）。
func (e *versionEnv) draftRuleID(t *testing.T, assetCode string) (int64, string) {
	t.Helper()
	ctx := context.Background()
	packageName := uniqueCode("ver_pkg")
	content := []byte(buildPackageYAML(assetCode, packageName))
	audit := service.NewAuditService(e.pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)
	configSvc := service.NewQcConfigService(e.pool, repository.NewQcConfigRepository())
	packages := service.NewQcPackageService(e.pool, repository.NewQcPackageRepository(),
		repository.NewAssetRepository(), audit, configSvc, testLogger())

	preview, err := packages.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: content, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("导入预览失败: %v", err)
	}
	if _, err := packages.ApplyImport(ctx, service.ApplyImportInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, PreviewToken: preview.PreviewToken,
		Content: content, Actor: testActor(),
	}); err != nil {
		t.Fatalf("确认执行失败: %v", err)
	}
	// 规则编码 = R_<assetCode>（buildPackageYAML 以资产编码生成规则/模板编码）。
	rules, _, _, err := e.config.ListRules(ctx, service.ListRulesInput{
		TenantID: 1, RuleCode: "R_" + assetCode, Page: 1, PageSize: 5,
	})
	if err != nil {
		t.Fatalf("查询规则失败: %v", err)
	}
	if len(rules) == 0 {
		t.Fatalf("未找到导入的规则 R_%s", assetCode)
	}
	return rules[0].ID, rules[0].RuleCode
}

// TestRuleVersionLifecycle 覆盖 21 §2.2 状态机与 §3.1 发布闸口。
func TestRuleVersionLifecycle(t *testing.T) {
	env := newVersionEnv(t)
	ctx := context.Background()

	assetCode := uniqueTestAssetCode(t, "ver_asset")
	if _, err := env.assets.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "版本写路径用例资产",
		Fields: []contract.Field{
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}

	ruleID, ruleCode := env.draftRuleID(t, assetCode)

	// 1) 保存草稿：字段更新成功，且写字段级 diff（11 §4.5）。
	updated, err := env.versions.SaveRuleDraft(ctx, service.RuleDraftInput{
		TenantID: 1, RuleVersionID: ruleID,
		RuleName: "姓名非空（已编辑）", RuleType: "custom_sql", TargetFieldCode: "person_name",
		RuleConfig:           map[string]any{"sql_template": "SELECT id AS record_id FROM {{asset:archive}} WHERE person_name IS NULL"},
		ErrorMessageTemplate: "姓名为空", Severity: "error", Category: "completeness",
		ScoreDeduction: 3, RemediationStrategy: "fill_candidate", Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("保存草稿失败: %v", err)
	}
	if updated.RuleName != "姓名非空（已编辑）" || updated.ScoreDeduction != 3 {
		t.Fatalf("草稿未按预期更新: %+v", updated)
	}
	var diffFields int
	if err := env.pool.QueryRow(ctx, `
		SELECT COALESCE(jsonb_array_length(diff), 0) FROM object_change_logs
		WHERE obj_type = 'qc_rule' AND obj_code = $1 AND action = 'qc_rule.save_draft'
		ORDER BY id DESC LIMIT 1`, ruleCode).Scan(&diffFields); err != nil {
		t.Fatalf("查询草稿变更日志失败: %v", err)
	}
	if diffFields == 0 {
		t.Fatal("草稿保存应写入字段级 diff（11 §4.5）")
	}

	// 2) 发布闸口：needs_verify=true 时拒绝且状态不变。
	if _, err := env.pool.Exec(ctx, `UPDATE qc_rule_versions SET needs_verify = TRUE WHERE id = $1`, ruleID); err != nil {
		t.Fatalf("设置 needs_verify 失败: %v", err)
	}
	report, err := env.versions.PublishRule(ctx, service.PublishRuleInput{
		TenantID: 1, RuleVersionID: ruleID, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("发布调用异常: %v", err)
	}
	if report.Passed {
		t.Fatal("needs_verify=true 时发布闸口应拒绝")
	}
	if !hasFailedCheck(report.Items, "字段核验已清位（needs_verify=false）") {
		t.Fatalf("闸口明细应指出字段核验未清位: %+v", report.Items)
	}
	unchanged, err := env.config.GetRule(ctx, 1, ruleID)
	if err != nil {
		t.Fatalf("读取规则失败: %v", err)
	}
	if unchanged.Status != "draft" {
		t.Fatalf("闸口拒绝后状态不应变化，实际 %s", unchanged.Status)
	}

	// 3) 清位后发布成功：状态迁移 + 写 qc_rule.publish 变更历史。
	if _, err := env.pool.Exec(ctx, `UPDATE qc_rule_versions SET needs_verify = FALSE WHERE id = $1`, ruleID); err != nil {
		t.Fatalf("清除 needs_verify 失败: %v", err)
	}
	report, err = env.versions.PublishRule(ctx, service.PublishRuleInput{
		TenantID: 1, RuleVersionID: ruleID, Reason: "集成用例发布", Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("发布失败: %v", err)
	}
	if !report.Passed || report.Version == nil || report.Version.Status != "published" {
		t.Fatalf("发布应通过并返回 published 版本: %+v", report)
	}
	if report.Version.PublishedBy != testActor().Username {
		t.Fatalf("published_by 应为发布人，实际 %s", report.Version.PublishedBy)
	}
	var publishLogs int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM object_change_logs
		WHERE obj_type = 'qc_rule' AND obj_code = $1 AND action = 'qc_rule.publish'`, ruleCode).
		Scan(&publishLogs); err != nil {
		t.Fatalf("查询发布日志失败: %v", err)
	}
	if publishLogs == 0 {
		t.Fatal("发布应写 qc_rule.publish 变更历史（21 §3.3）")
	}

	// 4) 重复发布：闸口以"明细报告"形式拒绝（状态非 draft），状态保持不变。
	repeat, err := env.versions.PublishRule(ctx, service.PublishRuleInput{
		TenantID: 1, RuleVersionID: ruleID, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("重复发布不应返回系统错误，实际 %v", err)
	}
	if repeat.Passed || !hasFailedCheck(repeat.Items, "状态为草稿") {
		t.Fatalf("重复发布应因状态非草稿被拒: %+v", repeat.Items)
	}

	// 5) 废弃：原因必填 + 状态迁移 + 变更历史。
	if _, err := env.versions.DeprecateRule(ctx, service.DeprecateRuleInput{
		TenantID: 1, RuleVersionID: ruleID, Actor: testActor(),
	}); err == nil {
		t.Fatal("缺少废弃原因应被拒绝")
	}
	deprecated, err := env.versions.DeprecateRule(ctx, service.DeprecateRuleInput{
		TenantID: 1, RuleVersionID: ruleID, Reason: "字段口径调整", Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("废弃失败: %v", err)
	}
	if deprecated.Status != "deprecated" || deprecated.DeprecatedBy != testActor().Username {
		t.Fatalf("废弃后状态/废弃人不符: %+v", deprecated)
	}
	var deprecateLogs int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM object_change_logs
		WHERE obj_type = 'qc_rule' AND obj_code = $1 AND action = 'qc_rule.deprecate'`, ruleCode).
		Scan(&deprecateLogs); err != nil {
		t.Fatalf("查询废弃日志失败: %v", err)
	}
	if deprecateLogs == 0 {
		t.Fatal("废弃应写 qc_rule.deprecate 变更历史")
	}

	// 6) 已废弃版本不可再发布（同样以闸口报告拒绝）。
	deprecatedPublish, err := env.versions.PublishRule(ctx, service.PublishRuleInput{
		TenantID: 1, RuleVersionID: ruleID, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("已废弃版本发布不应返回系统错误，实际 %v", err)
	}
	if deprecatedPublish.Passed {
		t.Fatal("已废弃版本不应可发布")
	}
}

// TestSaveDraftRejectsInvalidInput 覆盖草稿保存的字段校验与状态约束。
func TestSaveDraftRejectsInvalidInput(t *testing.T) {
	env := newVersionEnv(t)
	ctx := context.Background()

	assetCode := uniqueTestAssetCode(t, "ver_asset2")
	if _, err := env.assets.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "草稿校验用例资产",
		Fields: []contract.Field{
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}
	ruleID, _ := env.draftRuleID(t, assetCode)

	// 规则类型非法。
	if _, err := env.versions.SaveRuleDraft(ctx, service.RuleDraftInput{
		TenantID: 1, RuleVersionID: ruleID, RuleName: "x", RuleType: "not_a_type", Severity: "error",
		Actor: testActor(),
	}); err == nil {
		t.Fatal("非法规则类型应被拒绝")
	}

	// 严重度非法。
	if _, err := env.versions.SaveRuleDraft(ctx, servicesDraftInput(ruleID, "error_severity")); err == nil {
		t.Fatal("非法严重度应被拒绝")
	}

	// 扣分为负。
	if _, err := env.versions.SaveRuleDraft(ctx, servicesDraftInput(ruleID, "negative_score")); err == nil {
		t.Fatal("负扣分应被拒绝")
	}

	// 发布后不可再编辑（须克隆为新草稿，21 §2.2）。
	if _, err := env.pool.Exec(ctx, `UPDATE qc_rule_versions SET status = 'published' WHERE id = $1`, ruleID); err != nil {
		t.Fatalf("预置发布状态失败: %v", err)
	}
	if _, err := env.versions.SaveRuleDraft(ctx, servicesDraftInput(ruleID, "ok")); err == nil {
		t.Fatal("已发布版本不应可直接编辑")
	}
}

// servicesDraftInput 构造草稿保存输入（variant 控制非法字段）。
func servicesDraftInput(ruleID int64, variant string) service.RuleDraftInput {
	input := service.RuleDraftInput{
		TenantID: 1, RuleVersionID: ruleID, RuleName: "姓名非空", RuleType: "custom_sql",
		Severity: "error", Actor: testActor(),
	}
	switch variant {
	case "error_severity":
		input.Severity = "fatal"
	case "negative_score":
		input.ScoreDeduction = -1
	}
	return input
}

// hasFailedCheck 判断闸口明细中某项是否失败。
func hasFailedCheck(items []service.PublishGateItem, check string) bool {
	for _, item := range items {
		if item.Check == check && !item.Passed {
			return true
		}
	}
	return false
}
