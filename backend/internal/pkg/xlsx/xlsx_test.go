package xlsx

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// TestWriteReadRoundTrip 覆盖写入 → 读出的往返一致性：文本（含 Unicode/换行/XML 特殊字符）、
// 数字、布尔、空单元格与多工作表顺序。
func TestWriteReadRoundTrip(t *testing.T) {
	sheets := []Sheet{
		{
			Name:   "rules",
			Header: []string{"rule_code", "rule_name", "score", "enabled", "sql_template"},
			Rows: [][]Cell{
				{Text("R001"), Text("身份证校验"), Num(1.5), Bool(true), Text("SELECT 1\nWHERE a < b && c > 'd'")},
				{Text("R002"), Text("姓名与「档案」一致"), Num(0), Bool(false), Text("")},
			},
		},
		{Name: "package", Header: []string{"name"}, Rows: [][]Cell{{Text("质控规则包-20250927")}}},
	}

	data, err := Write(sheets)
	if err != nil {
		t.Fatalf("Write 失败: %v", err)
	}
	tables, err := Read(data)
	if err != nil {
		t.Fatalf("Read 失败: %v", err)
	}
	if len(tables) != 2 {
		t.Fatalf("工作表数 = %d，期望 2", len(tables))
	}
	if tables[0].Name != "rules" || tables[1].Name != "package" {
		t.Fatalf("工作表顺序错误: %s, %s", tables[0].Name, tables[1].Name)
	}
	if len(tables[0].Rows) != 2 {
		t.Fatalf("rules 数据行 = %d，期望 2", len(tables[0].Rows))
	}
	first := tables[0].Rows[0]
	if first[0] != "R001" || first[1] != "身份证校验" {
		t.Errorf("文本列不匹配: %v", first[:2])
	}
	if first[2] != "1.5" {
		t.Errorf("数字列 = %q，期望 1.5", first[2])
	}
	if first[3] != "true" {
		t.Errorf("布尔列 = %q，期望 true", first[3])
	}
	if first[4] != "SELECT 1\nWHERE a < b && c > 'd'" {
		t.Errorf("多行/特殊字符单元格不匹配: %q", first[4])
	}
	if tables[0].Rows[1][3] != "false" {
		t.Errorf("布尔列 = %q，期望 false", tables[0].Rows[1][3])
	}
	if value := tables[0].Column(tables[0].Rows[1], "sql_template"); value != "" {
		t.Errorf("空单元格 = %q，期望空串", value)
	}
	if value := tables[1].Column(tables[1].Rows[0], "name"); value != "质控规则包-20250927" {
		t.Errorf("中文包名不匹配: %q", value)
	}
}

// TestReadExcelStyleWorkbook 用"Excel/openpyxl 风格"的原始部件构造文件（共享字符串 + 稀疏单元格 +
// 公式缓存值 + 命名空间前缀 + 前导空行），验证读取侧不依赖本包写入格式。
func TestReadExcelStyleWorkbook(t *testing.T) {
	data := buildFixture(t, map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
<Default Extension="xml" ContentType="application/xml"/></Types>`,
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
<sheets><sheet name="rules" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/sharedStrings.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="4" uniqueCount="4">
<si><t>rule_code</t></si>
<si><r><t>R0</t></r><r><t>01</t></r></si>
<si><t xml:space="preserve">含 空格 的名称</t></si>
<si><t>custom_sql</t></si></sst>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>3</v></c></row>
<row r="2"><c r="A2" t="s"><v>1</v></c><c r="B2" t="s"><v>2</v></c><c r="C2" t="str"><f>CONCAT(A2,"x")</f><v>R001x</v></c></row>
<row r="3"><c r="A3" t="s"><v>3</v></c><c r="C3" t="b"><v>1</v></c></row>
<row r="4"></row>
<row r="5"><c r="A5"><v>42</v></c></row>
</sheetData></worksheet>`,
	})

	tables, err := Read(data)
	if err != nil {
		t.Fatalf("Read 失败: %v", err)
	}
	table, ok := Find(tables, " RULES ")
	if !ok {
		t.Fatalf("按名查找工作表失败: %+v", tables)
	}
	if table.Header[0] != "rule_code" || table.Header[1] != "custom_sql" {
		t.Fatalf("表头解析错误: %v", table.Header)
	}
	if len(table.Rows) != 3 {
		t.Fatalf("数据行 = %d，期望 3（全空行应被跳过）: %v", len(table.Rows), table.Rows)
	}
	if table.Rows[0][0] != "R001" {
		t.Errorf("共享字符串分段落拼接错误: %q", table.Rows[0][0])
	}
	if table.Rows[0][1] != "含 空格 的名称" {
		t.Errorf("xml:space=preserve 文本被裁剪: %q", table.Rows[0][1])
	}
	if table.Rows[0][2] != "R001x" {
		t.Errorf("公式缓存值未取到: %q", table.Rows[0][2])
	}
	// 第 3 行只有 A/C 列：B 列补空串，保持列位置（稀疏单元格还原）。
	if table.Rows[1][0] != "custom_sql" || table.Rows[1][1] != "" || table.Rows[1][2] != "true" {
		t.Errorf("稀疏单元格还原错误: %v", table.Rows[1])
	}
	if table.Rows[2][0] != "42" {
		t.Errorf("数字单元格 = %q，期望 42", table.Rows[2][0])
	}
}

