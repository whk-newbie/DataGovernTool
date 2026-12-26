//go:build integration

// Package integration 的 M4 质控引擎端到端用例（02 §5、05、21 §七）。
//
// 覆盖：模板闭包发布闸口（needs_verify / 依赖未发布 / 契约缺失）、
// 质控运行（编译 → 只读执行 → 汇总与问题落库）、机构范围与批次隔离、
// 非法 SQL 在运行期被安全层拒绝、问题查询。
package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// qcEnv 聚合 M4 被测依赖。
type qcEnv struct {
	pool *pgxpool.Pool
	svc  *service.QcRunService
	repo *repository.QcRepository
}

// newQcEnv 装配质控服务。
func newQcEnv(t *testing.T) *qcEnv {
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

	repo := repository.NewQcRepository()
	audit := service.NewAuditService(pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)

	svc := service.NewQcRunService(pool, repo, repository.NewAssetRepository(), audit, metrics.New(),
		config.QcConfig{DefaultTimeoutSeconds: 30, DefaultMaxIssues: 1000, SandboxSampleLimit: 100}, testLogger())
	return &qcEnv{pool: pool, svc: svc, repo: repo}
}

// seedQcRule 插入规则版本（返回 id）。
func (e *qcEnv) seedQcRule(t *testing.T, tenantID int64, code, ruleType, sqlTemplate, fieldCode string, needsVerify bool, status string) int64 {
	t.Helper()
	config := "{}"
	if sqlTemplate != "" {
		config = fmt.Sprintf(`{"sql_template": %q}`, sqlTemplate)
	}
	var id int64
	err := e.pool.QueryRow(context.Background(), `
		INSERT INTO qc_rule_versions (tenant_id, rule_code, rule_name, version, rule_type,
		    target_field_code, rule_config, error_message_template, severity, category,
		    score_deduction, remediation_strategy, status, needs_verify)
		VALUES ($1, $2, $2, '1.0', $3, NULLIF($4,''), $5::jsonb, '规则命中：{field}', 'error', 'accuracy', 1.5, 'manual_review', $6, $7)
		RETURNING id`, tenantID, code, ruleType, fieldCode, config, status, needsVerify).Scan(&id)
	if err != nil {
		t.Fatalf("插入规则版本失败: %v", err)
	}
	return id
}

// seedTemplate 插入模板版本 + 资产绑定 + 成员，返回模板版本 id。
func (e *qcEnv) seedTemplate(t *testing.T, tenantID int64, code, assetCode, assetAlias string, ruleIDs []int64, needsVerify bool) int64 {
	t.Helper()
	ctx := context.Background()
	var templateID int64
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO qc_template_versions (tenant_id, template_code, template_name, version, status, needs_verify)
		VALUES ($1, $2, $2, '1.0', 'draft', $3) RETURNING id`, tenantID, code, needsVerify).Scan(&templateID); err != nil {
		t.Fatalf("插入模板版本失败: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO qc_template_asset_bindings (template_version_id, asset_code, asset_alias, required_for_run)
		VALUES ($1, $2, $3, TRUE)`, templateID, assetCode, assetAlias); err != nil {
		t.Fatalf("插入模板资产绑定失败: %v", err)
	}
	for index, ruleID := range ruleIDs {
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO qc_template_rules (template_version_id, rule_version_id, rule_order)
			VALUES ($1, $2, $3)`, templateID, ruleID, index+1); err != nil {
			t.Fatalf("插入模板成员失败: %v", err)
		}
	}
	return templateID
}

// prepareBatch 建资产+契约、写入采集数据并收尾批次，返回 (assetCode, captureBatchID)。
func (e *qcEnv) prepareBatch(t *testing.T, assetEnv *assetEnv, qc *qcEnv, assetCode string, rows []map[string]any) int64 {
	t.Helper()
	ctx := context.Background()
	actor := testActor()

	// 1) 资产 + 契约（首版自动发布 → capture 表就绪）。
	if _, err := assetEnv.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "质控用例资产",
		Fields: []contract.Field{
			{FieldCode: "id_card", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
			{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true},
		},
		Actor: actor,
	}); err != nil {
		t.Fatalf("发布契约失败: %v", err)
	}

	// 2) 采集批次（直接建批次并钉住契约版本，避免依赖 M3 下发链路）。
	var assetID, contractVersionID int64
	if err := qc.pool.QueryRow(ctx, `
		SELECT da.id, cba.contract_version_id FROM tenant_asset_bindings cba
		JOIN data_assets da ON da.id = cba.data_asset_id
		WHERE cba.tenant_id = $1 AND da.code = $2`, actor.TenantID, assetCode).
		Scan(&assetID, &contractVersionID); err != nil {
		t.Fatalf("查询租户资产绑定失败: %v", err)
	}

	var businessBatchID, captureBatchID int64
	if err := qc.pool.QueryRow(ctx, `
		INSERT INTO business_batches (tenant_id, batch_no, name) VALUES ($1, $2, '质控用例') RETURNING id`,
		actor.TenantID, "QC-"+assetCode).Scan(&businessBatchID); err != nil {
		t.Fatalf("创建业务批次失败: %v", err)
	}
	if err := qc.pool.QueryRow(ctx, `
		INSERT INTO capture_batches (tenant_id, business_batch_id, capture_batch_no, name, status)
		VALUES ($1, $2, $3, '质控用例批次', 'capture_completed') RETURNING id`,
		actor.TenantID, businessBatchID, "QC-C-"+assetCode).Scan(&captureBatchID); err != nil {
		t.Fatalf("创建采集批次失败: %v", err)
	}
	if _, err := qc.pool.Exec(ctx, `
		INSERT INTO capture_batch_assets (capture_batch_id, asset_id, contract_version_id, required_for_qc)
		VALUES ($1, $2, $3, TRUE)`, captureBatchID, assetID, contractVersionID); err != nil {
		t.Fatalf("绑定批次资产失败: %v", err)
	}

	// 3) 写入采集数据（治理列 + 业务列）。
	table := contract.CaptureTableName(assetCode)
	for index, row := range rows {
		idCard, _ := row["id_card"].(string)
		personName, _ := row["person_name"].(string)
		var name any
		if personName != "" {
			name = personName
		}
		if _, err := qc.pool.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s (tenant_id, org_unit_id, capture_batch_id, source_system, source_record_id,
			                data_contract_version, captured_at, id_card, person_name)
			VALUES ($1, 2, $2, 'his_test', $3, '1.0.0', NOW(), $4, $5)`, table),
			actor.TenantID, captureBatchID, fmt.Sprintf("rec-%d", index+1), idCard, name); err != nil {
			t.Fatalf("写入采集数据失败: %v", err)
		}
	}
	return captureBatchID
}

