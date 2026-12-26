//go:build integration

// Package integration 的 M2 资产与契约生命周期端到端用例（06 §十九）。
//
// 运行前提：make dev-up && make migrate-up（000001-000010）。
package integration

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// testLogger 返回集成测试用的日志器（输出到 stderr，便于失败时排查）。
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

// assetEnv 聚合 M2 被测依赖。
type assetEnv struct {
	pool    *pgxpool.Pool
	service *service.AssetService
	repo    *repository.AssetRepository
}

// newAssetEnv 装配资产服务（自动发布兼容变更，便于验证 DDL 执行）。
func newAssetEnv(t *testing.T, autoPublish bool) *assetEnv {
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

	repo := repository.NewAssetRepository()
	svc := service.NewAssetService(pool, repo, config.ContractConfig{
		AutoPublishCompatible: autoPublish,
		MaxFieldsPerContract:  300,
	}, testLogger())

	return &assetEnv{pool: pool, service: svc, repo: repo}
}

// testActor 构造演示租户管理员动作上下文。
func testActor() service.Actor {
	return service.Actor{UserID: 2, Username: "admin", TenantID: 1, RequestIP: "10.0.0.1", UserAgent: "integration-test"}
}

// uniqueAssetCode 生成带测试标记（it_ 前缀）的唯一资产码，并在用例结束时自动回收。
// 实现见 test_residue_helper.go：t.Cleanup 只清理本次生成的资产码，不触碰其它数据。
func uniqueAssetCode(t *testing.T, prefix string) string {
	t.Helper()
	return uniqueTestAssetCode(t, prefix)
}

// field 构造测试字段。
func field(code, fieldType string, mutate ...func(*contract.Field)) contract.Field {
	f := contract.Field{FieldCode: code, FieldType: fieldType, IsNullable: true, IsQCEnabled: true, IsExportable: true}
	for _, apply := range mutate {
		apply(&f)
	}
	return f
}

// captureTableExists 判断 capture 表是否存在。
func (e *assetEnv) captureTableExists(ctx context.Context, t *testing.T, table string) bool {
	t.Helper()
	var exists bool
	err := e.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relname = $1)`, table).Scan(&exists)
	if err != nil {
		t.Fatalf("查询表存在性失败: %v", err)
	}
	return exists
}

// columnExists 判断列是否存在。
func (e *assetEnv) columnExists(ctx context.Context, t *testing.T, table, column string) bool {
	t.Helper()
	var exists bool
	err := e.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2)`, table, column).Scan(&exists)
	if err != nil {
		t.Fatalf("查询列存在性失败: %v", err)
	}
	return exists
}

