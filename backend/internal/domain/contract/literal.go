package contract

import (
	"fmt"
	"strings"
)

// SafeDefaultLiteral 校验并返回可安全拼入 DDL 的 DEFAULT 字面量。
//
// 设计取舍：不接受任意 SQL 表达式（如 `now() - interval '1 day'`），
// 只接受与字段类型匹配的字面量——需要函数默认值时应通过迁移评审加入白名单。
func SafeDefaultLiteral(value, fieldType string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", fmt.Errorf("默认值为空")
	}
	// 一律拒绝明显的注入载荷。
	if strings.ContainsAny(trimmed, ";\\") || strings.Contains(trimmed, "--") {
		return "", fmt.Errorf("默认值 %q 含非法字符", value)
	}

	switch fieldType {
	case TypeString, TypeText:
		// 字符串默认值以单引号包裹；去掉可能已存在的包裹引号后**只**转义一次。
		inner := trimmed
		if strings.HasPrefix(inner, "'") && strings.HasSuffix(inner, "'") && len(inner) >= 2 {
			inner = inner[1 : len(inner)-1]
		}
		return "'" + strings.ReplaceAll(inner, "'", "''") + "'", nil

	case TypeInteger, TypeBigint:
		if _, err := parsePositiveInt(strings.TrimPrefix(trimmed, "-"), "整型默认值"); err != nil {
			return "", err
		}
		return trimmed, nil

	case TypeFloat:
		if strings.Count(trimmed, ".") > 1 {
			return "", fmt.Errorf("小数默认值 %q 非法", value)
		}
		if _, err := parsePositiveInt(strings.Replace(strings.TrimPrefix(trimmed, "-"), ".", "", 1), "小数默认值"); err != nil {
			return "", err
		}
		return trimmed, nil

	case TypeBoolean:
		switch strings.ToLower(trimmed) {
		case "true", "false":
			return strings.ToLower(trimmed), nil
		default:
			return "", fmt.Errorf("布尔默认值只能是 true/false，实际 %q", value)
		}

	case TypeDate, TypeDatetime:
		// 日期/时间默认值仅接受字面量（如 2024-01-01 / 2024-01-01T00:00:00Z）；
		// 函数调用（now()、CURRENT_DATE 等）需经迁移评审加入白名单，此处一律拒绝。
		inner := strings.Trim(trimmed, "'")
		if inner == "" {
			return "", fmt.Errorf("时间默认值为空")
		}
		if strings.ContainsAny(inner, "()") {
			return "", fmt.Errorf("时间默认值不接受函数调用 %q，请改用固定时间字面量", value)
		}
		return "'" + strings.ReplaceAll(inner, "'", "''") + "'", nil

	case TypeJSON:
		if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
			return "", fmt.Errorf("JSON 默认值需以 { 或 [ 开头，实际 %q", value)
		}
		if strings.Count(trimmed, "'") > 0 {
			return "", fmt.Errorf("JSON 默认值含单引号，请改为双引号 JSON")
		}
		return "'" + trimmed + "'::jsonb", nil

	default:
		return "", fmt.Errorf("类型 %s 不支持默认值", fieldType)
	}
}
