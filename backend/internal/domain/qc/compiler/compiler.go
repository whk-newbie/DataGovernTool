package compiler

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// QcExecutionScope 是编译期的执行范围（05 §2.1）。
//
// 安全要点：范围（租户/批次/机构）由**服务端**构造，用户 SQL 无法影响；
// AssetAliasMap 决定 {{asset:alias}} 展开后的物理表，用户不可自报表名。
type QcExecutionScope struct {
	TenantID          int64
	AllowedOrgUnitIDs []int64
	CaptureBatchID    int64
	QcRunID           int64
	TemplateVersionID int64
	// AssetAliasMap：模板内声明的 asset_alias → capture_{asset_code} 物理表名。
	AssetAliasMap map[string]string
	// InstitutionProfile：${context.x} 变量的取值来源（21/03 号机构画像）。
	InstitutionProfile map[string]any
	// SampleLimit：沙盒/运行采样上限（注入 LIMIT，防全表扫描）。
	SampleLimit int
	// MaxIssues：问题数上限（超过即截断，02 §5.11）。
	MaxIssues int
}

// CompileRequest 是编译输入（05 §2.1）。
type CompileRequest struct {
	SQLTemplate     string
	Scope           *QcExecutionScope
	DeclaredAliases map[string]struct{}
}

// CompileResult 是编译产物（05 §2.1）。
type CompileResult struct {
	FinalSQL         string
	BoundParameters  []any
	ReferencedAssets []string
	UsedMacros       []string
	UsedContextVars  []string
	EstimatedRows    int
	EstimatedTimeMs  int
	HasLimit         bool
}

// Compiler 实现 05 §三 的 6 步编译流水线。
type Compiler struct {
	validator *Validator
}

// NewCompiler 构造编译器。
func NewCompiler() *Compiler { return &Compiler{validator: NewValidator()} }

// Compile 执行完整编译：词法分析 → 语法/安全校验 → 宏展开 → 范围注入 → 参数绑定 → 复杂度估算。
func (c *Compiler) Compile(request CompileRequest) (*CompileResult, error) {
	if request.Scope == nil {
		return nil, &ValidationError{Stage: "范围注入", Reason: "缺少执行范围（scope 不能为空）"}
	}
	if strings.TrimSpace(request.SQLTemplate) == "" {
		return nil, &ValidationError{Stage: "词法分析", Reason: "SQL 模板为空"}
	}

	// 步骤 1：词法分析。
	tokens, err := NewLexer(request.SQLTemplate).Tokenize()
	if err != nil {
		return nil, &ValidationError{Stage: "词法分析", Reason: err.Error()}
	}

	// 步骤 2/3/6：结构校验、资产层校验、注入检查。
	referenced, err := c.validator.ValidateTokens(tokens, request.DeclaredAliases)
	if err != nil {
		return nil, err
	}

	// 展开所需别名集合：显式声明 + SQL 实际引用。
	aliases := make([]string, 0, len(referenced))
	aliases = append(aliases, referenced...)
	if len(aliases) == 0 {
		return nil, &ValidationError{Stage: "资产宏展开", Reason: "SQL 未引用任何 {{asset:alias}} 资产"}
	}
	for _, alias := range aliases {
		if _, ok := request.Scope.AssetAliasMap[alias]; !ok {
			return nil, &ValidationError{Stage: "资产宏展开", Reason: "资产别名未在模板绑定中声明：" + alias}
		}
	}

	// 步骤 4/5：宏展开 + 范围注入（含参数绑定）。
	parameters := make([]any, 0, 8)
	parameters = append(parameters, request.Scope.TenantID)       // $1
	parameters = append(parameters, request.Scope.CaptureBatchID) // $2
	orgIDs := request.Scope.AllowedOrgUnitIDs
	if orgIDs == nil {
		orgIDs = []int64{}
	}
	parameters = append(parameters, orgIDs) // $3

	usedContextVars := make([]string, 0, 2)
	body, err := c.expandBody(tokens, request.Scope, &parameters, &usedContextVars)
	if err != nil {
		return nil, err
	}

	finalSQL := c.injectScopeCTE(aliases, request.Scope, body)

	// 采样上限：仅在用户未写 LIMIT 时注入，避免改变语义。
	hasLimit := hasLimitClause(tokens)
	if !hasLimit {
		limit := request.Scope.SampleLimit
		if limit <= 0 {
			limit = request.Scope.MaxIssues
		}
		if limit <= 0 {
			limit = 1000
		}
		parameters = append(parameters, limit)
		finalSQL = fmt.Sprintf("%s\nLIMIT $%d", finalSQL, len(parameters))
	}

	estimatedRows, estimatedMs := estimateComplexity(tokens, request.Scope)

	return &CompileResult{
		FinalSQL:         finalSQL,
		BoundParameters:  parameters,
		ReferencedAssets: aliases,
		UsedMacros:       macroList(aliases),
		UsedContextVars:  usedContextVars,
		EstimatedRows:    estimatedRows,
		EstimatedTimeMs:  estimatedMs,
		HasLimit:         hasLimit,
	}, nil
}