// TestContractLifecycleAutoPublish 覆盖 06 §十九 用例 1：
// 兼容变更自动 publish + 建表/加列成功，且 capture 表结构符合 15 §3.4。
func TestContractLifecycleAutoPublish(t *testing.T) {
	env := newAssetEnv(t, true)
	ctx := context.Background()
	actor := testActor()

	assetCode := uniqueAssetCode(t, "it_auto_pub")
	table := contract.CaptureTableName(assetCode)

	// 1) 首次上报（可空字段）→ minor → 自动 publish → 建表。
	first := []contract.Field{
		field("person_name", contract.TypeString, func(f *contract.Field) { f.MaxLength = 100 }),
		field("birth_date", contract.TypeDate),
	}
	result, err := env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode:     assetCode,
		AssetName:     "集成测试资产",
		ChangeSummary: "首版契约",
		Fields:        first,
		Actor:         actor,
	})
	if err != nil {
		t.Fatalf("首次上报失败: %v", err)
	}
	if result.Grade != contract.GradeMinor {
		t.Fatalf("首版（可空字段）应为 minor，实际 %s", result.Grade)
	}
	if !result.AutoPublished || result.ContractVersion.Status != entity.ContractPublished {
		t.Fatalf("兼容变更应自动发布，实际 status=%s auto=%v", result.ContractVersion.Status, result.AutoPublished)
	}
	if !env.captureTableExists(ctx, t, table) {
		t.Fatalf("capture 表未创建: %s", table)
	}

	// 表结构校验：16 个 HASH 分区 + 治理列 + 业务列。
	var partitionCount int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_inherits i
		JOIN pg_class parent ON parent.oid = i.inhparent
		WHERE parent.relname = $1`, table).Scan(&partitionCount); err != nil {
		t.Fatalf("统计分区失败: %v", err)
	}
	if partitionCount != contract.PartitionCount {
		t.Fatalf("分区数量期望 %d，实际 %d", contract.PartitionCount, partitionCount)
	}
	for _, column := range []string{"tenant_id", "capture_batch_id", "source_record_id", "person_name", "birth_date"} {
		if !env.columnExists(ctx, t, table, column) {
			t.Fatalf("缺少列 %s（表 %s）", column, table)
		}
	}

	// RLS 必须已启用（15 §4.2 / 20 §六）。
	var rlsEnabled, forced bool
	if err := env.pool.QueryRow(ctx, `
		SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname = $1`, table).
		Scan(&rlsEnabled, &forced); err != nil {
		t.Fatalf("查询 RLS 状态失败: %v", err)
	}
	if !rlsEnabled || !forced {
		t.Fatalf("capture 表未启用强制 RLS: enabled=%v forced=%v", rlsEnabled, forced)
	}

	// 存储绑定与租户绑定已写入。
	var boundContractID int64
	if err := env.pool.QueryRow(ctx,
		`SELECT contract_version_id FROM tenant_asset_bindings WHERE tenant_id = $1 AND data_asset_id = $2`,
		actor.TenantID, result.Asset.ID).Scan(&boundContractID); err != nil {
		t.Fatalf("租户绑定未写入: %v", err)
	}
	if boundContractID != result.ContractVersion.ID {
		t.Fatalf("绑定的契约版本不匹配: %d vs %d", boundContractID, result.ContractVersion.ID)
	}

	// 2) 兼容变更（新增可空字段 + 字符串扩展）→ patch/minor → ALTER 加列。
	second := []contract.Field{
		field("person_name", contract.TypeString, func(f *contract.Field) { f.MaxLength = 200 }),
		field("birth_date", contract.TypeDate),
		field("phone", contract.TypeString),
	}
	result2, err := env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode:     assetCode,
		ChangeSummary: "新增手机号并扩展姓名长度",
		Fields:        second,
		Actor:         actor,
	})
	if err != nil {
		t.Fatalf("兼容变更上报失败: %v", err)
	}
	if !result2.AutoPublished {
		t.Fatalf("兼容变更应自动发布，实际 status=%s", result2.ContractVersion.Status)
	}
	if result2.ContractVersion.Version == result.ContractVersion.Version {
		t.Fatalf("兼容变更应产生新版本，仍为 %s", result2.ContractVersion.Version)
	}
	if !env.columnExists(ctx, t, table, "phone") {
		t.Fatal("加列 DDL 未生效: phone 列不存在")
	}

	// 3) 幂等上报：字段集完全一致 → 复用已发布版本，不产生新版本（06 §13.2 场景一）。
	result3, err := env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode:     assetCode,
		ChangeSummary: "重复上报",
		Fields:        second,
		Actor:         actor,
	})
	if err != nil {
		t.Fatalf("幂等上报失败: %v", err)
	}
	if result3.ContractVersion.ID != result2.ContractVersion.ID {
		t.Fatalf("相同字段集应复用已发布版本：%d vs %d", result3.ContractVersion.ID, result2.ContractVersion.ID)
	}

	// 4) 字段核验：绑定契约下所有字段均存在 → verified。
	verify, err := env.service.VerifyFields(ctx, service.VerifyFieldsInput{
		TenantID:       actor.TenantID,
		AssetCode:      assetCode,
		RequiredFields: []string{"person_name", "phone"},
	})
	if err != nil {
		t.Fatalf("字段核验失败: %v", err)
	}
	if verify.Status != "verified" {
		t.Fatalf("期望 verified，实际 %s（缺失 %v）", verify.Status, verify.MissingFields)
	}

	// 5) 字段核验：依赖不存在字段 → missing_fields（12 §5.3）。
	verifyMissing, err := env.service.VerifyFields(ctx, service.VerifyFieldsInput{
		TenantID:       actor.TenantID,
		AssetCode:      assetCode,
		RequiredFields: []string{"person_name", "not_exist_field"},
	})
	if err != nil {
		t.Fatalf("字段核验失败: %v", err)
	}
	if verifyMissing.Status != "missing_fields" || len(verifyMissing.MissingFields) != 1 {
		t.Fatalf("期望 missing_fields 且 1 个缺失字段，实际 %s %v", verifyMissing.Status, verifyMissing.MissingFields)
	}

	// 6) 对象变更审计已记录（11 §4.4）。
	var changeCount int
	if err := env.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM object_change_logs WHERE obj_code = $1 AND action = 'contract.publish'`, assetCode).
		Scan(&changeCount); err != nil {
		t.Fatalf("统计变更审计失败: %v", err)
	}
	if changeCount < 2 {
		t.Fatalf("发布审计应至少 2 条（两次发布），实际 %d", changeCount)
	}
}

