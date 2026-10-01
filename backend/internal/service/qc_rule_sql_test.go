// 内置规则 SQL 生成器的表驱动用例（05 §四；guard 口径见 qc_rule_sql.go 文件头）。
//
// 覆盖：
//   - 五类内置规则各自的违规判定与关键参数（not_null / field_regex / field_range / enum / uniqueness）
//   - **前提规则 guard**：六种触发运算符的生成物，以及"guard 不满足不参与判定"的 WHERE 组合方式
//   - 安全边界：字段名白名单（注入防护）、字符串值单引号转义、LIKE 通配符转义
package service

import (
	"strings"
	"testing"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
)

// ruleFor 构造测试规则（默认目标字段 person_name）。
func ruleFor(ruleType string, config map[string]any) entity.QcRuleVersion {
	return entity.QcRuleVersion{
		RuleCode:             "R_TEST",
		RuleType:             ruleType,
		TargetFieldCode:      "person_name",
		RuleConfig:           config,
		ErrorMessageTemplate: "命中",
	}
}

func TestBuildRuleSQLTableDriven(t *testing.T) {
	cases := []struct {
		name         string
		rule         entity.QcRuleVersion
		wantContains []string
		wantErr      string
	}{
		{
			name:         "not_null：空值判定（NULL 与空串都算空）",
			rule:         ruleFor("not_null", nil),
			wantContains: []string{"BTRIM", "IS NULL", "{{asset:any_asset}}"},
		},
		{
			name:         "not_null + negate：必须为空",
			rule:         ruleFor("not_null", map[string]any{"negate": true}),
			wantContains: []string{"IS NOT NULL"},
		},
		{
			name: "guard is_not_empty：前置条件与违规判定用 AND 组合（不满足不参与判定）",
			rule: ruleFor("not_null", map[string]any{
				"guard": map[string]any{"field": "id_card_no", "operator": "is_not_empty"},
			}),
			wantContains: []string{"id_card_no", "AND", "person_name"},
		},
		{
			name: "guard contains：多值 OR",
			rule: ruleFor("not_null", map[string]any{
				"guard": map[string]any{"field": "disability_type", "operator": "contains",
					"values": []any{"肢体", "听力"}},
			}),
			wantContains: []string{"LIKE '%肢体%'", "OR", "LIKE '%听力%'"},
		},
		{
			name: "guard not_contains：多值 AND",
			rule: ruleFor("not_null", map[string]any{
				"guard": map[string]any{"field": "status", "operator": "not_contains",
					"values": []any{"已注销", "死亡"}},
			}),
			wantContains: []string{"NOT LIKE '%已注销%'", "AND", "NOT LIKE '%死亡%'"},
		},
		{
			name: "guard eq：等值触发",
			rule: ruleFor("not_null", map[string]any{
				"guard": map[string]any{"field": "cert_type", "operator": "eq", "values": []any{"身份证"}},
			}),
			wantContains: []string{"cert_type AS TEXT) = '身份证'"},
		},
		{
			name: "guard 非法运算符：明确拒绝",
			rule: ruleFor("not_null", map[string]any{
				"guard": map[string]any{"field": "cert_type", "operator": "startswith", "values": []any{"x"}},
			}),
			wantErr: "guard.operator 非法",
		},
		{
			name: "guard 缺少触发字段：明确拒绝",
			rule: ruleFor("not_null", map[string]any{
				"guard": map[string]any{"operator": "is_empty"},
			}),
			wantErr: "guard 缺少 field",
		},
		{
			name: "guard 字符串值含单引号：转义后不破坏 SQL",
			rule: ruleFor("not_null", map[string]any{
				"guard": map[string]any{"field": "remark", "operator": "eq", "values": []any{"O'Brien"}},
			}),
			wantContains: []string{"'O''Brien'"},
		},
		{
			name:         "field_regex：正则匹配且默认不允许为空",
			rule:         ruleFor("field_regex", map[string]any{"pattern": "^[0-9]{18}$"}),
			wantContains: []string{"~ '[0-9]{18}$'"},
		},
		{
			name:    "field_regex 缺 pattern：明确拒绝",
			rule:    ruleFor("field_regex", map[string]any{}),
			wantErr: "缺少 rule_config.pattern",
		},
		{
			name:         "field_range：上下界判定",
			rule:         ruleFor("field_range", map[string]any{"min": "0", "max": "150"}),
			wantContains: []string{"< 0", "> 150", "OR"},
		},
		{
			name:    "field_range 非数值：拒绝（避免生成坏 SQL）",
			rule:    ruleFor("field_range", map[string]any{"min": "abc"}),
			wantErr: "min 非法",
		},
		{
			name:         "enum allowed_values：NOT IN",
			rule:         ruleFor("enum", map[string]any{"allowed_values": []any{"男", "女"}}),
			wantContains: []string{"NOT IN ('男', '女')"},
		},
		{
			name:         "enum forbidden_values：IN",
			rule:         ruleFor("enum", map[string]any{"forbidden_values": []any{"未知"}}),
			wantContains: []string{"IN ('未知')"},
		},
		{
			name:         "uniqueness：同值计数 > 1",
			rule:         ruleFor("uniqueness", nil),
			wantContains: []string{"GROUP BY person_name HAVING COUNT(*) > 1"},
		},
		{
			name: "字段名注入尝试：被标识符白名单拒绝",
			rule: entity.QcRuleVersion{
				RuleCode: "R_BAD", RuleType: "not_null",
				TargetFieldCode: "person_name; DROP TABLE users",
			},
			wantErr: "不是合法标识符",
		},
		{
			name:         "custom_sql：原样返回模板",
			rule:         entity.QcRuleVersion{RuleCode: "R_SQL", RuleType: "custom_sql", RuleConfig: map[string]any{"sql_template": "SELECT 1 AS record_id, 'f' AS field_code, 'v' AS field_value, 'm' AS row_msg"}},
			wantContains: []string{"SELECT 1 AS record_id"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sql, err := buildRuleSQL(tc.rule)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("应报错（%s），实际成功：%s", tc.wantErr, sql)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("错误应包含 %q，实际 %q", tc.wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("不应报错，实际: %v", err)
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(sql, want) {
					t.Fatalf("生成 SQL 应包含 %q\n实际：%s", want, sql)
				}
			}
			// 统一投影：执行层按这四列读取，缺一不可。
			for _, column := range []string{"record_id", "field_code", "field_value", "row_msg"} {
				if !strings.Contains(sql, column) {
					t.Fatalf("生成 SQL 缺少投影列 %s：%s", column, sql)
				}
			}
		})
	}
}

