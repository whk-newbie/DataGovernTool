package contract

import (
	"strings"
	"testing"
)

// TestBuildCreateTableSQL 验证 capture_* 建表脚本符合 15 §3.4 模板。
func TestBuildCreateTableSQL(t *testing.T) {
	fields := []Field{
		mustField(t, "person_name", TypeString, func(f *Field) { f.MaxLength = 100 }),
		mustField(t, "birth_date", TypeDate),
		mustField(t, "extra", TypeJSON),
	}

	statements, err := BuildCreateTableSQL("resident_archive", fields)
	if err != nil {
		t.Fatalf("生成建表语句失败: %v", err)
	}

	joined := strings.Join(statements, "\n")
	expectations := []string{
		"CREATE TABLE IF NOT EXISTS capture_resident_archive",
		"PRIMARY KEY (id, capture_batch_id)",
		"UNIQUE (tenant_id, capture_batch_id, source_system, source_record_id)",
		"PARTITION BY HASH (capture_batch_id)",
		"person_name VARCHAR(100)",
		"birth_date DATE",
		"extra JSONB",
		"idx_cap_resident_archive_tenant_batch",
		"idx_cap_resident_archive_source",
		"idx_cap_resident_archive_task_result",
		"SELECT app_apply_tenant_rls('capture_resident_archive'::regclass)",
		"CREATE SCHEMA IF NOT EXISTS qc_scope",
		"CREATE OR REPLACE VIEW qc_scope.capture_resident_archive",
		"app_current_tenant()",
		"app.capture_batch_id",
		"app.org_unit_ids",
		"GRANT SELECT ON qc_scope.capture_resident_archive TO qc_executor",
	}
	for _, expected := range expectations {
		if !strings.Contains(joined, expected) {
			t.Errorf("建表脚本缺少: %s", expected)
		}
	}

	// 16 个 HASH 分区（MODULUS 16 / REMAINDER 0-15）。
	partitionCount := 0
	for i := 0; i < PartitionCount; i++ {
		fragment := CapturePartitionName("resident_archive", i)
		if strings.Contains(joined, "CREATE TABLE IF NOT EXISTS "+fragment) {
			partitionCount++
		}
	}
	if partitionCount != PartitionCount {
		t.Fatalf("分区数量期望 %d，实际 %d", PartitionCount, partitionCount)
	}
	if !strings.Contains(joined, "MODULUS 16, REMAINDER 15") {
		t.Error("缺少第 15 个分区的 MODULUS/REMAINDER 定义")
	}
}

// TestBuildCreateTableSQLRejectsUnsafe 验证非法输入在 DDL 生成前被拒绝。
func TestBuildCreateTableSQLRejectsUnsafe(t *testing.T) {
	cases := map[string]struct {
		assetCode string
		fields    []Field
	}{
		"资产码注入": {assetCode: "resident; DROP TABLE users", fields: nil},
		"资产码大写": {assetCode: "ResidentArchive", fields: nil},
		"重复物理列名": {assetCode: "resident_archive", fields: []Field{
			{FieldCode: "name", PhysicalColumnName: "same_col", FieldType: TypeString, IsNullable: true},
			{FieldCode: "other", PhysicalColumnName: "same_col", FieldType: TypeString, IsNullable: true},
		}},
		"列数超限": {assetCode: "resident_archive", fields: make([]Field, MaxCaptureColumns+1)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := BuildCreateTableSQL(tc.assetCode, tc.fields); err == nil {
				t.Fatal("期望被拒绝")
			}
		})
	}
}

// TestBuildAlterSQLForCompatibleChanges 验证兼容变更的增量 DDL（06 §十四）。
func TestBuildAlterSQLForCompatibleChanges(t *testing.T) {
	existing := []Field{
		mustField(t, "person_name", TypeString, func(f *Field) { f.MaxLength = 50 }),
	}
	incoming := []Field{
		mustField(t, "person_name", TypeString, func(f *Field) { f.MaxLength = 100 }),
		mustField(t, "phone", TypeString),
		mustField(t, "status", TypeString, func(f *Field) {
			f.IsNullable = false
			f.DefaultValue = "active"
		}),
	}

	changes := DetectChanges(existing, incoming)
	statements, err := BuildAlterSQL("resident_archive", incoming, changes)
	if err != nil {
		t.Fatalf("生成 ALTER 语句失败: %v", err)
	}

	joined := strings.Join(statements, "\n")
	if !strings.Contains(joined, "ADD COLUMN IF NOT EXISTS phone VARCHAR(255)") {
		t.Errorf("缺少 phone 加列语句:\n%s", joined)
	}
	if !strings.Contains(joined, "ADD COLUMN IF NOT EXISTS status VARCHAR(255) DEFAULT 'active' NOT NULL") {
		t.Errorf("缺少 status 加列语句（含默认值与非空）:\n%s", joined)
	}
	if !strings.Contains(joined, "ALTER COLUMN person_name TYPE VARCHAR(100)") {
		t.Errorf("缺少类型扩展语句:\n%s", joined)
	}
}

