package compiler

import (
	"fmt"
	"sort"
	"strings"
)

// allowedFunctions 是函数白名单（05 §3.3）。
//
// 白名单之外的函数一律拒绝：既防危险函数（pg_sleep/pg_read_file），
// 也避免用户 SQL 依赖未受控的行为影响质控结果可复现性。
var allowedFunctions = map[string]struct{}{
	"count": {}, "sum": {}, "avg": {}, "max": {}, "min": {},
	"upper": {}, "lower": {}, "trim": {}, "length": {}, "char_length": {},
	"coalesce": {}, "nullif": {}, "cast": {},
	"date": {}, "extract": {}, "age": {}, "date_part": {}, "to_char": {}, "to_date": {},
	"concat": {}, "substring": {}, "position": {}, "replace": {}, "abs": {}, "round": {},
	"floor": {}, "ceil": {}, "greatest": {}, "least": {}, "now": {}, "current_date": {},
}

// deniedFunctions 是显式黑名单（即使误入白名单也拒绝）——涉及文件/网络/睡眠/系统信息。
var deniedFunctions = map[string]struct{}{
	"pg_sleep": {}, "pg_read_file": {}, "pg_read_binary_file": {}, "pg_ls_dir": {},
	"pg_stat_file": {}, "lo_import": {}, "lo_export": {}, "dblink": {}, "dblink_exec": {},
	"pg_terminate_backend": {}, "pg_cancel_backend": {}, "current_setting": {}, "set_config": {},
	"pg_execute_server_program": {}, "query_to_xml": {}, "xpath": {}, "pg_notify": {},
}

// forbiddenKeywords 是禁止出现的 DML/DDL/会话/事务关键字（05 §3.3/§3.6）。
var forbiddenKeywords = map[string]struct{}{
	"insert": {}, "update": {}, "delete": {}, "merge": {}, "truncate": {},
	"create": {}, "alter": {}, "drop": {}, "grant": {}, "revoke": {},
	"copy": {}, "vacuum": {}, "analyze": {}, "reindex": {}, "cluster": {},
	"execute": {}, "prepare": {}, "deallocate": {}, "call": {}, "do": {},
	"begin": {}, "commit": {}, "rollback": {}, "savepoint": {}, "release": {},
	"set": {}, "reset": {}, "show": {}, "listen": {}, "notify": {}, "unlisten": {},
	"lock": {}, "load": {}, "refresh": {}, "comment": {}, "explain": {}, "into": {},
}

// injectionPatterns 是注入与越权特征（05 §3.6）。
var injectionPatterns = []string{
	";--", "/*", "*/", "union select", "drop table", "pg_sleep", "pg_read_file",
	"copy to", "copy from", "information_schema", "pg_catalog", "pg_shadow", "pg_authid",
	"current_setting", "set_config", "\\\\", "%00",
}

// SchemaBypassTokens 是禁止出现的 schema 前缀（必须走编译器注入的 CTE）。
var schemaBypassTokens = []string{"public.", "qc_scope.", "pg_temp", "pg_toast"}

// ValidationError 描述编译期安全校验失败（含违规定位信息）。
type ValidationError struct {
	// Stage 是失败的步骤（05 §三 的步骤名）。
	Stage string
	// Reason 是可读原因。
	Reason string
	// Token 是触发失败的词法单元（可为空）。
	Token string
}

// Error 实现 error。
func (e *ValidationError) Error() string {
	if e.Token != "" {
		return fmt.Sprintf("[%s] %s（位置：%s）", e.Stage, e.Reason, e.Token)
	}
	return fmt.Sprintf("[%s] %s", e.Stage, e.Reason)
}

// Validator 执行结构、函数与注入校验（05 §3.3 + §3.6）。
type Validator struct{}

// NewValidator 构造校验器。
func NewValidator() *Validator { return &Validator{} }

