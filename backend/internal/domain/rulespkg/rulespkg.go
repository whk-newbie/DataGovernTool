// Package rulespkg 实现质控规则包的导入导出模型（12 §三/§四）。
//
// 设计要点：
//   - YAML 包内规则间用 `ref` 相互引用（模板→规则/组、组→规则），避免重复定义；
//   - `sql_template` 保存**宏文本**而非编译后 SQL（编译产物随环境变化，导入后重编译）；
//   - 包内对象**不写死 version**：导入侧按冲突策略重新分配版本（12 §3.2 G2）；
//   - `field_dependencies` 由导出侧自动提取，供导入侧不查目标库即可做字段级比对（G6）。
//
// 本包为纯函数（解析/校验/冲突分析/依赖提取/渲染），不访问数据库。
package rulespkg

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// SupportedFormatVersion 是当前支持的包格式版本。
const SupportedFormatVersion = "1.0"

// 支持的包格式（12 §3.1：YAML 面向系统交换，XLSX 面向业务人员整理核对）。
const (
	FormatYAML = "yaml"
	FormatXLSX = "xlsx"
)

// NormalizeFormat 归一化格式名（大小写/空白不敏感，兼容 .yml/.xlsx 文件名扩展名）；
// 无法识别时返回空串，由调用方决定如何报错。
func NormalizeFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(strings.TrimPrefix(format, "."))) {
	case "yaml", "yml":
		return FormatYAML
	case "xlsx":
		return FormatXLSX
	default:
		return ""
	}
}

// ParseAs 按格式解析规则包（12 §3.1 单一内部模型：两种格式解析为同一 RulesPackage 后走同一流程）。
func ParseAs(format string, data []byte) (*RulesPackage, error) {
	switch NormalizeFormat(format) {
	case FormatXLSX:
		return ParseXLSX(data)
	default:
		return Parse(data)
	}
}

// RenderAs 按格式渲染规则包。
func RenderAs(format string, pkg *RulesPackage) ([]byte, error) {
	switch NormalizeFormat(format) {
	case FormatXLSX:
		return RenderXLSX(pkg)
	default:
		return Render(pkg)
	}
}

// 冲突分析结论（12 §5.4 conflict_analysis）。
const (
	ConflictWillCreate = "will_create"
	ConflictNewVersion = "new_version"
	ConflictSkip       = "skip"
	ConflictConflict   = "conflict"
)

// 字段核验结论（12 §5.3）。
const (
	FieldVerified  = "verified"
	FieldMissing   = "missing_fields"
	FieldAssetMiss = "asset_missing"
	FieldNotRun    = "not_run"
)

// RulesPackage 是规则包根结构（12 §四 RulesPackage）。
type RulesPackage struct {
	FormatVersion string            `yaml:"format_version" json:"format_version"`
	Package       PackageMeta       `yaml:"package" json:"package"`
	Dictionaries  []DictExport      `yaml:"dictionaries,omitempty" json:"dictionaries,omitempty"`
	Templates     []TemplateExport  `yaml:"templates" json:"templates"`
	RuleGroups    []RuleGroupExport `yaml:"rule_groups,omitempty" json:"rule_groups,omitempty"`
	Rules         []RuleExport      `yaml:"rules" json:"rules"`
	// FieldDependencies：asset_code → 本包规则用到的字段（导出侧自动提取）。
	FieldDependencies map[string][]string `yaml:"field_dependencies,omitempty" json:"field_dependencies,omitempty"`
}

// PackageMeta 是包元信息。
type PackageMeta struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	ExportedBy  string `yaml:"exported_by,omitempty" json:"exported_by,omitempty"`
	ExportedAt  string `yaml:"exported_at,omitempty" json:"exported_at,omitempty"`
	// TenantCode 仅用于展示，导入侧不信任（12 §5.2 目标租户以会话为准）。
	TenantCode string `yaml:"tenant_code,omitempty" json:"tenant_code,omitempty"`
}

