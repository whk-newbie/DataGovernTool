// Package xlsx 提供最小可用的 XLSX（OOXML SpreadsheetML）读写能力，仅依赖标准库。
//
// 为什么自己实现而不引入 excelize 等第三方库（12 §3.3）：
//   - 平台对规则包 XLSX 的需求是**受控多 sheet 表格**（固定 sheet 名与列白名单），
//     不需要公式、图表、样式、透视表；引入重型库会带来体积与供应链面；
//   - 读取侧必须**流式**（12 §3.3「XLSX 内存：流式逐 sheet 解析，避免整簿载入」），
//     本实现用 encoding/xml 逐 token 解析，不做整簿 DOM；
//   - 安全侧要求明确：不解析外部链接、不计算公式（只取缓存值）、有尺寸上限（防 zip 炸弹）。
//
// 写出的文件结构（OOXML 最小集合）：
//
//	[Content_Types].xml
//	_rels/.rels
//	xl/workbook.xml              —— sheet 名与顺序
//	xl/_rels/workbook.xml.rels   —— sheet 名 → worksheets/sheetN.xml 映射
//	xl/styles.xml                —— 最小样式表（Excel 要求存在）
//	xl/worksheets/sheetN.xml     —— 单元格数据（字符串用 inlineStr，避免 sharedStrings）
//
// 读取侧同时兼容 Excel/WPS/openpyxl 的常见写法：sharedStrings 共享字符串、inlineStr 内联字符串、
// 公式缓存值（t="str"）、数字/布尔、稀疏单元格（按 r="C5" 还原列位置）、空行空列。
package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// 尺寸上限（12 §3.3 包大小上限与流式解析要求的配套护栏）。
const (
	// MaxSheets 是最多处理的工作表数。
	MaxSheets = 32
	// MaxRows 是单表最多行数（含表头）。
	MaxRows = 100000
	// MaxColumns 是单表最多列数。
	MaxColumns = 256
	// MaxCells 是整簿最多单元格数（跨 sheet 累计），超出即拒绝，防内存放大。
	MaxCells = 500000
	// MaxCellBytes 是单元格文本上限（Excel 单元格上限 32767 字符）。
	MaxCellBytes = 32767
	// MaxUncompressedBytes 是解压后总量上限（防 zip 炸弹）。
	MaxUncompressedBytes = 256 << 20
)

// CellKind 是单元格值类型。
type CellKind uint8

// 单元格类型：文本 / 数字 / 布尔。
const (
	KindText CellKind = iota
	KindNumber
	KindBool
)

// Cell 是写入用的单元格值。零值为空文本，写盘时按"空单元格"处理（省略 <c>，靠 r 引用保持列位置）。
type Cell struct {
	Kind   CellKind
	Text   string
	Number float64
	Bool   bool
}

// Text 构造文本单元格。
func Text(value string) Cell { return Cell{Kind: KindText, Text: value} }

// Num 构造数字单元格（业务人员可在 Excel 中直接排序/求和）。
func Num(value float64) Cell { return Cell{Kind: KindNumber, Number: value} }

// Bool 构造布尔单元格。
func Bool(value bool) Cell { return Cell{Kind: KindBool, Bool: value} }

// Sheet 是待写入的工作表：第一行是表头，其余为数据行。
type Sheet struct {
	Name   string
	Header []string
	Rows   [][]Cell
}

// Table 是读出的工作表：Header 为第一行（按空白列裁剪），Rows 为数据行（跳过全空行）。
type Table struct {
	Name   string
	Header []string
	Rows   [][]string
}

// Column 返回指定列的值（按表头名匹配，大小写与首尾空白不敏感）；列不存在返回空串。
func (t *Table) Column(row []string, header string) string {
	index := t.HeaderIndex(header)
	if index < 0 || index >= len(row) {
		return ""
	}
	return row[index]
}

// HeaderIndex 返回表头列下标（大小写与首尾空白不敏感），不存在返回 -1。
func (t *Table) HeaderIndex(header string) int {
	want := strings.ToLower(strings.TrimSpace(header))
	for index, name := range t.Header {
		if strings.ToLower(strings.TrimSpace(name)) == want {
			return index
		}
	}
	return -1
}