// ValidateTokens 对词法单元序列执行完整安全校验。
//
// 检查项（对应 7 层安全的语法层/资产层）：
//  1. 仅单条语句（分号只允许出现在末尾）；
//  2. 语句以 SELECT 或 WITH 开头（只读）；
//  3. 禁止 DML/DDL/会话/事务关键字；
//  4. 函数必须在白名单内且不在黑名单；
//  5. FROM/JOIN 后的数据源必须是 {{asset:alias}} 宏，禁止物理表名；
//  6. 禁止 schema 限定名与系统目录；
//  7. 禁止递归 CTE（WITH RECURSIVE）。
func (v *Validator) ValidateTokens(tokens []Token, declaredAliases map[string]struct{}) ([]string, error) {
	if len(tokens) == 0 || tokens[0].Type == TokenEOF {
		return nil, &ValidationError{Stage: "语法解析", Reason: "SQL 为空"}
	}

	// 1) 语句数与只读性。
	if err := checkSingleSelectStatement(tokens); err != nil {
		return nil, err
	}

	// 2) 关键字黑名单。
	for _, token := range tokens {
		lower := strings.ToLower(token.Literal)
		if token.Type == TokenKeyword || token.Type == TokenIdentifier {
			if _, forbidden := forbiddenKeywords[lower]; forbidden {
				return nil, &ValidationError{Stage: "AST 验证", Reason: "禁止使用 " + strings.ToUpper(token.Literal) + "（仅允许 SELECT 查询）", Token: token.Literal}
			}
		}
		if lower == "recursive" {
			return nil, &ValidationError{Stage: "安全检查", Reason: "禁止使用递归 CTE（WITH RECURSIVE）", Token: token.Literal}
		}
	}

	// 3) 函数白名单。
	for index, token := range tokens {
		if token.Type != TokenIdentifier && token.Type != TokenKeyword {
			continue
		}
		if index+1 >= len(tokens) || tokens[index+1].Literal != "(" {
			continue
		}
		name := strings.ToLower(token.Literal)
		if _, isKeywordName := keywords[name]; isKeywordName {
			continue // 如 IN ( 、EXISTS ( 等结构关键字
		}
		if _, denied := deniedFunctions[name]; denied {
			return nil, &ValidationError{Stage: "AST 验证", Reason: "禁止使用危险函数 " + name, Token: token.Literal}
		}
		if _, allowed := allowedFunctions[name]; !allowed {
			return nil, &ValidationError{Stage: "AST 验证", Reason: "函数不在白名单内：" + name, Token: token.Literal}
		}
	}

	// 4) 数据源：FROM/JOIN 后必须是资产宏；同时禁止 schema 限定名。
	referenced, err := checkDataSources(tokens, declaredAliases)
	if err != nil {
		return nil, err
	}
	for _, token := range tokens {
		lower := strings.ToLower(token.Literal)
		for _, bypass := range schemaBypassTokens {
			if strings.HasPrefix(lower, bypass) {
				return nil, &ValidationError{Stage: "安全检查", Reason: "禁止访问 " + bypass + "（必须使用 {{asset:alias}} 宏）", Token: token.Literal}
			}
		}
		if strings.Contains(lower, ".") && (token.Type == TokenIdentifier) && !isAliasQualifiedColumn(token.Literal) {
			return nil, &ValidationError{Stage: "安全检查", Reason: "禁止 schema 限定引用：" + token.Literal, Token: token.Literal}
		}
	}

	// 5) 注入特征。
	lowered := strings.ToLower(renderTokens(tokens))
	for _, pattern := range injectionPatterns {
		if strings.Contains(lowered, strings.ToLower(pattern)) {
			return nil, &ValidationError{Stage: "安全检查", Reason: "检测到危险模式：" + pattern}
		}
	}

	return referenced, nil
}

// checkSingleSelectStatement 校验单条只读语句。
func checkSingleSelectStatement(tokens []Token) error {
	semicolons := 0
	firstMeaningful := -1
	for index, token := range tokens {
		if token.Type == TokenEOF {
			break
		}
		if token.Literal == ";" {
			semicolons++
			// 允许结尾分号；其余位置视为多语句。
			if index != len(tokens)-2 && index != len(tokens)-1 {
				return &ValidationError{Stage: "语法解析", Reason: "只允许单条语句（发现多余分号）", Token: token.Literal}
			}
			continue
		}
		if firstMeaningful < 0 {
			firstMeaningful = index
		}
	}
	if firstMeaningful < 0 {
		return &ValidationError{Stage: "语法解析", Reason: "SQL 为空"}
	}
	head := strings.ToLower(tokens[firstMeaningful].Literal)
	if head != "select" && head != "with" {
		return &ValidationError{Stage: "语法解析", Reason: "只允许 SELECT 查询（含 WITH ... SELECT），实际以 " + strings.ToUpper(tokens[firstMeaningful].Literal) + " 开头", Token: tokens[firstMeaningful].Literal}
	}
	_ = semicolons
	return nil
}