// DictExport 是数据字典导出条目。
type DictExport struct {
	DictCode string         `yaml:"dict_code" json:"dict_code"`
	Entries  []DictEntryRow `yaml:"entries" json:"entries"`
}

// DictEntryRow 是字典项。
type DictEntryRow struct {
	EntryCode  string `yaml:"entry_code" json:"entry_code"`
	EntryValue string `yaml:"entry_value" json:"entry_value"`
	SortOrder  int    `yaml:"sort_order,omitempty" json:"sort_order,omitempty"`
}

// RuleExport 是规则导出条目（`ref` 供模板/组引用）。
type RuleExport struct {
	Ref                  string         `yaml:"ref" json:"ref"`
	RuleCode             string         `yaml:"rule_code" json:"rule_code"`
	RuleName             string         `yaml:"rule_name" json:"rule_name"`
	RuleType             string         `yaml:"rule_type" json:"rule_type"`
	Severity             string         `yaml:"severity,omitempty" json:"severity,omitempty"`
	Category             string         `yaml:"category,omitempty" json:"category,omitempty"`
	TargetFieldCode      string         `yaml:"target_field_code,omitempty" json:"target_field_code,omitempty"`
	ErrorMessageTemplate string         `yaml:"error_message_template,omitempty" json:"error_message_template,omitempty"`
	ScoreDeduction       float64        `yaml:"score_deduction,omitempty" json:"score_deduction,omitempty"`
	RemediationStrategy  string         `yaml:"remediation_strategy,omitempty" json:"remediation_strategy,omitempty"`
	SQLTemplate          string         `yaml:"sql_template,omitempty" json:"sql_template,omitempty"`
	RuleConfig           map[string]any `yaml:"rule_config,omitempty" json:"rule_config,omitempty"`
}

// RuleGroupExport 是规则组导出条目。
type RuleGroupExport struct {
	Ref           string     `yaml:"ref" json:"ref"`
	GroupCode     string     `yaml:"group_code" json:"group_code"`
	GroupName     string     `yaml:"group_name" json:"group_name"`
	LogicOperator string     `yaml:"logic_operator,omitempty" json:"logic_operator,omitempty"`
	RuleRefs      []RefOrder `yaml:"rules" json:"rules"`
}

// RefOrder 是带顺序的引用（组内规则/模板内成员）。
type RefOrder struct {
	Ref   string `yaml:"ref" json:"ref"`
	Order int    `yaml:"order" json:"order"`
}

// TemplateAssetExport 是模板的资产绑定。
type TemplateAssetExport struct {
	AssetCode      string `yaml:"asset_code" json:"asset_code"`
	AssetAlias     string `yaml:"asset_alias" json:"asset_alias"`
	RequiredForRun bool   `yaml:"required_for_run,omitempty" json:"required_for_run,omitempty"`
}

// TemplateExport 是模板导出条目。
type TemplateExport struct {
	Ref          string                `yaml:"ref" json:"ref"`
	TemplateCode string                `yaml:"template_code" json:"template_code"`
	TemplateName string                `yaml:"template_name" json:"template_name"`
	Category     string                `yaml:"category,omitempty" json:"category,omitempty"`
	Description  string                `yaml:"description,omitempty" json:"description,omitempty"`
	Assets       []TemplateAssetExport `yaml:"assets" json:"assets"`
	Rules        []RefOrder            `yaml:"rules,omitempty" json:"rules,omitempty"`
}

// Parse 解析并校验 YAML 规则包（12 §3.2）。
func Parse(data []byte) (*RulesPackage, error) {
	pkg := &RulesPackage{}
	if err := yaml.Unmarshal(data, pkg); err != nil {
		return nil, fmt.Errorf("解析规则包失败: %w", err)
	}
	if err := pkg.Validate(); err != nil {
		return nil, err
	}
	return pkg, nil
}

