// 内置质控规则的 SQL 生成器（05 §四 规则编译；21 §二 版本口径）。
//
// 设计要点：
//  1. **前提规则（guard）**：所有内置类型都支持一个可选的"前提条件"——
//     形如「当【触发字段】满足条件时，才校验【目标字段】」。
//     口径（明确写死，避免统计歧义）：guard **不满足的行不参与该规则判定**，
//     而不是"判过"——前者不进入分母，后者会稀释问题率，两者对质控结论影响不同。
//  2. 生成物是**参数化前的 SQL 模板**：`{{asset:any_asset}}` 占位由编译器替换为具体采集表，
//     其余字面量在此处完成转义（字段名走标识符白名单，字符串值走单引号转义），
//     不把用户输入直接拼进 SQL 结构。
//  3. 规则语义与参考实现一致（RPA_web_manage_template/qc_rules/engine.py）：
//     not_null / field_regex / field_range / enum / uniqueness，参数名保持兼容
//     （pattern、min、max、allowed_values、forbidden_values、allow_empty、negate）。
package service

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
)

// sqlIdentifierPattern 限定字段名为安全标识符（防注入；采集表列名均为 snake_case）。
var sqlIdentifierPattern = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ruleGuard 是规则的前提条件（触发条件）。
type ruleGuard struct {
	Field    string
	Operator string
	Values   []string
}

// guardOperators 是支持的触发运算符（与参考实现 field_dependency 对齐）。
var guardOperators = []string{"is_not_empty", "is_empty", "contains", "not_contains", "eq", "ne"}

// parseRuleGuard 从 rule_config 解析前提条件；未配置时返回 nil（表示无条件，等价于原行为）。
func parseRuleGuard(rule entity.QcRuleVersion) (*ruleGuard, error) {
	config := rule.RuleConfig
	if len(config) == 0 {
		return nil, nil
	}
	rawGuard, ok := config["guard"]
	if !ok || rawGuard == nil {
		return nil, nil
	}
	guardMap, ok := rawGuard.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("规则 %s 的 guard 必须是对象", rule.RuleCode)
	}
	field, _ := guardMap["field"].(string)
	field = strings.TrimSpace(field)
	if field == "" {
		return nil, fmt.Errorf("规则 %s 的 guard 缺少 field（触发字段）", rule.RuleCode)
	}
	operator, _ := guardMap["operator"].(string)
	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "is_not_empty"
	}
	if !containsString(guardOperators, operator) {
		return nil, fmt.Errorf("规则 %s 的 guard.operator 非法：%s（可用：%s）",
			rule.RuleCode, operator, strings.Join(guardOperators, "/"))
	}
	guard := &ruleGuard{Field: field, Operator: operator, Values: toStringList(guardMap["values"])}
	if guard.Operator != "is_not_empty" && guard.Operator != "is_empty" && len(guard.Values) == 0 {
		return nil, fmt.Errorf("规则 %s 的 guard 运算符 %s 需要 values（触发值）", rule.RuleCode, operator)
	}
	return guard, nil
}

// predicate 生成 guard 的 SQL 布尔表达式（不含 WHERE 关键字）。
func (g *ruleGuard) predicate() (string, error) {
	column, err := sqlIdentifier(g.Field)
	if err != nil {
		return "", err
	}
	// 空值判定：采集数据里空串与 NULL 都视为"空"（与参考实现 str(value).strip() 口径一致）。
	const notEmpty = `NULLIF(BTRIM(CAST(%s AS TEXT)), '') IS NOT NULL`
	const isEmpty = `NULLIF(BTRIM(CAST(%s AS TEXT)), '') IS NULL`
	switch g.Operator {
	case "is_not_empty":
		return fmt.Sprintf(notEmpty, column), nil
	case "is_empty":
		return fmt.Sprintf(isEmpty, column), nil
	case "contains":
		parts := make([]string, 0, len(g.Values))
		for _, value := range g.Values {
			parts = append(parts, fmt.Sprintf("CAST(%s AS TEXT) LIKE '%%%s%%'", column, escapeLikeLiteral(value)))
		}
		return "(" + strings.Join(parts, " OR ") + ")", nil
	case "not_contains":
		parts := make([]string, 0, len(g.Values))
		for _, value := range g.Values {
			parts = append(parts, fmt.Sprintf("CAST(%s AS TEXT) NOT LIKE '%%%s%%'", column, escapeLikeLiteral(value)))
		}
		return "(" + strings.Join(parts, " AND ") + ")", nil
	case "eq":
		return fmt.Sprintf("CAST(%s AS TEXT) = '%s'", column, escapeLiteral(g.Values[0])), nil
	case "ne":
		return fmt.Sprintf("CAST(%s AS TEXT) <> '%s'", column, escapeLiteral(g.Values[0])), nil
	default:
		return "", fmt.Errorf("guard 运算符 %s 无生成器", g.Operator)
	}
}

