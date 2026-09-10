// Package compiler 实现质控 SQL 编译器（05 §三：6 步流水线 + §八：7 层安全）。
//
// 设计原则：
//   - **纯函数、不连数据库**：编译结果可复现、可 golden 测试；
//   - **白名单优先**：只允许单条 SELECT，函数白名单 + 危险模式黑名单双保险；
//   - **范围由编译器强制注入**：租户/批次/机构过滤一律以绑定参数注入 CTE，
//     用户 SQL 无法绕过（05 §3.4/§3.5、20 §六 org 缺省拒绝）；
//   - **宏与上下文变量**：{{asset:alias}} 是唯一合法的数据来源；${context.x} 仅允许
//     白名单键，且一律以参数绑定，绝不字符串拼接（防注入）。
package compiler

import (
	"fmt"
	"strings"
)

// TokenType 是词法单元类型（05 §3.1）。
type TokenType int

// 词法单元类型枚举。
const (
	TokenKeyword TokenType = iota
	TokenIdentifier
	TokenMacro      // {{asset:alias}}
	TokenContextVar // ${context.key}
	TokenString
	TokenNumber
	TokenOperator
	TokenParameter
	TokenEOF
)

// Token 是词法单元。
type Token struct {
	Type    TokenType
	Literal string
	Pos     int
}

// String 便于错误信息与调试输出。
func (t Token) String() string {
	return fmt.Sprintf("%s(%q@%d)", tokenTypeName(t.Type), t.Literal, t.Pos)
}

// tokenTypeName 返回可读的类型名。
func tokenTypeName(t TokenType) string {
	switch t {
	case TokenKeyword:
		return "KEYWORD"
	case TokenIdentifier:
		return "IDENT"
	case TokenMacro:
		return "MACRO"
	case TokenContextVar:
		return "CTXVAR"
	case TokenString:
		return "STRING"
	case TokenNumber:
		return "NUMBER"
	case TokenOperator:
		return "OP"
	case TokenParameter:
		return "PARAM"
	default:
		return "EOF"
	}
}

// keywords 是编译期需要识别的关键字（用于函数白名单与表引用判定）。
var keywords = map[string]struct{}{
	"select": {}, "from": {}, "where": {}, "and": {}, "or": {}, "not": {}, "null": {},
	"is": {}, "in": {}, "as": {}, "join": {}, "left": {}, "right": {}, "inner": {}, "outer": {},
	"full": {}, "cross": {}, "on": {}, "group": {}, "by": {}, "order": {}, "having": {},
	"limit": {}, "offset": {}, "union": {}, "all": {}, "distinct": {}, "case": {}, "when": {},
	"then": {}, "else": {}, "end": {}, "with": {}, "asc": {}, "desc": {}, "between": {},
	"like": {}, "ilike": {}, "exists": {}, "any": {}, "some": {}, "cast": {}, "true": {}, "false": {},
	"nulls": {}, "first": {}, "last": {}, "over": {}, "partition": {}, "filter": {}, "using": {},
}

// isKeyword 判断标识符是否为关键字。
func isKeyword(value string) bool {
	_, ok := keywords[strings.ToLower(value)]
	return ok
}

// Lexer 扫描 SQL 文本（05 §3.1）。
type Lexer struct {
	input string
	pos   int
}

// NewLexer 构造词法分析器。
func NewLexer(input string) *Lexer { return &Lexer{input: input} }

// Tokenize 返回全部词法单元（末尾追加 EOF）。
//
// 处理规则：
//   - 行注释 `--` 直接丢弃；块注释 `/* */` 视为危险（可能用于混淆），在本层报错；
//   - 单引号字符串支持 `”` 转义；
//   - `{{...}}` → TokenMacro；`${...}` → TokenContextVar；`$1` → TokenParameter。
func (l *Lexer) Tokenize() ([]Token, error) {
	tokens := make([]Token, 0, 64)
	for {
		token, err := l.Next()
		if err != nil {
			return nil, err
		}
		if token.Type == TokenEOF {
			tokens = append(tokens, token)
			return tokens, nil
		}
		tokens = append(tokens, token)
	}
}

