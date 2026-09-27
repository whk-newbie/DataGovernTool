package rulespkg

import (
	"reflect"
	"strings"
	"testing"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/xlsx"
)

// TestRenderXLSXRoundTrip 验证 YAML 样例包 → XLSX → 内部模型 的往返：
// 编码、组内顺序、模板成员顺序、资产绑定、分值与 rule_config 全部保持一致（12 §3.3 同一内部模型）。
func TestRenderXLSXRoundTrip(t *testing.T) {
	original, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("解析样例 YAML 失败: %v", err)
	}

	data, err := RenderXLSX(original)
	if err != nil {
		t.Fatalf("渲染 XLSX 失败: %v", err)
	}
	restored, err := ParseXLSX(data)
	if err != nil {
		t.Fatalf("解析 XLSX 失败: %v", err)
	}

	if restored.FormatVersion != SupportedFormatVersion {
		t.Errorf("format_version = %q", restored.FormatVersion)
	}
	if restored.Package.Name != original.Package.Name || restored.Package.ExportedBy != original.Package.ExportedBy {
		t.Errorf("包头丢失: %+v", restored.Package)
	}
	if len(restored.Rules) != len(original.Rules) {
		t.Fatalf("规则数 = %d，期望 %d", len(restored.Rules), len(original.Rules))
	}

	originalRules := map[string]RuleExport{}
	for _, rule := range original.Rules {
		originalRules[rule.RuleCode] = rule
	}
	for _, rule := range restored.Rules {
		// XLSX 无 ref 列：ref 必须等于编码（跨表引用靠编码承载）。
		if rule.Ref != rule.RuleCode {
			t.Errorf("规则 %s 的 ref = %q，期望等于编码", rule.RuleCode, rule.Ref)
		}
		expect, ok := originalRules[rule.RuleCode]
		if !ok {
			t.Fatalf("出现未预期的规则：%s", rule.RuleCode)
		}
		if rule.RuleName != expect.RuleName || rule.RuleType != expect.RuleType ||
			rule.Severity != expect.Severity || rule.TargetFieldCode != expect.TargetFieldCode ||
			rule.SQLTemplate != expect.SQLTemplate || rule.ScoreDeduction != expect.ScoreDeduction {
			t.Errorf("规则 %s 字段不一致:\n得到 %+v\n期望 %+v", rule.RuleCode, rule, expect)
		}
		if !reflect.DeepEqual(rule.RuleConfig, expect.RuleConfig) {
			t.Errorf("规则 %s 的 rule_config 不一致: %v vs %v", rule.RuleCode, rule.RuleConfig, expect.RuleConfig)
		}
	}

	// 模板成员顺序是语义（执行顺序），必须逐位保持：规则在前、组在后。
	if len(restored.Templates) != 1 {
		t.Fatalf("模板数 = %d，期望 1", len(restored.Templates))
	}
	members := refCodes(restored.Templates[0].Rules)
	if want := []string{"REQ_NAME_NOT_EMPTY", "GRP_CONSISTENCY"}; !reflect.DeepEqual(members, want) {
		t.Errorf("模板成员顺序 = %v，期望 %v", members, want)
	}
	if len(restored.Templates[0].Assets) != 2 ||
		restored.Templates[0].Assets[0].AssetCode != "resident_archive" ||
		!restored.Templates[0].Assets[0].RequiredForRun {
		t.Errorf("模板资产绑定丢失: %+v", restored.Templates[0].Assets)
	}

	if len(restored.RuleGroups) != 1 {
		t.Fatalf("规则组数 = %d，期望 1", len(restored.RuleGroups))
	}
	group := restored.RuleGroups[0]
	if group.GroupCode != "GRP_CONSISTENCY" || group.LogicOperator != "AND" {
		t.Errorf("规则组字段不一致: %+v", group)
	}
	if members := refCodes(group.RuleRefs); !reflect.DeepEqual(members, []string{"INSTITUTION_MISMATCH"}) {
		t.Errorf("规则组成员 = %v", members)
	}

	// 字段依赖：由导出侧自动提取，导入后应能还原为同一份（顺序已排序）。
	if len(restored.FieldDependencies) == 0 {
		t.Fatalf("field_dependencies 表未还原")
	}
	for assetCode, fields := range original.FieldDependencies {
		if !reflect.DeepEqual(restored.FieldDependencies[assetCode], fields) {
			t.Errorf("资产 %s 字段依赖 = %v，期望 %v", assetCode, restored.FieldDependencies[assetCode], fields)
		}
	}
}

