// Package logger 提供基于 slog 的结构化日志能力。
//
// 约定（30-development-plan.md §4.1）：
//   - 统一 JSON 输出，便于采集到日志平台；
//   - 全链路携带 trace_id（由 RequestID 中间件注入）；
//   - 不打印密钥、令牌与个人敏感信息（20 §五）。
package logger

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
)

// contextKey 是本包私有的 context 键类型，避免与其它包冲突。
type contextKey struct{ name string }

var traceIDKey = contextKey{name: "trace_id"}

// WithTraceID 把链路 ID 写入 context，供日志自动携带。
func WithTraceID(ctx context.Context, traceID string) context.Context {
	return context.WithValue(ctx, traceIDKey, traceID)
}

// TraceID 从 context 取出链路 ID，不存在时返回空串。
func TraceID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(traceIDKey).(string); ok {
		return v
	}
	return ""
}

// New 依据配置构建 *slog.Logger。
func New(cfg config.LoggerConfig) (*slog.Logger, error) {
	writer, err := outputWriter(cfg.Output)
	if err != nil {
		return nil, err
	}

	options := &slog.HandlerOptions{
		Level:       parseLevel(cfg.Level),
		ReplaceAttr: replaceAttr, // 统一时间格式并剔除敏感键
	}

	var handler slog.Handler
	switch cfg.Format {
	case "text":
		handler = slog.NewTextHandler(writer, options)
	default:
		handler = slog.NewJSONHandler(writer, options)
	}

	return slog.New(handler).With(slog.String("service", "rpa-backend")), nil
}

// outputWriter 解析日志输出目标。
func outputWriter(output string) (io.Writer, error) {
	switch strings.ToLower(strings.TrimSpace(output)) {
	case "", "stdout":
		return os.Stdout, nil
	case "stderr":
		return os.Stderr, nil
	default:
		file, err := os.OpenFile(output, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
		if err != nil {
			return nil, fmt.Errorf("打开日志文件失败 %s: %w", output, err)
		}
		return file, nil
	}
}

// parseLevel 把配置字符串转换为 slog 级别。
func parseLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// sensitiveKeys 是不允许出现在日志中的字段名（20 §五）。
var sensitiveKeys = map[string]struct{}{
	"password":      {},
	"passwd":        {},
	"secret":        {},
	"token":         {},
	"access_token":  {},
	"refresh_token": {},
	"api_key":       {},
	"authorization": {},
	"id_card":       {},
}

// replaceAttr 统一时间格式，并在输出前拦截敏感字段。
func replaceAttr(_ []string, attr slog.Attr) slog.Attr {
	if _, hit := sensitiveKeys[strings.ToLower(attr.Key)]; hit {
		return slog.String(attr.Key, "[REDACTED]")
	}
	return attr
}
