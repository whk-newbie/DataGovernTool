package middleware

import (
	"log/slog"
	"time"

	"github.com/gin-gonic/gin"
)

// Logging 记录访问日志（方法/路径/状态/耗时/链路 ID/客户端 IP）。
//
// 健康检查与指标路径按配置可忽略，避免污染日志（见 main.go 装配）。
func Logging(log *slog.Logger, skipPaths ...string) gin.HandlerFunc {
	skipped := make(map[string]struct{}, len(skipPaths))
	for _, path := range skipPaths {
		skipped[path] = struct{}{}
	}

	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		if _, skip := skipped[c.FullPath()]; skip {
			return
		}

		traceID, _ := c.Get(ContextTraceID)
		attrs := []any{
			slog.String("method", c.Request.Method),
			slog.String("path", c.Request.URL.Path),
			slog.Int("status", c.Writer.Status()),
			slog.Int64("latency_ms", time.Since(start).Milliseconds()),
			slog.String("client_ip", c.ClientIP()),
		}
		if id, ok := traceID.(string); ok && id != "" {
			attrs = append(attrs, slog.String("trace_id", id))
		}
		if errs := c.Errors.ByType(gin.ErrorTypePrivate); len(errs) > 0 {
			attrs = append(attrs, slog.String("error", errs.String()))
		}

		switch {
		case c.Writer.Status() >= 500:
			log.Error("http_request", attrs...)
		case c.Writer.Status() >= 400:
			log.Warn("http_request", attrs...)
		default:
			log.Info("http_request", attrs...)
		}
	}
}
