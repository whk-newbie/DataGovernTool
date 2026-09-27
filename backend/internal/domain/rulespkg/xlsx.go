// XLSX 规则包读写（12 §3.3）。
//
// 定位：YAML 面向系统间交换，XLSX 面向**业务人员批量整理与人工核对**（12 §3.3、§八）。
// 两种格式共用同一内部模型 `RulesPackage`：XLSX 先映射为同一个结构，再走完全相同的
// 静态校验 / 字段核验 / 冲突分析 / 落库流程——保证"同一份内容，两种格式行为一致"。
//
// 与 YAML 的两点表述差异（12 §3.3 的刻意设计）：
//  1. XLSX **没有 ref 列**：跨表引用用"编码"承载（模板/组的 rules 列是编码有序 JSON 列表），
//     导入时 ref 直接取编码——包内编码唯一（Validate 已保证），因此 ref 稳定且可读；
//  2. 关联改用 JSON 列："规则 code 有序列表 + JSON 列"，避免多行易错（12 §3.3 原文）。
//
// sheet 与列均为**白名单**：sheet 名与列名不允许自造，未知即拒绝（12 §3.3「固定 sheet/列白名单」），
// 避免"业务人员加了一列以为生效、实际被静默忽略"。
package rulespkg

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/xlsx"
)

// XLSX sheet 名（12 §3.3 表格第一列）。
const (
	SheetPackage           = "package"
	SheetTemplates         = "templates"
	SheetRuleGroups        = "rule_groups"
	SheetRules             = "rules"
	SheetFieldDependencies = "field_dependencies"
	SheetDictionaries      = "dictionaries"
)

// xlsxSheetColumns 是每张 sheet 的列白名单（顺序即导出时的列顺序）。
var xlsxSheetColumns = map[string][]string{
	SheetPackage:    {"format_version", "name", "description", "exported_by", "exported_at", "tenant_code"},
	SheetTemplates:  {"template_code", "template_name", "category", "description", "assets", "rules"},
	SheetRuleGroups: {"group_code", "group_name", "logic_operator", "rules"},
	SheetRules: {"rule_code", "rule_name", "rule_type", "severity", "category", "target_field_code",
		"error_message_template", "score_deduction", "remediation_strategy", "rule_config", "sql_template"},
	SheetFieldDependencies: {"asset_code", "required_fields"},
	SheetDictionaries:      {"dict_code", "entries"},
}

// xlsxRequiredSheets 是导入时必需的 sheet（缺失即拒绝）。
var xlsxRequiredSheets = []string{SheetPackage, SheetRules}

// xlsxRequiredColumns 是各 sheet 的必填列。
var xlsxRequiredColumns = map[string][]string{
	SheetPackage:    {"name"},
	SheetTemplates:  {"template_code", "template_name", "assets"},
	SheetRuleGroups: {"group_code", "group_name", "rules"},
	SheetRules:      {"rule_code", "rule_name", "rule_type"},
}

// xlsxSheetOrder 是导出时的工作表顺序（package 在前，便于人工先看包头）。
var xlsxSheetOrder = []string{SheetPackage, SheetTemplates, SheetRuleGroups, SheetRules,
	SheetFieldDependencies, SheetDictionaries}

// RenderXLSX 把规则包渲染为 XLSX（12 §3.3 多 sheet）。
//
// 行序按编码排序，保证同一份数据每次导出字节级可预期（便于人工比对与 diff）。
func RenderXLSX(pkg *RulesPackage) ([]byte, error) {
	if pkg.FormatVersion == "" {
		pkg.FormatVersion = SupportedFormatVersion
	}
	if pkg.FieldDependencies == nil {
		pkg.FieldDependencies = pkg.ExtractFieldDependencies()
	}

	// 顺序与 xlsxSheetOrder 一致（package 在最前，dictionaries 可选且在最后）。
	sheets := []xlsx.Sheet{
		renderPackageSheet(pkg),
		renderTemplatesSheet(pkg),
		renderRuleGroupsSheet(pkg),
		renderRulesSheet(pkg),
		renderFieldDependenciesSheet(pkg),
		renderDictionariesSheet(pkg),
	}
	if len(pkg.Dictionaries) == 0 {
		// dictionaries 为可选 sheet（12 §3.3）：无字典时不产出空表，避免误导。
		sheets = sheets[:len(sheets)-1]
	}
	data, err := xlsx.Write(sheets)
	if err != nil {
		return nil, fmt.Errorf("生成 XLSX 规则包失败: %w", err)
	}
	return data, nil
}

