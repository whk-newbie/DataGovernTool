package testresidue

import (
	"strings"
	"testing"
)

func linkedCandidate() Candidate {
	return Candidate{
		AssetCode:      "it_auto_pub_123",
		CaptureTable:   "capture_it_auto_pub_123",
		Linked:         true,
		AssetID:        7,
		AssetName:      "集成测试资产",
		TableExists:    true,
		Partitioned:    true,
		PartitionCount: 16,
		PolicyNames:    []string{"tenant_isolation", "tenant_isolation_readonly"},
		Canonical:      true,
		ViewExists:     true,
	}
}

func TestBuildStatementsOrderAndSQL(t *testing.T) {
	statements, err := BuildStatements(linkedCandidate())
	if err != nil {
		t.Fatalf("生成清理语句失败: %v", err)
	}
	var kinds []string
	for _, statement := range statements {
		kinds = append(kinds, statement.Kind)
	}
	wantPrefix := []string{KindDropPolicy, KindDropPolicy, KindDropView, KindDropTable}
	for i, want := range wantPrefix {
		if i >= len(kinds) || kinds[i] != want {
			t.Fatalf("前 %d 条语句顺序应为 %v，实际 %v", len(wantPrefix), wantPrefix, kinds)
		}
	}
	metadataCount := 0
	for _, kind := range kinds {
		if kind == KindDeleteMetadata {
			metadataCount++
		}
	}
	if metadataCount != len(MetadataTableNames()) {
		t.Fatalf("应生成 %d 条元数据删除语句，实际 %d", len(MetadataTableNames()), metadataCount)
	}

	if got := statements[0].SQL; got != `DROP POLICY IF EXISTS "tenant_isolation" ON "public"."capture_it_auto_pub_123"` {
		t.Errorf("策略 DROP SQL 不符: %s", got)
	}
	if got := statements[1].SQL; got != `DROP POLICY IF EXISTS "tenant_isolation_readonly" ON "public"."capture_it_auto_pub_123"` {
		t.Errorf("只读策略 DROP SQL 不符: %s", got)
	}
	if got := statements[2].SQL; got != `DROP VIEW IF EXISTS "qc_scope"."capture_it_auto_pub_123"` {
		t.Errorf("视图 DROP SQL 不符: %s", got)
	}
	if got := statements[3].SQL; got != `DROP TABLE IF EXISTS "public"."capture_it_auto_pub_123"` {
		t.Errorf("capture 表 DROP SQL 不符: %s", got)
	}

	// 元数据删除顺序：qc_issues 必须在 remediation_items 之后，data_assets 必须最后。
	last := statements[len(statements)-1]
	if last.Kind != KindDeleteMetadata || last.MetadataTable != "data_assets" {
		t.Fatalf("最后一条应为 data_assets 删除，实际 kind=%s table=%s", last.Kind, last.MetadataTable)
	}
	if last.SQL != "DELETE FROM public.data_assets WHERE id = $1 AND code = $2" {
		t.Errorf("资产删除 SQL 不符: %s", last.SQL)
	}
	if len(last.Args) != 2 || last.Args[0] != int64(7) || last.Args[1] != "it_auto_pub_123" {
		t.Errorf("资产删除参数不符: %#v", last.Args)
	}

	issueIndex, remediationIndex, fillLogIndex := -1, -1, -1
	for i, statement := range statements {
		if statement.MetadataTable == "qc_issues" {
			issueIndex = i
		}
		if statement.MetadataTable == "remediation_items" {
			remediationIndex = i
		}
		if statement.MetadataTable == "fill_execution_logs" {
			fillLogIndex = i
		}
	}
	if remediationIndex < 0 || issueIndex < 0 || remediationIndex > issueIndex {
		t.Errorf("remediation_items(%d) 必须在 qc_issues(%d) 之前删除", remediationIndex, issueIndex)
	}
	if fillLogIndex < 0 || remediationIndex < 0 || fillLogIndex > remediationIndex {
		t.Errorf("fill_execution_logs(%d) 必须在 remediation_items(%d) 之前删除", fillLogIndex, remediationIndex)
	}

	// 安全断言：不允许 CASCADE / TRUNCATE；所有元数据都在 public schema 上显式限定。
	for _, statement := range statements {
		upper := strings.ToUpper(statement.SQL)
		if strings.Contains(upper, "CASCADE") {
			t.Errorf("清理语句不应包含 CASCADE: %s", statement.SQL)
		}
		if strings.Contains(upper, "TRUNCATE") {
			t.Errorf("清理语句不应包含 TRUNCATE: %s", statement.SQL)
		}
		if statement.Kind == KindDeleteMetadata {
			if !strings.Contains(statement.SQL, "public.") {
				t.Errorf("元数据删除应显式限定 public schema: %s", statement.SQL)
			}
			if statement.MetadataTable == "" {
				t.Errorf("元数据删除缺少表名标记: %s", statement.SQL)
			}
		}
	}
}