// TestQcPublishGateAndRun 覆盖 21 §七 发布闸口 + 02 §5 质控运行落库。
func TestQcPublishGateAndRun(t *testing.T) {
	assetEnv := newAssetEnv(t, true)
	env := newQcEnv(t)
	ctx := context.Background()

	unique := uniqueTestAssetCode(t, "qc_asset")
	captureBatchID := env.prepareBatch(t, assetEnv, env, unique, []map[string]any{
		{"id_card": "QC-1", "person_name": "张三"},
		{"id_card": "QC-2", "person_name": ""}, // 命中 not_null 规则
		{"id_card": "QC-3", "person_name": "王五"},
	})

	// 规则一：合法 custom_sql（查 person_name 为空）；规则二：needs_verify=true（应拦发布）。
	sqlTemplate := `SELECT id AS record_id, 'person_name' AS field_code, 'null' AS field_value, '姓名为空' AS row_msg
FROM {{asset:archive}} WHERE person_name IS NULL`
	goodRuleID := env.seedQcRule(t, 1, unique+"_R1", "custom_sql", sqlTemplate, "person_name", false, "published")
	pendingRuleID := env.seedQcRule(t, 1, unique+"_R2", "custom_sql", sqlTemplate, "person_name", true, "published")

	// 模板 A：仅含合规规则 → 闸口通过 → 发布成功。
	templateA := env.seedTemplate(t, 1, unique+"_TPL_A", unique, "archive", []int64{goodRuleID}, false)
	report, err := env.svc.PublishTemplate(ctx, templateA, testActor())
	if err != nil {
		t.Fatalf("发布模板 A 失败: %v", err)
	}
	if !report.Passed {
		t.Fatalf("模板 A 应通过闸口，实际: %+v", report.Errors)
	}

	// 模板 B：含 needs_verify 规则 → 闸口拦截并返回逐对象错误。
	templateB := env.seedTemplate(t, 1, unique+"_TPL_B", unique, "archive", []int64{goodRuleID, pendingRuleID}, false)
	reportB, err := env.svc.PublishTemplate(ctx, templateB, testActor())
	if err != nil {
		t.Fatalf("闸口拦截不应返回错误，而应返回报告: %v", err)
	}
	if reportB.Passed {
		t.Fatal("含 needs_verify 规则的模板不应通过闸口")
	}
	foundPending := false
	for _, item := range reportB.Errors {
		if item.Kind == "needs_verify" {
			foundPending = true
		}
	}
	if !foundPending {
		t.Fatalf("应报告 needs_verify 错误，实际 %+v", reportB.Errors)
	}

	// 模板 C：资产无可用契约 → contract_unavailable。
	otherAsset := uniqueTestAssetCode(t, "qc_no_contract")
	templateC := env.seedTemplate(t, 1, unique+"_TPL_C", otherAsset, "archive", []int64{goodRuleID}, false)
	reportC, err := env.svc.PublishTemplate(ctx, templateC, testActor())
	if err != nil {
		t.Fatalf("发布模板 C 调用失败: %v", err)
	}
	if reportC.Passed {
		t.Fatal("资产无可用契约时不应通过闸口")
	}

	// 质控运行（正式）：命中 1 条问题并落库。
	result, err := env.svc.RunQc(ctx, service.RunQcInput{
		TemplateVersionID: templateA,
		CaptureBatchID:    captureBatchID,
		AllowedOrgUnitIDs: []int64{2},
		Actor:             testActor(),
	})
	if err != nil {
		t.Fatalf("质控运行失败: %v", err)
	}
	if result.Status != "completed" {
		t.Fatalf("质控运行状态应为 completed，实际 %s（%+v）", result.Status, result.RuleResults)
	}
	if result.TotalIssues != 1 {
		t.Fatalf("应命中 1 条问题，实际 %d（%+v）", result.TotalIssues, result.RuleResults)
	}

	// 问题落库并可按运行检索。
	issues, total, err := env.svc.ListIssues(ctx, 1, repository.QcIssueQuery{RunID: result.QcRunID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("查询质控问题失败: %v", err)
	}
	if total != 1 || len(issues) != 1 {
		t.Fatalf("应检索到 1 条问题，实际 total=%d len=%d", total, len(issues))
	}
	if issues[0].Severity != "error" || issues[0].RuleVersionID != goodRuleID {
		t.Fatalf("问题字段不正确: %+v", issues[0])
	}

	// 运行详情含规则汇总（pass_rate 与扣分）。
	run, summaries, err := env.svc.GetRun(ctx, 1, result.QcRunID)
	if err != nil {
		t.Fatalf("查询运行详情失败: %v", err)
	}
	if run.Status != "completed" || len(summaries) != 1 {
		t.Fatalf("运行详情不正确: status=%s summaries=%d", run.Status, len(summaries))
	}
	if summaries[0].IssueCount != 1 || summaries[0].ScoreDeduction <= 0 {
		t.Fatalf("规则汇总不正确: %+v", summaries[0])
	}
}

// TestQcRunRespectsOrgScope 验证机构范围裁剪（20 §六：空范围查不到数据）。
func TestQcRunRespectsOrgScope(t *testing.T) {
	assetEnv := newAssetEnv(t, true)
	env := newQcEnv(t)
	ctx := context.Background()

	unique := uniqueTestAssetCode(t, "qc_scope_asset")
	captureBatchID := env.prepareBatch(t, assetEnv, env, unique, []map[string]any{
		{"id_card": "S-1", "person_name": ""},
	})

	sqlTemplate := `SELECT id AS record_id, 'person_name' AS field_code FROM {{asset:archive}} WHERE person_name IS NULL`
	ruleID := env.seedQcRule(t, 1, unique+"_R1", "custom_sql", sqlTemplate, "person_name", false, "published")
	templateID := env.seedTemplate(t, 1, unique+"_TPL", unique, "archive", []int64{ruleID}, false)

	// 机构范围命中（数据写入 org_unit_id=2）。
	inScope, err := env.svc.RunQc(ctx, service.RunQcInput{
		TemplateVersionID: templateID, CaptureBatchID: captureBatchID,
		AllowedOrgUnitIDs: []int64{2}, Mode: "sandbox", Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("质控运行失败: %v", err)
	}
	if inScope.TotalIssues != 1 {
		t.Fatalf("机构范围内应命中 1 条，实际 %d", inScope.TotalIssues)
	}

	// nil = 全租户（19 §4.2：org_unit_scope_ids IS NULL）→ 展开为本租户全部机构。
	tenantWide, err := env.svc.RunQc(ctx, service.RunQcInput{
		TemplateVersionID: templateID, CaptureBatchID: captureBatchID,
		AllowedOrgUnitIDs: nil, Mode: "sandbox", Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("质控运行失败: %v", err)
	}
	if tenantWide.TotalIssues != 1 {
		t.Fatalf("全租户会话应看到本租户数据（1 条），实际 %d", tenantWide.TotalIssues)
	}

	// 显式空切片 = 无机构范围 → 查不到任何数据（缺省拒绝，20 §六）。
	denied, err := env.svc.RunQc(ctx, service.RunQcInput{
		TemplateVersionID: templateID, CaptureBatchID: captureBatchID,
		AllowedOrgUnitIDs: []int64{}, Mode: "sandbox", Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("质控运行失败: %v", err)
	}
	if denied.TotalIssues != 0 {
		t.Fatalf("显式空机构范围应返回空集，实际命中 %d", denied.TotalIssues)
	}

	// 其它机构 → 同样查不到（越权防护）。
	otherOrg, err := env.svc.RunQc(ctx, service.RunQcInput{
		TemplateVersionID: templateID, CaptureBatchID: captureBatchID,
		AllowedOrgUnitIDs: []int64{99}, Mode: "sandbox", Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("质控运行失败: %v", err)
	}
	if otherOrg.TotalIssues != 0 {
		t.Fatalf("越权机构应返回空集，实际命中 %d", otherOrg.TotalIssues)
	}
}

// TestQcRunRejectsUnsafeSQL 验证非法 SQL 在运行期被安全层拒绝（05 §八）。
func TestQcRunRejectsUnsafeSQL(t *testing.T) {
	assetEnv := newAssetEnv(t, true)
	env := newQcEnv(t)
	ctx := context.Background()

	unique := uniqueTestAssetCode(t, "qc_unsafe_asset")
	captureBatchID := env.prepareBatch(t, assetEnv, env, unique, []map[string]any{{"id_card": "U-1", "person_name": "x"}})

	cases := map[string]string{
		"直引物理表":  `SELECT id AS record_id FROM capture_` + unique,
		"删除语句":   `DELETE FROM {{asset:archive}} WHERE id = 1`,
		"危险函数":   `SELECT id AS record_id, pg_sleep(1) FROM {{asset:archive}}`,
		"系统目录":   `SELECT id AS record_id FROM {{asset:archive}} WHERE name IN (SELECT usename FROM pg_catalog.pg_user)`,
		"未声明资产宏": `SELECT id AS record_id FROM {{asset:not_bound}}`,
	}
	for name, sqlTemplate := range cases {
		t.Run(name, func(t *testing.T) {
			ruleID := env.seedQcRule(t, 1, unique+"_"+name, "custom_sql", sqlTemplate, "", false, "published")
			templateID := env.seedTemplate(t, 1, unique+"_TPL_"+name, unique, "archive", []int64{ruleID}, false)

			result, err := env.svc.RunQc(ctx, service.RunQcInput{
				TemplateVersionID: templateID, CaptureBatchID: captureBatchID,
				AllowedOrgUnitIDs: []int64{2}, Mode: "sandbox", Actor: testActor(),
			})
			if err != nil {
				t.Fatalf("沙盒运行不应返回错误: %v", err)
			}
			if len(result.RuleResults) != 1 || result.RuleResults[0].Status != "failed" {
				t.Fatalf("非法 SQL 应判为 failed，实际 %+v", result.RuleResults)
			}
			if result.RuleResults[0].Error == "" {
				t.Fatal("应记录安全拒绝原因")
			}
		})
	}
}

// TestQcRunRejectsUnsealedBatch 验证未收尾批次不可运行质控（18 §3.2）。
func TestQcRunRejectsUnsealedBatch(t *testing.T) {
	assetEnv := newAssetEnv(t, true)
	env := newQcEnv(t)
	ctx := context.Background()

	unique := uniqueTestAssetCode(t, "qc_unsealed")
	captureBatchID := env.prepareBatch(t, assetEnv, env, unique, nil)
	if _, err := env.pool.Exec(ctx, `UPDATE capture_batches SET status='in_progress' WHERE id=$1`, captureBatchID); err != nil {
		t.Fatalf("更新批次状态失败: %v", err)
	}

	ruleID := env.seedQcRule(t, 1, unique+"_R1", "custom_sql",
		`SELECT id AS record_id FROM {{asset:archive}}`, "", false, "published")
	templateID := env.seedTemplate(t, 1, unique+"_TPL", unique, "archive", []int64{ruleID}, false)

	if _, err := env.svc.RunQc(ctx, service.RunQcInput{
		TemplateVersionID: templateID, CaptureBatchID: captureBatchID,
		AllowedOrgUnitIDs: []int64{2}, Actor: testActor(),
	}); err == nil {
		t.Fatal("批次未收尾时不应允许质控")
	}

	_ = time.Now
}