func renderPackageSheet(pkg *RulesPackage) xlsx.Sheet {
	meta := pkg.Package
	return xlsx.Sheet{
		Name:   SheetPackage,
		Header: xlsxSheetColumns[SheetPackage],
		Rows: [][]xlsx.Cell{{
			xlsx.Text(pkg.FormatVersion), xlsx.Text(meta.Name), xlsx.Text(meta.Description),
			xlsx.Text(meta.ExportedBy), xlsx.Text(meta.ExportedAt), xlsx.Text(meta.TenantCode),
		}},
	}
}

func renderTemplatesSheet(pkg *RulesPackage) xlsx.Sheet {
	refToCode := refToCodeMap(pkg)
	templates := append([]TemplateExport(nil), pkg.Templates...)
	sort.Slice(templates, func(i, j int) bool { return templates[i].TemplateCode < templates[j].TemplateCode })

	sheet := xlsx.Sheet{Name: SheetTemplates, Header: xlsxSheetColumns[SheetTemplates]}
	for _, template := range templates {
		sheet.Rows = append(sheet.Rows, []xlsx.Cell{
			xlsx.Text(template.TemplateCode), xlsx.Text(template.TemplateName), xlsx.Text(template.Category),
			xlsx.Text(template.Description), xlsx.Text(mustJSON(template.Assets)),
			xlsx.Text(mustJSON(refOrdersToCodes(template.Rules, refToCode))),
		})
	}
	return sheet
}

func renderRuleGroupsSheet(pkg *RulesPackage) xlsx.Sheet {
	refToCode := refToCodeMap(pkg)
	groups := append([]RuleGroupExport(nil), pkg.RuleGroups...)
	sort.Slice(groups, func(i, j int) bool { return groups[i].GroupCode < groups[j].GroupCode })

	sheet := xlsx.Sheet{Name: SheetRuleGroups, Header: xlsxSheetColumns[SheetRuleGroups]}
	for _, group := range groups {
		sheet.Rows = append(sheet.Rows, []xlsx.Cell{
			xlsx.Text(group.GroupCode), xlsx.Text(group.GroupName), xlsx.Text(group.LogicOperator),
			xlsx.Text(mustJSON(refOrdersToCodes(group.RuleRefs, refToCode))),
		})
	}
	return sheet
}

func renderRulesSheet(pkg *RulesPackage) xlsx.Sheet {
	rules := append([]RuleExport(nil), pkg.Rules...)
	sort.Slice(rules, func(i, j int) bool { return rules[i].RuleCode < rules[j].RuleCode })

	sheet := xlsx.Sheet{Name: SheetRules, Header: xlsxSheetColumns[SheetRules]}
	for _, rule := range rules {
		sheet.Rows = append(sheet.Rows, []xlsx.Cell{
			xlsx.Text(rule.RuleCode), xlsx.Text(rule.RuleName), xlsx.Text(rule.RuleType),
			xlsx.Text(rule.Severity), xlsx.Text(rule.Category), xlsx.Text(rule.TargetFieldCode),
			xlsx.Text(rule.ErrorMessageTemplate), xlsx.Num(rule.ScoreDeduction),
			xlsx.Text(rule.RemediationStrategy), xlsx.Text(mustJSON(rule.RuleConfig)), xlsx.Text(rule.SQLTemplate),
		})
	}
	return sheet
}

func renderFieldDependenciesSheet(pkg *RulesPackage) xlsx.Sheet {
	assets := make([]string, 0, len(pkg.FieldDependencies))
	for assetCode := range pkg.FieldDependencies {
		assets = append(assets, assetCode)
	}
	sort.Strings(assets)

	sheet := xlsx.Sheet{Name: SheetFieldDependencies, Header: xlsxSheetColumns[SheetFieldDependencies]}
	for _, assetCode := range assets {
		fields := append([]string(nil), pkg.FieldDependencies[assetCode]...)
		sort.Strings(fields)
		sheet.Rows = append(sheet.Rows, []xlsx.Cell{xlsx.Text(assetCode), xlsx.Text(mustJSON(fields))})
	}
	return sheet
}

