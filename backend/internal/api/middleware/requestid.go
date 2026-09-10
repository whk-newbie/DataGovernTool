// Package middleware 提供 HTTP 中间件。
//
// 中间件顺序（main.go 中装配）：Recovery → RequestID → Logging。
package middleware

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
)

// HeaderTraceID 是链路 ID 的请求/响应头名称。
const HeaderTraceID = "X-Request-ID"

// ContextTraceID 是写入 gin.Context 的键名。
const ContextTraceID = "trace_id"

// RequestID 为每个请求生成（或透传）链路 ID，并注入 context 与响应头。
//
// 调用方传入 X-Request-ID 时沿用，便于跨服务串联排查。
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		traceID := c.GetHeader(HeaderTraceID)
		if traceID == "" {
			traceID = uuid.NewString()
		}
		c.Set(ContextTraceID, traceID)
		c.Request = c.Request.WithContext(logger.WithTraceID(c.Request.Context(), traceID))
		c.Writer.Header().Set(HeaderTraceID, traceID)
		c.Next()
	}
}
