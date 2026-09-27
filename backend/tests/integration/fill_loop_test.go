//go:build integration

// Package integration 的 M5 回填（补救）闭环用例（03 §6）。
//
// 闭环：QC 命中问题 → 生成补救批次/项 → 提交回填值（契约校验）→ 执行回填
//
//	（stale 检测 + 写 capture_* + 执行日志）→ 复检重跑并结算已解决/剩余。
package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/fill"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// fillEnv 聚合回填闭环被测依赖。
type fillEnv struct {
	pool   *pgxpool.Pool
	fill   *service.FillService
	qc     *service.QcRunService
	qcRepo *repository.QcRepository
}

// newFillEnv 装配回填服务（复用 M4 的 QC 服务做复检重跑）。
func newFillEnv(t *testing.T) *fillEnv {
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

	qcRepo := repository.NewQcRepository()
	assetRepo := repository.NewAssetRepository()
	audit := service.NewAuditService(pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)

	qcService := service.NewQcRunService(pool, qcRepo, assetRepo, audit, metrics.New(),
		config.QcConfig{DefaultTimeoutSeconds: 30, DefaultMaxIssues: 1000}, testLogger())
	fillService := service.NewFillService(pool, repository.NewFillRepository(), assetRepo, qcRepo, audit, testLogger())

	return &fillEnv{pool: pool, fill: fillService, qc: qcService, qcRepo: qcRepo}
}