// TestContractBreakingChangeRequiresReview 覆盖 06 §十九 用例 2：
// Major 变更不产生 DDL、进入 review，批准后才发布。
func TestContractBreakingChangeRequiresReview(t *testing.T) {
	env := newAssetEnv(t, true)
	ctx := context.Background()
	actor := testActor()

	assetCode := uniqueAssetCode(t, "it_major")
	table := contract.CaptureTableName(assetCode)

	// 首版发布（可空字段）。
	if _, err := env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "Major 用例资产",
		Fields: []contract.Field{
			field("person_name", contract.TypeString),
			field("legacy_field", contract.TypeString),
		},
		Actor: actor,
	}); err != nil {
		t.Fatalf("首版上报失败: %v", err)
	}

	// 删除字段（Major）。
	major, err := env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode:     assetCode,
		ChangeSummary: "删除 legacy_field",
		Fields:        []contract.Field{field("person_name", contract.TypeString)},
		Actor:         actor,
	})
	if err != nil {
		t.Fatalf("Major 上报失败: %v", err)
	}
	if major.Grade != contract.GradeMajor {
		t.Fatalf("删除字段应判 major，实际 %s", major.Grade)
	}
	if !major.RequiresReview || major.ContractVersion.Status != entity.ContractReview {
		t.Fatalf("Major 应进入 review，实际 status=%s requires_review=%v", major.ContractVersion.Status, major.RequiresReview)
	}
	if major.AutoPublished {
		t.Fatal("Major 变更绝不自动发布（06 §十五）")
	}
	if !env.columnExists(ctx, t, table, "legacy_field") {
		t.Fatal("Major 变更在 review 期间不应改动线上表")
	}

	// 未批准直接 publish 应被拒（状态机：review 未 review 记录）。
	if _, _, err := env.service.PublishContract(ctx, major.ContractVersion.ID, "", actor); err == nil {
		t.Fatal("未批准的 Major 契约不应允许 publish")
	}

	// 职责分离：提交人不能自己批准（19 §3.2）。
	if _, _, err := env.service.ApproveContract(ctx, major.ContractVersion.ID, "自己批自己", actor); err == nil {
		t.Fatal("提交人不应能批准自己的 Major 变更")
	} else if apperr.CodeOf(err) != apperr.CodePermissionDenied {
		t.Fatalf("期望 PERMISSION_DENIED，实际 %s", apperr.CodeOf(err))
	}

	// owner 批准 → publish → DDL（删除字段不产生破坏性 ALTER，仅状态流转）。
	approver := service.Actor{UserID: 9, Username: "qc_reviewer", TenantID: 1, RequestIP: "10.0.0.2"}
	published, plan, err := env.service.ApproveContract(ctx, major.ContractVersion.ID, "确认删除字段并已通知下游", approver)
	if err != nil {
		t.Fatalf("批准失败: %v", err)
	}
	if published.Status != entity.ContractPublished {
		t.Fatalf("批准后应发布，实际 %s", published.Status)
	}
	if published.ReviewedBy != approver.Username {
		t.Fatalf("评审人未记录: %s", published.ReviewedBy)
	}
	// Major 不走破坏性 ALTER（C-4：不改旧表），DDL 计划为空且必须带说明。
	if plan == nil {
		t.Fatal("Major 发布应返回空计划对象（含说明），而非 nil")
	}
	if len(plan.Statements) != 0 {
		t.Fatalf("Major 发布不应产生破坏性 DDL: %v", plan.Statements)
	}
	if plan.Note == "" {
		t.Fatal("空计划必须说明原因（C-4/P1-8）")
	}
	if !env.columnExists(ctx, t, table, "legacy_field") {
		t.Fatal("C-4 要求不改旧表：legacy_field 列应保留")
	}

	// 4) 停用契约：published → deprecated。
	deprecated, err := env.service.DeprecateContract(ctx, major.ContractVersion.ID, "版本下线", approver)
	if err != nil {
		t.Fatalf("停用失败: %v", err)
	}
	if deprecated.Status != entity.ContractDeprecated || deprecated.DeprecatedBy != approver.Username {
		t.Fatalf("停用状态或执行人未记录: %+v", deprecated)
	}
}