// Validate 执行静态校验：格式版本、必填项、引用完整性（12 §5.2）。
func (p *RulesPackage) Validate() error {
	var problems []string

	if strings.TrimSpace(p.FormatVersion) == "" {
		problems = append(problems, "缺少 format_version")
	} else if p.FormatVersion != SupportedFormatVersion {
		problems = append(problems, fmt.Sprintf("不支持的 format_version：%s（当前支持 %s）", p.FormatVersion, SupportedFormatVersion))
	}
	if strings.TrimSpace(p.Package.Name) == "" {
		problems = append(problems, "缺少 package.name")
	}
	if len(p.Rules) == 0 {
		problems = append(problems, "包内没有任何规则")
	}

	// 规则：ref/编码/类型/自定义 SQL 必填。
	ruleRefs := map[string]struct{}{}
	ruleCodes := map[string]struct{}{}
	for index, rule := range p.Rules {
		label := fmt.Sprintf("rules[%d]", index)
		if strings.TrimSpace(rule.Ref) == "" {
			problems = append(problems, label+" 缺少 ref（模板/组引用需要）")
		} else if _, duplicated := ruleRefs[rule.Ref]; duplicated {
			problems = append(problems, "规则 ref 重复："+rule.Ref)
		} else {
			ruleRefs[rule.Ref] = struct{}{}
		}
		if strings.TrimSpace(rule.RuleCode) == "" {
			problems = append(problems, label+" 缺少 rule_code")
		} else {
			if _, duplicated := ruleCodes[rule.RuleCode]; duplicated {
				problems = append(problems, "规则编码重复："+rule.RuleCode)
			}
			ruleCodes[rule.RuleCode] = struct{}{}
		}
		switch rule.RuleType {
		case "custom_sql":
			if strings.TrimSpace(rule.SQLTemplate) == "" {
				problems = append(problems, label+"（custom_sql）缺少 sql_template")
			}
		case "":
			problems = append(problems, label+" 缺少 rule_type")
		}
	}

	// 规则组：编码与成员引用。
	groupRefs := map[string]struct{}{}
	for index, group := range p.RuleGroups {
		label := fmt.Sprintf("rule_groups[%d]", index)
		if strings.TrimSpace(group.GroupCode) == "" {
			problems = append(problems, label+" 缺少 group_code")
		}
		if strings.TrimSpace(group.Ref) == "" {
			problems = append(problems, label+" 缺少 ref")
		} else if _, duplicated := groupRefs[group.Ref]; duplicated {
			problems = append(problems, "规则组 ref 重复："+group.Ref)
		} else {
			groupRefs[group.Ref] = struct{}{}
		}
		if len(group.RuleRefs) == 0 {
			problems = append(problems, label+" 没有任何规则成员")
		}
		for _, ref := range group.RuleRefs {
			if _, ok := ruleRefs[ref.Ref]; !ok {
				problems = append(problems, fmt.Sprintf("%s 引用了不存在的规则 ref：%s", label, ref.Ref))
			}
		}
	}

	// 模板：资产绑定与成员引用。
	seenAssetAlias := map[string]struct{}{}
	for index, template := range p.Templates {
		label := fmt.Sprintf("templates[%d]", index)
		if strings.TrimSpace(template.TemplateCode) == "" {
			problems = append(problems, label+" 缺少 template_code")
		}
		if len(template.Assets) == 0 {
			problems = append(problems, label+" 未绑定任何资产")
		}
		for _, asset := range template.Assets {
			if strings.TrimSpace(asset.AssetCode) == "" || strings.TrimSpace(asset.AssetAlias) == "" {
				problems = append(problems, label+" 的资产绑定缺少 asset_code/asset_alias")
			}
			if _, duplicated := seenAssetAlias[asset.AssetAlias]; duplicated {
				problems = append(problems, "资产别名在同一包内重复："+asset.AssetAlias)
			}
			seenAssetAlias[asset.AssetAlias] = struct{}{}
		}
		for _, ref := range template.Rules {
			if _, ok := ruleRefs[ref.Ref]; ok {
				continue
			}
			if _, ok := groupRefs[ref.Ref]; !ok {
				problems = append(problems, fmt.Sprintf("%s 引用了不存在的 ref：%s", label, ref.Ref))
			}
		}
	}

	if len(problems) > 0 {
		return fmt.Errorf("规则包静态校验失败: %s", strings.Join(problems, "; "))
	}
	return nil
}

