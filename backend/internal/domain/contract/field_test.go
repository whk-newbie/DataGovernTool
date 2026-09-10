package contract

import (
	"strings"
	"testing"
)

// mustField 构造规范化后的字段，测试内简化样板。
func mustField(t *testing.T, code, fieldType string, mutate ...func(*Field)) Field {
	t.Helper()
	field := Field{FieldCode: code, FieldType: fieldType, IsNullable: true, IsQCEnabled: true, IsExportable: true}
	for _, apply := range mutate {
		apply(&field)
	}
	normalized, err := field.Normalize()
	if err != nil {
		t.Fatalf("规范化字段 %s 失败: %v", code, err)
	}
	return normalized
}

// TestNormalizeRejectsUnsafeIdentifiers 验证标识符防护（17 §六：注入与保留字）。
func TestNormalizeRejectsUnsafeIdentifiers(t *testing.T) {
	cases := map[string]Field{
		"注入载荷":    {FieldCode: "a; DROP TABLE users", FieldType: TypeString},
		"引号载荷":    {FieldCode: "name", PhysicalColumnName: "name'--", FieldType: TypeString},
		"数字开头":    {FieldCode: "1st_field", FieldType: TypeString},
		"保留字":     {FieldCode: "order", FieldType: TypeString},
		"治理列冲突":   {FieldCode: "tenant_id", FieldType: TypeString},
		"超长标识符":   {FieldCode: strings.Repeat("a", MaxIdentifierLen+1), FieldType: TypeString},
		"未知类型":    {FieldCode: "ok_field", FieldType: "uuid"},
		"精度小数位越界": {FieldCode: "amount", FieldType: TypeFloat, PrecisionScale: "4,6"},
	}
	for name, field := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := field.Normalize(); err == nil {
				t.Fatalf("字段 %+v 期望被拒绝", field)
			}
		})
	}
}

// TestNormalizeNamingConventions 验证命名规范化（06 §十五 步骤 1）。
func TestNormalizeNamingConventions(t *testing.T) {
	cases := []struct {
		rawCode     string
		rawColumn   string
		expectedCol string
	}{
		{"Name", "", "name"},
		{"PersonName", "", "person_name"},
		{"first-name", "", "first_name"},
		{"birthDate", "Birth-Date", "birth_date"},
		{"HTTPServer", "", "httpserver"},
	}
	for _, tc := range cases {
		field := Field{FieldCode: tc.rawCode, PhysicalColumnName: tc.rawColumn, FieldType: TypeString}
		normalized, err := field.Normalize()
		if err != nil {
			t.Fatalf("规范化 %q 失败: %v", tc.rawCode, err)
		}
		if normalized.PhysicalColumnName != tc.expectedCol {
			t.Errorf("%q 期望列名 %s，实际 %s", tc.rawCode, tc.expectedCol, normalized.PhysicalColumnName)
		}
	}
}

// TestPGTypeMapping 验证 06 §3.2 类型映射表。
func TestPGTypeMapping(t *testing.T) {
	cases := []struct {
		field    Field
		expected string
	}{
		{Field{FieldType: TypeString, MaxLength: 64}, "VARCHAR(64)"},
		{Field{FieldType: TypeString}, "VARCHAR(255)"},
		{Field{FieldType: TypeText}, "TEXT"},
		{Field{FieldType: TypeInteger}, "INTEGER"},
		{Field{FieldType: TypeBigint}, "BIGINT"},
		{Field{FieldType: TypeFloat, PrecisionScale: "12,4"}, "NUMERIC(12,4)"},
		{Field{FieldType: TypeBoolean}, "BOOLEAN"},
		{Field{FieldType: TypeDate}, "DATE"},
		{Field{FieldType: TypeDatetime}, "TIMESTAMPTZ"},
		{Field{FieldType: TypeJSON}, "JSONB"},
	}
	for _, tc := range cases {
		actual, err := tc.field.PGType()
		if err != nil {
			t.Fatalf("PGType(%s) 失败: %v", tc.field.FieldType, err)
		}
		if actual != tc.expected {
			t.Errorf("%s 期望 %s，实际 %s", tc.field.FieldType, tc.expected, actual)
		}
	}
}

// TestSafeDefaultLiteral 验证默认值仅接受白名单字面量。
func TestSafeDefaultLiteral(t *testing.T) {
	valid := []struct{ value, fieldType, expected string }{
		{"active", TypeString, "'active'"},
		{"O'Brien", TypeString, "'O''Brien'"},
		{"0", TypeInteger, "0"},
		{"-12", TypeBigint, "-12"},
		{"1.50", TypeFloat, "1.50"},
		{"true", TypeBoolean, "true"},
		{"2024-01-01", TypeDate, "'2024-01-01'"},
		{`{"a":1}`, TypeJSON, `'{"a":1}'::jsonb`},
	}
	for _, tc := range valid {
		actual, err := SafeDefaultLiteral(tc.value, tc.fieldType)
		if err != nil {
			t.Fatalf("SafeDefaultLiteral(%q) 失败: %v", tc.value, err)
		}
		if actual != tc.expected {
			t.Errorf("默认值 %q 期望 %s，实际 %s", tc.value, tc.expected, actual)
		}
	}

	invalid := []struct{ value, fieldType string }{
		{"1; DROP TABLE users", TypeInteger},
		{"now()", TypeDatetime},
		{"not-a-bool", TypeBoolean},
		{"abc", TypeInteger},
		{"1.2.3", TypeFloat},
		{"x'; DELETE FROM users; --", TypeText},
		{"json", TypeJSON},
	}
	for _, tc := range invalid {
		if _, err := SafeDefaultLiteral(tc.value, tc.fieldType); err == nil {
			t.Errorf("默认值 %q（%s）期望被拒绝", tc.value, tc.fieldType)
		}
	}
}