// TestRuleGuardSQLForDenominator 校验分母口径与判定口径使用**同一份** guard 表达式。
//
// 分母统计若与判定条件不一致，会出现"分子分母口径不同"的隐性错误（比报错更难发现），
// 故这里显式断言两者的一致性。
func TestRuleGuardSQLForDenominator(t *testing.T) {
	withGuard := ruleFor("not_null", map[string]any{
		"guard": map[string]any{"field": "id_card_no", "operator": "is_not_empty"},
	})
	guardSQL, err := ruleGuardSQL(withGuard)
	if err != nil {
		t.Fatalf("生成 guard 表达式失败: %v", err)
	}
	if guardSQL == "" {
		t.Fatal("配了 guard 的规则应返回非空表达式")
	}

	ruleSQLText, err := buildRuleSQL(withGuard)
	if err != nil {
		t.Fatalf("生成规则 SQL 失败: %v", err)
	}
	if !strings.Contains(ruleSQLText, guardSQL) {
		t.Fatalf("判定 SQL 应包含与分母相同的 guard 表达式\n判定：%s\n分母：%s", ruleSQLText, guardSQL)
	}

	withoutGuard := ruleFor("not_null", nil)
	empty, err := ruleGuardSQL(withoutGuard)
	if err != nil {
		t.Fatalf("无 guard 规则不应报错: %v", err)
	}
	if empty != "" {
		t.Fatalf("无 guard 规则应返回空表达式，实际 %q", empty)
	}
}