// HeaderIndex 返回写入侧工作表的表头列下标（大小写与首尾空白不敏感），不存在返回 -1。
//
// 与 Table.HeaderIndex 对称，便于"读出 → 修改 → 写回"的编辑链路按列名定位。
func (s *Sheet) HeaderIndex(header string) int {
	want := strings.ToLower(strings.TrimSpace(header))
	for index, name := range s.Header {
		if strings.ToLower(strings.TrimSpace(name)) == want {
			return index
		}
	}
	return -1
}

// CellText 按列名读取数据行的文本值（数字/布尔按写盘形态返回）；列不存在或越界返回空串。
func (s *Sheet) CellText(row []Cell, header string) string {
	index := s.HeaderIndex(header)
	if index < 0 || index >= len(row) {
		return ""
	}
	switch row[index].Kind {
	case KindNumber:
		return strconv.FormatFloat(row[index].Number, 'f', -1, 64)
	case KindBool:
		if row[index].Bool {
			return "true"
		}
		return "false"
	default:
		return row[index].Text
	}
}

// SetCell 在指定数据行（0 基）的指定列写入单元格；列不存在或行越界返回 false。
func (s *Sheet) SetCell(rowIndex int, header string, cell Cell) bool {
	index := s.HeaderIndex(header)
	if index < 0 || rowIndex < 0 || rowIndex >= len(s.Rows) || index >= len(s.Rows[rowIndex]) {
		return false
	}
	s.Rows[rowIndex][index] = cell
	return true
}

// SetText 在指定数据行的指定列写入文本（SetCell 的便捷形式）。
func (s *Sheet) SetText(rowIndex int, header, value string) bool {
	return s.SetCell(rowIndex, header, Text(value))
}

// Write 把多张工作表写成 XLSX 字节流。
//
// 校验项：sheet 名非空、≤31 字符、不含 []:*?/\ 且不重复；单元格数不超过 MaxCells。
func Write(sheets []Sheet) ([]byte, error) {
	if len(sheets) == 0 {
		return nil, fmt.Errorf("xlsx: 至少需要一张工作表")
	}
	if len(sheets) > MaxSheets {
		return nil, fmt.Errorf("xlsx: 工作表数 %d 超过上限 %d", len(sheets), MaxSheets)
	}
	seen := map[string]struct{}{}
	total := 0
	for _, sheet := range sheets {
		if err := validateSheetName(sheet.Name); err != nil {
			return nil, err
		}
		if _, duplicated := seen[sheet.Name]; duplicated {
			return nil, fmt.Errorf("xlsx: 工作表名重复：%s", sheet.Name)
		}
		seen[sheet.Name] = struct{}{}
		if len(sheet.Rows)+1 > MaxRows {
			return nil, fmt.Errorf("xlsx: 工作表 %s 行数超过上限 %d", sheet.Name, MaxRows)
		}
		for _, row := range append([][]Cell{toCells(sheet.Header)}, sheet.Rows...) {
			if len(row) > MaxColumns {
				return nil, fmt.Errorf("xlsx: 工作表 %s 列数 %d 超过上限 %d", sheet.Name, len(row), MaxColumns)
			}
			total += len(row)
		}
	}
	if total > MaxCells {
		return nil, fmt.Errorf("xlsx: 单元格总数 %d 超过上限 %d", total, MaxCells)
	}

	buffer := &bytes.Buffer{}
	archive := zip.NewWriter(buffer)
	parts := []struct {
		name    string
		content string
	}{
		{"[Content_Types].xml", contentTypes(len(sheets))},
		{"_rels/.rels", rootRels()},
		{"xl/workbook.xml", workbookXML(sheets)},
		{"xl/_rels/workbook.xml.rels", workbookRels(len(sheets))},
		{"xl/styles.xml", stylesXML()},
	}
	for index, sheet := range sheets {
		parts = append(parts, struct {
			name    string
			content string
		}{fmt.Sprintf("xl/worksheets/sheet%d.xml", index+1), sheetXML(sheet)})
	}
	for _, part := range parts {
		writer, err := archive.Create(part.name)
		if err != nil {
			return nil, fmt.Errorf("xlsx: 写入 %s 失败: %w", part.name, err)
		}
		if _, err := io.WriteString(writer, part.content); err != nil {
			return nil, fmt.Errorf("xlsx: 写入 %s 失败: %w", part.name, err)
		}
	}
	if err := archive.Close(); err != nil {
		return nil, fmt.Errorf("xlsx: 关闭压缩包失败: %w", err)
	}
	return buffer.Bytes(), nil
}