func renderDictionariesSheet(pkg *RulesPackage) xlsx.Sheet {
	dicts := append([]DictExport(nil), pkg.Dictionaries...)
	sort.Slice(dicts, func(i, j int) bool { return dicts[i].DictCode < dicts[j].DictCode })

	sheet := xlsx.Sheet{Name: SheetDictionaries, Header: xlsxSheetColumns[SheetDictionaries]}
	for _, dict := range dicts {
		sheet.Rows = append(sheet.Rows, []xlsx.Cell{xlsx.Text(dict.DictCode), xlsx.Text(mustJSON(dict.Entries))})
	}
	return sheet
}

// ParseXLSX 解析并校验 XLSX 规则包（12 §3.3）：白名单校验 → 逐行映射 → 复用 Validate。
func ParseXLSX(data []byte) (*RulesPackage, error) {
	tables, err := xlsx.Read(data)
	if err != nil {
		return nil, fmt.Errorf("解析 XLSX 规则包失败: %w", err)
	}
	if len(tables) == 0 {
		return nil, fmt.Errorf("解析 XLSX 规则包失败: 工作簿内没有任何工作表")
	}

	// 1) sheet 名白名单（大小写不敏感：Excel 用户容易手改大小写）。
	byName := map[string]*xlsx.Table{}
	for index := range tables {
		table := &tables[index]
		canonical, allowed := canonicalSheetName(table.Name)
		if !allowed {
			return nil, fmt.Errorf("XLSX 规则包含未知工作表 %q（允许：%s）",
				table.Name, strings.Join(xlsxSheetOrder, "、"))
		}
		if _, duplicated := byName[canonical]; duplicated {
			return nil, fmt.Errorf("XLSX 规则包含重复工作表 %q", canonical)
		}
		byName[canonical] = table
	}
	for _, required := range xlsxRequiredSheets {
		if _, ok := byName[required]; !ok {
			return nil, fmt.Errorf("XLSX 规则包缺少必需工作表 %q（必需：%s）",
				required, strings.Join(xlsxRequiredSheets, "、"))
		}
	}

	// 2) 列白名单与必填列。
	for name, table := range byName {
		if err := checkColumns(name, table); err != nil {
			return nil, err
		}
	}

	pkg := &RulesPackage{FormatVersion: SupportedFormatVersion}
	if err := parsePackageSheet(pkg, byName[SheetPackage]); err != nil {
		return nil, err
	}
	if table, ok := byName[SheetRules]; ok {
		rules, err := parseRulesSheet(table)
		if err != nil {
			return nil, err
		}
		pkg.Rules = rules
	}
	if table, ok := byName[SheetRuleGroups]; ok {
		groups, err := parseRuleGroupsSheet(table)
		if err != nil {
			return nil, err
		}
		pkg.RuleGroups = groups
	}
	if table, ok := byName[SheetTemplates]; ok {
		templates, err := parseTemplatesSheet(table)
		if err != nil {
			return nil, err
		}
		pkg.Templates = templates
	}
	if table, ok := byName[SheetFieldDependencies]; ok {
		dependencies, err := parseFieldDependenciesSheet(table)
		if err != nil {
			return nil, err
		}
		pkg.FieldDependencies = dependencies
	}
	if table, ok := byName[SheetDictionaries]; ok {
		dicts, err := parseDictionariesSheet(table)
		if err != nil {
			return nil, err
		}
		pkg.Dictionaries = dicts
	}

	if err := pkg.Validate(); err != nil {
		return nil, err
	}
	return pkg, nil
}

// canonicalSheetName 把工作表名归一化为白名单内的规范名。
func canonicalSheetName(name string) (string, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(name))
	for _, canonical := range xlsxSheetOrder {
		if trimmed == canonical {
			return canonical, true
		}
	}
	return "", false
}

