// Package contract 实现数据契约的领域逻辑：字段模型、变更分级、DDL 生成与依赖提取。
//
// 设计依据：
//   - 06 §三（字段类型映射）、§5.1（变更检测）、§十二（变更分级与兼容矩阵）、
//     §十四（publish 触发的 DDL）、§十五（主流程编排）、§十九（验收用例）；
//   - 15 §3.4（capture_{asset_code} 权威模板：PK 含分区键、16 个 HASH 分区）；
//   - 03 §9（qc_scope 视图：租户 + 批次 + 机构范围，参数缺省拒绝）；
//   - 17 §六（标识符 63 字节与保留字防护）。
//
// 本包为纯函数：不访问数据库、不依赖 gin，便于对“分级判定/DDL 生成”的边界做穷举测试。
// 所有进入 SQL 的标识符都必须经过本包校验（拒绝拼接注入）。
package contract

import (
	"fmt"
	"regexp"
	"strings"
)

// 字段类型（06 §三 类型映射表；含 02 §4.3 注释中的 7 型与文档提到的 text/bigint，共 9 型）。
const (
	TypeString   = "string"
	TypeText     = "text"
	TypeInteger  = "integer"
	TypeBigint   = "bigint"
	TypeFloat    = "float"
	TypeBoolean  = "boolean"
	TypeDate     = "date"
	TypeDatetime = "datetime"
	TypeJSON     = "json"
)

// 默认长度与精度（06 §3.1 的默认值）。
const (
	DefaultMaxLength  = 255
	DefaultPrecision  = 10
	DefaultScale      = 2
	MaxIdentifierLen  = 63  // PostgreSQL 标识符上限（17 §六）
	MaxAssetCodeLen   = 40  // 资产码上限：capture_{code}_p15 等派生名需留足余量
	MaxCaptureColumns = 500 // 单表业务列上限，防超宽表
)

// identifierPattern 是允许的标识符形态：小写字母开头，仅含小写字母/数字/下划线。
//
// 该约束同时满足 PostgreSQL 未加引号标识符规则与 17 §六 的“小写 snake_case”口径，
// 从根上排除 SQL 注入（不做转义拼接，而是直接拒绝非法输入）。
var identifierPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// reservedWords 是 PostgreSQL 主要保留字（不可直接作为列名/表名后缀）。
//
// 采用最小必要集合：命名规范已要求 snake_case 且带业务前缀，实际冲突概率低，
// 但 `user`、`order`、`table` 等高频词必须拦截，避免建表失败或语义歧义。
var reservedWords = map[string]struct{}{
	"all": {}, "analyse": {}, "analyze": {}, "and": {}, "any": {}, "array": {}, "as": {},
	"asc": {}, "asymmetric": {}, "both": {}, "case": {}, "cast": {}, "check": {},
	"collate": {}, "column": {}, "constraint": {}, "create": {}, "current_catalog": {},
	"current_date": {}, "current_role": {}, "current_time": {}, "current_timestamp": {},
	"current_user": {}, "default": {}, "deferrable": {}, "desc": {}, "distinct": {},
	"do": {}, "else": {}, "end": {}, "except": {}, "false": {}, "fetch": {}, "for": {},
	"foreign": {}, "from": {}, "grant": {}, "group": {}, "having": {}, "in": {},
	"initially": {}, "intersect": {}, "into": {}, "lateral": {}, "leading": {}, "limit": {},
	"localtime": {}, "localtimestamp": {}, "not": {}, "null": {}, "offset": {}, "on": {},
	"only": {}, "or": {}, "order": {}, "placing": {}, "primary": {}, "references": {},
	"returning": {}, "select": {}, "session_user": {}, "some": {}, "symmetric": {},
	"table": {}, "then": {}, "to": {}, "trailing": {}, "true": {}, "union": {}, "unique": {},
	"user": {}, "using": {}, "variadic": {}, "when": {}, "where": {}, "window": {}, "with": {},
	// 与治理列同名的业务字段一律禁止，避免与 capture_* 治理列冲突。
	"id": {}, "tenant_id": {}, "org_unit_id": {}, "capture_batch_id": {}, "source_system": {},
	"source_record_id": {}, "data_contract_version": {}, "capture_task_result_id": {},
	"content_hash": {}, "captured_at": {}, "created_at": {}, "updated_at": {},
}

// Field 是契约字段定义（对应 data_contract_version_fields，02 §4.3）。
type Field struct {
	FieldCode          string         `json:"field_code"`
	FieldName          string         `json:"field_name"`
	FieldType          string         `json:"field_type"`
	PhysicalColumnName string         `json:"physical_column_name"`
	MaxLength          int            `json:"max_length,omitempty"`
	PrecisionScale     string         `json:"precision_scale,omitempty"`
	IsNullable         bool           `json:"is_nullable"`
	IsNaturalKey       bool           `json:"is_natural_key"`
	DefaultValue       string         `json:"default_value,omitempty"`
	ValidationRules    map[string]any `json:"validation_rules,omitempty"`
	DictionaryCode     string         `json:"dictionary_code,omitempty"`
	SensitivityLevel   string         `json:"sensitivity_level,omitempty"`
	IsIndexed          bool           `json:"is_indexed"`
	IsQCEnabled        bool           `json:"is_qc_enabled"`
	IsExportable       bool           `json:"is_exportable"`
	IsFillable         bool           `json:"is_fillable"`
	FillStrategy       string         `json:"fill_strategy,omitempty"`
	FieldOrder         int            `json:"field_order"`
	Description        string         `json:"description,omitempty"`
}