// TestContractDDLInjectionRejected 验证注入载荷在服务层被拒绝（17 §六）。
func TestContractDDLInjectionRejected(t *testing.T) {
	env := newAssetEnv(t, true)
	ctx := context.Background()

	cases := map[string]service.SubmitContractInput{
		"资产码注入": {
			AssetCode: "evil; DROP TABLE data_assets",
			AssetName: "注入资产",
			Fields:    []contract.Field{field("person_name", contract.TypeString)},
		},
		"列名注入": {
			AssetCode: uniqueAssetCode(t, "it_inject"),
			AssetName: "注入资产",
			Fields:    []contract.Field{{FieldCode: "name", PhysicalColumnName: "name; DROP TABLE users", FieldType: contract.TypeString, IsNullable: true}},
		},
		"默认值注入": {
			AssetCode: uniqueAssetCode(t, "it_inject"),
			AssetName: "注入资产",
			Fields: []contract.Field{
				field("status", contract.TypeString, func(f *contract.Field) { f.DefaultValue = "x'; DROP TABLE users; --" }),
			},
		},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := env.service.SubmitContract(ctx, input); err == nil {
				t.Fatal("注入载荷应被拒绝")
			}
		})
	}
}

// TestSubmitContractWithoutAutoPublish 验证关闭自动发布时仅产生 draft（人工 publish）。
func TestSubmitContractWithoutAutoPublish(t *testing.T) {
	env := newAssetEnv(t, false)
	ctx := context.Background()
	actor := testActor()

	assetCode := uniqueAssetCode(t, "it_manual")
	result, err := env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "人工发布用例",
		Fields:    []contract.Field{field("person_name", contract.TypeString)},
		Actor:     actor,
	})
	if err != nil {
		t.Fatalf("上报失败: %v", err)
	}
	if result.ContractVersion.Status != entity.ContractDraft {
		t.Fatalf("关闭自动发布后应停在 draft，实际 %s", result.ContractVersion.Status)
	}
	if env.captureTableExists(ctx, t, contract.CaptureTableName(assetCode)) {
		t.Fatal("draft 阶段不应建表（DDL 仅 publish 触发）")
	}

	// 人工发布 → 建表。
	published, plan, err := env.service.PublishContract(ctx, result.ContractVersion.ID, "人工确认", actor)
	if err != nil {
		t.Fatalf("人工发布失败: %v", err)
	}
	if published.Status != entity.ContractPublished || plan == nil || !plan.IsNewTable {
		t.Fatalf("人工发布结果不正确: status=%s plan=%+v", published.Status, plan)
	}
	if !env.captureTableExists(ctx, t, contract.CaptureTableName(assetCode)) {
		t.Fatal("人工发布后应建表")
	}

	// published 不可变：再次 publish 应被拒（C-1）。
	if _, _, err := env.service.PublishContract(ctx, result.ContractVersion.ID, "", actor); err == nil {
		t.Fatal("published 版本不可变，重复发布应被拒")
	}
}

