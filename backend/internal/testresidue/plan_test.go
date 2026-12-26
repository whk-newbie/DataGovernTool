package testresidue

import (
	"strings"
	"testing"
)

func completeColumns() map[string]bool {
	columns := make(map[string]bool, len(governanceColumnNames))
	for _, name := range governanceColumnNames {
		columns[name] = true
	}
	return columns
}

func TestEvaluateLinkedAssetCleanable(t *testing.T) {
	asset := assetRow{ID: 12, Code: "it_auto_pub_123", Name: "集成测试资产"}
	table := &tableInfo{Name: "capture_it_auto_pub_123", Relkind: "p", PartitionCount: 16, PolicyNames: []string{"tenant_isolation", "tenant_isolation_readonly"}}
	candidate := evaluateLinkedAsset(asset, table, completeColumns(),
		[]string{"qc_scope.capture_it_auto_pub_123"}, true)
	if !candidate.Cleanable() {
		t.Fatalf("规范测试资产应可清理，实际跳过原因: %s", candidate.SkipReason)
	}
	if !candidate.TableExists || !candidate.Canonical || !candidate.ViewExists || candidate.PartitionCount != 16 {
		t.Fatalf("候选字段不符: %+v", candidate)
	}
	if len(candidate.PolicyNames) != 2 {
		t.Fatalf("应识别 2 条 RLS 策略，实际 %v", candidate.PolicyNames)
	}
}

func TestEvaluateLinkedAssetRequiresCanonicalColumns(t *testing.T) {
	columns := completeColumns()
	delete(columns, "content_hash")
	candidate := evaluateLinkedAsset(
		assetRow{ID: 1, Code: "it_x_1"},
		&tableInfo{Name: "capture_it_x_1", Relkind: "p", PartitionCount: 16},
		columns, nil, false)
	if candidate.Cleanable() {
		t.Fatal("缺少治理列的 capture 表不应自动清理")
	}
	if !strings.Contains(candidate.SkipReason, "content_hash") {
		t.Errorf("跳过原因应指出缺失列: %s", candidate.SkipReason)
	}
}

func TestEvaluateLinkedAssetProtectsSystemAsset(t *testing.T) {
	candidate := evaluateLinkedAsset(
		assetRow{ID: 1, Code: "it_x_1", IsSystem: true},
		&tableInfo{Name: "capture_it_x_1", Relkind: "p", PartitionCount: 16},
		completeColumns(), nil, false)
	if candidate.Cleanable() {
		t.Fatal("is_system 资产不应自动清理")
	}
	if !strings.Contains(candidate.SkipReason, "is_system") {
		t.Errorf("跳过原因应说明系统资产保护: %s", candidate.SkipReason)
	}
}

func TestEvaluateLinkedAssetSkipsUnexpectedDependents(t *testing.T) {
	candidate := evaluateLinkedAsset(
		assetRow{ID: 1, Code: "it_x_1"},
		&tableInfo{Name: "capture_it_x_1", Relkind: "p", PartitionCount: 16},
		completeColumns(),
		[]string{"qc_scope.capture_it_x_1", "public.report_view"}, false)
	if candidate.Cleanable() {
		t.Fatal("存在非 qc_scope 依赖视图时不应自动清理")
	}
	if len(candidate.Dependents) != 1 || candidate.Dependents[0] != "public.report_view" {
		t.Errorf("应记录意外依赖视图，实际 %v", candidate.Dependents)
	}
}

func TestEvaluateLinkedAssetWithoutTableStillCleanable(t *testing.T) {
	candidate := evaluateLinkedAsset(
		assetRow{ID: 5, Code: "it_major_9", Name: "仅契约"},
		nil, nil, nil, false)
	if !candidate.Cleanable() {
		t.Fatalf("没有 capture 表的测试资产仍应清理元数据: %s", candidate.SkipReason)
	}
	if candidate.TableExists || candidate.ViewExists {
		t.Fatalf("不应声称存在表/视图: %+v", candidate)
	}
}