// TestBuildPublishPlanRejectsBreaking 验证不兼容变更有 DDL 计划（必须走 review）。
func TestBuildPublishPlanRejectsBreaking(t *testing.T) {
	existing := []Field{mustField(t, "person_name", TypeString)}
	incoming := []Field{mustField(t, "birth_date", TypeDate)}

	plan, changes, grade, err := BuildPublishPlan("resident_archive", existing, incoming)
	if err == nil {
		t.Fatal("不兼容变更不应生成 DDL 计划")
	}
	if plan != nil {
		t.Fatal("不兼容变更应返回空计划")
	}
	if grade != GradeMajor {
		t.Fatalf("期望 major，实际 %s", grade)
	}
	if len(changes.Removed) != 1 || len(changes.Added) != 1 {
		t.Fatalf("变更集不正确: %+v", changes)
	}
}

// TestBuildPublishPlanForNewAsset 验证首版契约生成建表计划。
func TestBuildPublishPlanForNewAsset(t *testing.T) {
	incoming := []Field{mustField(t, "person_name", TypeString)}

	plan, _, grade, err := BuildPublishPlan("resident_archive", nil, incoming)
	if err != nil {
		t.Fatalf("首版应可生成计划: %v", err)
	}
	if !plan.IsNewTable || plan.Table != "capture_resident_archive" {
		t.Fatalf("计划不正确: %+v", plan)
	}
	if grade != GradeMinor {
		t.Fatalf("首版（可空字段）期望 minor，实际 %s", grade)
	}
	if len(plan.Statements) == 0 {
		t.Fatal("计划语句为空")
	}
}

// TestExtractDependencies 验证字段依赖提取（12 §3.2）。
func TestExtractDependencies(t *testing.T) {
	sqlTemplate := `SELECT person_name, birth_date FROM {{resident_archive}} WHERE id_card = {{resident_archive:id_card}} AND age > 0`

	dependencies := ExtractDependencies("resident_archive", sqlTemplate)
	if len(dependencies) == 0 {
		t.Fatal("依赖清单为空")
	}

	fields := map[string]bool{}
	for _, dependency := range dependencies {
		if dependency.AssetCode != "resident_archive" {
			t.Fatalf("意外的资产码: %s", dependency.AssetCode)
		}
		for _, field := range dependency.RequiredFields {
			fields[field] = true
		}
	}
	for _, expected := range []string{"person_name", "birth_date", "id_card"} {
		if !fields[expected] {
			t.Errorf("缺少依赖字段: %s（实际 %v）", expected, fields)
		}
	}
	// SQL 关键字与资产码不应被当作字段（占位符片段已在提取前剔除）。
	if fields["from"] || fields["where"] || fields["select"] {
		t.Error("SQL 关键字被误判为字段")
	}
	if fields["resident_archive"] {
		t.Error("资产码被误判为字段")
	}
}

// TestExtractDependenciesCrossAsset 验证跨资产占位符（别名形态）。
func TestExtractDependenciesCrossAsset(t *testing.T) {
	dependencies := ExtractDependencies("resident_archive", "SELECT a.id_card FROM {{resident_archive}} a JOIN {{physical_exam:exam_no}} b ON a.id_card = b.id_card")

	byAsset := map[string][]string{}
	for _, dependency := range dependencies {
		byAsset[dependency.AssetCode] = dependency.RequiredFields
	}
	if _, ok := byAsset["physical_exam"]; !ok {
		t.Fatalf("跨资产依赖未提取: %+v", byAsset)
	}
}

// TestCompareDependencies 验证字段核验判定（12 §5.3）。
func TestCompareDependencies(t *testing.T) {
	dependencies := []Dependency{
		{AssetCode: "resident_archive", RequiredFields: []string{"id_card", "person_name"}},
	}

	status, missing := CompareDependencies(dependencies, map[string][]string{
		"resident_archive": {"id_card", "person_name", "birth_date"},
	})
	if status != "verified" || len(missing) != 0 {
		t.Fatalf("期望 verified，实际 %s %v", status, missing)
	}

	status, missing = CompareDependencies(dependencies, map[string][]string{
		"resident_archive": {"id_card"},
	})
	if status != "missing_fields" || len(missing["resident_archive"]) != 1 {
		t.Fatalf("期望 missing_fields 且列出 1 个缺失字段，实际 %s %v", status, missing)
	}

	status, _ = CompareDependencies(dependencies, map[string][]string{})
	if status != "asset_missing" {
		t.Fatalf("期望 asset_missing，实际 %s", status)
	}
}