// TestQCScopeViewDenyByDefault 验证 qc_scope 视图参数缺省拒绝（20 §六）。
func TestQCScopeViewDenyByDefault(t *testing.T) {
	env := newAssetEnv(t, true)
	ctx := context.Background()
	actor := testActor()

	assetCode := uniqueAssetCode(t, "it_scope")
	result, err := env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "qc_scope 用例",
		Fields:    []contract.Field{field("person_name", contract.TypeString)},
		Actor:     actor,
	})
	if err != nil {
		t.Fatalf("上报失败: %v", err)
	}

	view := "qc_scope." + contract.CaptureTableName(assetCode)

	// 写入一行采集数据（治理列齐全）。
	table := contract.CaptureTableName(assetCode)
	_, err = env.pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s (tenant_id, org_unit_id, capture_batch_id, source_system, source_record_id,
		                data_contract_version, captured_at, person_name)
		VALUES ($1, 2, 1001, 'test', 'rec-1', $2, NOW(), '张三')`, table),
		actor.TenantID, result.ContractVersion.Version)
	if err != nil {
		t.Fatalf("写入采集数据失败: %v", err)
	}

	// 设置租户 + 批次但**不设** org_unit_ids：应返回空集（参数缺省拒绝）。
	var visible int
	err = env.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT COUNT(*) FROM (
			SELECT set_config('app.tenant_id', $1, false),
			       set_config('app.capture_batch_id', '1001', false)
		) AS cfg, %s`, view), fmt.Sprintf("%d", actor.TenantID)).Scan(&visible)
	if err != nil {
		t.Fatalf("查询 qc_scope 视图失败: %v", err)
	}
	if visible != 0 {
		t.Fatalf("未设置 org_unit_ids 时视图应返回空集，实际 %d 行", visible)
	}

	// 设置 org_unit_ids 后可见（scope 内）。
	err = env.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT COUNT(*) FROM (
			SELECT set_config('app.tenant_id', $1, false),
			       set_config('app.capture_batch_id', '1001', false),
			       set_config('app.org_unit_ids', '2', false)
		) AS cfg, %s`, view), fmt.Sprintf("%d", actor.TenantID)).Scan(&visible)
	if err != nil {
		t.Fatalf("查询 qc_scope 视图失败: %v", err)
	}
	if visible != 1 {
		t.Fatalf("设置 org_unit_ids 后应可见 1 行，实际 %d", visible)
	}

	// 清理测试数据（避免污染后续用例）。
	if _, err := env.pool.Exec(ctx, fmt.Sprintf("DELETE FROM %s WHERE capture_batch_id = 1001", table)); err != nil {
		t.Fatalf("清理采集数据失败: %v", err)
	}
}

// TestExtractDependenciesIntegration 验证字段依赖提取与核验联动（12 §3.2/§5.3）。
func TestExtractDependenciesIntegration(t *testing.T) {
	dependencies := contract.ExtractDependencies("resident_archive",
		"SELECT person_name FROM {{resident_archive}} WHERE id_card = {{resident_archive:id_card}}")

	status, missing := contract.CompareDependencies(dependencies, map[string][]string{
		"resident_archive": {"person_name"},
	})
	if status != "missing_fields" {
		t.Fatalf("期望 missing_fields，实际 %s", status)
	}
	if len(missing["resident_archive"]) != 1 || !strings.Contains(missing["resident_archive"][0], "id_card") {
		t.Fatalf("缺失字段不正确: %v", missing)
	}
}

// TestListContractsForReview 覆盖契约审批页的"待审列表"（19 §二 asset:contract.review 的入口）。
//
// 场景：上报契约（人工发布模式 → 停在 draft）→ 送审（in_review）→
// 列表按 status=in_review 能查到且带出资产编码/名称 → 驳回后从待审列表消失 →
// 空状态筛选返回全部、分页总数与过滤一致。
func TestListContractsForReview(t *testing.T) {
	env := newAssetEnv(t, false)
	ctx := context.Background()
	actor := testActor()

	assetCode := uniqueAssetCode(t, "it_review_list")
	submitted, err := env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode:     assetCode,
		AssetName:     "待审列表用例",
		ChangeSummary: "新增字段",
		Fields:        []contract.Field{field("person_name", contract.TypeString)},
		Actor:         actor,
	})
	if err != nil {
		t.Fatalf("上报失败: %v", err)
	}
	contractID := submitted.ContractVersion.ID

	// 草稿态：不在待审列表里。
	pending, total, err := env.service.ListContracts(ctx, entity.ContractReview, "", 1, 20)
	if err != nil {
		t.Fatalf("查询待审契约失败: %v", err)
	}
	if containsContract(pending, contractID) {
		t.Fatalf("draft 版本不应出现在待审列表（total=%d）", total)
	}

	// 送审 → 出现在待审列表，且带出资产编码/名称。
	if _, err := env.service.ReviewContract(ctx, contractID, "开始复核", actor); err != nil {
		t.Fatalf("送审失败: %v", err)
	}
	pending, total, err = env.service.ListContracts(ctx, entity.ContractReview, "", 1, 20)
	if err != nil {
		t.Fatalf("查询待审契约失败: %v", err)
	}
	row, found := findContract(pending, contractID)
	if !found {
		t.Fatalf("送审后应出现在待审列表（total=%d）", total)
	}
	if row.AssetCode != assetCode || row.AssetName == "" {
		t.Fatalf("待审列表应带出资产编码/名称，实际 code=%q name=%q", row.AssetCode, row.AssetName)
	}
	if row.Version.ChangeSummary != "新增字段" {
		t.Fatalf("变更说明未带出: %+v", row.Version)
	}
	if total < 1 {
		t.Fatalf("待审总数应 ≥1，实际 %d", total)
	}

	// 驳回 → 从待审列表消失（回到 draft）。
	if _, err := env.service.RejectContract(ctx, contractID, "字段命名不规范", actor); err != nil {
		t.Fatalf("驳回失败: %v", err)
	}
	pending, _, err = env.service.ListContracts(ctx, entity.ContractReview, "", 1, 20)
	if err != nil {
		t.Fatalf("查询待审契约失败: %v", err)
	}
	if containsContract(pending, contractID) {
		t.Fatal("驳回后不应再出现在待审列表")
	}

	// 不带状态筛选：返回全部，且能查到该版本（draft）。
	all, totalAll, err := env.service.ListContracts(ctx, "", "", 1, 200)
	if err != nil {
		t.Fatalf("查询全部契约失败: %v", err)
	}
	if totalAll < 1 {
		t.Fatalf("全部契约总数应 ≥1，实际 %d", totalAll)
	}
	if _, found := findContract(all, contractID); !found {
		t.Fatal("不带状态筛选时应能查到该契约版本")
	}

	// 分页：page_size=1 时每页 1 条。
	first, _, err := env.service.ListContracts(ctx, "draft", "", 1, 1)
	if err != nil {
		t.Fatalf("分页查询失败: %v", err)
	}
	if len(first) > 1 {
		t.Fatalf("page_size=1 时最多返回 1 条，实际 %d", len(first))
	}
}

// containsContract 判断列表中是否含指定契约版本。
func containsContract(rows []repository.ContractListRow, contractVersionID int64) bool {
	_, found := findContract(rows, contractVersionID)
	return found
}

// findContract 在列表中查找指定契约版本。
func findContract(rows []repository.ContractListRow, contractVersionID int64) (repository.ContractListRow, bool) {
	for _, row := range rows {
		if row.Version.ID == contractVersionID {
			return row, true
		}
	}
	return repository.ContractListRow{}, false
}

// TestSubmitWhileReviewPending 覆盖"评审中的版本阻塞新上报"的可操作报错（实现期补正）。
//
// 背景：版本号只从已发布版本推进，若上一版仍在 review，再次上报会撞唯一键并返回
// "契约版本 x.y.z 已存在"——对用户没有指导意义。现在应明确提示"先批准或驳回"。
func TestSubmitWhileReviewPending(t *testing.T) {
	env := newAssetEnv(t, false)
	ctx := context.Background()
	actor := testActor()

	assetCode := uniqueAssetCode(t, "it_pending_review")
	// 首次上报：关闭自动发布时停在 draft（人工决定何时送审）。
	first, err := env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "评审阻塞用例",
		Fields:    []contract.Field{field("id_card", contract.TypeString)},
		Actor:     actor,
	})
	if err != nil {
		t.Fatalf("首次上报失败: %v", err)
	}
	if first.ContractVersion.Status != entity.ContractDraft {
		t.Fatalf("关闭自动发布时应停在 draft，实际 %s", first.ContractVersion.Status)
	}
	// 送审 → review，构造"评审中"这一阻塞态。
	if _, err := env.service.ReviewContract(ctx, first.ContractVersion.ID, "开始评审", actor); err != nil {
		t.Fatalf("送审失败: %v", err)
	}

	// 评审期间再次上报：应给出可操作提示（而不是"版本已存在"）。
	_, err = env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "评审阻塞用例",
		Fields:    []contract.Field{field("id_card", contract.TypeString), field("person_name", contract.TypeString)},
		Actor:     actor,
	})
	if err == nil {
		t.Fatal("存在评审中版本时应拒绝新上报")
	}
	if !strings.Contains(err.Error(), "请先完成评审并发布") {
		t.Fatalf("报错应给出可操作提示，实际: %v", err)
	}

	// 走完评审并发布后，版本号才能推进（06 §十一 C-1）。
	reviewer := service.Actor{UserID: 3, Username: "qc_owner", TenantID: 1, RequestIP: "10.0.0.2", UserAgent: "integration-test"}
	published, plan, err := env.service.ApproveContract(ctx, first.ContractVersion.ID, "字段已核对，同意发布", reviewer)
	if err != nil {
		t.Fatalf("批准发布失败: %v", err)
	}
	if published.Status != entity.ContractPublished || plan == nil {
		t.Fatalf("批准后应为 published 且返回 DDL 计划，实际 status=%s plan=%+v", published.Status, plan)
	}

	// 已发布后再上报：应生成**新版本号**（而不是撞 1.0.0）。
	second, err := env.service.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode,
		AssetName: "评审阻塞用例",
		Fields: []contract.Field{
			field("id_card", contract.TypeString),
			field("person_name", contract.TypeString),
		},
		Actor: actor,
	})
	if err != nil {
		t.Fatalf("发布后应可上报新版本: %v", err)
	}
	if second.ContractVersion.Version == published.Version {
		t.Fatalf("新上报应推进版本号（旧 %s，新 %s）", published.Version, second.ContractVersion.Version)
	}
}