// setupQcRunForFill 建资产/契约/数据/规则/模板并跑一次质控，返回 (qcRunID, captureBatchID, assetCode, 采集表名)。
func (e *fillEnv) setupQcRunForFill(t *testing.T, missingRecords int) (int64, int64, string, string) {
	t.Helper()
	ctx := context.Background()
	assetEnv := newAssetEnv(t, true)

	assetCode := uniqueCode("fill_asset")
	rows := make([]map[string]any, 0, missingRecords+2)
	for index := 0; index < missingRecords; index++ {
		rows = append(rows, map[string]any{"id_card": fmt.Sprintf("F-%d", index+1), "person_name": ""})
	}
	rows = append(rows, map[string]any{"id_card": "F-OK-1", "person_name": "张三"})
	qcHelper := newQcEnvForFill(t, e)
	captureBatchID := qcHelper.prepareBatch(t, assetEnv, qcHelper, assetCode, rows)

	// 规则：person_name 为空 → 命中缺失记录。
	sqlTemplate := `SELECT id AS record_id, 'person_name' AS field_code FROM {{asset:archive}} WHERE person_name IS NULL`
	var ruleID int64
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO qc_rule_versions (tenant_id, rule_code, rule_name, version, rule_type, target_field_code,
		    rule_config, error_message_template, severity, category, score_deduction, remediation_strategy, status)
		VALUES (1, $1, '姓名非空', '1.0', 'custom_sql', 'person_name', $2::jsonb, '姓名为空', 'error', 'completeness', 2.0, 'fill_candidate', 'published')
		RETURNING id`, assetCode+"_R1", fmt.Sprintf(`{"sql_template": %q}`, sqlTemplate)).Scan(&ruleID); err != nil {
		t.Fatalf("插入规则失败: %v", err)
	}
	var templateID int64
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO qc_template_versions (tenant_id, template_code, template_name, version, status)
		VALUES (1, $1, '回填用例模板', '1.0', 'published') RETURNING id`, assetCode+"_TPL").Scan(&templateID); err != nil {
		t.Fatalf("插入模板失败: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO qc_template_asset_bindings (template_version_id, asset_code, asset_alias, required_for_run)
		VALUES ($1, $2, 'archive', TRUE)`, templateID, assetCode); err != nil {
		t.Fatalf("插入模板资产绑定失败: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO qc_template_rules (template_version_id, rule_version_id, rule_order) VALUES ($1, $2, 1)`,
		templateID, ruleID); err != nil {
		t.Fatalf("插入模板成员失败: %v", err)
	}

	run, err := e.qc.RunQc(ctx, service.RunQcInput{
		TemplateVersionID: templateID, CaptureBatchID: captureBatchID,
		AllowedOrgUnitIDs: []int64{2}, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("质控运行失败: %v", err)
	}
	if run.TotalIssues != missingRecords {
		t.Fatalf("应命中 %d 条问题，实际 %d", missingRecords, run.TotalIssues)
	}
	return run.QcRunID, captureBatchID, assetCode, contract.CaptureTableName(assetCode)
}

// newQcEnvForFill 复用一个轻量 QC 环境（仅用于批次创建阶段的资产/契约准备）。
func newQcEnvForFill(t *testing.T, env *fillEnv) *qcEnv {
	t.Helper()
	return &qcEnv{pool: env.pool, svc: env.qc, repo: env.qcRepo}
}

// TestFillClosedLoop 覆盖 03 §6 完整闭环：批次 → 校验 → 执行 → 复检结算。
func TestFillClosedLoop(t *testing.T) {
	env := newFillEnv(t)
	ctx := context.Background()

	qcRunID, _, _, table := env.setupQcRunForFill(t, 2)

	// 1) 生成补救批次（问题 → 补救项，快照 original_values 与 source_version）。
	batch, err := env.fill.CreateBatch(ctx, service.CreateBatchInput{
		QcRunID: qcRunID, Name: "回填闭环用例", Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("生成补救批次失败: %v", err)
	}
	if batch.ItemCount != 2 {
		t.Fatalf("应生成 2 个补救项，实际 %d", batch.ItemCount)
	}
	if batch.Status != fill.BatchExported {
		t.Fatalf("批次状态应为 exported，实际 %s", batch.Status)
	}

	_, items, err := env.fill.GetBatch(ctx, 1, batch.BatchID)
	if err != nil {
		t.Fatalf("读取批次失败: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("补救项数量不正确: %d", len(items))
	}
	if items[0].SourceVersion == "" {
		t.Fatal("补救项应记录 source_version（stale 检测依据）")
	}
	if items[0].OriginalValues == nil {
		t.Fatal("补救项应快照 original_values")
	}

	// 2) 提交回填值：先提交非法值（越权字段），再提交合法值。
	firstItem := items[0]
	badResults, err := env.fill.SubmitValues(ctx, batch.BatchID, []service.SubmitItemInput{
		{ItemID: firstItem.ID, FillValues: map[string]any{"person_name": "李四", "hacked_col": "x"}},
	}, testActor())
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if len(badResults) != 1 || badResults[0].Status != fill.StatusPending || len(badResults[0].ValidationErrors) == 0 {
		t.Fatalf("越权字段应校验失败并保持 pending: %+v", badResults)
	}

	goodResults, err := env.fill.SubmitValues(ctx, batch.BatchID, []service.SubmitItemInput{
		{ItemID: items[0].ID, FillValues: map[string]any{"person_name": "李四"}},
		{ItemID: items[1].ID, FillValues: map[string]any{"person_name": "王五"}},
	}, testActor())
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	for _, result := range goodResults {
		if result.Status != fill.StatusValidated {
			t.Fatalf("合法回填值应进入 validated: %+v", result)
		}
	}

	// 3) 执行回填：写入 capture_* 并记录执行日志。
	execResult, err := env.fill.ExecuteFill(ctx, batch.BatchID, testActor())
	if err != nil {
		t.Fatalf("执行回填失败: %v", err)
	}
	if execResult.Succeeded != 2 || execResult.Failed != 0 {
		t.Fatalf("回填结果不正确: %+v", execResult)
	}
	if execResult.Status != fill.BatchCompleted {
		t.Fatalf("批次应完成，实际 %s", execResult.Status)
	}

	// 数据已写入采集表。
	var filled int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COUNT(*) FROM %s WHERE person_name IS NULL`, table)).Scan(&filled); err != nil {
		t.Fatalf("查询采集表失败: %v", err)
	}
	if filled != 0 {
		t.Fatalf("回填后不应存在 person_name 为空的记录，实际 %d", filled)
	}

	// 执行日志已落库（每项一条 succeeded）。
	var logs int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM fill_execution_logs l
		JOIN remediation_items i ON i.id = l.remediation_item_id
		WHERE i.remediation_batch_id = $1 AND l.status = 'succeeded'`, batch.BatchID).Scan(&logs); err != nil {
		t.Fatalf("查询执行日志失败: %v", err)
	}
	if logs != 2 {
		t.Fatalf("应有 2 条成功执行日志，实际 %d", logs)
	}

	// 4) 复检：重跑质控 → 问题消失 → 结算为已解决。
	recheck, err := env.fill.Recheck(ctx, batch.BatchID, testActor(),
		func(ctx context.Context, templateVersionID, captureBatchID int64, orgUnitIDs []int64, actor service.Actor) (int64, error) {
			run, err := env.qc.RunQc(ctx, service.RunQcInput{
				TemplateVersionID: templateVersionID, CaptureBatchID: captureBatchID,
				AllowedOrgUnitIDs: orgUnitIDs, Actor: actor,
			})
			if err != nil {
				return 0, err
			}
			return run.QcRunID, nil
		})
	if err != nil {
		t.Fatalf("复检失败: %v", err)
	}
	if recheck.ResolvedCount != 2 || recheck.RemainingCount != 0 {
		t.Fatalf("复检应结算 2 条已解决，实际 resolved=%d remaining=%d", recheck.ResolvedCount, recheck.RemainingCount)
	}

	// 原问题已标记 resolved。
	var openIssues int
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM qc_issues WHERE qc_run_id = $1 AND status = 'open'`, qcRunID).
		Scan(&openIssues); err != nil {
		t.Fatalf("查询问题状态失败: %v", err)
	}
	if openIssues != 0 {
		t.Fatalf("原问题应全部 resolved，实际仍开放 %d 条", openIssues)
	}
}

// TestFillStaleDetection 验证 stale 检测：源记录被删除后不写库并标记 stale（03 §6.3）。
func TestFillStaleDetection(t *testing.T) {
	env := newFillEnv(t)
	ctx := context.Background()

	qcRunID, _, _, table := env.setupQcRunForFill(t, 1)
	batch, err := env.fill.CreateBatch(ctx, service.CreateBatchInput{QcRunID: qcRunID, Actor: testActor()})
	if err != nil {
		t.Fatalf("生成补救批次失败: %v", err)
	}
	_, items, err := env.fill.GetBatch(ctx, 1, batch.BatchID)
	if err != nil {
		t.Fatalf("读取批次失败: %v", err)
	}

	// 提交合法值后删除源记录（模拟批次重采/清理）。
	if _, err := env.fill.SubmitValues(ctx, batch.BatchID, []service.SubmitItemInput{
		{ItemID: items[0].ID, FillValues: map[string]any{"person_name": "李四"}},
	}, testActor()); err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	recordID, err := parseInt64Value(items[0].SourceRecordID)
	if err != nil {
		t.Fatalf("解析来源记录 id 失败: %v", err)
	}
	if _, err := env.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id = $1`, table), recordID); err != nil {
		t.Fatalf("删除源记录失败: %v", err)
	}

	result, err := env.fill.ExecuteFill(ctx, batch.BatchID, testActor())
	if err != nil {
		t.Fatalf("执行回填失败: %v", err)
	}
	if result.Stale != 1 || result.Succeeded != 0 {
		t.Fatalf("源记录缺失应判 stale，实际 %+v", result)
	}

	var status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM remediation_items WHERE id = $1`, items[0].ID).Scan(&status); err != nil {
		t.Fatalf("查询补救项失败: %v", err)
	}
	if status != fill.StatusStale {
		t.Fatalf("补救项状态应为 stale，实际 %s", status)
	}
}

// TestFillRejectsUnvalidatedExecute 验证未校验的批次不能执行回填。
func TestFillRejectsUnvalidatedExecute(t *testing.T) {
	env := newFillEnv(t)
	ctx := context.Background()

	qcRunID, _, _, _ := env.setupQcRunForFill(t, 1)
	batch, err := env.fill.CreateBatch(ctx, service.CreateBatchInput{QcRunID: qcRunID, Actor: testActor()})
	if err != nil {
		t.Fatalf("生成补救批次失败: %v", err)
	}
	if _, err := env.fill.ExecuteFill(ctx, batch.BatchID, testActor()); err == nil {
		t.Fatal("未提交回填值时不应允许执行回填")
	}
}

// parseInt64Value 解析补救项的来源记录 id。
func parseInt64Value(value string) (int64, error) {
	var parsed int64
	_, err := fmt.Sscanf(value, "%d", &parsed)
	return parsed, err
}

// TestCreateFillBatchMissingCaptureTable 覆盖"资产尚无采集表"的可操作报错（实现期补正）。
//
// 背景：`CreateBatch` 循环里原写作 `return err`（此时 err 为 nil），把 FindCaptureRow 的真实错误吞掉，
// 接口表现为 500「内部错误」，日志里也查不到原因。现在应返回明确提示（资产还没采集数据）。
//
// 注意（测试卫生）：**不能**删表来构造该场景——采集表是多个用例共享的状态，
// 删表会让其它用例以"表不存在"失败（实测踩到）。这里改为克隆一个问题行、把它的 asset_code
// 指向一个**从未建表**的资产编码，非破坏性地构造同一条件。
func TestCreateFillBatchMissingCaptureTable(t *testing.T) {
	env := newFillEnv(t)
	ctx := context.Background()

	runID, _, _, _ := env.setupQcRunForFill(t, 1)
	missingAsset := uniqueAssetCode(t, "fill_missing_table")
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO qc_issues (tenant_id, org_unit_id, qc_run_id, issue_no, asset_code, record_id,
		                       natural_key_value, rule_version_id, field_code, field_value, severity,
		                       error_message, remediation_strategy, status)
		SELECT tenant_id, org_unit_id, qc_run_id, issue_no || '-missing-table', $2, record_id,
		       natural_key_value, rule_version_id, field_code, field_value, severity,
		       error_message, 'manual_review', 'open'
		FROM qc_issues WHERE qc_run_id = $1 LIMIT 1`, runID, missingAsset); err != nil {
		t.Fatalf("构造缺表问题行失败: %v", err)
	}

	_, err := env.fill.CreateBatch(ctx, service.CreateBatchInput{
		QcRunID: runID, Name: "缺表用例", Actor: testActor(),
	})
	if err == nil {
		t.Fatal("采集表不存在时应报错而不是静默成功")
	}
	// 断言：报错可操作（含资产编码与"采集表"字样），而不是笼统的内部错误。
	message := err.Error()
	if !strings.Contains(message, "采集表") || !strings.Contains(message, missingAsset) {
		t.Fatalf("报错应说明采集表缺失并带资产编码 %s，实际: %s", missingAsset, message)
	}
}
