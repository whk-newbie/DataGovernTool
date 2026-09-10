package fill

import (
	"testing"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
)

// fields 构造测试用契约字段集。
func fields() []contract.Field {
	return []contract.Field{
		{FieldCode: "person_name", PhysicalColumnName: "person_name", FieldType: contract.TypeString, MaxLength: 10, IsNullable: true},
		{FieldCode: "id_card", PhysicalColumnName: "id_card", FieldType: contract.TypeString, MaxLength: 18, IsNullable: false},
		{FieldCode: "age", PhysicalColumnName: "age", FieldType: contract.TypeInteger, IsNullable: true},
		{FieldCode: "birth_date", PhysicalColumnName: "birth_date", FieldType: contract.TypeDate, IsNullable: true},
	}
}

// TestValidateFillValuesHappy 验证合法回填值通过。
func TestValidateFillValuesHappy(t *testing.T) {
	issues := ValidateFillValues(fields(), map[string]FieldConfig{
		"person_name": {FieldCode: "person_name", IsRequired: true},
	}, map[string]any{
		"person_name": "张三",
		"id_card":     "110101199001011234",
		"age":         "30",
		"birth_date":  "1990-01-01",
	})
	if len(issues) != 0 {
		t.Fatalf("合法回填值不应报错: %+v", issues)
	}
}

// TestValidateFillValuesRules 验证越权/只读/必填/类型校验（03 §6.3）。
func TestValidateFillValuesRules(t *testing.T) {
	base := map[string]any{"id_card": "110101199001011234", "person_name": "张三"}

	cases := map[string]struct {
		configs map[string]FieldConfig
		values  map[string]any
		kind    string
	}{
		"未知字段": {
			configs: nil,
			values:  map[string]any{"id_card": "110101199001011234", "secret_col": "x"},
			kind:    "unknown_field",
		},
		"只读字段": {
			configs: map[string]FieldConfig{"id_card": {FieldCode: "id_card", IsReadonly: true}},
			values:  base,
			kind:    "readonly",
		},
		"必填缺失": {
			configs: map[string]FieldConfig{"person_name": {FieldCode: "person_name", IsRequired: true}},
			values:  map[string]any{"id_card": "110101199001011234"},
			kind:    "required",
		},
		"必填字段填空串": {
			// id_card 在契约中为 NOT NULL：显式填空串同样视为缺失。
			configs: nil,
			values:  map[string]any{"id_card": "   "},
			kind:    "required",
		},
		"模板必填字段填空串": {
			configs: map[string]FieldConfig{"person_name": {FieldCode: "person_name", IsRequired: true}},
			values:  map[string]any{"id_card": "110101199001011234", "person_name": "   "},
			kind:    "required",
		},
		"可空字段填空串允许": {
			// 反例：可空且模板未要求必填 → 空串属于合法取值（用于清空字段）。
			configs: nil,
			values:  map[string]any{"id_card": "110101199001011234", "person_name": ""},
			kind:    "",
		},
		"整数非法": {
			configs: nil,
			values:  map[string]any{"id_card": "110101199001011234", "age": "三十"},
			kind:    "type_mismatch",
		},
		"日期非法": {
			configs: nil,
			values:  map[string]any{"id_card": "110101199001011234", "birth_date": "1990/01/01"},
			kind:    "type_mismatch",
		},
		"超长": {
			configs: nil,
			values:  map[string]any{"id_card": "110101199001011234", "person_name": "这是一个非常长的姓名超过十个字"},
			kind:    "too_long",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			issues := ValidateFillValues(fields(), tc.configs, tc.values)
			if tc.kind == "" {
				if len(issues) != 0 {
					t.Fatalf("期望通过，实际 %+v", issues)
				}
				return
			}
			if len(issues) == 0 {
				t.Fatalf("期望校验失败，实际通过（values=%v）", tc.values)
			}
			found := false
			for _, issue := range issues {
				if issue.Kind == tc.kind {
					found = true
				}
			}
			if !found {
				t.Fatalf("期望错误类别 %s，实际 %+v", tc.kind, issues)
			}
		})
	}
}

// TestValidateFillValuesAcceptsPhysicalColumn 验证允许用物理列名回填。
func TestValidateFillValuesAcceptsPhysicalColumn(t *testing.T) {
	issues := ValidateFillValues(fields(), nil, map[string]any{
		"id_card":     "110101199001011234",
		"person_name": "张三",
	})
	if len(issues) != 0 {
		t.Fatalf("物理列名回填应被接受: %+v", issues)
	}
}

// TestDetectStale 验证 stale 判定（03 §6.3 source_version）。
func TestDetectStale(t *testing.T) {
	cases := []struct {
		name     string
		expected string
		current  string
		exists   bool
		reason   StaleReason
	}{
		{"未变化", "1.0.0", "1.0.0", true, StaleNone},
		{"版本变化", "1.0.0", "1.1.0", true, StaleVersionChanged},
		{"记录缺失", "1.0.0", "", false, StaleRecordMissing},
		{"无期望版本", "", "1.0.0", true, StaleNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetectStale(tc.expected, tc.current, tc.exists); got != tc.reason {
				t.Fatalf("期望 %q，实际 %q", tc.reason, got)
			}
		})
	}
}

// TestSettleRecheck 验证复检结算口径（03 §6.4）。
func TestSettleRecheck(t *testing.T) {
	original := []IssueRef{
		{IssueID: 1, RuleVersionID: 10, AssetCode: "resident_archive", RecordID: 100},
		{IssueID: 2, RuleVersionID: 10, AssetCode: "resident_archive", RecordID: 101},
		{IssueID: 3, RuleVersionID: 11, AssetCode: "physical_exam", RecordID: 200},
	}
	// 复检后：记录 100 的问题消失（已修复），101 仍存在，新增 200 仍在。
	recheck := []IssueRef{
		{IssueID: 9, RuleVersionID: 10, AssetCode: "resident_archive", RecordID: 101},
		{IssueID: 10, RuleVersionID: 11, AssetCode: "physical_exam", RecordID: 200},
	}

	outcome := SettleRecheck(original, recheck)
	if len(outcome.Resolved) != 1 || outcome.Resolved[0] != 1 {
		t.Fatalf("应结算 1 条已解决（issue 1），实际 %v", outcome.Resolved)
	}
	if len(outcome.Remaining) != 2 {
		t.Fatalf("应剩 2 条未解决，实际 %v", outcome.Remaining)
	}
}

// TestSettleRecheckDuplicates 验证原始集合去重（同一身份只结算一次）。
func TestSettleRecheckDuplicates(t *testing.T) {
	original := []IssueRef{
		{IssueID: 1, RuleVersionID: 10, AssetCode: "a", RecordID: 1},
		{IssueID: 2, RuleVersionID: 10, AssetCode: "a", RecordID: 1},
	}
	outcome := SettleRecheck(original, nil)
	if len(outcome.Resolved) != 1 {
		t.Fatalf("重复身份应只结算一次，实际 %v", outcome.Resolved)
	}
}
