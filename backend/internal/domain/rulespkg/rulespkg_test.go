package rulespkg

import (
	"strings"
	"testing"
)

// sampleYAML 是合法规则包样例（两规则 + 一组 + 一模板 + 字段依赖）。
const sampleYAML = `format_version: "1.0"
package:
  name: 居民档案质控规则包-2024
  description: 导出自租户 1
  exported_by: admin
  exported_at: "2024-07-23T10:00:00+08:00"
templates:
  - ref: templates.RESIDENT_ARCHIVE_QC
    template_code: RESIDENT_ARCHIVE_QC
    template_name: 居民档案质控模板
    category: resident_archive
    assets:
      - {asset_code: resident_archive, asset_alias: resident_archive, required_for_run: true}
      - {asset_code: physical_exam, asset_alias: physical_exam, required_for_run: true}
    rules:
      - {ref: rules.REQ_NAME_NOT_EMPTY, order: 1}
      - {ref: groups.GRP_CONSISTENCY, order: 2}
rule_groups:
  - ref: groups.GRP_CONSISTENCY
    group_code: GRP_CONSISTENCY
    group_name: 档案一致性规则组
    logic_operator: AND
    rules:
      - {ref: rules.INSTITUTION_MISMATCH, order: 1}
rules:
  - ref: rules.REQ_NAME_NOT_EMPTY
    rule_code: REQ_NAME_NOT_EMPTY
    rule_name: 姓名非空
    rule_type: not_null
    severity: error
    category: completeness
    target_field_code: person_name
    error_message_template: 姓名为空
    score_deduction: 1.0
    remediation_strategy: fill_candidate
    rule_config: {}
  - ref: rules.INSTITUTION_MISMATCH
    rule_code: INSTITUTION_MISMATCH
    rule_name: 体检机构与档案机构不一致
    rule_type: custom_sql
    severity: error
    category: consistency
    target_field_code: exam_institution_name
    error_message_template: 体检机构与档案机构不一致
    sql_template: |
      SELECT p.id AS record_id, 'exam_institution_name' AS field_code
      FROM {{asset:physical_exam}} p
      LEFT JOIN {{asset:resident_archive}} r
        ON p.person_id_number = r.person_id_number
      WHERE p.exam_institution_name IS DISTINCT FROM r.registered_institution_name
`

// TestParseAndValidate 验证合法包解析通过并提取统计。
func TestParseAndValidate(t *testing.T) {
	pkg, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if pkg.FormatVersion != SupportedFormatVersion {
		t.Fatalf("format_version 不正确: %s", pkg.FormatVersion)
	}
	if len(pkg.Rules) != 2 || len(pkg.Templates) != 1 || len(pkg.RuleGroups) != 1 {
		t.Fatalf("包内对象数量不正确: rules=%d templates=%d groups=%d", len(pkg.Rules), len(pkg.Templates), len(pkg.RuleGroups))
	}
	if len(pkg.Templates[0].Assets) != 2 {
		t.Fatalf("模板资产绑定数量不正确: %d", len(pkg.Templates[0].Assets))
	}
}

// TestValidateStaticRules 验证静态校验（12 §5.2）。
func TestValidateStaticRules(t *testing.T) {
	cases := map[string]struct {
		yaml      string
		expectSub string
	}{
		"缺少 format_version": {
			yaml:      strings.Replace(sampleYAML, `format_version: "1.0"`, "", 1),
			expectSub: "缺少 format_version",
		},
		"不支持的格式版本": {
			yaml:      strings.Replace(sampleYAML, `format_version: "1.0"`, `format_version: "9.9"`, 1),
			expectSub: "不支持的 format_version",
		},
		"缺少包名": {
			yaml:      strings.Replace(sampleYAML, "name: 居民档案质控规则包-2024", "name: ''", 1),
			expectSub: "缺少 package.name",
		},
		"引用不存在的规则": {
			yaml:      strings.Replace(sampleYAML, "ref: rules.INSTITUTION_MISMATCH, order: 1", "ref: rules.NOT_EXIST, order: 1", 1),
			expectSub: "引用了不存在的规则 ref",
		},
		"模板引用不存在的 ref": {
			yaml:      strings.Replace(sampleYAML, "ref: groups.GRP_CONSISTENCY, order: 2", "ref: groups.NOT_EXIST, order: 2", 1),
			expectSub: "引用了不存在的 ref",
		},
		"规则组无成员": {
			yaml: `format_version: "1.0"
package: {name: 空组用例}
rules:
  - {ref: r1, rule_code: R1, rule_name: 规则, rule_type: not_null}
rule_groups:
  - {ref: g1, group_code: G1, group_name: 组, rules: []}
`,
			expectSub: "没有任何规则成员",
		},
		"custom_sql 缺模板": {
			yaml:      strings.Replace(sampleYAML, "sql_template: |", "sql_template_missing: |", 1),
			expectSub: "缺少 sql_template",
		},
		"模板未绑定资产": {
			yaml: `format_version: "1.0"
package: {name: 无资产用例}
rules:
  - {ref: r1, rule_code: R1, rule_name: 规则, rule_type: not_null}
templates:
  - {ref: t1, template_code: T1, template_name: 模板, assets: []}
`,
			expectSub: "未绑定任何资产",
		},
		"规则编码重复": {
			yaml:      strings.Replace(sampleYAML, "rule_code: INSTITUTION_MISMATCH", "rule_code: REQ_NAME_NOT_EMPTY", 1),
			expectSub: "规则编码重复",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil {
				t.Fatal("非法包应被拒绝")
			}
			if !strings.Contains(err.Error(), tc.expectSub) {
				t.Fatalf("错误信息应包含 %q，实际: %v", tc.expectSub, err)
			}
		})
	}
}

