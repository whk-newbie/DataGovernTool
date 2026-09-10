package middleware

import (
	"log/slog"
	"runtime/debug"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
)

// Recovery 捕获 panic，记录堆栈并返回统一 500 响应。
//
// 统一包络与错误码见 dto / apperr（24 §四）。
func Recovery(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if recovered := recover(); recovered != nil {
				traceID, _ := c.Get(ContextTraceID)
				log.Error("panic_recovered",
					slog.Any("panic", recovered),
					slog.String("path", c.Request.URL.Path),
					slog.Any("trace_id", traceID),
					slog.String("stack", string(debug.Stack())),
				)
				dto.FailWithCode(c, apperr.CodeCommonInternal, "服务内部错误")
				c.Abort()
			}
		}()
		c.Next()
	}
}