// Normalize 规范化字段：缺省 physical_column_name 取 field_code、缺省长度/精度、
// 缺省开关（默认参与质控与导出，默认不可回填），并校验标识符合法性。
func (f Field) Normalize() (Field, error) {
	if err := rejectMetaCharacters("字段编码", f.FieldCode); err != nil {
		return Field{}, err
	}
	if err := rejectMetaCharacters("物理列名", f.PhysicalColumnName); err != nil {
		return Field{}, err
	}

	normalized := f
	normalized.FieldCode = ToSnakeCase(f.FieldCode)
	normalized.FieldType = strings.TrimSpace(strings.ToLower(f.FieldType))
	normalized.PhysicalColumnName = ToSnakeCase(f.PhysicalColumnName)
	if normalized.PhysicalColumnName == "" {
		normalized.PhysicalColumnName = normalized.FieldCode
	}
	if normalized.FieldName == "" {
		normalized.FieldName = normalized.FieldCode
	}

	if err := ValidateIdentifier("字段编码", normalized.FieldCode); err != nil {
		return Field{}, err
	}
	if err := ValidateIdentifier("物理列名", normalized.PhysicalColumnName); err != nil {
		return Field{}, err
	}
	if !IsSupportedType(normalized.FieldType) {
		return Field{}, fmt.Errorf("字段 %s 的类型 %q 不受支持（可选：%s）",
			normalized.FieldCode, f.FieldType, strings.Join(SupportedTypes(), "/"))
	}

	switch normalized.FieldType {
	case TypeString:
		if normalized.MaxLength <= 0 {
			normalized.MaxLength = DefaultMaxLength
		}
		if normalized.MaxLength > 10485760 {
			return Field{}, fmt.Errorf("字段 %s 的 max_length 过大: %d", normalized.FieldCode, normalized.MaxLength)
		}
	case TypeFloat:
		if normalized.PrecisionScale == "" {
			normalized.PrecisionScale = fmt.Sprintf("%d,%d", DefaultPrecision, DefaultScale)
		}
		if _, _, err := ParsePrecisionScale(normalized.PrecisionScale); err != nil {
			return Field{}, fmt.Errorf("字段 %s: %w", normalized.FieldCode, err)
		}
	}
	return normalized, nil
}

// IsSupportedType 判断字段类型是否在受控枚举内。
func IsSupportedType(fieldType string) bool {
	switch fieldType {
	case TypeString, TypeText, TypeInteger, TypeBigint, TypeFloat, TypeBoolean, TypeDate, TypeDatetime, TypeJSON:
		return true
	default:
		return false
	}
}

// SupportedTypes 返回受支持的字段类型清单。
func SupportedTypes() []string {
	return []string{TypeString, TypeText, TypeInteger, TypeBigint, TypeFloat, TypeBoolean, TypeDate, TypeDatetime, TypeJSON}
}

// PGType 返回字段对应的 PostgreSQL 类型（06 §3.1/§3.2）。
//
// 返回值由 FieldType 与数值参数决定，不含任何来自用户的自由文本，可直接拼入 DDL。
func (f Field) PGType() (string, error) {
	switch f.FieldType {
	case TypeString:
		maxLength := f.MaxLength
		if maxLength <= 0 {
			maxLength = DefaultMaxLength
		}
		return fmt.Sprintf("VARCHAR(%d)", maxLength), nil
	case TypeText:
		return "TEXT", nil
	case TypeInteger:
		return "INTEGER", nil
	case TypeBigint:
		return "BIGINT", nil
	case TypeFloat:
		precision, scale, err := ParsePrecisionScale(f.PrecisionScale)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("NUMERIC(%d,%d)", precision, scale), nil
	case TypeBoolean:
		return "BOOLEAN", nil
	case TypeDate:
		return "DATE", nil
	case TypeDatetime:
		return "TIMESTAMPTZ", nil
	case TypeJSON:
		return "JSONB", nil
	default:
		return "", fmt.Errorf("不支持的字段类型: %s", f.FieldType)
	}
}

// ColumnDefinition 返回单列的 DDL 片段（含 NULL/DEFAULT 约束）。
func (f Field) ColumnDefinition() (string, error) {
	pgType, err := f.PGType()
	if err != nil {
		return "", err
	}
	definition := fmt.Sprintf("%s %s", f.PhysicalColumnName, pgType)
	// DEFAULT 仅接受字面量/白名单表达式形态（拒绝任意 SQL 文本）。
	if f.DefaultValue != "" {
		literal, err := SafeDefaultLiteral(f.DefaultValue, f.FieldType)
		if err != nil {
			return "", fmt.Errorf("字段 %s: %w", f.FieldCode, err)
		}
		definition += " DEFAULT " + literal
	}
	if !f.IsNullable {
		definition += " NOT NULL"
	}
	return definition, nil
}

