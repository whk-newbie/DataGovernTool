package compiler

import (
	"strings"
	"testing"
)

// testScope 构造测试执行范围（两个资产别名 + 机构画像）。
func testScope() *QcExecutionScope {
	return &QcExecutionScope{
		TenantID:          1,
		CaptureBatchID:    7,
		QcRunID:           88,
		AllowedOrgUnitIDs: []int64{2, 5},
		AssetAliasMap: map[string]string{
			"physical_exam":    "capture_physical_exam",
			"resident_archive": "capture_resident_archive",
		},
		InstitutionProfile: map[string]any{"institution_name": "演示体检中心"},
		MaxIssues:          500,
	}
}

// TestCompileGoldenSQL 验证 05 §3.5 的 golden SQL：宏展开 + 范围 CTE + 参数绑定。
func TestCompileGoldenSQL(t *testing.T) {
	template := `SELECT p.id AS row_key, '体检机构与档案机构不一致' AS row_msg
FROM {{asset:physical_exam}} p
LEFT JOIN {{asset:resident_archive}} r
  ON p.person_id_number = r.person_id_number
WHERE p.exam_institution_name != ${context.institution_name}`

	compiler := NewCompiler()
	result, err := compiler.Compile(CompileRequest{SQLTemplate: template, Scope: testScope()})
	if err != nil {
		t.Fatalf("编译失败: %v", err)
	}

	// 范围 CTE：每个资产一个，租户/批次/机构全部以参数注入。
	expectations := []string{
		"WITH",
		`"physical_exam" AS (`,
		`"resident_archive" AS (`,
		"SELECT * FROM \"capture_physical_exam\"",
		"WHERE tenant_id = $1",
		"AND capture_batch_id = $2",
		"AND org_unit_id = ANY($3)",
		// 正文中的宏已替换为 CTE 名。
		"FROM \"physical_exam\" p",
		"LEFT JOIN \"resident_archive\" r",
		// 上下文变量以参数绑定（第 4 个参数）。
		"!= $4",
		// 未写 LIMIT 时注入采样上限（第 5 个参数）。
		"LIMIT $5",
	}
	for _, expected := range expectations {
		if !strings.Contains(result.FinalSQL, expected) {
			t.Errorf("编译结果缺少 %q\n实际 SQL:\n%s", expected, result.FinalSQL)
		}
	}

	// 参数绑定：$1 租户、$2 批次、$3 机构清单、$4 上下文值、$5 采样上限。
	if len(result.BoundParameters) != 5 {
		t.Fatalf("参数数量期望 5，实际 %d（%v）", len(result.BoundParameters), result.BoundParameters)
	}
	if result.BoundParameters[0] != int64(1) || result.BoundParameters[1] != int64(7) {
		t.Fatalf("租户/批次参数不正确: %v", result.BoundParameters[:2])
	}
	orgIDs, ok := result.BoundParameters[2].([]int64)
	if !ok || len(orgIDs) != 2 {
		t.Fatalf("机构清单参数不正确: %v", result.BoundParameters[2])
	}
	if result.BoundParameters[3] != "演示体检中心" {
		t.Fatalf("上下文参数不正确: %v", result.BoundParameters[3])
	}

	// 引用资产与上下文变量清单（供审计与字段依赖）。
	if len(result.ReferencedAssets) != 2 || result.UsedMacros[0] != "{{asset:physical_exam}}" {
		t.Fatalf("资产清单不正确: %v / %v", result.ReferencedAssets, result.UsedMacros)
	}
	if len(result.UsedContextVars) != 1 || result.UsedContextVars[0] != "institution_name" {
		t.Fatalf("上下文变量清单不正确: %v", result.UsedContextVars)
	}
	if result.HasLimit {
		t.Fatal("模板未写 LIMIT，HasLimit 应为 false")
	}
	if result.EstimatedRows <= 0 || result.EstimatedTimeMs <= 0 {
		t.Fatalf("复杂度估算不合理: rows=%d ms=%d", result.EstimatedRows, result.EstimatedTimeMs)
	}
}

// TestCompileKeepsUserLimit 验证用户显式 LIMIT 时不重复注入。
func TestCompileKeepsUserLimit(t *testing.T) {
	template := `SELECT * FROM {{asset:physical_exam}} LIMIT 10`
	result, err := NewCompiler().Compile(CompileRequest{SQLTemplate: template, Scope: testScope()})
	if err != nil {
		t.Fatalf("编译失败: %v", err)
	}
	if !result.HasLimit {
		t.Fatal("应识别到用户 LIMIT")
	}
	if strings.Count(result.FinalSQL, "LIMIT") != 1 {
		t.Fatalf("不应重复注入 LIMIT:\n%s", result.FinalSQL)
	}
}