// TestExtractFieldDependencies 验证字段依赖提取与别名归集（12 §4.2 G6）。
func TestExtractFieldDependencies(t *testing.T) {
	pkg, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	dependencies := pkg.ExtractFieldDependencies()

	physicalExam := dependencies["physical_exam"]
	if len(physicalExam) == 0 {
		t.Fatalf("应提取 physical_exam 的字段依赖，实际 %+v", dependencies)
	}
	found := false
	for _, field := range physicalExam {
		if field == "exam_institution_name" {
			found = true
		}
	}
	if !found {
		t.Fatalf("physical_exam 依赖应含 exam_institution_name，实际 %v", physicalExam)
	}

	// 别名（宏里的 physical_exam）应归集到 asset_code，而不是别名键。
	if _, aliasKeyExists := dependencies["physical_exam_alias"]; aliasKeyExists {
		t.Fatal("不应出现别名键")
	}
	// target_field_code 也应被收录。
	if _, ok := dependencies["resident_archive"]; !ok {
		t.Fatalf("应包含 resident_archive 依赖（target_field_code/join 列）: %+v", dependencies)
	}
}

// TestAnalyzeConflicts 验证冲突分析三态（12 §5.4）。
func TestAnalyzeConflicts(t *testing.T) {
	pkg, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}

	// 目标租户：规则已存在、模板不存在 → rule 为 new_version、template 为 will_create。
	conflicts := pkg.AnalyzeConflicts(
		map[string]ExistingObject{"REQ_NAME_NOT_EMPTY": {Code: "REQ_NAME_NOT_EMPTY", Version: "1.0", Status: "published"}},
		map[string]ExistingObject{},
	)

	statusByKey := map[string]string{}
	for _, conflict := range conflicts {
		statusByKey[conflict.ObjectType+":"+conflict.Code] = conflict.Status
	}
	if statusByKey["rule:REQ_NAME_NOT_EMPTY"] != ConflictNewVersion {
		t.Fatalf("已存在规则应为 new_version，实际 %s", statusByKey["rule:REQ_NAME_NOT_EMPTY"])
	}
	if statusByKey["rule:INSTITUTION_MISMATCH"] != ConflictWillCreate {
		t.Fatalf("新规则应为 will_create，实际 %s", statusByKey["rule:INSTITUTION_MISMATCH"])
	}
	if statusByKey["template:RESIDENT_ARCHIVE_QC"] != ConflictWillCreate {
		t.Fatalf("新模板应为 will_create，实际 %s", statusByKey["template:RESIDENT_ARCHIVE_QC"])
	}

	// 全新建：全部 will_create。
	allNew := pkg.AnalyzeConflicts(nil, nil)
	for _, conflict := range allNew {
		if conflict.Status != ConflictWillCreate {
			t.Fatalf("全新建场景应为 will_create，实际 %+v", conflict)
		}
	}
}

// TestRenderRoundTrip 验证导出渲染可被再次解析（导入导出往返）。
func TestRenderRoundTrip(t *testing.T) {
	pkg, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	pkg.FieldDependencies = pkg.ExtractFieldDependencies()

	rendered, err := Render(pkg)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if !strings.Contains(string(rendered), "format_version") || !strings.Contains(string(rendered), "field_dependencies") {
		t.Fatalf("渲染结果缺少关键节:\n%s", string(rendered))
	}

	reparsed, err := Parse(rendered)
	if err != nil {
		t.Fatalf("往返解析失败: %v", err)
	}
	if len(reparsed.Rules) != len(pkg.Rules) || len(reparsed.Templates) != len(pkg.Templates) {
		t.Fatalf("往返对象数量不一致: rules=%d/%d templates=%d/%d",
			len(reparsed.Rules), len(pkg.Rules), len(reparsed.Templates), len(pkg.Templates))
	}
	if len(reparsed.FieldDependencies) == 0 {
		t.Fatal("往返后字段依赖丢失")
	}
	// sql_template 必须保留宏文本（不做编译）。
	if !strings.Contains(reparsed.Rules[1].SQLTemplate, "{{asset:physical_exam}}") {
		t.Fatalf("sql_template 宏文本未保留: %s", reparsed.Rules[1].SQLTemplate)
	}
}