// checkColumns 校验列白名单与必填列。
func checkColumns(name string, table *xlsx.Table) error {
	allowed := map[string]struct{}{}
	for _, column := range xlsxSheetColumns[name] {
		allowed[column] = struct{}{}
	}
	for _, column := range table.Header {
		trimmed := strings.TrimSpace(column)
		if trimmed == "" {
			continue
		}
		if _, ok := allowed[strings.ToLower(trimmed)]; !ok {
			return fmt.Errorf("工作表 %s 含未知列 %q（允许：%s）", name, trimmed,
				strings.Join(xlsxSheetColumns[name], "、"))
		}
	}
	for _, required := range xlsxRequiredColumns[name] {
		if table.HeaderIndex(required) < 0 {
			return fmt.Errorf("工作表 %s 缺少必需列 %q（允许：%s）", name, required,
				strings.Join(xlsxSheetColumns[name], "、"))
		}
	}
	return nil
}

func parsePackageSheet(pkg *RulesPackage, table *xlsx.Table) error {
	if len(table.Rows) == 0 {
		return fmt.Errorf("工作表 %s 没有数据行（需要一行包头）", SheetPackage)
	}
	row := table.Rows[0]
	if version := cellValue(table, row, "format_version"); version != "" {
		pkg.FormatVersion = version
	}
	pkg.Package = PackageMeta{
		Name:        cellValue(table, row, "name"),
		Description: cellValue(table, row, "description"),
		ExportedBy:  cellValue(table, row, "exported_by"),
		ExportedAt:  cellValue(table, row, "exported_at"),
		TenantCode:  cellValue(table, row, "tenant_code"),
	}
	return nil
}