// TestCompileRejectsUndeclaredAsset 验证未绑定别名被拒绝（05 §3.3 第 4 条）。
func TestCompileRejectsUndeclaredAsset(t *testing.T) {
	template := `SELECT * FROM {{asset:unknown_asset}}`
	_, err := NewCompiler().Compile(CompileRequest{SQLTemplate: template, Scope: testScope()})
	if err == nil {
		t.Fatal("未声明的资产别名应被拒绝")
	}
	if !strings.Contains(err.Error(), "资产别名未在模板绑定中声明") {
		t.Fatalf("错误信息不正确: %v", err)
	}
}

// TestCompileRejectsMissingContextVar 验证缺失上下文变量被拒绝（不拼空串）。
func TestCompileRejectsMissingContextVar(t *testing.T) {
	template := `SELECT * FROM {{asset:physical_exam}} WHERE a = ${context.unknown_key}`
	_, err := NewCompiler().Compile(CompileRequest{SQLTemplate: template, Scope: testScope()})
	if err == nil {
		t.Fatal("缺失上下文变量应被拒绝")
	}
	if !strings.Contains(err.Error(), "缺少变量") {
		t.Fatalf("错误信息不正确: %v", err)
	}
}

// TestCompileEmptyOrgScopeDenies 验证机构范围为空时以空数组绑定（缺省拒绝语义）。
func TestCompileEmptyOrgScopeDenies(t *testing.T) {
	scope := testScope()
	scope.AllowedOrgUnitIDs = nil

	result, err := NewCompiler().Compile(CompileRequest{
		SQLTemplate: `SELECT * FROM {{asset:physical_exam}}`,
		Scope:       scope,
	})
	if err != nil {
		t.Fatalf("编译失败: %v", err)
	}
	orgIDs, ok := result.BoundParameters[2].([]int64)
	if !ok {
		t.Fatalf("机构参数应为 []int64，实际 %T", result.BoundParameters[2])
	}
	if len(orgIDs) != 0 {
		t.Fatalf("机构范围应为空数组（ANY(空)=false），实际 %v", orgIDs)
	}
}

// TestSecurityNegativeCases 验证 7 层安全的语法层/资产层/注入层正反用例（05 §3.3/§3.6/§八）。
func TestSecurityNegativeCases(t *testing.T) {
	compiler := NewCompiler()
	scope := testScope()

	cases := map[string]struct {
		sql       string
		expectSub string
	}{
		"DELETE 语句": {
			sql:       `DELETE FROM capture_resident_archive WHERE id = 1`,
			expectSub: "只允许 SELECT",
		},
		"多语句注入": {
			sql:       `SELECT * FROM {{asset:physical_exam}}; DROP TABLE capture_physical_exam`,
			expectSub: "只允许单条语句",
		},
		"INSERT 注入": {
			sql:       `SELECT * FROM {{asset:physical_exam}} WHERE 1=1; INSERT INTO users VALUES (1)`,
			expectSub: "只允许单条语句",
		},
		"物理表名直引": {
			sql:       `SELECT * FROM capture_resident_archive`,
			expectSub: "禁止直接引用表名",
		},
		"schema 限定名": {
			sql:       `SELECT * FROM public.capture_resident_archive`,
			expectSub: "禁止",
		},
		"系统目录探测": {
			// 子查询数据源被禁（必须走资产宏），因此在此层即被拦截。
			sql:       `SELECT * FROM {{asset:physical_exam}} WHERE name IN (SELECT usename FROM pg_catalog.pg_user)`,
			expectSub: "禁止直接引用表名",
		},
		"危险函数 pg_sleep": {
			sql:       `SELECT pg_sleep(10) FROM {{asset:physical_exam}}`,
			expectSub: "禁止使用危险函数",
		},
		"危险函数 pg_read_file": {
			sql:       `SELECT pg_read_file('/etc/passwd') FROM {{asset:physical_exam}}`,
			expectSub: "禁止使用危险函数",
		},
		"非白名单函数": {
			sql:       `SELECT dblink('x') FROM {{asset:physical_exam}}`,
			expectSub: "禁止使用危险函数",
		},
		"未知函数": {
			sql:       `SELECT my_udf(1) FROM {{asset:physical_exam}}`,
			expectSub: "函数不在白名单内",
		},
		"块注释混淆": {
			sql:       `SELECT * FROM {{asset:physical_exam}} /* 混淆 */ WHERE 1=1`,
			expectSub: "块注释",
		},
		"递归 CTE": {
			sql:       `WITH RECURSIVE t AS (SELECT 1) SELECT * FROM {{asset:physical_exam}}`,
			expectSub: "递归 CTE",
		},
		"动态 SQL": {
			sql:       `SELECT * FROM {{asset:physical_exam}} WHERE x = (SELECT EXECUTE 'x')`,
			expectSub: "禁止使用",
		},
		"FROM 子查询": {
			sql:       `SELECT * FROM (SELECT * FROM capture_resident_archive) t`,
			expectSub: "禁止",
		},
		"空 SQL": {
			sql:       `   `,
			expectSub: "空",
		},
		"非法宏": {
			sql:       `SELECT * FROM {{table:physical_exam}}`,
			expectSub: "仅支持 {{asset:alias}}",
		},
		"宏别名注入": {
			sql:       `SELECT * FROM {{asset:physical_exam; DROP TABLE x}}`,
			expectSub: "别名非法",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := compiler.Compile(CompileRequest{SQLTemplate: tc.sql, Scope: scope})
			if err == nil {
				t.Fatalf("危险 SQL 应被拒绝：%s", tc.sql)
			}
			if !strings.Contains(err.Error(), tc.expectSub) {
				t.Fatalf("错误信息应包含 %q，实际: %v", tc.expectSub, err)
			}
		})
	}
}