// Read 解析 XLSX 字节流，按工作簿顺序返回全部工作表（保持 sheet 声明顺序，便于按名取值）。
func Read(data []byte) ([]Table, error) {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("xlsx: 不是合法的 XLSX 压缩包: %w", err)
	}
	files := map[string]*zip.File{}
	uncompressed := uint64(0)
	for _, file := range reader.File {
		uncompressed += file.UncompressedSize64
		if uncompressed > MaxUncompressedBytes {
			return nil, fmt.Errorf("xlsx: 解压后体积超过上限 %d 字节，拒绝处理", MaxUncompressedBytes)
		}
		files[normalizePartName(file.Name)] = file
	}

	workbookFile, ok := files["xl/workbook.xml"]
	if !ok {
		return nil, fmt.Errorf("xlsx: 缺少 xl/workbook.xml（不是工作簿文件）")
	}
	workbookData, err := readPart(workbookFile)
	if err != nil {
		return nil, err
	}
	sheetRefs, err := parseWorkbook(workbookData)
	if err != nil {
		return nil, err
	}
	if len(sheetRefs) == 0 {
		return nil, fmt.Errorf("xlsx: 工作簿内没有任何工作表")
	}
	if len(sheetRefs) > MaxSheets {
		return nil, fmt.Errorf("xlsx: 工作表数 %d 超过上限 %d", len(sheetRefs), MaxSheets)
	}

	targets := map[string]string{}
	if relsFile, ok := files["xl/_rels/workbook.xml.rels"]; ok {
		relsData, err := readPart(relsFile)
		if err != nil {
			return nil, err
		}
		targets, err = parseRels(relsData)
		if err != nil {
			return nil, err
		}
	}

	shared := []string{}
	if sharedFile, ok := files["xl/sharedStrings.xml"]; ok {
		sharedData, err := readPart(sharedFile)
		if err != nil {
			return nil, err
		}
		shared, err = parseSharedStrings(sharedData)
		if err != nil {
			return nil, err
		}
	}

	tables := make([]Table, 0, len(sheetRefs))
	cells := 0
	for _, ref := range sheetRefs {
		target := targets[ref.RID]
		if target == "" {
			target = fmt.Sprintf("worksheets/sheet%d.xml", ref.SheetID)
		}
		sheetFile, ok := files[normalizePartName("xl/"+target)]
		if !ok {
			return nil, fmt.Errorf("xlsx: 工作表 %s 的数据部件缺失（%s）", ref.Name, target)
		}
		sheetData, err := readPart(sheetFile)
		if err != nil {
			return nil, err
		}
		matrix, used, err := parseSheet(sheetData, shared, MaxCells-cells)
		if err != nil {
			return nil, fmt.Errorf("xlsx: 解析工作表 %s 失败: %w", ref.Name, err)
		}
		cells += used
		tables = append(tables, toTable(ref.Name, matrix))
	}
	return tables, nil
}

// Find 按名取工作表（大小写与首尾空白不敏感）。
func Find(tables []Table, name string) (*Table, bool) {
	want := strings.ToLower(strings.TrimSpace(name))
	for index := range tables {
		if strings.ToLower(strings.TrimSpace(tables[index].Name)) == want {
			return &tables[index], true
		}
	}
	return nil, false
}

// normalizePartName 归一化压缩包内路径（去掉前导斜杠与 "./"）。
func normalizePartName(name string) string {
	name = strings.TrimPrefix(strings.ReplaceAll(name, "\\", "/"), "/")
	return strings.TrimPrefix(name, "./")
}

// readPart 读取压缩包内文件（总解压体积已在 Read 内统一设限）。
func readPart(file *zip.File) ([]byte, error) {
	reader, err := file.Open()
	if err != nil {
		return nil, fmt.Errorf("xlsx: 打开部件 %s 失败: %w", file.Name, err)
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, MaxUncompressedBytes+1))
	if err != nil {
		return nil, fmt.Errorf("xlsx: 读取部件 %s 失败: %w", file.Name, err)
	}
	return data, nil
}

// ---------------------------------------------------------------------------
// 写入侧
// ---------------------------------------------------------------------------