func parseRulesSheet(table *xlsx.Table) ([]RuleExport, error) {
	rules := make([]RuleExport, 0, len(table.Rows))
	for index, row := range table.Rows {
		// XLSX 无 ref 列：ref 取编码（包内编码唯一，Validate 已保证）。
		code := strings.TrimSpace(cellValue(table, row, "rule_code"))
		rule := RuleExport{
			RuleCode:             cellValue(table, row, "rule_code"),
			RuleName:             cellValue(table, row, "rule_name"),
			RuleType:             cellValue(table, row, "rule_type"),
			Severity:             cellValue(table, row, "severity"),
			Category:             cellValue(table, row, "category"),
			TargetFieldCode:      cellValue(table, row, "target_field_code"),
			ErrorMessageTemplate: cellValue(table, row, "error_message_template"),
			RemediationStrategy:  cellValue(table, row, "remediation_strategy"),
			// sql_template 原样保留（含末尾换行）：与 YAML 包及库内已存版本保持逐字一致。
			SQLTemplate: table.Column(row, "sql_template"),
			Ref:         code,
		}
		score, err := parseScore(cellValue(table, row, "score_deduction"))
		if err != nil {
			return nil, fmt.Errorf("工作表 %s 第 %d 行：%w", SheetRules, rowNumber(index), err)
		}
		rule.ScoreDeduction = score
		if raw := cellValue(table, row, "rule_config"); raw != "" {
			config := map[string]any{}
			if err := json.Unmarshal([]byte(raw), &config); err != nil {
				return nil, fmt.Errorf("工作表 %s 第 %d 行：rule_config 不是合法 JSON 对象: %w",
					SheetRules, rowNumber(index), err)
			}
			rule.RuleConfig = config
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func parseRuleGroupsSheet(table *xlsx.Table) ([]RuleGroupExport, error) {
	groups := make([]RuleGroupExport, 0, len(table.Rows))
	for index, row := range table.Rows {
		code := strings.TrimSpace(cellValue(table, row, "group_code"))
		refs, err := parseRefOrders(cellValue(table, row, "rules"))
		if err != nil {
			return nil, fmt.Errorf("工作表 %s 第 %d 行：rules %w", SheetRuleGroups, rowNumber(index), err)
		}
		groups = append(groups, RuleGroupExport{
			Ref:           code,
			GroupCode:     code,
			GroupName:     cellValue(table, row, "group_name"),
			LogicOperator: cellValue(table, row, "logic_operator"),
			RuleRefs:      refs,
		})
	}
	return groups, nil
}

func parseTemplatesSheet(table *xlsx.Table) ([]TemplateExport, error) {
	templates := make([]TemplateExport, 0, len(table.Rows))
	for index, row := range table.Rows {
		code := strings.TrimSpace(cellValue(table, row, "template_code"))
		assets, err := parseTemplateAssets(cellValue(table, row, "assets"))
		if err != nil {
			return nil, fmt.Errorf("工作表 %s 第 %d 行：assets %w", SheetTemplates, rowNumber(index), err)
		}
		refs, err := parseRefOrders(cellValue(table, row, "rules"))
		if err != nil {
			return nil, fmt.Errorf("工作表 %s 第 %d 行：rules %w", SheetTemplates, rowNumber(index), err)
		}
		templates = append(templates, TemplateExport{
			Ref:          code,
			TemplateCode: code,
			TemplateName: cellValue(table, row, "template_name"),
			Category:     cellValue(table, row, "category"),
			Description:  cellValue(table, row, "description"),
			Assets:       assets,
			Rules:        refs,
		})
	}
	return templates, nil
}

func parseFieldDependenciesSheet(table *xlsx.Table) (map[string][]string, error) {
	dependencies := map[string][]string{}
	for index, row := range table.Rows {
		assetCode := strings.TrimSpace(cellValue(table, row, "asset_code"))
		if assetCode == "" {
			continue
		}
		raw := cellValue(table, row, "required_fields")
		fields, err := parseStringList(raw)
		if err != nil {
			return nil, fmt.Errorf("工作表 %s 第 %d 行：required_fields %w",
				SheetFieldDependencies, rowNumber(index), err)
		}
		dependencies[assetCode] = fields
	}
	return dependencies, nil
}

func parseDictionariesSheet(table *xlsx.Table) ([]DictExport, error) {
	dicts := make([]DictExport, 0, len(table.Rows))
	for index, row := range table.Rows {
		dictCode := strings.TrimSpace(cellValue(table, row, "dict_code"))
		if dictCode == "" {
			continue
		}
		entries := []DictEntryRow{}
		if raw := cellValue(table, row, "entries"); raw != "" {
			if err := json.Unmarshal([]byte(raw), &entries); err != nil {
				return nil, fmt.Errorf("工作表 %s 第 %d 行：entries 不是合法 JSON 数组: %w",
					SheetDictionaries, rowNumber(index), err)
			}
		}
		dicts = append(dicts, DictExport{DictCode: dictCode, Entries: entries})
	}
	return dicts, nil
}

// parseTemplateAssets 解析 assets 列：数组元素可为对象（asset_code/asset_alias/required_for_run）
// 或简写字符串（资产编码，别名默认同编码）——后者便于业务人员手填。
func parseTemplateAssets(raw string) ([]TemplateAssetExport, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
		return nil, fmt.Errorf("不是合法 JSON 数组: %w", err)
	}
	assets := make([]TemplateAssetExport, 0, len(items))
	for _, item := range items {
		text := strings.TrimSpace(string(item))
		if strings.HasPrefix(text, `"`) {
			code := ""
			if err := json.Unmarshal(item, &code); err != nil {
				return nil, fmt.Errorf("资产编码解析失败: %w", err)
			}
			code = strings.TrimSpace(code)
			assets = append(assets, TemplateAssetExport{AssetCode: code, AssetAlias: code})
			continue
		}
		var asset TemplateAssetExport
		if err := json.Unmarshal(item, &asset); err != nil {
			return nil, fmt.Errorf("资产绑定解析失败: %w", err)
		}
		if strings.TrimSpace(asset.AssetAlias) == "" {
			asset.AssetAlias = strings.TrimSpace(asset.AssetCode)
		}
		assets = append(assets, asset)
	}
	return assets, nil
}

// parseRefOrders 解析"编码有序列表"：元素为字符串（编码）或对象（ref/code + order）。
//
// 顺序口径：字符串元素用其在列表中的位置（从 1 开始）；对象元素显式给出 order 时以 order 为准。
func parseRefOrders(raw string) ([]RefOrder, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
		if strings.HasPrefix(trimmed, "[") {
			// 看着像 JSON 但解析失败：如实报错，不猜测（避免把坏数据当编码列表）。
			return nil, fmt.Errorf("不是合法 JSON 数组: %w", err)
		}
		// 兼容业务人员手填的逗号/顿号分隔写法。
		return parseRefOrdersFromList(trimmed), nil
	}
	refs := make([]RefOrder, 0, len(items))
	for index, item := range items {
		text := strings.TrimSpace(string(item))
		if strings.HasPrefix(text, `"`) {
			code := ""
			if err := json.Unmarshal(item, &code); err != nil {
				return nil, fmt.Errorf("引用解析失败: %w", err)
			}
			refs = append(refs, RefOrder{Ref: strings.TrimSpace(code), Order: index + 1})
			continue
		}
		entry := struct {
			Ref   string `json:"ref"`
			Code  string `json:"code"`
			Order int    `json:"order"`
		}{}
		if err := json.Unmarshal(item, &entry); err != nil {
			return nil, fmt.Errorf("引用解析失败: %w", err)
		}
		ref := strings.TrimSpace(entry.Ref)
		if ref == "" {
			ref = strings.TrimSpace(entry.Code)
		}
		order := entry.Order
		if order <= 0 {
			order = index + 1
		}
		refs = append(refs, RefOrder{Ref: ref, Order: order})
	}
	return refs, nil
}

// parseRefOrdersFromList 解析逗号/顿号/分号/空白分隔的编码列表（手填容错）。
func parseRefOrdersFromList(raw string) []RefOrder {
	fields := strings.FieldsFunc(raw, func(char rune) bool {
		return char == ',' || char == '，' || char == '、' || char == ';' || char == '；' ||
			char == '\n' || char == '\r' || char == '\t' || char == ' '
	})
	refs := make([]RefOrder, 0, len(fields))
	for _, field := range fields {
		code := strings.Trim(strings.TrimSpace(field), `"'`)
		if code == "" {
			continue
		}
		refs = append(refs, RefOrder{Ref: code, Order: len(refs) + 1})
	}
	return refs
}

// parseStringList 解析字符串数组；非 JSON 时按逗号/顿号/空白分隔（手填容错）。
func parseStringList(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	values := []string{}
	if err := json.Unmarshal([]byte(trimmed), &values); err != nil {
		for _, field := range strings.FieldsFunc(trimmed, func(char rune) bool {
			return char == ',' || char == '，' || char == '、' || char == ';' || char == '；' ||
				char == '\n' || char == '\r' || char == '\t' || char == ' '
		}) {
			values = append(values, strings.TrimSpace(field))
		}
	}
	cleaned := make([]string, 0, len(values))
	seen := map[string]struct{}{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, duplicated := seen[value]; duplicated {
			continue
		}
		seen[value] = struct{}{}
		cleaned = append(cleaned, value)
	}
	sort.Strings(cleaned)
	return cleaned, nil
}

// parseScore 解析分值（空 → 0）。
func parseScore(raw string) (float64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	value, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return 0, fmt.Errorf("score_deduction 不是数字：%q", trimmed)
	}
	return value, nil
}