// Validate 仅做校验（沙盒/保存前预检，不产出 SQL；05 §2.1 Validate）。
func (c *Compiler) Validate(sqlTemplate string, declaredAliases map[string]struct{}) ([]string, error) {
	tokens, err := NewLexer(sqlTemplate).Tokenize()
	if err != nil {
		return nil, &ValidationError{Stage: "词法分析", Reason: err.Error()}
	}
	return c.validator.ValidateTokens(tokens, declaredAliases)
}

// EstimateComplexity 估算复杂度（05 §五）：返回估算行数与毫秒数。
func (c *Compiler) EstimateComplexity(sqlTemplate string) (int, int, error) {
	tokens, err := NewLexer(sqlTemplate).Tokenize()
	if err != nil {
		return 0, 0, &ValidationError{Stage: "词法分析", Reason: err.Error()}
	}
	if _, err := c.validator.ValidateTokens(tokens, nil); err != nil {
		return 0, 0, err
	}
	rows, ms := estimateComplexity(tokens, nil)
	return rows, ms, nil
}

// expandBody 展开宏与上下文变量，返回可拼入最终 SQL 的正文。
func (c *Compiler) expandBody(tokens []Token, scope *QcExecutionScope, parameters *[]any, usedContextVars *[]string) (string, error) {
	var builder strings.Builder
	for index := 0; index < len(tokens); index++ {
		token := tokens[index]
		if token.Type == TokenEOF {
			break
		}
		switch token.Type {
		case TokenMacro:
			alias, err := ParseAssetMacro(token.Literal)
			if err != nil {
				return "", &ValidationError{Stage: "资产宏展开", Reason: err.Error(), Token: token.Literal}
			}
			// 宏在正文中替换为 CTE 名（范围过滤已在 WITH 子句内注入）。
			builder.WriteString(quoteIdentifier(alias))
			builder.WriteByte(' ')
		case TokenContextVar:
			key, err := parseContextVar(token.Literal)
			if err != nil {
				return "", &ValidationError{Stage: "上下文替换", Reason: err.Error(), Token: token.Literal}
			}
			value, ok := scope.InstitutionProfile[key]
			if !ok {
				return "", &ValidationError{Stage: "上下文替换",
					Reason: "机构上下文缺少变量 " + key + "（模板不得依赖未提供的上下文）", Token: token.Literal}
			}
			*parameters = append(*parameters, value)
			builder.WriteString(fmt.Sprintf("$%d", len(*parameters)))
			builder.WriteByte(' ')
			*usedContextVars = append(*usedContextVars, key)
		default:
			builder.WriteString(token.Literal)
			builder.WriteByte(' ')
		}
	}
	return strings.TrimSpace(builder.String()), nil
}

