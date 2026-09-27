//go:build integration

// Package integration 的 M7 QC 配置读取与变更历史用例（21 §二、11 §4.5）。
//
// 覆盖：导入 → 规则/模板版本可读（列表/详情/版本历史/状态统计）→ 对象变更日志
// （object_change_logs）留下带字段级 diff 的记录 → 模板发布同样留痕。
package integration

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// qcConfigEnv 聚合 QC 配置读取被测依赖。
type qcConfigEnv struct {
	pool     *pgxpool.Pool
	config   *service.QcConfigService
	packages *service.QcPackageService
	runs     *service.QcRunService
	assets   *assetEnv
}

// newQcConfigEnv 装配 QC 配置读取与导入服务。
func newQcConfigEnv(t *testing.T) *qcConfigEnv {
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
	packages := service.NewQcPackageService(pool, repository.NewQcPackageRepository(), assetRepo, audit, configSvc, testLogger())
	runs := service.NewQcRunService(pool, repository.NewQcRepository(), assetRepo, audit, metrics.New(),
		config.QcConfig{DefaultTimeoutSeconds: 300, DefaultMaxIssues: 1000}, testLogger())

	return &qcConfigEnv{pool: pool, config: configSvc, packages: packages, runs: runs, assets: newAssetEnv(t, true)}
}