// TestWriteValidation 覆盖写入侧校验：工作表名约束、重复名、超列上限。
func TestWriteValidation(t *testing.T) {
	cases := []struct {
		name   string
		sheets []Sheet
		want   string
	}{
		{"空工作表名", []Sheet{{Name: "  "}}, "工作表名不能为空"},
		{"超长工作表名", []Sheet{{Name: strings.Repeat("长", 32)}}, "超过 31 字符"},
		{"非法字符", []Sheet{{Name: "a/b"}}, "非法字符"},
		{"重名", []Sheet{{Name: "rules"}, {Name: "rules"}}, "工作表名重复"},
		{"无工作表", nil, "至少需要一张工作表"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if _, err := Write(testCase.sheets); err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("err = %v，期望包含 %q", err, testCase.want)
			}
		})
	}

	wide := make([]Cell, MaxColumns+1)
	if _, err := Write([]Sheet{{Name: "rules", Rows: [][]Cell{wide}}}); err == nil ||
		!strings.Contains(err.Error(), "列数") {
		t.Fatalf("超列上限未被拒绝: %v", err)
	}
}

// TestReadRejectsAbnormalInput 覆盖读取侧异常输入：非 ZIP、缺 workbook、行数超限。
func TestReadRejectsAbnormalInput(t *testing.T) {
	if _, err := Read([]byte("这不是一个 XLSX 文件")); err == nil ||
		!strings.Contains(err.Error(), "不是合法的 XLSX") {
		t.Fatalf("非 ZIP 输入未被拒绝: %v", err)
	}

	noWorkbook := buildFixture(t, map[string]string{"xl/styles.xml": "<styleSheet/>"})
	if _, err := Read(noWorkbook); err == nil || !strings.Contains(err.Error(), "缺少 xl/workbook.xml") {
		t.Fatalf("缺 workbook 未被拒绝: %v", err)
	}

	manyRows := &strings.Builder{}
	manyRows.WriteString(`<?xml version="1.0"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for row := 1; row <= MaxRows+5; row++ {
		fmt.Fprintf(manyRows, `<row r="%d"><c r="A%d"><v>%d</v></c></row>`, row, row, row)
	}
	manyRows.WriteString(`</sheetData></worksheet>`)
	oversized := buildFixture(t, map[string]string{
		"xl/workbook.xml":            `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="rules" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   manyRows.String(),
	})
	if _, err := Read(oversized); err == nil || !strings.Contains(err.Error(), "行数超过上限") {
		t.Fatalf("超行上限未被拒绝: %v", err)
	}
}

// TestSanitizeAndTruncate 覆盖 XML 非法控制字符剔除与超长单元格按 rune 边界截断。
func TestSanitizeAndTruncate(t *testing.T) {
	long := strings.Repeat("宽", MaxCellBytes)
	data, err := Write([]Sheet{{
		Name:   "package",
		Header: []string{"name", "description"},
		Rows:   [][]Cell{{Text("正常\u0000名\u0001称"), Text(long)}},
	}})
	if err != nil {
		t.Fatalf("Write 失败: %v", err)
	}
	tables, err := Read(data)
	if err != nil {
		t.Fatalf("Read 失败（写出内容含非法字符会导致 Excel 拒开，这里同时验证可读）: %v", err)
	}
	row := tables[0].Rows[0]
	if row[0] != "正常名称" {
		t.Errorf("非法控制字符未被剔除: %q", row[0])
	}
	if len(row[1]) == 0 || len([]rune(row[1])) > MaxCellBytes {
		t.Errorf("超长单元格截断异常: rune 数 = %d", len([]rune(row[1])))
	}
	if strings.ContainsRune(row[1], '\uFFFD') {
		t.Errorf("截断产生了非法 UTF-8 替换字符（Excel 会报错）")
	}
}

// TestTableHelpers 覆盖表头匹配与越界取值。
func TestTableHelpers(t *testing.T) {
	table := Table{Name: "rules", Header: []string{" rule_code ", "Rule_Name"}, Rows: [][]string{{"R001"}}}
	if index := table.HeaderIndex("RULE_CODE"); index != 0 {
		t.Errorf("HeaderIndex 大小写/空白不敏感失败: %d", index)
	}
	if index := table.HeaderIndex("不存在"); index != -1 {
		t.Errorf("不存在的列应返回 -1：%d", index)
	}
	if value := table.Column(table.Rows[0], "rule_name"); value != "" {
		t.Errorf("越界取值应为空串：%q", value)
	}
}

// buildFixture 把部件名 → 内容写成 ZIP，用于构造非本包产出的 XLSX 输入。
func buildFixture(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	buffer := &bytes.Buffer{}
	archive := zip.NewWriter(buffer)
	for name, content := range parts {
		writer, err := archive.Create(name)
		if err != nil {
			t.Fatalf("构造夹具失败: %v", err)
		}
		if _, err := writer.Write([]byte(content)); err != nil {
			t.Fatalf("构造夹具失败: %v", err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatalf("构造夹具失败: %v", err)
	}
	return buffer.Bytes()
}