func TestBuildStatementsOrphanCleansOnlyCodeKeyedMetadata(t *testing.T) {
	candidate := Candidate{
		AssetCode:      "qc_asset_99",
		CaptureTable:   "capture_qc_asset_99",
		Linked:         false,
		TableExists:    true,
		Partitioned:    true,
		PartitionCount: 16,
		PolicyNames:    []string{"tenant_isolation", "tenant_isolation_readonly"},
		Canonical:      true,
	}
	statements, err := BuildStatements(candidate)
	if err != nil {
		t.Fatalf("孤立表语句生成失败: %v", err)
	}
	want := 3 + len(CodeMetadataTableNames())
	if len(statements) != want {
		t.Fatalf("孤立表应生成 2 策略 + 1 表 + %d 条 code-keyed 元数据删除，实际 %d 条: %#v",
			len(CodeMetadataTableNames()), len(statements), statements)
	}
	allowed := make(map[string]struct{})
	for _, table := range CodeMetadataTableNames() {
		allowed[table] = struct{}{}
	}
	for _, statement := range statements {
		if statement.Kind == KindDeleteMetadata {
			if _, ok := allowed[statement.MetadataTable]; !ok {
				t.Fatalf("孤立表不应删除按资产 id 关联的元数据 %s: %s", statement.MetadataTable, statement.SQL)
			}
			if statement.SQL == "DELETE FROM public.data_assets WHERE id = $1 AND code = $2" {
				t.Fatalf("孤立表不应删除 data_assets: %s", statement.SQL)
			}
		}
	}
}

func TestBuildStatementsViewOnlyOrphan(t *testing.T) {
	candidate := Candidate{
		AssetCode:    "it_view_only_1",
		CaptureTable: "capture_it_view_only_1",
		ViewExists:   true,
	}
	statements, err := BuildStatements(candidate)
	if err != nil {
		t.Fatalf("仅视图的孤立对象语句生成失败: %v", err)
	}
	if statements[0].Kind != KindDropView {
		t.Fatalf("首条应为 DROP VIEW，实际 %#v", statements)
	}
	if len(statements) != 1+len(CodeMetadataTableNames()) {
		t.Fatalf("应生成 1 条 DROP VIEW + %d 条 code-keyed 元数据删除，实际 %d 条",
			len(CodeMetadataTableNames()), len(statements))
	}
	for _, statement := range statements[1:] {
		if statement.Kind != KindDeleteMetadata {
			t.Fatalf("视图之后应只清理 code-keyed 元数据，实际 %s", statement.Kind)
		}
	}
}

func TestBuildStatementsMetadataOnlyCandidate(t *testing.T) {
	candidate := Candidate{
		AssetCode:    "it_qc_no_contract_123",
		CaptureTable: "capture_it_qc_no_contract_123",
		CodeMetadata: true,
	}
	statements, err := BuildStatements(candidate)
	if err != nil {
		t.Fatalf("孤立测试元数据应可清理: %v", err)
	}
	if len(statements) != len(CodeMetadataTableNames()) {
		t.Fatalf("应只生成 code-keyed 元数据删除，实际 %d 条", len(statements))
	}
	for _, statement := range statements {
		if statement.Kind != KindDeleteMetadata {
			t.Errorf("不应出现 %s: %s", statement.Kind, statement.SQL)
		}
		if len(statement.Args) != 1 || statement.Args[0] != "it_qc_no_contract_123" {
			t.Errorf("code-keyed 删除参数应为资产码: %s %#v", statement.SQL, statement.Args)
		}
	}
	if got := statements[len(statements)-1].MetadataTable; got != "qc_issues" {
		t.Errorf("最后一条应为 qc_issues（删除顺序与关联资产一致），实际 %q", got)
	}
}

