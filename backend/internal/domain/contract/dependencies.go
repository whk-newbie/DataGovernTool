package contract

import (
	"regexp"
	"sort"
	"strings"
)

// fieldPlaceholderPattern 匹配模板占位符 {{asset:alias.field}} / {{asset:alias}}（12 §3.2）。
//
// 说明：M2 提供基于占位符与列引用的**保守提取**；基于 SQL AST 的精确提取随 05 号编译器
// （M4）落地后替换本实现，二者输出结构一致（asset_code → 字段清单），上层无需改动。
var fieldPlaceholderPattern = regexp.MustCompile(`\{\{\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*(?::\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*)?(?:\:\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*)?\}\}`)

// sqlIdentifierPattern 匹配 SQL 中的裸标识符（用于 custom_sql 列引用提取）。
var sqlIdentifierPattern = regexp.MustCompile(`\b([a-z_][a-z0-9_]{1,62})\b`)

// sqlNoiseWords 是提取列引用时必须排除的 SQL 关键字与函数名。
var sqlNoiseWords = map[string]struct{}{
	"select": {}, "from": {}, "where": {}, "and": {}, "or": {}, "not": {}, "null": {},
	"is": {}, "in": {}, "as": {}, "join": {}, "left": {}, "right": {}, "inner": {}, "outer": {},
	"on": {}, "group": {}, "by": {}, "order": {}, "having": {}, "limit": {}, "offset": {},
	"case": {}, "when": {}, "then": {}, "else": {}, "end": {}, "distinct": {}, "count": {},
	"sum": {}, "avg": {}, "min": {}, "max": {}, "coalesce": {}, "cast": {}, "upper": {},
	"lower": {}, "trim": {}, "length": {}, "substring": {}, "now": {}, "date": {}, "interval": {},
	"true": {}, "false": {}, "union": {}, "all": {}, "exists": {}, "between": {}, "like": {},
	"ilike": {}, "asc": {}, "desc": {}, "with": {}, "public": {},
}

// Dependency 描述一个规则对某资产字段的依赖（12 §3.2 field_dependencies 的元素形态）。
type Dependency struct {
	AssetCode      string   `json:"asset_code"`
	AssetAlias     string   `json:"asset_alias,omitempty"`
	RequiredFields []string `json:"required_fields"`
}

// ExtractDependencies 从规则定义（目标字段 + SQL 模板 + 配置）中提取字段依赖清单。
//
// 返回值按 asset_code 聚合、字段去重并排序，保证“同一规则多次解析结果稳定”，
// 便于导入侧与目标契约字段集做集合比对（12 §5.3）。
func ExtractDependencies(targetAssetCode string, sqlTemplate string, referencedTexts ...string) []Dependency {
	collected := map[string]map[string]struct{}{}

	add := func(assetCode, field string) {
		assetCode = strings.ToLower(strings.TrimSpace(assetCode))
		field = strings.ToLower(strings.TrimSpace(field))
		if assetCode == "" || field == "" {
			return
		}
		if _, ok := collected[assetCode]; !ok {
			collected[assetCode] = map[string]struct{}{}
		}
		collected[assetCode][field] = struct{}{}
	}

	// 1. 目标资产由规则自身声明（target_field_code 所在资产）。
	add(targetAssetCode, targetFieldFromSQL(sqlTemplate))

	// 2. 模板占位符：{{asset}}、{{asset:field}}、{{asset:alias:field}} 三种书写。
	for _, text := range append([]string{sqlTemplate}, referencedTexts...) {
		for _, match := range fieldPlaceholderPattern.FindAllStringSubmatch(text, -1) {
			assetCode := strings.ToLower(match[1])
			field := ""
			switch {
			case match[3] != "":
				field = match[3]
			case match[2] != "" && match[2] != assetCode:
				field = match[2]
			}
			add(assetCode, field)
		}
	}

	// 3. SQL 列引用（保守提取）：先剔除占位符片段（已在第 2 步处理），
	//    再排除关键字/函数名与资产码本身（{{asset}} 会被正则扫到 asset 名，属噪声）。
	stripped := fieldPlaceholderPattern.ReplaceAllString(sqlTemplate, " ")
	for _, identifier := range sqlIdentifierPattern.FindAllString(strings.ToLower(stripped), -1) {
		if _, noise := sqlNoiseWords[identifier]; noise {
			continue
		}
		if identifier == strings.ToLower(targetAssetCode) {
			continue
		}
		add(targetAssetCode, identifier)
	}

	dependencies := make([]Dependency, 0, len(collected))
	for assetCode, fields := range collected {
		if len(fields) == 0 {
			continue
		}
		list := make([]string, 0, len(fields))
		for field := range fields {
			list = append(list, field)
		}
		sort.Strings(list)
		dependencies = append(dependencies, Dependency{AssetCode: assetCode, RequiredFields: list})
	}
	sort.Slice(dependencies, func(i, j int) bool { return dependencies[i].AssetCode < dependencies[j].AssetCode })
	return dependencies
}

// targetFieldFromSQL 从 SQL 模板中提取目标字段（形如 target_field_code = xxx 或 xxx = ...）。
//
// 简化实现：识别 `target_field_code` 后的标识符；未识别时返回空。
func targetFieldFromSQL(sqlTemplate string) string {
	lowered := strings.ToLower(sqlTemplate)
	index := strings.Index(lowered, "target_field_code")
	if index < 0 {
		return ""
	}
	rest := lowered[index+len("target_field_code"):]
	rest = strings.TrimLeft(rest, " \t=:'\"")
	match := sqlIdentifierPattern.FindString(rest)
	if _, noise := sqlNoiseWords[match]; noise {
		return ""
	}
	return match
}

// CompareDependencies 把依赖清单与目标契约字段集比对（12 §5.3 字段核验判定）。
//
// 返回：
//
//	verified        —— 全部依赖字段存在；
//	missing_fields  —— 资产存在但部分字段缺失（列出缺失项）；
//	asset_missing   —— 目标租户未绑定该资产契约。
func CompareDependencies(dependencies []Dependency, contractFields map[string][]string) (status string, missing map[string][]string) {
	missing = map[string][]string{}
	if len(dependencies) == 0 {
		return "verified", missing
	}
	assetMissing := false
	for _, dependency := range dependencies {
		fields, exists := contractFields[dependency.AssetCode]
		if !exists {
			assetMissing = true
			continue
		}
		available := make(map[string]struct{}, len(fields))
		for _, field := range fields {
			available[field] = struct{}{}
		}
		for _, required := range dependency.RequiredFields {
			if _, ok := available[required]; !ok {
				missing[dependency.AssetCode] = append(missing[dependency.AssetCode], required)
			}
		}
	}
	if len(missing) > 0 {
		return "missing_fields", missing
	}
	if assetMissing {
		return "asset_missing", missing
	}
	return "verified", missing
}