// cellValue 按列名取值（大小写/空白不敏感）。
func cellValue(table *xlsx.Table, row []string, column string) string {
	return strings.TrimSpace(table.Column(row, column))
}

// rowNumber 把数据行下标换算为表格行号（表头占第 1 行），用于可读的报错定位。
func rowNumber(index int) int { return index + 2 }

// refToCodeMap 建立 ref → 编码映射（导出时把内部 ref 引用改写为对业务人员可读的编码）。
func refToCodeMap(pkg *RulesPackage) map[string]string {
	mapping := map[string]string{}
	for _, rule := range pkg.Rules {
		if rule.Ref != "" {
			mapping[rule.Ref] = rule.RuleCode
		}
	}
	for _, group := range pkg.RuleGroups {
		if group.Ref != "" {
			mapping[group.Ref] = group.GroupCode
		}
	}
	for _, template := range pkg.Templates {
		if template.Ref != "" {
			mapping[template.Ref] = template.TemplateCode
		}
	}
	return mapping
}

// refOrdersToCodes 把带顺序的引用列表改写为编码列表（保持顺序）。
//
// 若引用无法映射到编码（数据异常），保留原引用字面量：导入侧会因校验失败而报错，
// 而不是静默丢弃该引用。
func refOrdersToCodes(refs []RefOrder, refToCode map[string]string) []string {
	codes := make([]string, 0, len(refs))
	for _, ref := range refs {
		if code, ok := refToCode[ref.Ref]; ok {
			codes = append(codes, code)
			continue
		}
		codes = append(codes, ref.Ref)
	}
	return codes
}

// mustJSON 序列化为 JSON 文本（导出用；失败时返回空串，不阻断整包导出）。
func mustJSON(value any) string {
	if value == nil {
		return ""
	}
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(data)
}