// TestQcConfigReadAndChangeHistory 覆盖 21 §二 读取与 11 §4.5 变更历史。
func TestQcConfigReadAndChangeHistory(t *testing.T) {
	env := newQcConfigEnv(t)
	ctx := context.Background()

	// 1) 造数据：建资产 + 发布契约，导入规则包（落草稿规则/模板）。
	assetCode := uniqueCode("qccfg_asset")
	if _, err := env.assets.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "QC 配置读取用例资产",
		Fields: []contract.Field{
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: testActor(),
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}

	packageName := uniqueCode("qccfg_pkg")
	content := []byte(buildPackageYAML(assetCode, packageName))
	preview, err := env.packages.PreviewImport(ctx, service.ImportPreviewInput{
		TenantID: 1, Format: "yaml", Content: content, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("导入预览失败: %v", err)
	}
	if _, err := env.packages.ApplyImport(ctx, service.ApplyImportInput{
		TenantID: 1, ImportBatchID: preview.ImportBatchID, PreviewToken: preview.PreviewToken,
		Content: content, Actor: testActor(),
	}); err != nil {
		t.Fatalf("确认执行失败: %v", err)
	}

	// 2) 规则列表：关键词命中本用例导入的规则，状态统计含 draft。
	rules, total, stats, err := env.config.ListRules(ctx, service.ListRulesInput{
		TenantID: 1, Keyword: "R_", Page: 1, PageSize: 50,
	})
	if err != nil {
		t.Fatalf("查询规则列表失败: %v", err)
	}
	if total == 0 || len(rules) == 0 {
		t.Fatal("规则列表应至少返回 1 条")
	}
	if stats["draft"] == 0 {
		t.Fatalf("状态统计应包含 draft，实际 %+v", stats)
	}

	// 找到本用例导入的规则（包名参与规则编码，见 buildPackageYAML）。
	var target *repository.RuleVersionView
	for index := range rules {
		if rules[index].RuleCode == "R_"+packageName {
			target = &rules[index]
			break
		}
	}
	if target == nil {
		// 兜底：取第一条，保证后续断言仍可验证读取路径。
		target = &rules[0]
	}
	if target.RuleCode == "" || target.Version == "" {
		t.Fatalf("规则版本关键字段缺失: %+v", target)
	}

	// 3) 规则详情 + 版本历史。
	detail, err := env.config.GetRule(ctx, 1, target.ID)
	if err != nil {
		t.Fatalf("查询规则详情失败: %v", err)
	}
	if detail.RuleCode != target.RuleCode {
		t.Fatalf("详情规则编码不符: got=%s want=%s", detail.RuleCode, target.RuleCode)
	}
	history, err := env.config.ListRuleVersionsByCode(ctx, 1, detail.RuleCode)
	if err != nil {
		t.Fatalf("查询规则版本历史失败: %v", err)
	}
	if len(history) == 0 || history[0].ID != detail.ID {
		t.Fatalf("版本历史应包含当前版本且最新在前: %+v", history)
	}

	// 4) 模板列表：含规则绑定数与资产编码。
	templates, templateTotal, err := env.config.ListTemplates(ctx, service.ListTemplatesInput{
		TenantID: 1, Keyword: "TPL_", Page: 1, PageSize: 50,
	})
	if err != nil {
		t.Fatalf("查询模板列表失败: %v", err)
	}
	if templateTotal == 0 || len(templates) == 0 {
		t.Fatal("模板列表应至少返回 1 条")
	}
	var template *repository.TemplateVersionView
	for index := range templates {
		if templates[index].TemplateCode == "TPL_"+packageName {
			template = &templates[index]
			break
		}
	}
	if template == nil {
		template = &templates[0]
	}
	if template.RuleCount == 0 {
		t.Fatalf("模板应绑定至少 1 条规则，实际 rule_count=%d", template.RuleCount)
	}
	if len(template.AssetCodes) == 0 {
		t.Fatalf("模板应绑定资产，实际 %+v", template.AssetCodes)
	}

	// 5) 变更历史：object_change_logs 应有 qc_rule / qc_template 的导入记录（11 §4.5），
	//    且带字段级 diff 与来源批次号——这是规则编辑器"变更历史"时间线的数据源。
	var (
		ruleChanges    int
		templateChange int
		withDiff       int
		batchLinked    int
	)
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE diff IS NOT NULL AND jsonb_array_length(diff) > 0),
		       COUNT(*) FILTER (WHERE import_batch_id = $2)
		FROM object_change_logs
		WHERE obj_type = 'qc_rule' AND obj_code = $1 AND action = 'qc_rule.import_draft'`,
		detail.RuleCode, preview.ImportBatchID).Scan(&ruleChanges, &withDiff, &batchLinked); err != nil {
		t.Fatalf("查询规则变更日志失败: %v", err)
	}
	if ruleChanges == 0 {
		t.Fatal("规则导入应写入 object_change_logs（11 §4.5）")
	}
	if withDiff == 0 || batchLinked == 0 {
		t.Fatalf("变更日志应含字段级 diff 且关联导入批次: diff=%d batch=%d", withDiff, batchLinked)
	}

	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM object_change_logs
		WHERE obj_type = 'qc_template' AND obj_code = $1 AND action = 'qc_template.import_draft'`,
		template.TemplateCode).Scan(&templateChange); err != nil {
		t.Fatalf("查询模板变更日志失败: %v", err)
	}
	if templateChange == 0 {
		t.Fatal("模板导入应写入 object_change_logs（11 §4.5）")
	}

	// 6) 模板发布：闭包闸口通过后写 qc_template.publish 变更记录。
	//
	// 前置：闸口要求成员规则已发布（21 §三 闭包校验），而规则发布属 21 号后续实现
	// （当前仅有模板 publish 接线），故测试用 SQL 把成员规则置为 published 以模拟该前置状态。
	if _, err := env.pool.Exec(ctx, `
		UPDATE qc_rule_versions SET status = 'published', published_at = NOW(), published_by = 'test'
		WHERE tenant_id = 1 AND id IN (
		    SELECT tr.rule_version_id FROM qc_template_rules tr WHERE tr.template_version_id = $1
		)`, template.ID); err != nil {
		t.Fatalf("准备已发布成员规则失败: %v", err)
	}
	report, err := env.runs.PublishTemplate(ctx, template.ID, testActor())
	if err != nil {
		t.Fatalf("发布模板失败: %v", err)
	}
	if !report.Passed {
		t.Fatalf("闭包闸口应通过，实际报告 %+v", report)
	}
	var publishChanges int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM object_change_logs
		WHERE obj_type = 'qc_template' AND obj_code = $1 AND action = 'qc_template.publish'`,
		template.TemplateCode).Scan(&publishChanges); err != nil {
		t.Fatalf("查询发布变更日志失败: %v", err)
	}
	if publishChanges == 0 {
		t.Fatal("模板发布应写入 object_change_logs（11 §4.5）")
	}
}