// TestRenderXLSXDeterministic 验证同一份数据（含乱序输入）导出的字节完全一致——便于人工比对与存档。
func TestRenderXLSXDeterministic(t *testing.T) {
	pkg, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("解析样例 YAML 失败: %v", err)
	}
	shuffled := &RulesPackage{
		FormatVersion: pkg.FormatVersion,
		Package:       pkg.Package,
		Templates:     append([]TemplateExport(nil), pkg.Templates...),
		RuleGroups:    append([]RuleGroupExport(nil), pkg.RuleGroups...),
		Rules:         []RuleExport{pkg.Rules[1], pkg.Rules[0]}, // 故意倒序
	}
	first, err := RenderXLSX(pkg)
	if err != nil {
		t.Fatalf("首次渲染失败: %v", err)
	}
	second, err := RenderXLSX(shuffled)
	if err != nil {
		t.Fatalf("二次渲染失败: %v", err)
	}
	if string(first) != string(second) {
		t.Errorf("相同数据两次导出字节不一致（行序未稳定排序）")
	}
}

// TestParseXLSXBusinessEditing 模拟业务人员在 Excel 中修改后回传：
// 调整分值、改规则名、组内成员调序、资产用简写字符串、字段依赖用手填逗号分隔。
func TestParseXLSXBusinessEditing(t *testing.T) {
	pkg, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("解析样例 YAML 失败: %v", err)
	}
	data, err := RenderXLSX(pkg)
	if err != nil {
		t.Fatalf("渲染 XLSX 失败: %v", err)
	}
	tables, err := xlsx.Read(data)
	if err != nil {
		t.Fatalf("读取导出的 XLSX 失败: %v", err)
	}

	edited := make([]xlsx.Sheet, 0, len(tables))
	for _, table := range tables {
		sheet := xlsx.Sheet{Name: table.Name, Header: table.Header}
		for _, row := range table.Rows {
			cells := make([]xlsx.Cell, 0, len(row))
			for _, value := range row {
				cells = append(cells, xlsx.Text(value))
			}
			sheet.Rows = append(sheet.Rows, cells)
		}
		edited = append(edited, sheet)
	}

	for index := range edited {
		switch edited[index].Name {
		case SheetRules:
			for rowIndex, row := range edited[index].Rows {
				code := edited[index].CellText(row, "rule_code")
				if code == "REQ_NAME_NOT_EMPTY" {
					// 业务人员把分值改成 2.5，并把规则名补上括号说明。
					edited[index].SetCell(rowIndex, "score_deduction", xlsx.Num(2.5))
					edited[index].SetText(rowIndex, "rule_name", "姓名非空（必填）")
				}
				if code == "INSTITUTION_MISMATCH" {
					edited[index].SetText(rowIndex, "rule_config", `{"tolerance":0.5,"ignore_case":true}`)
				}
			}
		case SheetRuleGroups:
			// 组内成员改成"编码有序列表"的手填写法（逗号分隔），验证容错解析。
			for rowIndex := range edited[index].Rows {
				edited[index].SetText(rowIndex, "rules", "INSTITUTION_MISMATCH")
			}
		case SheetTemplates:
			for rowIndex := range edited[index].Rows {
				// 资产绑定改为简写字符串形式。
				edited[index].SetText(rowIndex, "assets", `["resident_archive","physical_exam"]`)
				// 模板成员顺序调换：组在前、规则在后。
				edited[index].SetText(rowIndex, "rules", `["GRP_CONSISTENCY","REQ_NAME_NOT_EMPTY"]`)
			}
		case SheetFieldDependencies:
			for rowIndex := range edited[index].Rows {
				// 手填写法：顿号分隔（非 JSON）。
				edited[index].SetText(rowIndex, "required_fields", "person_name、person_id_number")
			}
		}
	}

	editedData, err := xlsx.Write(edited)
	if err != nil {
		t.Fatalf("重建 XLSX 失败: %v", err)
	}
	restored, err := ParseXLSX(editedData)
	if err != nil {
		t.Fatalf("解析人工修改后的 XLSX 失败: %v", err)
	}

	rules := map[string]RuleExport{}
	for _, rule := range restored.Rules {
		rules[rule.RuleCode] = rule
	}
	if rules["REQ_NAME_NOT_EMPTY"].ScoreDeduction != 2.5 {
		t.Errorf("修改后的分值未生效: %v", rules["REQ_NAME_NOT_EMPTY"].ScoreDeduction)
	}
	if rules["REQ_NAME_NOT_EMPTY"].RuleName != "姓名非空（必填）" {
		t.Errorf("修改后的规则名未生效: %q", rules["REQ_NAME_NOT_EMPTY"].RuleName)
	}
	if config := rules["INSTITUTION_MISMATCH"].RuleConfig; config["tolerance"] != 0.5 || config["ignore_case"] != true {
		t.Errorf("rule_config JSON 解析错误: %v", config)
	}
	// 模板成员顺序按修改后的顺序（组在前）。
	if members := refCodes(restored.Templates[0].Rules); !reflect.DeepEqual(members,
		[]string{"GRP_CONSISTENCY", "REQ_NAME_NOT_EMPTY"}) {
		t.Errorf("模板成员顺序 = %v，期望按修改后的顺序", members)
	}
	// 简写资产字符串：别名默认同编码。
	if assets := restored.Templates[0].Assets; len(assets) != 2 || assets[1].AssetAlias != "physical_exam" {
		t.Errorf("简写资产解析错误: %+v", assets)
	}
	if fields := restored.FieldDependencies["resident_archive"]; !reflect.DeepEqual(fields,
		[]string{"person_id_number", "person_name"}) {
		t.Errorf("手填字段依赖解析错误: %v", fields)
	}
}

