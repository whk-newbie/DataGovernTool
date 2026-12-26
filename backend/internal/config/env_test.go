package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeConfig 写入一个最小可校验的配置文件，供环境变量覆盖测试使用。
func writeConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := `server:
  host: 0.0.0.0
  port: 8080
  mode: debug
logger:
  level: info
  format: json
database:
  dsn: postgres://app:app@localhost:5432/rpa_governance?sslmode=disable
  max_open_conns: 20
  connect_timeout: 3s
redis:
  addr: localhost:6379
mongo:
  uri: mongodb://localhost:27017
  database: rpa_logs
scheduler:
  enabled: true
  archive_logs: 1h
compliance:
  retention_days:
    audit_logs: 365
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写入测试配置失败: %v", err)
	}
	return path
}

// TestLoadAppliesEnvOverrides 验证环境变量覆盖各类叶子字段。
func TestLoadAppliesEnvOverrides(t *testing.T) {
	t.Setenv("DGP_SERVER_PORT", "9090")
	t.Setenv("DGP_SERVER_MODE", "release")
	t.Setenv("DGP_DATABASE_DSN", "postgres://app:secret@postgres:5432/rpa_governance?sslmode=disable")
	t.Setenv("DGP_DATABASE_MAX_OPEN_CONNS", "50")
	t.Setenv("DGP_DATABASE_CONNECT_TIMEOUT", "7s")
	t.Setenv("DGP_REDIS_ADDR", "redis:6379")
	t.Setenv("DGP_MONGO_URI", "mongodb://mongo:27017")
	t.Setenv("DGP_SCHEDULER_ENABLED", "false")
	t.Setenv("DGP_SCHEDULER_ARCHIVE_LOGS", "30m")
	t.Setenv("DGP_COMPLIANCE_RETENTION_DAYS", "audit_logs=730,task_logs=90")
	t.Setenv("DGP_AUTH_JWT_ISSUER", "rpa-docker")

	cfg, err := Load(writeConfig(t))
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}

	if cfg.Server.Port != 9090 {
		t.Errorf("server.port 期望 9090，实际 %d", cfg.Server.Port)
	}
	if cfg.Server.Mode != "release" {
		t.Errorf("server.mode 期望 release，实际 %s", cfg.Server.Mode)
	}
	if cfg.Database.MaxOpenConns != 50 {
		t.Errorf("database.max_open_conns 期望 50，实际 %d", cfg.Database.MaxOpenConns)
	}
	if cfg.Database.ConnectTimeout != 7*time.Second {
		t.Errorf("database.connect_timeout 期望 7s，实际 %s", cfg.Database.ConnectTimeout)
	}
	if cfg.Redis.Addr != "redis:6379" {
		t.Errorf("redis.addr 期望 redis:6379，实际 %s", cfg.Redis.Addr)
	}
	if cfg.Scheduler.Enabled {
		t.Error("scheduler.enabled 期望 false，实际 true")
	}
	if cfg.Scheduler.ArchiveLogs != 30*time.Minute {
		t.Errorf("scheduler.archive_logs 期望 30m，实际 %s", cfg.Scheduler.ArchiveLogs)
	}
	if cfg.Compliance.RetentionDays["audit_logs"] != 730 || cfg.Compliance.RetentionDays["task_logs"] != 90 {
		t.Errorf("compliance.retention_days 覆盖失败: %v", cfg.Compliance.RetentionDays)
	}
	if cfg.Auth.JWT.Issuer != "rpa-docker" {
		t.Errorf("auth.jwt.issuer 期望 rpa-docker，实际 %s", cfg.Auth.JWT.Issuer)
	}
}

// TestLoadEnvFileIndirection 验证 *_FILE 形式读取挂载的密钥文件。
func TestLoadEnvFileIndirection(t *testing.T) {
	secretPath := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(secretPath, []byte("postgres://app:fromfile@postgres:5432/rpa_governance\n"), 0o600); err != nil {
		t.Fatalf("写入密钥文件失败: %v", err)
	}
	t.Setenv("DGP_DATABASE_DSN_FILE", secretPath)

	cfg, err := Load(writeConfig(t))
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Database.DSN != "postgres://app:fromfile@postgres:5432/rpa_governance" {
		t.Errorf("密钥文件内容未被采用（应去除换行）: %q", cfg.Database.DSN)
	}
}

// TestLoadRejectsInvalidEnv 验证非法取值直接报错，避免带病启动。
func TestLoadRejectsInvalidEnv(t *testing.T) {
	cases := map[string]string{
		"DGP_SERVER_PORT":              "not-a-number",
		"DGP_SCHEDULER_ENABLED":        "maybe",
		"DGP_DATABASE_CONNECT_TIMEOUT": "5",
	}
	for key, value := range cases {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			if _, err := Load(writeConfig(t)); err == nil {
				t.Fatalf("环境变量 %s=%s 期望报错，实际通过", key, value)
			}
		})
	}
}

// TestLoadWithoutEnvKeepsFileValues 验证无环境变量时行为不变。
func TestLoadWithoutEnvKeepsFileValues(t *testing.T) {
	cfg, err := Load(writeConfig(t))
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Server.Port != 8080 || cfg.Database.MaxOpenConns != 20 {
		t.Errorf("配置文件取值被意外修改: port=%d max_open=%d", cfg.Server.Port, cfg.Database.MaxOpenConns)
	}
}

// TestEnvNames 覆盖环境变量名枚举：与 bindEnv 的递归规则一致，且包含关键配置项。
func TestEnvNames(t *testing.T) {
	names := EnvNames()
	index := map[string]struct{}{}
	for _, name := range names {
		if !strings.HasPrefix(name, EnvPrefix) {
			t.Errorf("环境变量名缺少前缀：%s", name)
		}
		if _, duplicated := index[name]; duplicated {
			t.Errorf("环境变量名重复：%s", name)
		}
		index[name] = struct{}{}
	}
	for _, want := range []string{
		"DGP_SERVER_PORT",             // 平铺字段
		"DGP_DATABASE_DSN",            // 嵌套两级
		"DGP_AUTH_JWT_SECRET_REF",     // 嵌套三级 + 缩写段（JWT 不拆）
		"DGP_AUTH_AGENT_MTLS_ENABLED", // 缩写后接单词：MTLS_ENABLED（旧拼写 MTLSENABLED 仍兼容）
		"DGP_ALERTS_CPU_WARN",
		"DGP_SCHEDULER_ENABLED",
		"DGP_MONGO_DATABASE",
		"DGP_STORAGE_ENDPOINT",
		"DGP_LOGGER_FORMAT",
		"DGP_COMPLIANCE_SECRET_DENY_EXPORT",
		"DGP_VAULT_ADDRESS",
		"DGP_VAULT_TOKEN_REF",
		"DGP_VAULT_NAMESPACE",
		"DGP_VAULT_TIMEOUT",
		"DGP_VAULT_CA_CERT_PATH",
		"DGP_VAULT_INSECURE_SKIP_VERIFY",
		// Agent 目标凭证取用开关（task-12）：默认关闭，环境变量自动映射。
		"DGP_AUTH_AGENT_ALLOW_CREDENTIAL_ACQUISITION",
	} {
		if _, ok := index[want]; !ok {
			t.Errorf("缺少环境变量名：%s", want)
		}
	}
}

// TestEnvLegacySpellingCompat 验证修正 envKey 后旧拼写仍然生效（不破坏既有部署）。
func TestEnvLegacySpellingCompat(t *testing.T) {
	for name, want := range map[string]int{
		"DGP_ALERTS_CPU_WARN":         77, // 新（规范）拼写
		"DGP_ALERTS_CPUWARN":          78, // 旧拼写
		"DGP_AUTH_AGENT_MTLS_ENABLED": 0,
		"DGP_AUTH_AGENT_MTLSENABLED":  0,
	} {
		t.Setenv(name, fmt.Sprint(want))
	}
	cfg, err := Load(writeConfig(t))
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if cfg.Alerts.CPUWarn != 77 {
		t.Errorf("规范拼写未生效：CPUWarn=%v", cfg.Alerts.CPUWarn)
	}
}