// Next 扫描下一个词法单元。
func (l *Lexer) Next() (Token, error) {
	l.skipWhitespaceAndLineComments()
	if l.pos >= len(l.input) {
		return Token{Type: TokenEOF, Pos: l.pos}, nil
	}

	start := l.pos
	switch {
	case strings.HasPrefix(l.input[l.pos:], "/*"):
		return Token{}, fmt.Errorf("第 %d 字符处出现块注释：为防混淆攻击，禁止使用 /* */（05 §3.6）", l.pos)
	case strings.HasPrefix(l.input[l.pos:], "{{"):
		end := strings.Index(l.input[l.pos:], "}}")
		if end < 0 {
			return Token{}, fmt.Errorf("第 %d 字符处的宏缺少结束符 }}", l.pos)
		}
		literal := l.input[l.pos : l.pos+end+2]
		l.pos += end + 2
		return Token{Type: TokenMacro, Literal: literal, Pos: start}, nil
	case strings.HasPrefix(l.input[l.pos:], "${"):
		end := strings.Index(l.input[l.pos:], "}")
		if end < 0 {
			return Token{}, fmt.Errorf("第 %d 字符处的上下文变量缺少结束符 }", l.pos)
		}
		literal := l.input[l.pos : l.pos+end+1]
		l.pos += end + 1
		return Token{Type: TokenContextVar, Literal: literal, Pos: start}, nil
	case l.input[l.pos] == '\'':
		value, err := l.readString()
		if err != nil {
			return Token{}, err
		}
		return Token{Type: TokenString, Literal: value, Pos: start}, nil
	case l.input[l.pos] == '$':
		l.pos++
		digitsStart := l.pos
		for l.pos < len(l.input) && l.input[l.pos] >= '0' && l.input[l.pos] <= '9' {
			l.pos++
		}
		if digitsStart == l.pos {
			return Token{}, fmt.Errorf("第 %d 字符处的 $ 未跟随编号（仅支持 $1、$2 形式参数）", start)
		}
		return Token{Type: TokenParameter, Literal: l.input[start:l.pos], Pos: start}, nil
	case isIdentStart(l.input[l.pos]):
		for l.pos < len(l.input) && (isIdentPart(l.input[l.pos]) || l.input[l.pos] == '.') {
			l.pos++
		}
		literal := l.input[start:l.pos]
		if isKeyword(literal) {
			return Token{Type: TokenKeyword, Literal: literal, Pos: start}, nil
		}
		return Token{Type: TokenIdentifier, Literal: literal, Pos: start}, nil
	case l.input[l.pos] >= '0' && l.input[l.pos] <= '9':
		for l.pos < len(l.input) && (isDigitOrDot(l.input[l.pos]) || l.input[l.pos] == 'e' || l.input[l.pos] == 'E') {
			l.pos++
		}
		return Token{Type: TokenNumber, Literal: l.input[start:l.pos], Pos: start}, nil
	default:
		operator := l.readOperator()
		if operator == "" {
			return Token{}, fmt.Errorf("第 %d 字符处出现无法识别的符号 %q", start, string(l.input[l.pos]))
		}
		return Token{Type: TokenOperator, Literal: operator, Pos: start}, nil
	}
}

// skipWhitespaceAndLineComments 跳过空白与 `--` 行注释。
func (l *Lexer) skipWhitespaceAndLineComments() {
	for l.pos < len(l.input) {
		switch {
		case l.input[l.pos] == ' ' || l.input[l.pos] == '\t' || l.input[l.pos] == '\n' || l.input[l.pos] == '\r':
			l.pos++
		case strings.HasPrefix(l.input[l.pos:], "--"):
			for l.pos < len(l.input) && l.input[l.pos] != '\n' {
				l.pos++
			}
		default:
			return
		}
	}
}

// readString 读取单引号字符串（支持 ” 转义）。
func (l *Lexer) readString() (string, error) {
	start := l.pos
	l.pos++ // 跳过起始单引号
	var builder strings.Builder
	for l.pos < len(l.input) {
		if l.input[l.pos] == '\'' {
			if l.pos+1 < len(l.input) && l.input[l.pos+1] == '\'' {
				builder.WriteByte('\'')
				l.pos += 2
				continue
			}
			l.pos++
			return l.input[start:l.pos], nil
		}
		builder.WriteByte(l.input[l.pos])
		l.pos++
	}
	return "", fmt.Errorf("第 %d 字符处的字符串未闭合", start)
}

// readOperator 读取多字符或单字符运算符。
func (l *Lexer) readOperator() string {
	for _, multi := range []string{"::", "<>", "<=", ">=", "!=", "||"} {
		if strings.HasPrefix(l.input[l.pos:], multi) {
			l.pos += len(multi)
			return multi
		}
	}
	switch l.input[l.pos] {
	case '=', '<', '>', '(', ')', ',', '.', '*', '+', '-', '/', '%', ';':
		ch := l.input[l.pos]
		l.pos++
		return string(ch)
	default:
		return ""
	}
}

// isIdentStart 判断标识符首字符（允许字母与下划线）。
func isIdentStart(ch byte) bool {
	return ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
}

// isIdentPart 判断标识符后续字符。
func isIdentPart(ch byte) bool {
	return isIdentStart(ch) || (ch >= '0' && ch <= '9')
}

// isDigitOrDot 判断数字字符。
func isDigitOrDot(ch byte) bool { return (ch >= '0' && ch <= '9') || ch == '.' }