// TestParseXLSXErrors 覆盖白名单与逐行校验的错误路径（错误信息需可定位、可操作）。
func TestParseXLSXErrors(t *testing.T) {
	valid := validXLSXSheets()

	cases := []struct {
		name   string
		sheets []xlsx.Sheet
		want   string
	}{
		{
			name: "未知工作表",
			sheets: append(cloneSheets(valid),
				xlsx.Sheet{Name: "extra", Header: []string{"a"}, Rows: [][]xlsx.Cell{{xlsx.Text("1")}}}),
			want: "未知工作表",
		},
		{
			name:   "缺少必需工作表",
			sheets: []xlsx.Sheet{valid[0], valid[3]}, // 只有 package/rules 之外的裁剪由下方构造
			want:   "缺少必需工作表",
		},
		{
			name:   "未知列",
			sheets: replaceSheet(valid, xlsx.Sheet{Name: SheetRules, Header: []string{"rule_code", "rule_name", "rule_type", "自造列"}, Rows: [][]xlsx.Cell{{xlsx.Text("R1"), xlsx.Text("规则"), xlsx.Text("not_null"), xlsx.Text("x")}}}),
			want:   "含未知列",
		},
		{
			name:   "缺少必需列",
			sheets: replaceSheet(valid, xlsx.Sheet{Name: SheetRules, Header: []string{"rule_code", "rule_name"}, Rows: [][]xlsx.Cell{{xlsx.Text("R1"), xlsx.Text("规则")}}}),
			want:   "缺少必需列",
		},
		{
			name:   "rule_config 非法 JSON",
			sheets: replaceSheet(valid, xlsx.Sheet{Name: SheetRules, Header: []string{"rule_code", "rule_name", "rule_type", "rule_config"}, Rows: [][]xlsx.Cell{{xlsx.Text("R1"), xlsx.Text("规则"), xlsx.Text("not_null"), xlsx.Text("{不是 JSON}")}}}),
			want:   "rule_config 不是合法 JSON 对象",
		},
		{
			name:   "分值非数字",
			sheets: replaceSheet(valid, xlsx.Sheet{Name: SheetRules, Header: []string{"rule_code", "rule_name", "rule_type", "score_deduction"}, Rows: [][]xlsx.Cell{{xlsx.Text("R1"), xlsx.Text("规则"), xlsx.Text("not_null"), xlsx.Text("一分")}}}),
			want:   "score_deduction 不是数字",
		},
		{
			name:   "模板引用了不存在的规则",
			sheets: replaceSheet(valid, xlsx.Sheet{Name: SheetTemplates, Header: []string{"template_code", "template_name", "assets", "rules"}, Rows: [][]xlsx.Cell{{xlsx.Text("T1"), xlsx.Text("模板"), xlsx.Text(`["A1"]`), xlsx.Text(`["NOT_EXIST"]`)}}}),
			want:   "引用了不存在的 ref",
		},
		{
			name: "缺少包名",
			sheets: replaceSheet(valid, xlsx.Sheet{Name: SheetPackage, Header: []string{"name", "description"},
				Rows: [][]xlsx.Cell{{xlsx.Text(""), xlsx.Text("只有描述没填包名")}}}),
			want: "缺少 package.name",
		},
		{
			name: "包头整行为空",
			sheets: replaceSheet(valid, xlsx.Sheet{Name: SheetPackage, Header: []string{"name", "description"},
				Rows: [][]xlsx.Cell{{xlsx.Text(""), xlsx.Text("")}}}),
			want: "没有数据行",
		},
		{
			name:   "不支持的格式版本",
			sheets: replaceSheet(valid, xlsx.Sheet{Name: SheetPackage, Header: []string{"format_version", "name"}, Rows: [][]xlsx.Cell{{xlsx.Text("9.9"), xlsx.Text("包")}}}),
			want:   "不支持的 format_version",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			sheets := testCase.sheets
			if testCase.name == "缺少必需工作表" {
				sheets = []xlsx.Sheet{valid[0]} // 仅 package：缺 rules
			}
			data, err := xlsx.Write(sheets)
			if err != nil {
				t.Fatalf("构造夹具失败: %v", err)
			}
			_, err = ParseXLSX(data)
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("err = %v，期望包含 %q", err, testCase.want)
			}
		})
	}
}