// TestSecurityPositiveCases 验证合法写法通过（含 WITH）、函数白名单与别名限定列。
func TestSecurityPositiveCases(t *testing.T) {
	compiler := NewCompiler()
	scope := testScope()

	valid := []string{
		`SELECT p.id FROM {{asset:physical_exam}} p`,
		`SELECT COUNT(*) AS total FROM {{asset:physical_exam}}`,
		`SELECT UPPER(p.person_name) FROM {{asset:physical_exam}} p WHERE p.age > 0`,
		`SELECT COALESCE(p.a, 'x') FROM {{asset:physical_exam}} p GROUP BY p.a HAVING COUNT(*) > 1`,
		`SELECT * FROM {{asset:physical_exam}} p JOIN {{asset:resident_archive}} r ON p.id = r.id`,
		`SELECT CAST(p.age AS INTEGER) FROM {{asset:physical_exam}} p`,
		`SELECT p.id FROM {{asset:physical_exam}} p LIMIT 10`,
		"-- 行注释允许\nSELECT p.id FROM {{asset:physical_exam}} p",
	}
	for _, sql := range valid {
		if _, err := compiler.Compile(CompileRequest{SQLTemplate: sql, Scope: scope}); err != nil {
			t.Errorf("合法 SQL 被拒绝: %s\n错误: %v", sql, err)
		}
	}
}

// TestValidateAndEstimate 验证 Validate/EstimateComplexity 接口（05 §2.1）。
func TestValidateAndEstimate(t *testing.T) {
	compiler := NewCompiler()

	referenced, err := compiler.Validate(`SELECT * FROM {{asset:physical_exam}}`, map[string]struct{}{"physical_exam": {}})
	if err != nil {
		t.Fatalf("校验失败: %v", err)
	}
	if len(referenced) != 1 || referenced[0] != "physical_exam" {
		t.Fatalf("引用资产识别不正确: %v", referenced)
	}

	rows, milliseconds, err := compiler.EstimateComplexity(
		`SELECT COUNT(*) FROM {{asset:physical_exam}} p JOIN {{asset:resident_archive}} r ON p.id = r.id`)
	if err != nil {
		t.Fatalf("复杂度估算失败: %v", err)
	}
	if rows <= 0 || milliseconds <= 0 {
		t.Fatalf("复杂度估算不合理: rows=%d ms=%d", rows, milliseconds)
	}
}

// TestLexerTokenTypes 验证词法分析识别宏/上下文变量/字符串/参数（05 §3.1）。
func TestLexerTokenTypes(t *testing.T) {
	input := `SELECT '文本' AS a FROM {{asset:t}} WHERE x = ${context.k} AND y = $1 LIMIT 5`
	tokens, err := NewLexer(input).Tokenize()
	if err != nil {
		t.Fatalf("词法分析失败: %v", err)
	}

	counts := map[TokenType]int{}
	for _, token := range tokens {
		counts[token.Type]++
	}
	if counts[TokenMacro] != 1 || counts[TokenContextVar] != 1 || counts[TokenString] != 1 || counts[TokenParameter] != 1 {
		t.Fatalf("词法单元计数不正确: %v", counts)
	}
	if tokens[len(tokens)-1].Type != TokenEOF {
		t.Fatal("最后一个单元应为 EOF")
	}
}