func TestBuildStatementsLinkedAssetWithoutCaptureTable(t *testing.T) {
	candidate := Candidate{
		AssetCode:    "it_major_555",
		CaptureTable: "capture_it_major_555",
		Linked:       true,
		AssetID:      88,
	}
	statements, err := BuildStatements(candidate)
	if err != nil {
		t.Fatalf("无表的关联测试资产也应可清理元数据: %v", err)
	}
	if len(statements) != len(MetadataTableNames()) {
		t.Fatalf("应只有元数据删除语句，实际 %d 条", len(statements))
	}
	for _, statement := range statements {
		if statement.Kind != KindDeleteMetadata {
			t.Errorf("不应出现 %s: %s", statement.Kind, statement.SQL)
		}
	}
}

func TestBuildStatementsRejectsUnsafeCandidates(t *testing.T) {
	cases := []struct {
		name      string
		candidate Candidate
	}{
		{
			name: "跳过原因非空",
			candidate: Candidate{
				AssetCode:  "it_skip_1",
				SkipReason: "结构不符",
			},
		},
		{
			name: "非法资产码",
			candidate: Candidate{
				AssetCode:    "bad; DROP TABLE data_assets",
				CaptureTable: "capture_bad; DROP TABLE data_assets",
				TableExists:  true,
			},
		},
		{
			name: "表名与资产码不匹配",
			candidate: Candidate{
				AssetCode:    "it_ok_1",
				CaptureTable: "capture_other_1",
				TableExists:  true,
			},
		},
		{
			name: "关联资产缺少 id",
			candidate: Candidate{
				AssetCode:    "it_ok_1",
				CaptureTable: "capture_it_ok_1",
				Linked:       true,
				AssetID:      0,
			},
		},
		{
			name: "没有任何可清理对象",
			candidate: Candidate{
				AssetCode:    "it_none_1",
				CaptureTable: "capture_it_none_1",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildStatements(tc.candidate); err == nil {
				t.Fatal("应拒绝生成清理语句")
			}
		})
	}
}

func TestQuoteIdentifier(t *testing.T) {
	if got := QuoteIdentifier(`a"b`); got != `"a""b"` {
		t.Errorf("标识符转义不符: %s", got)
	}
	if got := Qualify("public", "capture_x"); got != `"public"."capture_x"` {
		t.Errorf("Qualify 不符: %s", got)
	}
}

func TestMetadataTableNamesAndCountsStayInSync(t *testing.T) {
	deleteNames := MetadataTableNames()
	countSet := make(map[string]struct{}, len(metadataCountTables))
	for _, table := range metadataCountTables {
		countSet[table] = struct{}{}
	}
	if len(deleteNames) != len(countSet) {
		t.Fatalf("元数据删除表数 %d 与统计表数 %d 不一致", len(deleteNames), len(countSet))
	}
	for _, table := range deleteNames {
		if _, ok := countSet[table]; !ok {
			t.Errorf("删除清单中的表 %q 未出现在统计查询中", table)
		}
	}
	if deleteNames[len(deleteNames)-1] != "data_assets" {
		t.Errorf("data_assets 必须是最后删除的表，实际 %q", deleteNames[len(deleteNames)-1])
	}
}

func TestCodeMetadataTableNamesStayInSync(t *testing.T) {
	names := CodeMetadataTableNames()
	if len(names) != len(codeMetadataTables) {
		t.Fatalf("code-keyed 元数据表数不一致: %v vs %v", names, codeMetadataTables)
	}
	for i := range names {
		if names[i] != codeMetadataTables[i] {
			t.Errorf("code-keyed 元数据表顺序不一致: %v vs %v", names, codeMetadataTables)
		}
		if _, ok := codeKeyedDeleteSet()[names[i]]; !ok {
			t.Errorf("code-keyed 删除清单缺少 %q", names[i])
		}
	}
}

func codeKeyedDeleteSet() map[string]struct{} {
	out := make(map[string]struct{})
	for _, item := range linkedMetadataDeletes {
		if item.CodeKeyed {
			out[item.Table] = struct{}{}
		}
	}
	return out
}

func TestSplitMetadataStatements(t *testing.T) {
	statements, err := BuildStatements(linkedCandidate())
	if err != nil {
		t.Fatalf("生成语句失败: %v", err)
	}
	metadata := SplitMetadataStatements(statements)
	if len(metadata) != len(MetadataTableNames()) {
		t.Fatalf("拆分元数据语句数量不符: %d", len(metadata))
	}
}