// checkDataSources 校验 FROM/JOIN 后的数据源必须是已声明资产宏，返回引用的资产别名。
func checkDataSources(tokens []Token, declaredAliases map[string]struct{}) ([]string, error) {
	referenced := make([]string, 0, 4)
	seen := map[string]struct{}{}

	for index, token := range tokens {
		lower := strings.ToLower(token.Literal)
		if token.Type != TokenKeyword || (lower != "from" && lower != "join") {
			continue
		}
		// 跳过空白后第一个有效单元即数据源。
		next := nextMeaningful(tokens, index+1)
		if next < 0 {
			return nil, &ValidationError{Stage: "资产宏展开", Reason: strings.ToUpper(lower) + " 后缺少数据源", Token: token.Literal}
		}
		source := tokens[next]
		switch source.Type {
		case TokenMacro:
			alias, err := ParseAssetMacro(source.Literal)
			if err != nil {
				return nil, &ValidationError{Stage: "资产宏展开", Reason: err.Error(), Token: source.Literal}
			}
			if declaredAliases != nil {
				if _, ok := declaredAliases[alias]; !ok {
					return nil, &ValidationError{Stage: "AST 验证", Reason: "资产未在模板中声明：" + alias, Token: source.Literal}
				}
			}
			if _, ok := seen[alias]; !ok {
				seen[alias] = struct{}{}
				referenced = append(referenced, alias)
			}
		case TokenIdentifier, TokenKeyword:
			// 允许子查询与 CTE 自引用？——设计上禁止：数据来源只能是资产宏（05 §3.3 第 5 条）。
			return nil, &ValidationError{Stage: "AST 验证",
				Reason: "禁止直接引用表名 " + source.Literal + "，必须使用 {{asset:alias}} 宏", Token: source.Literal}
		case TokenOperator:
			if source.Literal == "(" {
				return nil, &ValidationError{Stage: "AST 验证",
					Reason: "禁止在 FROM 中写子查询：数据来源必须使用 {{asset:alias}} 宏", Token: source.Literal}
			}
			return nil, &ValidationError{Stage: "语法解析", Reason: "FROM/JOIN 数据源非法", Token: source.Literal}
		default:
			return nil, &ValidationError{Stage: "语法解析", Reason: "FROM/JOIN 数据源非法", Token: source.Literal}
		}
	}

	sort.Strings(referenced)
	return referenced, nil
}

// ParseAssetMacro 解析 {{asset:alias}}，返回别名。
func ParseAssetMacro(literal string) (string, error) {
	trimmed := strings.TrimSpace(literal)
	if !strings.HasPrefix(trimmed, "{{") || !strings.HasSuffix(trimmed, "}}") {
		return "", fmt.Errorf("宏格式非法：%s（应形如 {{asset:alias}}）", literal)
	}
	body := strings.TrimSpace(trimmed[2 : len(trimmed)-2])
	parts := strings.SplitN(body, ":", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) != "asset" {
		return "", fmt.Errorf("仅支持 {{asset:alias}} 宏，实际 %s", literal)
	}
	alias := strings.TrimSpace(parts[1])
	if alias == "" || !isValidAlias(alias) {
		return "", fmt.Errorf("资产别名非法：%q（仅允许字母、数字、下划线）", alias)
	}
	return alias, nil
}

// isValidAlias 校验别名形态（防注入：别名会进入 CTE 名）。
func isValidAlias(alias string) bool {
	if len(alias) == 0 || len(alias) > 63 {
		return false
	}
	for index, ch := range alias {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch == '_' {
			continue
		}
		if ch >= '0' && ch <= '9' && index > 0 {
			continue
		}
		return false
	}
	return true
}

// isAliasQualifiedColumn 判断是否为「别名.列」形态（合法，不属于 schema 限定）。
//
// 判定依据：点号前是短标识符（<= 32 字符）且不含其它点号，视为表别名限定。
func isAliasQualifiedColumn(literal string) bool {
	parts := strings.Split(literal, ".")
	if len(parts) != 2 {
		return false
	}
	return len(parts[0]) <= 32 && isValidAlias(parts[0])
}

// nextMeaningful 返回从 start 起的下一个非 EOF 单元下标（-1 表示没有）。
func nextMeaningful(tokens []Token, start int) int {
	for index := start; index < len(tokens); index++ {
		if tokens[index].Type != TokenEOF {
			return index
		}
	}
	return -1
}

// renderTokens 还原 SQL 文本（用于注入特征扫描）。
func renderTokens(tokens []Token) string {
	var builder strings.Builder
	for _, token := range tokens {
		if token.Type == TokenEOF {
			break
		}
		builder.WriteString(token.Literal)
		builder.WriteByte(' ')
	}
	return builder.String()
}