func TestEvaluateOrphanTableRules(t *testing.T) {
	base := tableInfo{Name: "capture_qc_asset_123", Relkind: "p", PartitionCount: 16, PolicyNames: []string{"tenant_isolation", "tenant_isolation_readonly"}}

	t.Run("规范孤立表可清理", func(t *testing.T) {
		candidate := evaluateOrphanTable(base, "qc_asset_123", completeColumns(),
			[]string{"qc_scope.capture_qc_asset_123"}, true)
		if !candidate.Cleanable() {
			t.Fatalf("规范孤立 capture 表应可清理: %s", candidate.SkipReason)
		}
		if candidate.Linked {
			t.Fatal("孤立表不应标记为关联测试资产")
		}
	})
	t.Run("结构不符保留", func(t *testing.T) {
		columns := completeColumns()
		delete(columns, "capture_batch_id")
		candidate := evaluateOrphanTable(base, "qc_asset_123", columns, nil, false)
		if candidate.Cleanable() || !strings.Contains(candidate.SkipReason, "capture_batch_id") {
			t.Fatalf("缺列孤立表应跳过并说明缺列: %+v", candidate)
		}
	})
	t.Run("非分区父表保留", func(t *testing.T) {
		table := base
		table.Relkind = "r"
		candidate := evaluateOrphanTable(table, "qc_asset_123", completeColumns(), nil, false)
		if candidate.Cleanable() {
			t.Fatal("普通表不满足孤立 capture 表的结构条件，应保留")
		}
	})
	t.Run("无子分区保留", func(t *testing.T) {
		table := base
		table.PartitionCount = 0
		candidate := evaluateOrphanTable(table, "qc_asset_123", completeColumns(), nil, false)
		if candidate.Cleanable() {
			t.Fatal("没有子分区的孤立表应保留")
		}
	})
	t.Run("意外依赖视图保留", func(t *testing.T) {
		candidate := evaluateOrphanTable(base, "qc_asset_123", completeColumns(),
			[]string{"public.user_view"}, false)
		if candidate.Cleanable() {
			t.Fatal("存在意外依赖视图时应保留")
		}
	})
	t.Run("非法资产码保留", func(t *testing.T) {
		candidate := evaluateOrphanTable(base, "QC-Asset-123", completeColumns(), nil, false)
		if candidate.Cleanable() {
			t.Fatal("非法资产码应保留")
		}
	})
}

func TestMissingGovernanceColumns(t *testing.T) {
	if missing := missingGovernanceColumns(nil); len(missing) != len(governanceColumnNames) {
		t.Fatalf("空列集应缺少全部 %d 个治理列，实际 %d", len(governanceColumnNames), len(missing))
	}
	if missing := missingGovernanceColumns(completeColumns()); len(missing) != 0 {
		t.Fatalf("完整治理列不应缺列: %v", missing)
	}
}

func TestUnexpectedDependents(t *testing.T) {
	table := "capture_it_x_1"
	if got := unexpectedDependents(table, []string{"qc_scope.capture_it_x_1"}); len(got) != 0 {
		t.Fatalf("只依赖 qc_scope 视图时不应有意外依赖: %v", got)
	}
	got := unexpectedDependents(table, []string{"qc_scope.capture_it_x_1", "public.v1", "other_schema.v2"})
	if len(got) != 2 {
		t.Fatalf("应识别 2 个意外依赖，实际 %v", got)
	}
}

func TestUnknownForeignKeyTables(t *testing.T) {
	children := []string{
		"data_contract_versions",
		"data_contract_version_fields",
		"data_asset_storage_bindings",
		"workflow_asset_bindings",
		"capture_mapping_profile_versions",
		"tenant_asset_bindings",
		"future_child_table",
		"other_schema.future_child",
	}
	unknown := unknownForeignKeyTables(children)
	if len(unknown) != 2 || unknown[0] != "future_child_table" || unknown[1] != "other_schema.future_child" {
		t.Fatalf("未纳入白名单的外键子表识别不符: %v", unknown)
	}
}

func TestHandledForeignKeyChildTablesCoverCurrentSchema(t *testing.T) {
	// 当前迁移中引用 data_assets / data_contract_versions 的子表清单（新增迁移时需同步更新本测试与工具白名单）。
	want := []string{
		"data_contract_versions",
		"data_contract_version_fields",
		"data_asset_storage_bindings",
		"workflow_asset_bindings",
		"capture_mapping_profile_versions",
		"tenant_asset_bindings",
	}
	for _, table := range want {
		if _, ok := handledForeignKeyChildTables[table]; !ok {
			t.Errorf("外键白名单缺少 %q", table)
		}
	}
	if len(handledForeignKeyChildTables) != len(want) {
		t.Errorf("外键白名单数量 %d 与预期 %d 不一致", len(handledForeignKeyChildTables), len(want))
	}
}