// validateSheetName 校验工作表名（Excel 约束：≤31 字符，不含 []:*?/\）。
func validateSheetName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return fmt.Errorf("xlsx: 工作表名不能为空")
	}
	if len([]rune(trimmed)) > 31 {
		return fmt.Errorf("xlsx: 工作表名超过 31 字符：%s", trimmed)
	}
	if strings.ContainsAny(trimmed, "[]:*?/\\") {
		return fmt.Errorf("xlsx: 工作表名含非法字符（[]:*?/\\）：%s", trimmed)
	}
	return nil
}

// toCells 把表头字符串转为单元格行。
func toCells(header []string) []Cell {
	row := make([]Cell, 0, len(header))
	for _, name := range header {
		row = append(row, Text(name))
	}
	return row
}

func contentTypes(sheetCount int) string {
	builder := &strings.Builder{}
	builder.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	builder.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`)
	builder.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	builder.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	builder.WriteString(`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`)
	builder.WriteString(`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	for index := 1; index <= sheetCount; index++ {
		fmt.Fprintf(builder, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, index)
	}
	builder.WriteString(`</Types>`)
	return builder.String()
}

func rootRels() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
		`</Relationships>`
}

func workbookXML(sheets []Sheet) string {
	builder := &strings.Builder{}
	builder.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	builder.WriteString(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" `)
	builder.WriteString(`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>`)
	for index, sheet := range sheets {
		fmt.Fprintf(builder, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`,
			escapeAttribute(sheet.Name), index+1, index+1)
	}
	builder.WriteString(`</sheets></workbook>`)
	return builder.String()
}

func workbookRels(sheetCount int) string {
	builder := &strings.Builder{}
	builder.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	builder.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	for index := 1; index <= sheetCount; index++ {
		fmt.Fprintf(builder, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, index, index)
	}
	fmt.Fprintf(builder, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`, sheetCount+1)
	builder.WriteString(`</Relationships>`)
	return builder.String()
}

// stylesXML 返回最小样式表：字体 + 两种填充（Excel 约定要求 fills ≥ 2）。
func stylesXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<fonts count="1"><font><sz val="11"/><name val="Calibri"/></font></fonts>` +
		`<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills>` +
		`<borders count="1"><border/></borders>` +
		`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
		`<cellXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/></cellXfs>` +
		// cellStyles 声明内置 Normal 样式：缺它时 openpyxl 会告警 "Workbook contains no default style"，
		// Excel 虽能打开但会把文件判为"缺少默认样式"。实测（openpyxl 3.1.5）补上后告警消失。
		`<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>` +
		`</styleSheet>`
}

func sheetXML(sheet Sheet) string {
	builder := &strings.Builder{}
	builder.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	builder.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	rows := append([][]Cell{toCells(sheet.Header)}, sheet.Rows...)
	for rowIndex, row := range rows {
		fmt.Fprintf(builder, `<row r="%d">`, rowIndex+1)
		for columnIndex, cell := range row {
			ref := cellReference(columnIndex+1, rowIndex+1)
			switch cell.Kind {
			case KindNumber:
				fmt.Fprintf(builder, `<c r="%s"><v>%s</v></c>`, ref, strconv.FormatFloat(cell.Number, 'f', -1, 64))
			case KindBool:
				value := "0"
				if cell.Bool {
					value = "1"
				}
				fmt.Fprintf(builder, `<c r="%s" t="b"><v>%s</v></c>`, ref, value)
			default:
				if cell.Text == "" {
					continue // 空文本不写 <c>，列位置由后续单元格的 r 引用保持
				}
				fmt.Fprintf(builder, `<c r="%s" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`,
					ref, escapeText(cell.Text))
			}
		}
		builder.WriteString(`</row>`)
	}
	builder.WriteString(`</sheetData></worksheet>`)
	return builder.String()
}

// cellReference 把 1-based 行列号转为 A1 形式引用（如 3,5 → "C5"）。
func cellReference(column, row int) string {
	name := ""
	for column > 0 {
		column--
		name = string(rune('A'+column%26)) + name
		column /= 26
	}
	return name + strconv.Itoa(row)
}

// columnIndex 把 A1 引用中的列字母转为 1-based 列号（"C5" → 3）；非法返回 0。
func columnIndex(ref string) int {
	index := 0
	for _, char := range ref {
		switch {
		case char >= 'A' && char <= 'Z':
			index = index*26 + int(char-'A') + 1
		case char >= 'a' && char <= 'z':
			index = index*26 + int(char-'a') + 1
		default:
			return index
		}
	}
	return index
}

// escapeText 转义 XML 文本节点，并剔除 XML 1.0 非法控制字符（Excel 会拒绝打开含这类字符的文件）。
func escapeText(value string) string {
	cleaned := sanitizeXMLText(value)
	buffer := &bytes.Buffer{}
	_ = xml.EscapeText(buffer, []byte(cleaned))
	return buffer.String()
}

// escapeAttribute 转义 XML 属性值。
func escapeAttribute(value string) string {
	return strings.ReplaceAll(escapeText(value), "\n", " ")
}

// sanitizeXMLText 剔除 XML 1.0 不允许的字符（保留 \t \n \r），并按上限截断。
func sanitizeXMLText(value string) string {
	builder := &strings.Builder{}
	for _, char := range value {
		if char == '\t' || char == '\n' || char == '\r' || char >= 0x20 {
			if char == 0xFFFE || char == 0xFFFF {
				continue
			}
			builder.WriteRune(char)
		}
	}
	cleaned := builder.String()
	if len(cleaned) <= MaxCellBytes {
		return cleaned
	}
	// 按 rune 边界截断，避免产生非法 UTF-8（Excel 会拒绝打开）。
	runes := []rune(cleaned)
	if len(runes) > MaxCellBytes {
		runes = runes[:MaxCellBytes]
	}
	return string(runes)
}

// ---------------------------------------------------------------------------
// 读取侧
// ---------------------------------------------------------------------------

// sheetRef 是工作簿内的一张工作表声明。
type sheetRef struct {
	Name    string
	SheetID int
	RID     string
}

// parseWorkbook 解析 xl/workbook.xml 的 <sheets> 声明（保持顺序）。
func parseWorkbook(data []byte) ([]sheetRef, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	refs := []sheetRef{}
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("xlsx: 解析 workbook.xml 失败: %w", err)
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "sheet" {
			continue
		}
		ref := sheetRef{}
		for _, attr := range start.Attr {
			switch attr.Name.Local {
			case "name":
				ref.Name = attr.Value
			case "sheetId":
				ref.SheetID, _ = strconv.Atoi(attr.Value)
			case "id": // r:id（命名空间前缀不固定，按 local name 匹配）
				ref.RID = attr.Value
			}
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// parseRels 解析关系文件：rId → Target（相对 xl/ 目录）。
func parseRels(data []byte) (map[string]string, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	targets := map[string]string{}
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("xlsx: 解析关系文件失败: %w", err)
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "Relationship" {
			continue
		}
		var id, target string
		for _, attr := range start.Attr {
			switch attr.Name.Local {
			case "Id":
				id = attr.Value
			case "Target":
				target = attr.Value
			}
		}
		if id != "" && target != "" {
			target = strings.TrimPrefix(target, "/xl/")
			targets[id] = normalizePartName(target)
		}
	}
	return targets, nil
}

// parseSharedStrings 解析共享字符串表（Excel/openpyxl 的默认字符串存储方式）。
func parseSharedStrings(data []byte) ([]string, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	values := []string{}
	current := strings.Builder{}
	inItem := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("xlsx: 解析 sharedStrings.xml 失败: %w", err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			switch element.Name.Local {
			case "si":
				inItem = true
				current.Reset()
			case "t":
				if inItem {
					text, err := readElementText(decoder, element)
					if err != nil {
						return nil, err
					}
					current.WriteString(text)
				}
			}
		case xml.EndElement:
			if element.Name.Local == "si" && inItem {
				values = append(values, current.String())
				inItem = false
			}
		}
	}
	return values, nil
}

// parseSheet 流式解析一张工作表为矩阵（行 × 列，缺失单元格补空串）。
//
// 返回值为矩阵、使用到的单元格数（用于整簿上限累计）与错误。
func parseSheet(data []byte, shared []string, remainingCells int) ([][]string, int, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	rows := [][]string{}
	var (
		currentRow []string
		inRow      bool
		cellColumn int
		cellType   string
		cellText   strings.Builder
		inValue    bool
		inInline   bool
		used       int
	)
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, used, fmt.Errorf("解析 sheet XML 失败: %w", err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			switch element.Name.Local {
			case "row":
				if len(rows) >= MaxRows {
					return nil, used, fmt.Errorf("行数超过上限 %d", MaxRows)
				}
				inRow = true
				currentRow = []string{}
				cellColumn = 0
			case "c":
				if !inRow {
					continue
				}
				cellType = ""
				cellText.Reset()
				cellColumn++
				for _, attr := range element.Attr {
					switch attr.Name.Local {
					case "r":
						if index := columnIndex(attr.Value); index > 0 {
							cellColumn = index
						}
					case "t":
						cellType = attr.Value
					}
				}
				if cellColumn > MaxColumns {
					return nil, used, fmt.Errorf("列数超过上限 %d", MaxColumns)
				}
				used++
				if used > remainingCells {
					return nil, used, fmt.Errorf("整簿单元格数超过上限 %d", MaxCells)
				}
			case "v":
				if inRow {
					inValue = true
				}
			case "is":
				inInline = true
			case "t":
				if inRow && inInline {
					text, err := readElementText(decoder, element)
					if err != nil {
						return nil, used, err
					}
					cellText.WriteString(text)
				}
			}
		case xml.CharData:
			if inRow && inValue {
				cellText.Write([]byte(element))
			}
		case xml.EndElement:
			switch element.Name.Local {
			case "v":
				inValue = false
			case "is":
				inInline = false
			case "c":
				if !inRow {
					continue
				}
				value := resolveCellValue(cellType, cellText.String(), shared)
				for len(currentRow) < cellColumn-1 {
					currentRow = append(currentRow, "")
				}
				if len(currentRow) == cellColumn-1 {
					currentRow = append(currentRow, value)
				} else {
					currentRow[cellColumn-1] = value
				}
			case "row":
				if inRow {
					rows = append(rows, currentRow)
				}
				inRow = false
			}
		}
	}
	return rows, used, nil
}

