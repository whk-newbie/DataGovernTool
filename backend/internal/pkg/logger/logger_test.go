package logger

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
)

// TestNewWritesJSONToFile 校验 JSON 输出与文件落盘。
func TestNewWritesJSONToFile(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "app.log")
	log, err := New(config.LoggerConfig{Level: "info", Format: "json", Output: logPath})
	if err != nil {
		t.Fatalf("初始化日志失败: %v", err)
	}

	log.Info("测试消息", slog.String("task_id", "102345"))
	assertFileContains(t, logPath, `"msg":"测试消息"`)
	assertFileContains(t, logPath, `"task_id":"102345"`)
}

// TestSensitiveKeysRedacted 校验敏感字段被脱敏（20 §五）。
func TestSensitiveKeysRedacted(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "app.log")
	log, err := New(config.LoggerConfig{Level: "info", Format: "json", Output: logPath})
	if err != nil {
		t.Fatalf("初始化日志失败: %v", err)
	}

	log.Info("登录尝试",
		slog.String("username", "admin"),
		slog.String("password", "s3cr3t"),
		slog.String("access_token", "eyJhbGciOi"),
	)

	content := readFile(t, logPath)
	if strings.Contains(content, "s3cr3t") {
		t.Error("password 明文不应出现在日志中")
	}
	if strings.Contains(content, "eyJhbGciOi") {
		t.Error("access_token 明文不应出现在日志中")
	}
	if !strings.Contains(content, "[REDACTED]") {
		t.Error("敏感字段应被替换为 [REDACTED]")
	}
	if !strings.Contains(content, "admin") {
		t.Error("非敏感字段应保留")
	}
}

// TestTraceIDContext 校验链路 ID 的存取。
func TestTraceIDContext(t *testing.T) {
	ctx := WithTraceID(context.Background(), "trace-123")
	if got := TraceID(ctx); got != "trace-123" {
		t.Errorf("TraceID = %q, want trace-123", got)
	}
	if got := TraceID(context.Background()); got != "" {
		t.Errorf("未注入时应返回空串，得到 %q", got)
	}
	if got := TraceID(nil); got != "" {
		t.Errorf("nil context 应返回空串，得到 %q", got)
	}
}

// TestParseLevel 校验日志级别解析。
func TestParseLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"debug":   slog.LevelDebug,
		"info":    slog.LevelInfo,
		"WARN":    slog.LevelWarn,
		" error ": slog.LevelError,
		"":        slog.LevelInfo,
	}
	for input, want := range cases {
		if got := parseLevel(input); got != want {
			t.Errorf("parseLevel(%q) = %v, want %v", input, got, want)
		}
	}
}

// assertFileContains 断言文件包含指定子串。
func assertFileContains(t *testing.T, path, substr string) {
	t.Helper()
	if content := readFile(t, path); !strings.Contains(content, substr) {
		t.Errorf("日志文件应包含 %q，实际内容：%s", substr, content)
	}
}

// readFile 读取文件内容（测试辅助）。
func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取文件失败 %s: %v", path, err)
	}
	return string(raw)
}