// assetMacroPattern 匹配 `{{asset:alias}} [AS] sql_alias` 形态（05 号 QC SQL 的标准写法）。
var assetMacroPattern = regexp.MustCompile(`\{\{\s*asset\s*:\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}\s*(?:AS\s+)?([A-Za-z_][A-Za-z0-9_]*)?`)

// qualifiedColumnPattern 匹配 `alias.column` 列引用。
var qualifiedColumnPattern = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\.([A-Za-z_][A-Za-z0-9_]*)\b`)

// fieldCodeLiteralPattern 匹配 `'xxx' AS field_code` 形态的显式字段标注。
var fieldCodeLiteralPattern = regexp.MustCompile(`'([A-Za-z_][A-Za-z0-9_]*)'\s+AS\s+field_code`)

// ExtractFieldDependencies 提取字段依赖清单（12 §4.2 G6）。
//
// 实现说明（与 12 §4.2 的三种来源对齐）：
//  1. `{{asset:alias}} [AS] p` 建立 SQL 别名 → 资产别名映射，再按 `p.column` 归集列引用；
//  2. `'field' AS field_code` 显式字段标注（规则返回值的字段名）；
//  3. `target_field_code` 显式目标字段。
//
// 注意：**不使用** contract.ExtractDependencies——那套占位符方言是 12 §3.2 的
// 规则模板变量（{{asset}} / {{asset:field}}），与 05 号资产宏 `{{asset:alias}}` 语义不同，
// 混用会把 `asset` 误当资产码。
func (p *RulesPackage) ExtractFieldDependencies() map[string][]string {
	aliasToAsset := map[string]string{}
	for _, template := range p.Templates {
		for _, asset := range template.Assets {
			aliasToAsset[asset.AssetAlias] = asset.AssetCode
		}
	}

	collected := map[string]map[string]struct{}{}
	add := func(assetCode, field string) {
		assetCode, field = strings.TrimSpace(assetCode), strings.TrimSpace(field)
		if assetCode == "" || field == "" {
			return
		}
		if _, ok := collected[assetCode]; !ok {
			collected[assetCode] = map[string]struct{}{}
		}
		collected[assetCode][field] = struct{}{}
	}

	for _, rule := range p.Rules {
		sqlAliasToAsset := map[string]string{}
		referencedAssets := make([]string, 0, 2)
		for _, match := range assetMacroPattern.FindAllStringSubmatch(rule.SQLTemplate, -1) {
			assetAlias := match[1]
			sqlAlias := match[2]
			assetCode, ok := aliasToAsset[assetAlias]
			if !ok {
				assetCode = assetAlias // 未在模板绑定中出现：按资产码字面处理（预览阶段会判 asset_missing）
			}
			if sqlAlias == "" {
				sqlAlias = assetAlias
			}
			sqlAliasToAsset[sqlAlias] = assetCode
			referencedAssets = append(referencedAssets, assetCode)
		}

		// 1) alias.column 列引用。
		for _, match := range qualifiedColumnPattern.FindAllStringSubmatch(rule.SQLTemplate, -1) {
			qualifier, column := match[1], match[2]
			if assetCode, ok := sqlAliasToAsset[qualifier]; ok {
				add(assetCode, column)
			}
		}

		// 2) 'xxx' AS field_code 显式标注。
		literalFields := make([]string, 0, 2)
		for _, match := range fieldCodeLiteralPattern.FindAllStringSubmatch(rule.SQLTemplate, -1) {
			literalFields = append(literalFields, match[1])
		}

		// 3) target_field_code 与显式标注归属到本规则引用的资产（无引用时归入全部绑定资产）。
		targets := referencedAssets
		if len(targets) == 0 {
			for _, assetCode := range aliasToAsset {
				targets = append(targets, assetCode)
			}
		}
		seenTarget := map[string]struct{}{}
		for _, assetCode := range targets {
			if _, duplicated := seenTarget[assetCode]; duplicated {
				continue
			}
			seenTarget[assetCode] = struct{}{}
			if rule.TargetFieldCode != "" {
				add(assetCode, rule.TargetFieldCode)
			}
			for _, field := range literalFields {
				add(assetCode, field)
			}
		}
	}

	result := make(map[string][]string, len(collected))
	for assetCode, fields := range collected {
		list := make([]string, 0, len(fields))
		for field := range fields {
			list = append(list, field)
		}
		sort.Strings(list)
		result[assetCode] = list
	}
	return result
}

// ExistingObject 是目标租户已存在的对象（冲突分析输入）。
type ExistingObject struct {
	Code    string
	Version string
	Status  string
}

// ObjectConflict 是单对象的冲突分析结论（12 §5.4）。
type ObjectConflict struct {
	ObjectType      string `json:"object_type"`
	Code            string `json:"code"`
	Status          string `json:"status"`
	ExistingVersion string `json:"existing_version,omitempty"`
	Message         string `json:"message,omitempty"`
}

// AnalyzeConflicts 逐对象分析导入冲突（12 §5.4 conflict_analysis）。
//
// 口径：
//   - 目标不存在 → will_create；
//   - 已存在且内容不同 → new_version（导入侧分配新版本，不改动已发布版本）；
//   - 已存在且同名同类型 → 交由调用方按策略处理（此处标记 new_version 并给出提示）。
func (p *RulesPackage) AnalyzeConflicts(existingRules, existingTemplates map[string]ExistingObject) []ObjectConflict {
	conflicts := make([]ObjectConflict, 0, len(p.Rules)+len(p.Templates))

	for _, rule := range p.Rules {
		existing, found := existingRules[rule.RuleCode]
		if !found {
			conflicts = append(conflicts, ObjectConflict{ObjectType: "rule", Code: rule.RuleCode, Status: ConflictWillCreate})
			continue
		}
		conflicts = append(conflicts, ObjectConflict{
			ObjectType: "rule", Code: rule.RuleCode, Status: ConflictNewVersion,
			ExistingVersion: existing.Version,
			Message:         "目标已存在同编码规则，将按新版本草稿导入（不覆盖已发布版本）",
		})
	}

	for _, template := range p.Templates {
		existing, found := existingTemplates[template.TemplateCode]
		if !found {
			conflicts = append(conflicts, ObjectConflict{ObjectType: "template", Code: template.TemplateCode, Status: ConflictWillCreate})
			continue
		}
		conflicts = append(conflicts, ObjectConflict{
			ObjectType: "template", Code: template.TemplateCode, Status: ConflictNewVersion,
			ExistingVersion: existing.Version,
			Message:         "目标已存在同编码模板，将按新版本草稿导入",
		})
	}

	sort.Slice(conflicts, func(i, j int) bool {
		if conflicts[i].ObjectType != conflicts[j].ObjectType {
			return conflicts[i].ObjectType < conflicts[j].ObjectType
		}
		return conflicts[i].Code < conflicts[j].Code
	})
	return conflicts
}

// Render 把包渲染为 YAML（导出侧使用，12 §4.2 第 4 步）。
func Render(pkg *RulesPackage) ([]byte, error) {
	if pkg.FormatVersion == "" {
		pkg.FormatVersion = SupportedFormatVersion
	}
	if pkg.FieldDependencies == nil {
		pkg.FieldDependencies = pkg.ExtractFieldDependencies()
	}
	data, err := yaml.Marshal(pkg)
	if err != nil {
		return nil, fmt.Errorf("渲染规则包失败: %w", err)
	}
	header := "# RPA 数据治理平台 · 质控规则包（format_version=" + pkg.FormatVersion + "）\n" +
		"# 说明：sql_template 保存宏文本，导入后由 05 编译器重编译；包内对象不写死 version。\n"
	return append([]byte(header), data...), nil
}