// guardPredicates 用于 WHERE 组合：命中 guard 才参与判定。
func guardPredicates(rule entity.QcRuleVersion) ([]string, error) {
	guard, err := parseRuleGuard(rule)
	if err != nil {
		return nil, err
	}
	if guard == nil {
		return nil, nil
	}
	condition, err := guard.predicate()
	if err != nil {
		return nil, err
	}
	return []string{condition}, nil
}

// ruleGuardSQL 返回规则的 guard 布尔表达式（无 guard 时返回空串）。
//
// 与 buildRuleSQL 共用同一份解析与转义逻辑：分母统计必须与判定用的条件**完全一致**，
// 否则会出现"分子分母口径不同"的隐性错误（这比报错更难发现）。
func ruleGuardSQL(rule entity.QcRuleVersion) (string, error) {
	predicates, err := guardPredicates(rule)
	if err != nil {
		return "", err
	}
	if len(predicates) == 0 {
		return "", nil
	}
	return strings.Join(predicates, " AND "), nil
}

// buildRuleSQL 依据规则类型生成可编译 SQL（内置类型）。
//
// 返回的 SQL 统一投影 `record_id / field_code / field_value / row_msg`，
// 与执行层 ruleRow 对齐；WHERE 子句 = guard（可空） AND 违规判定。
func buildRuleSQL(rule entity.QcRuleVersion) (string, error) {
	if rule.RuleType == "custom_sql" {
		template := rule.SQLTemplate()
		if strings.TrimSpace(template) == "" {
			return "", fmt.Errorf("custom_sql 规则 %s 缺少 rule_config.sql_template", rule.RuleCode)
		}
		return template, nil
	}
	field, err := sqlIdentifier(rule.TargetFieldCode)
	if err != nil {
		return "", fmt.Errorf("规则 %s 的目标字段非法: %w", rule.RuleCode, err)
	}
	guards, err := guardPredicates(rule)
	if err != nil {
		return "", err
	}

	config := rule.RuleConfig
	violation := ""
	switch rule.RuleType {
	case "not_null":
		// negate=true 表示"必须为空"（参考实现的 is_empty 语义）。
		if boolValue(config["negate"], false) {
			violation = fmt.Sprintf("NULLIF(BTRIM(CAST(%s AS TEXT)), '') IS NOT NULL", field)
		} else {
			violation = fmt.Sprintf("NULLIF(BTRIM(CAST(%s AS TEXT)), '') IS NULL", field)
		}
	case "field_regex":
		pattern, _ := config["pattern"].(string)
		if strings.TrimSpace(pattern) == "" {
			return "", fmt.Errorf("field_regex 规则 %s 缺少 rule_config.pattern", rule.RuleCode)
		}
		// 允许为空时先放行空值（参考实现 allow_empty 语义）。
		empty := fmt.Sprintf("NULLIF(BTRIM(CAST(%s AS TEXT)), '') IS NULL", field)
		match := fmt.Sprintf("CAST(%s AS TEXT) ~ '%s'", field, escapeLiteral(strings.TrimPrefix(pattern, "^")))
		if boolValue(config["negate"], false) {
			violation = fmt.Sprintf("NOT (%s IS NULL) AND (%s) AND NOT (%s)", field, empty, match)
		} else if boolValue(config["allow_empty"], false) {
			violation = fmt.Sprintf("NOT (%s) AND NOT (%s)", empty, match)
		} else {
			violation = fmt.Sprintf("NOT (%s)", match)
		}
	case "field_range":
		conditions := make([]string, 0, 2)
		if raw, ok := config["min"]; ok {
			text := strings.TrimSpace(fmt.Sprintf("%v", raw))
			if text != "" {
				if _, err := strconv.ParseFloat(text, 64); err != nil {
					return "", fmt.Errorf("field_range 规则 %s 的 min 非法: %s", rule.RuleCode, text)
				}
				conditions = append(conditions, fmt.Sprintf("CAST(%s AS NUMERIC) < %s", field, text))
			}
		}
		if raw, ok := config["max"]; ok {
			text := strings.TrimSpace(fmt.Sprintf("%v", raw))
			if text != "" {
				if _, err := strconv.ParseFloat(text, 64); err != nil {
					return "", fmt.Errorf("field_range 规则 %s 的 max 非法: %s", rule.RuleCode, text)
				}
				conditions = append(conditions, fmt.Sprintf("CAST(%s AS NUMERIC) > %s", field, text))
			}
		}
		if len(conditions) == 0 {
			return "", fmt.Errorf("field_range 规则 %s 至少需要 min 或 max", rule.RuleCode)
		}
		sort.Strings(conditions)
		body := "(" + strings.Join(conditions, " OR ") + ")"
		if boolValue(config["allow_empty"], false) {
			body = fmt.Sprintf("NULLIF(BTRIM(CAST(%s AS TEXT)), '') IS NOT NULL AND %s", field, body)
		}
		violation = body
	case "enum":
		allowed := toStringList(config["allowed_values"])
		forbidden := toStringList(config["forbidden_values"])
		switch {
		case len(allowed) > 0:
			quoted := make([]string, 0, len(allowed))
			for _, value := range allowed {
				quoted = append(quoted, "'"+escapeLiteral(value)+"'")
			}
			violation = fmt.Sprintf("CAST(%s AS TEXT) NOT IN (%s)", field, strings.Join(quoted, ", "))
		case len(forbidden) > 0:
			quoted := make([]string, 0, len(forbidden))
			for _, value := range forbidden {
				quoted = append(quoted, "'"+escapeLiteral(value)+"'")
			}
			violation = fmt.Sprintf("CAST(%s AS TEXT) IN (%s)", field, strings.Join(quoted, ", "))
		default:
			return "", fmt.Errorf("enum 规则 %s 需要 allowed_values 或 forbidden_values", rule.RuleCode)
		}
	case "uniqueness":
		// 唯一性在 SQL 层用"同值计数 > 1"表达；执行层按 record_id 逐行落问题。
		violation = fmt.Sprintf(`%s IN (SELECT %s FROM {{asset:any_asset}}
      WHERE NULLIF(BTRIM(CAST(%s AS TEXT)), '') IS NOT NULL
      GROUP BY %s HAVING COUNT(*) > 1)`, field, field, field, field)
	default:
		return "", fmt.Errorf("规则类型 %s 暂未实现内置生成器", rule.RuleType)
	}

	where := violation
	if len(guards) > 0 {
		where = strings.Join(append(guards, violation), " AND ")
	}
	return fmt.Sprintf(`SELECT id AS record_id, '%s' AS field_code, CAST(%s AS TEXT) AS field_value,
       '命中规则' AS row_msg
FROM {{asset:any_asset}} WHERE %s`, field, field, where), nil
}

// sqlIdentifier 校验并返回安全字段名。
func sqlIdentifier(raw string) (string, error) {
	value := strings.TrimSpace(strings.ToLower(raw))
	if !sqlIdentifierPattern.MatchString(value) {
		return "", fmt.Errorf("字段名 %q 不是合法标识符（仅允许小写字母/数字/下划线，且不以数字开头）", raw)
	}
	return value, nil
}

// escapeLiteral 转义 SQL 字符串字面量中的单引号。
func escapeLiteral(value string) string {
	return strings.ReplaceAll(value, "'", "''")
}

// escapeLikeLiteral 额外转义 LIKE 通配符，避免用户值被当作模式解释。
func escapeLikeLiteral(value string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
	return escapeLiteral(escaped)
}

// toStringList 把 JSON 数组读成字符串列表（忽略空项）。
func toStringList(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		if typed, isStringSlice := raw.([]string); isStringSlice {
			return typed
		}
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text := strings.TrimSpace(fmt.Sprintf("%v", item))
		if text != "" && text != "<nil>" {
			out = append(out, text)
		}
	}
	return out
}