// TestParseXLSXRejectsBrokenArchive 覆盖非 XLSX 输入。
func TestParseXLSXRejectsBrokenArchive(t *testing.T) {
	if _, err := ParseXLSX([]byte("format_version: '1.0'")); err == nil ||
		!strings.Contains(err.Error(), "解析 XLSX 规则包失败") {
		t.Fatalf("非 XLSX 输入未被拒绝: %v", err)
	}
}

// validXLSXSheets 返回一份可通过校验的最小工作表集合（package/templates/rule_groups/rules）。
func validXLSXSheets() []xlsx.Sheet {
	return []xlsx.Sheet{
		{Name: SheetPackage, Header: []string{"format_version", "name"},
			Rows: [][]xlsx.Cell{{xlsx.Text("1.0"), xlsx.Text("最小包")}}},
		{Name: SheetTemplates, Header: []string{"template_code", "template_name", "assets", "rules"},
			Rows: [][]xlsx.Cell{{xlsx.Text("T1"), xlsx.Text("模板"), xlsx.Text(`[{"asset_code":"A1","asset_alias":"a1"}]`), xlsx.Text(`["R1"]`)}}},
		{Name: SheetRuleGroups, Header: []string{"group_code", "group_name", "rules"},
			Rows: [][]xlsx.Cell{{xlsx.Text("G1"), xlsx.Text("组"), xlsx.Text(`["R1"]`)}}},
		{Name: SheetRules, Header: []string{"rule_code", "rule_name", "rule_type", "score_deduction", "rule_config"},
			Rows: [][]xlsx.Cell{{xlsx.Text("R1"), xlsx.Text("规则"), xlsx.Text("not_null"), xlsx.Num(1), xlsx.Text(`{"a":1}`)}}},
	}
}

// replaceSheet 用同名的给定 sheet 替换基础集合中的那张（其余保持不变）。
func replaceSheet(base []xlsx.Sheet, replacement xlsx.Sheet) []xlsx.Sheet {
	sheets := cloneSheets(base)
	for index := range sheets {
		if sheets[index].Name == replacement.Name {
			sheets[index] = replacement
			return sheets
		}
	}
	return append(sheets, replacement)
}

// cloneSheets 复制工作表集合，避免用例之间互相影响。
func cloneSheets(base []xlsx.Sheet) []xlsx.Sheet {
	sheets := make([]xlsx.Sheet, 0, len(base))
	for _, sheet := range base {
		rows := make([][]xlsx.Cell, 0, len(sheet.Rows))
		for _, row := range sheet.Rows {
			rows = append(rows, append([]xlsx.Cell(nil), row...))
		}
		sheets = append(sheets, xlsx.Sheet{
			Name:   sheet.Name,
			Header: append([]string(nil), sheet.Header...),
			Rows:   rows,
		})
	}
	return sheets
}

// refCodes 取出引用列表的编码序列（XLSX 场景下 ref 即编码）。
func refCodes(refs []RefOrder) []string {
	codes := make([]string, 0, len(refs))
	for _, ref := range refs {
		codes = append(codes, ref.Ref)
	}
	return codes
}
