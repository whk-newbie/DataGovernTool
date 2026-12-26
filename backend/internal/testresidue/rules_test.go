package testresidue

import "testing"

func TestMatchAssetCodeAcceptsKnownTestCodes(t *testing.T) {
	opts := DefaultMatchOptions()
	codes := []string{
		"it_auto_pub_123456",
		"it_major_42",
		"it_scope_100",
		"it_capture_1",
		"it_capture_gov_9",
		"it_policy_auto_7",
		"approval_asset_123",
		"fill_asset_123",
		"job_asset_123",
		"qccfg_asset_123",
		"qc_asset_123",
		"qc_no_contract_123",
		"qc_scope_asset_123",
		"qc_unsafe_asset_123",
		"qc_unsealed_123",
		"recheck_missing_123",
		"async_asset_123",
		"pkg_asset_123",
		"pkg_missing_123",
		"pkg_export_123",
		"ver_asset_123",
		"ver_asset2_123",
	}
	for _, code := range codes {
		if !opts.MatchAssetCode(code) {
			t.Errorf("测试资产码 %q 应命中默认识别规则", code)
		}
	}
}

func TestMatchAssetCodeRejectsNonTestCodes(t *testing.T) {
	opts := DefaultMatchOptions()
	codes := []string{
		"",
		"it_",
		"it_report",
		"itreport_123",
		"it_report_123_x",
		"demo_asset",
		"resident_archive",
		"t_it_report_1",
		"IT_REPORT_123",
		"qc_asset",
		"qc_asset_abc",
		"ver_asset_abc",
		"capture_batches",
		"my_it_report_1",
		"some_qc_asset_123",
	}
	for _, code := range codes {
		if opts.MatchAssetCode(code) {
			t.Errorf("非测试资产码 %q 不应命中默认识别规则", code)
		}
	}
}

func TestMatchAssetCodeRequiresNumericSuffixUnlessOverridden(t *testing.T) {
	opts := DefaultMatchOptions()
	if opts.MatchAssetCode("it_report") {
		t.Fatal("默认规则要求 _<数字> 结尾")
	}
	if !opts.MatchAssetCode("it_report_1") {
		t.Fatal("it_report_1 应命中")
	}
	opts.AllowAnySuffix = true
	if !opts.MatchAssetCode("it_report") {
		t.Fatal("AllowAnySuffix=true 时应匹配 it_report")
	}
}

func TestEveryDefaultPrefixMatchesGeneratedCode(t *testing.T) {
	opts := DefaultMatchOptions()
	for _, prefix := range opts.Prefixes {
		code := prefix + "12345"
		if !opts.MatchAssetCode(code) {
			t.Errorf("默认前缀 %q 无法匹配其产物 %q", prefix, code)
		}
	}
}

func TestMatchCaptureTable(t *testing.T) {
	opts := DefaultMatchOptions()
	cases := []struct {
		table string
		code  string
		ok    bool
	}{
		{"capture_it_auto_pub_123", "it_auto_pub_123", true},
		{"capture_qc_asset_123", "qc_asset_123", true},
		{"capture_job_asset_1", "job_asset_1", true},
		{"capture_it_report", "", false},
		{"capture_demo_asset", "", false},
		{"capture_it_", "", false},
		{"capture_batches", "", false},
		{"capture_batch_assets", "", false},
		{"capture_mapping_profile_versions", "", false},
		{"capture_mapping_entries", "", false},
		{"capture_record_refs", "", false},
		{"other_it_report_1", "", false},
	}
	for _, tc := range cases {
		code, ok := opts.MatchCaptureTable(tc.table)
		if ok != tc.ok || code != tc.code {
			t.Errorf("MatchCaptureTable(%q) = (%q, %v)，期望 (%q, %v)", tc.table, code, ok, tc.code, tc.ok)
		}
	}
}

func TestParsePrefixList(t *testing.T) {
	prefixes, err := ParsePrefixList(" it_, job_asset_ ,it_, my_legacy_ ")
	if err != nil {
		t.Fatalf("合法前缀列表不应报错: %v", err)
	}
	want := []string{"it_", "job_asset_", "my_legacy_"}
	if len(prefixes) != len(want) {
		t.Fatalf("前缀去重失败: got %v want %v", prefixes, want)
	}
	for i := range want {
		if prefixes[i] != want[i] {
			t.Fatalf("前缀顺序/去重不符: got %v want %v", prefixes, want)
		}
	}

	for _, invalid := range []string{"", " , ", "IT_", "it", "it-report_", "it report_", "1it_"} {
		if _, err := ParsePrefixList(invalid); err == nil {
			t.Errorf("非法前缀列表 %q 应报错", invalid)
		}
	}
}

func TestMatchOptionsEmptyPrefixesFallBackToDefaults(t *testing.T) {
	opts := MatchOptions{}
	if !opts.MatchAssetCode("it_demo_1") {
		t.Fatal("Prefixes 为空时应使用默认前缀（避免意外关闭识别）")
	}
}