// injectScopeCTE 生成 WITH 子句：每个资产别名对应一个带租户/批次/机构过滤的 CTE（05 §3.5）。
//
// 机构过滤采用 `org_unit_id = ANY($3)`：机构清单为空数组时返回空集（缺省拒绝，20 §六）。
func (c *Compiler) injectScopeCTE(aliases []string, scope *QcExecutionScope, body string) string {
	sorted := append([]string{}, aliases...)
	sort.Strings(sorted)

	var builder strings.Builder
	builder.WriteString("WITH\n")
	for index, alias := range sorted {
		tableName := scope.AssetAliasMap[alias]
		if index > 0 {
			builder.WriteString(",\n")
		}
		builder.WriteString(fmt.Sprintf(`  %s AS (
    SELECT * FROM %s
    WHERE tenant_id = $1
      AND capture_batch_id = $2
      AND org_unit_id = ANY($3)
  )`, quoteIdentifier(alias), quoteIdentifier(tableName)))
	}
	builder.WriteString("\n")
	builder.WriteString(body)
	return builder.String()
}

// parseContextVar 解析 ${context.key}。
func parseContextVar(literal string) (string, error) {
	trimmed := strings.TrimSpace(literal)
	if !strings.HasPrefix(trimmed, "${") || !strings.HasSuffix(trimmed, "}") {
		return "", fmt.Errorf("上下文变量格式非法：%s（应形如 ${context.key}）", literal)
	}
	body := strings.TrimSpace(trimmed[2 : len(trimmed)-1])
	parts := strings.SplitN(body, ".", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) != "context" {
		return "", fmt.Errorf("仅支持 ${context.key} 形式，实际 %s", literal)
	}
	key := strings.TrimSpace(parts[1])
	if key == "" || !isValidAlias(key) {
		return "", fmt.Errorf("上下文键非法：%q", key)
	}
	return key, nil
}

// quoteIdentifier 对标识符加双引号（别名与表名均已通过白名单校验）。
func quoteIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

// hasLimitClause 判断 SQL 是否已含 LIMIT 子句。
func hasLimitClause(tokens []Token) bool {
	for _, token := range tokens {
		if token.Type == TokenKeyword && strings.EqualFold(token.Literal, "limit") {
			return true
		}
	}
	return false
}

// estimateComplexity 依据 join 数、资产数与函数数估算（05 §五 的简化模型）。
func estimateComplexity(tokens []Token, scope *QcExecutionScope) (rows int, milliseconds int) {
	joins, functions, conditions := 0, 0, 0
	for index, token := range tokens {
		lower := strings.ToLower(token.Literal)
		if token.Type == TokenKeyword {
			switch lower {
			case "join":
				joins++
			case "where", "and", "or":
				conditions++
			}
		}
		if (token.Type == TokenIdentifier || token.Type == TokenKeyword) && index+1 < len(tokens) && tokens[index+1].Literal == "(" {
			if !isKeyword(lower) {
				functions++
			}
		}
	}

	baseRows := 1000
	if scope != nil && scope.MaxIssues > 0 {
		baseRows = scope.MaxIssues * 10
	}
	rows = baseRows * (joins + 1)
	milliseconds = 20 + joins*35 + functions*5 + conditions*2
	if milliseconds > 30000 {
		milliseconds = 30000
	}
	return rows, milliseconds
}

// macroList 生成宏清单（供审计与界面展示）。
func macroList(aliases []string) []string {
	macros := make([]string, 0, len(aliases))
	for _, alias := range aliases {
		macros = append(macros, "{{asset:"+alias+"}}")
	}
	return macros
}

// FormatParameters 把参数渲染为可读文本（仅用于日志/审计展示，禁止拼回 SQL）。
func FormatParameters(parameters []any) string {
	parts := make([]string, 0, len(parameters))
	for index, value := range parameters {
		parts = append(parts, "$"+strconv.Itoa(index+1)+"="+fmt.Sprintf("%v", value))
	}
	return strings.Join(parts, ", ")
}