// ParsePrecisionScale 解析 "10,2" 形态的精度定义。
func ParsePrecisionScale(value string) (int, int, error) {
	parts := strings.Split(strings.TrimSpace(value), ",")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("precision_scale 需为 \"精度,小数位\" 形态，实际 %q", value)
	}
	precision, err := parsePositiveInt(strings.TrimSpace(parts[0]), "精度")
	if err != nil {
		return 0, 0, err
	}
	scale, err := parsePositiveInt(strings.TrimSpace(parts[1]), "小数位")
	if err != nil {
		return 0, 0, err
	}
	if precision > 1000 {
		return 0, 0, fmt.Errorf("精度 %d 超出上限 1000", precision)
	}
	if scale > precision {
		return 0, 0, fmt.Errorf("小数位 %d 不能大于精度 %d", scale, precision)
	}
	return precision, scale, nil
}

// ToSnakeCase 把 Agent 上报的命名规范化为小写 snake_case。
//
// 依据 06 §十五 步骤 1「规范化命名」：Agent 常用 CamelCase（personName），
// 平台统一落 snake_case（person_name），避免同一字段因书写差异被判定为新增/删除。
func ToSnakeCase(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	var builder strings.Builder
	var previous rune
	for i, r := range trimmed {
		switch {
		case r >= 'A' && r <= 'Z':
			// 仅在小写/数字之后插入下划线，避免 HTTPServer → h_t_t_p_server。
			if i > 0 && ((previous >= 'a' && previous <= 'z') || (previous >= '0' && previous <= '9')) {
				builder.WriteByte('_')
			}
			builder.WriteRune(r + ('a' - 'A'))
		case r == '-' || r == ' ' || r == '.':
			builder.WriteByte('_')
		default:
			builder.WriteRune(r)
		}
		previous = r
	}
	return strings.Trim(builder.String(), "_")
}

// metaCharacters 是绝不允许出现在标识符中的 SQL 元字符。
//
// 说明：命名规范化只处理大小写与分隔符（CamelCase/kebab → snake_case），
// 含元字符的输入一律**拒绝**而非静默改写——否则 "a; DROP TABLE users" 会被
// 洗成合法列名，掩盖调用方的错误（且不符合 17 §六 的受控命名口径）。
const metaCharacters = `;'"\()[]{}%*+/<>|&$#!?@~^`

// rejectMetaCharacters 拒绝含 SQL 元字符的标识符。
func rejectMetaCharacters(label, value string) error {
	if strings.ContainsAny(value, metaCharacters) {
		return fmt.Errorf("%s %q 含非法字符（SQL 元字符），请使用字母/数字/下划线", label, value)
	}
	return nil
}

// ValidateIdentifier 校验标识符：小写 snake_case、长度 <= 63、非保留字。
func ValidateIdentifier(label, value string) error {
	if value == "" {
		return fmt.Errorf("%s不能为空", label)
	}
	if len(value) > MaxIdentifierLen {
		return fmt.Errorf("%s %q 超过 %d 字节（17 §六）", label, value, MaxIdentifierLen)
	}
	if !identifierPattern.MatchString(value) {
		return fmt.Errorf("%s %q 非法：仅允许小写字母开头、由小写字母/数字/下划线组成", label, value)
	}
	if _, reserved := reservedWords[value]; reserved {
		return fmt.Errorf("%s %q 是保留字或治理列名，请改名（如加业务前缀）", label, value)
	}
	return nil
}

// ValidateAssetCode 校验资产码（决定 capture_* 表名，约束更严）。
func ValidateAssetCode(code string) error {
	if err := ValidateIdentifier("资产码", code); err != nil {
		return err
	}
	if len(code) > MaxAssetCodeLen {
		return fmt.Errorf("资产码 %q 超过 %d 字节（派生表名/分区名需留余量）", code, MaxAssetCodeLen)
	}
	return nil
}

// CaptureTableName 返回资产的采集表名。
func CaptureTableName(assetCode string) string { return "capture_" + assetCode }

// CapturePartitionName 返回采集表的第 index 个 HASH 分区名。
func CapturePartitionName(assetCode string, index int) string {
	return fmt.Sprintf("capture_%s_p%d", assetCode, index)
}

// ColumnNameSet 返回字段集合的物理列名集合，用于查重。
func ColumnNameSet(fields []Field) map[string]string {
	result := make(map[string]string, len(fields))
	for _, field := range fields {
		result[field.PhysicalColumnName] = field.FieldCode
	}
	return result
}

// parsePositiveInt 解析非负整数。
func parsePositiveInt(value, label string) (int, error) {
	if value == "" {
		return 0, fmt.Errorf("%s不能为空", label)
	}
	number := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("%s %q 不是非负整数", label, value)
		}
		number = number*10 + int(r-'0')
		if number > 1_000_000 {
			return 0, fmt.Errorf("%s %q 过大", label, value)
		}
	}
	return number, nil
}
