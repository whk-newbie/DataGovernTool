package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// maxAuditPayloadBytes 是写入审计的请求体上限（超出则只记长度，避免审计表膨胀）。
const maxAuditPayloadBytes = 4096

// sensitiveKeys 是请求体中必须脱敏的字段（20 §五：口令/令牌/密钥不入审计）。
var sensitiveKeys = map[string]struct{}{
	"password":      {},
	"new_password":  {},
	"old_password":  {},
	"password_hash": {},
	"token":         {},
	"access_token":  {},
	"refresh_token": {},
	"secret":        {},
	// secret_ref 是「密钥引用」字段（凭证登记/轮换接口）：引用本身不是明文，但用户可能误把
	// 真实口令粘进这个字段。HTTP 级审计统一脱敏它，避免误贴的明文落进 audit_logs；
	// 领域级凭证审计（credential.*）会记录**校验通过**的引用，供追溯。
	"secret_ref":    {},
	"api_key":       {},
	"authorization": {},
	"private_key":   {},
}

// AuditRecorder 是审计写入能力（由 service.AuditService 实现）。
type AuditRecorder interface {
	RecordAsync(ctx context.Context, entry repository.AuditEntry)
}

// Audit 记录变更类请求的 HTTP 级审计（11 §4.2：audit_logs）。
//
// 规则：
//   - 仅记录写操作（POST/PUT/PATCH/DELETE），GET/HEAD/OPTIONS 不产生审计噪声；
//   - 认证端点由 AuthService 显式记录（含失败原因与用户名），此处跳过避免重复；
//   - 请求体做敏感字段脱敏后入库（口令/令牌绝不出现在审计里）。
func Audit(recorder AuditRecorder) gin.HandlerFunc {
	return func(c *gin.Context) {
		if recorder == nil || !shouldAudit(c) {
			c.Next()
			return
		}

		payload := captureBody(c, maxAuditPayloadBytes)
		start := time.Now()

		c.Next()

		claims := ClaimsFrom(c)
		entry := repository.AuditEntry{
			Action:           deriveAction(c),
			ActionResult:     classifyResult(c.Writer.Status()),
			RequestMethod:    c.Request.Method,
			RequestPath:      c.Request.URL.Path,
			RequestIP:        c.ClientIP(),
			RequestUserAgent: c.GetHeader("User-Agent"),
			RequestPayload:   payload,
			ResponseStatus:   c.Writer.Status(),
			ExecutionTimeMS:  int(time.Since(start).Milliseconds()),
			TraceID:          logger.TraceID(c.Request.Context()),
		}
		if claims != nil {
			entry.Username = claims.Username
			entry.UserID = &claims.UserID
			if !claims.IsPlatformAdmin {
				tenantID := claims.TenantID
				entry.TenantID = &tenantID
			}
		}
		recorder.RecordAsync(c.Request.Context(), entry)
	}
}

// shouldAudit 判断本次请求是否需要记审计。
func shouldAudit(c *gin.Context) bool {
	switch c.Request.Method {
	case "POST", "PUT", "PATCH", "DELETE":
	default:
		return false
	}
	// 认证端点由 AuthService 显式记录（需要用户名与失败原因）。
	return !strings.HasPrefix(c.Request.URL.Path, "/api/v1/auth/")
}

// deriveAction 由路由推导审计动作：/api/v1/audit/logs → audit.logs.<method>。
//
// 说明：审计 action 命名（域.对象.动作）与权限点 code（resource:action）是两套体系，
// 不混用（19 §2.1）；此处以「资源路径 + HTTP 语义」生成稳定可检索的 action。
func deriveAction(c *gin.Context) string {
	route := c.FullPath()
	if route == "" {
		route = c.Request.URL.Path
	}
	route = strings.TrimPrefix(route, "/api/v1/")
	route = strings.Trim(route, "/")
	if route == "" {
		route = "root"
	}
	segments := make([]string, 0, 4)
	for _, segment := range strings.Split(route, "/") {
		// 跳过参数段（:id / *rest），保持 action 可聚合。
		if strings.HasPrefix(segment, ":") || strings.HasPrefix(segment, "*") {
			continue
		}
		segments = append(segments, strings.ReplaceAll(path.Base(segment), "-", "_"))
	}
	return strings.Join(segments, ".") + "." + strings.ToLower(c.Request.Method)
}

// classifyResult 由 HTTP 状态码归类审计结果（11 §4.1：success/failure/denied）。
func classifyResult(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "success"
	case status == 401 || status == 403:
		return "denied"
	default:
		return "failure"
	}
}

// captureBody 读取请求体用于审计，并做敏感字段脱敏。
//
// 读取后会把 Body 复位，保证业务 handler 仍能正常解析（审计不得影响业务语义）。
func captureBody(c *gin.Context, limit int) []byte {
	if c.Request.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, int64(limit)+1))
	if err != nil {
		return nil
	}
	c.Request.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), c.Request.Body))

	if len(raw) == 0 {
		return nil
	}
	if len(raw) > limit {
		// 大请求体（如导入包）只记录摘要，避免审计表膨胀。
		summary, _ := json.Marshal(map[string]any{
			"truncated": true,
			"bytes":     len(raw),
		})
		return summary
	}
	return redactJSON(raw)
}

// redactJSON 递归替换敏感字段值。
func redactJSON(raw []byte) []byte {
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		// 非 JSON（如表单/二进制）：不落原文，仅记类型与长度。
		summary, _ := json.Marshal(map[string]any{
			"content_type": "non-json",
			"bytes":        len(raw),
		})
		return summary
	}
	redacted, err := json.Marshal(redactValue(parsed))
	if err != nil {
		return nil
	}
	return redacted
}

// redactValue 递归处理 map/slice。
func redactValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			if _, sensitive := sensitiveKeys[strings.ToLower(key)]; sensitive {
				typed[key] = "[REDACTED]"
				continue
			}
			typed[key] = redactValue(item)
		}
		return typed
	case []any:
		for i, item := range typed {
			typed[i] = redactValue(item)
		}
		return typed
	default:
		return value
	}
}