// resolveCellValue 把单元格原始值按类型还原为字符串。
func resolveCellValue(cellType, raw string, shared []string) string {
	switch cellType {
	case "s": // 共享字符串：值为 sharedStrings 下标
		index, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || index < 0 || index >= len(shared) {
			return ""
		}
		return shared[index]
	case "inlineStr", "str": // 内联字符串 / 公式字符串结果
		return raw
	case "b": // 布尔
		value := strings.TrimSpace(raw)
		if value == "1" || strings.EqualFold(value, "true") {
			return "true"
		}
		return "false"
	case "e": // 错误值（如 #N/A）按原文返回，交由上层判定
		return strings.TrimSpace(raw)
	default: // 数字（t="n" 或缺省）
		return strings.TrimSpace(raw)
	}
}

// readElementText 读取当前元素的全部文本（含 <r><t> 分段），调用后消费到对应结束标签。
func readElementText(decoder *xml.Decoder, start xml.StartElement) (string, error) {
	builder := &strings.Builder{}
	depth := 1
	for depth > 0 {
		token, err := decoder.Token()
		if err != nil {
			return builder.String(), fmt.Errorf("读取元素 %s 文本失败: %w", start.Name.Local, err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			builder.Write([]byte(element))
		}
	}
	return builder.String(), nil
}

// toTable 把单元格矩阵裁剪为 Table：丢弃尾部空行空列，第一行作为表头，其余数据行跳过全空行。
func toTable(name string, matrix [][]string) Table {
	// 1) 计算有效列数（任一非空单元格的最大列）。
	maxColumns := 0
	for _, row := range matrix {
		for index, value := range row {
			if strings.TrimSpace(value) != "" && index+1 > maxColumns {
				maxColumns = index + 1
			}
		}
	}
	if maxColumns == 0 {
		return Table{Name: name}
	}

	table := Table{Name: name}
	for _, row := range matrix {
		if isBlankRow(row) {
			continue
		}
		// 注意：**原样保留**单元格内容（不 TrimSpace）——sql_template 之类文本的
		// 末尾换行是内容的一部分，读取侧改写会导致与 YAML 包/已存版本比对时出现假差异。
		// 列名匹配在 HeaderIndex/Column 内单独做大小写与空白归一化。
		values := make([]string, maxColumns)
		for index := 0; index < maxColumns; index++ {
			if index < len(row) {
				values[index] = row[index]
			}
		}
		if table.Header == nil {
			table.Header = values
			continue
		}
		table.Rows = append(table.Rows, values)
	}
	return table
}

// isBlankRow 判断整行是否全为空。
func isBlankRow(row []string) bool {
	for _, value := range row {
		if strings.TrimSpace(value) != "" {
			return false
		}
	}
	return true
}
