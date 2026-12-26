package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/agentca"
)

// TestLoadExampleConfig 校验仓库内示例配置可被完整加载并填充默认值。
func TestLoadExampleConfig(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "configs", "config.yaml"))
	if err != nil {
		t.Fatalf("加载示例配置失败: %v", err)
	}

	if got, want := cfg.Server.Addr(), "0.0.0.0:8080"; got != want {
		t.Errorf("server.addr = %q, want %q", got, want)
	}
	if cfg.Database.DSN == "" {
		t.Error("database.dsn 不应为空")
	}
	if got, want := cfg.Lease.TaskTTL, 5*time.Minute; got != want {
		t.Errorf("lease.task_ttl = %v, want %v", got, want)
	}
	if got, want := cfg.RabbitMQ.QueuePrefix, "agent."; got != want {
		t.Errorf("rabbitmq.queue_prefix = %q, want %q", got, want)
	}
	if !cfg.Compliance.SecretDenyExport {
		t.Error("compliance.secret_deny_export 默认应为 true（20 §4.1）")
	}
	// 16 §4.1：Agent 客户端证书默认有效期约 1 年；示例配置只写 CA 路径（不写私钥本体）。
	if cfg.Auth.Agent.CertValidity != agentca.DefaultValidity {
		t.Errorf("auth.agent.cert_validity 默认应为 1 年，实际 %v", cfg.Auth.Agent.CertValidity)
	}
	if cfg.Auth.Agent.CACertPath == "" || cfg.Auth.Agent.CAKeyPath == "" {
		t.Error("示例配置应给出签发 CA 的证书/私钥路径（仅路径，私钥本体由 secret 挂载）")
	}
	if cfg.Vault.Configured() {
		t.Errorf("示例配置默认不应启用 Vault: %+v", cfg.Vault)
	}
	if cfg.Vault.Timeout != 5*time.Second {
		t.Errorf("vault.timeout 默认应为 5s，实际 %s", cfg.Vault.Timeout)
	}
	if cfg.Auth.Agent.AllowCredentialAcquisition {
		t.Error("示例配置的 allow_credential_acquisition 默认必须为 false（敏感开关 fail-closed）")
	}
}

// TestVaultDefaults 验证 Vault 缺省值：timeout=5s；仅配置地址时 token_ref 缺省 env:DGP_VAULT_TOKEN。
func TestVaultDefaults(t *testing.T) {
	cfg := &Config{}
	cfg.applyDefaults()
	if cfg.Vault.Timeout != 5*time.Second {
		t.Errorf("vault.timeout 默认应为 5s，实际 %s", cfg.Vault.Timeout)
	}
	if cfg.Vault.TokenRef != "" {
		t.Errorf("未配置地址时不应填充 token_ref，实际 %q", cfg.Vault.TokenRef)
	}

	cfg.Vault.Address = "https://vault.internal:8200"
	cfg.applyDefaults()
	if cfg.Vault.TokenRef != "env:DGP_VAULT_TOKEN" {
		t.Errorf("配置地址后 token_ref 缺省应为 env:DGP_VAULT_TOKEN，实际 %q", cfg.Vault.TokenRef)
	}
}

// TestLoadVaultEnvOverrides 验证 Vault 配置可用 DGP_VAULT_* 环境变量覆盖。
func TestLoadVaultEnvOverrides(t *testing.T) {
	t.Setenv("DGP_VAULT_ADDRESS", "https://vault.internal:8200")
	t.Setenv("DGP_VAULT_TOKEN_REF", "file:///run/secrets/vault_token")
	t.Setenv("DGP_VAULT_NAMESPACE", "ns-team-a")
	t.Setenv("DGP_VAULT_TIMEOUT", "3s")
	t.Setenv("DGP_VAULT_CA_CERT_PATH", "/etc/vault/ca.pem")
	t.Setenv("DGP_VAULT_INSECURE_SKIP_VERIFY", "false")

	cfg, err := Load(writeConfig(t))
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if !cfg.Vault.Configured() {
		t.Fatal("vault 应视为已配置")
	}
	if cfg.Vault.Address != "https://vault.internal:8200" || cfg.Vault.TokenRef != "file:///run/secrets/vault_token" ||
		cfg.Vault.Namespace != "ns-team-a" || cfg.Vault.Timeout != 3*time.Second ||
		cfg.Vault.CACertPath != "/etc/vault/ca.pem" || cfg.Vault.InsecureSkipVerify {
		t.Fatalf("vault 环境变量覆盖不符: %+v", cfg.Vault)
	}
}

// TestLoadVaultOnlyAddressDefaultsTokenRef 验证只设置地址时 token_ref 缺省为 env:DGP_VAULT_TOKEN。
func TestLoadVaultOnlyAddressDefaultsTokenRef(t *testing.T) {
	t.Setenv("DGP_VAULT_ADDRESS", "http://vault:8200")
	cfg, err := Load(writeConfig(t))
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Vault.TokenRef != "env:DGP_VAULT_TOKEN" {
		t.Fatalf("token_ref 缺省不符: %q", cfg.Vault.TokenRef)
	}
	if cfg.Vault.Timeout != 5*time.Second {
		t.Fatalf("timeout 缺省不符: %s", cfg.Vault.Timeout)
	}
}

// TestValidateVaultConfig 验证 Vault 配置校验（地址/token 引用/CA/TLS/模式）。
func TestValidateVaultConfig(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Config)
		wantErr bool
	}{
		{"未配置 Vault 合法", func(c *Config) {}, false},
		{"合法配置（env token + namespace + CA）", func(c *Config) {
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
			c.Vault.Namespace = "ns-team-a"
			c.Vault.CACertPath = "/etc/vault/ca.pem"
		}, false},
		{"合法配置（file token）", func(c *Config) {
			c.Vault.Address = "http://vault:8200"
			c.Vault.TokenRef = "file:///run/secrets/vault_token"
		}, false},
		{"debug 模式显式跳过证书校验", func(c *Config) {
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
			c.Vault.InsecureSkipVerify = true
		}, false},
		{"仅设置 token_ref 无地址", func(c *Config) {
			c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
		}, true},
		{"仅设置 namespace 无地址", func(c *Config) {
			c.Vault.Namespace = "ns"
		}, true},
		{"地址非 http(s)", func(c *Config) {
			c.Vault.Address = "vault.internal:8200"
			c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
		}, true},
		{"地址含用户信息", func(c *Config) {
			c.Vault.Address = "https://user:pass@vault.internal:8200"
			c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
		}, true},
		{"token_ref 明文", func(c *Config) {
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "hvs.plaintext-token"
		}, true},
		{"token_ref 为 vault:// 自引用", func(c *Config) {
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "vault://secret/vault-token#value"
		}, true},
		{"token_ref env 变量名非法", func(c *Config) {
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "env:1BAD"
		}, true},
		{"token_ref file 相对路径", func(c *Config) {
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "file://relative/token"
		}, true},
		{"CA 与 insecure 同时设置", func(c *Config) {
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
			c.Vault.CACertPath = "/etc/vault/ca.pem"
			c.Vault.InsecureSkipVerify = true
		}, true},
		{"CA 相对路径", func(c *Config) {
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
			c.Vault.CACertPath = "ca.pem"
		}, true},
		{"release 模式禁止跳过证书校验", func(c *Config) {
			c.Server.Mode = "release"
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
			c.Vault.InsecureSkipVerify = true
		}, true},
		{"namespace 含空白", func(c *Config) {
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
			c.Vault.Namespace = "ns team"
		}, true},
		{"timeout 为负", func(c *Config) {
			c.Vault.Address = "https://vault.internal:8200"
			c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
			c.Vault.Timeout = -time.Second
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mutate(cfg)
			err := cfg.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("期望配置校验失败，实际通过")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("期望配置校验通过，实际: %v", err)
			}
		})
	}
}

// TestApplyDefaults 校验缺省值填充逻辑。
func TestApplyDefaults(t *testing.T) {
	cfg := &Config{}
	cfg.applyDefaults()

	if cfg.Server.Port != 8080 {
		t.Errorf("默认端口应为 8080，得到 %d", cfg.Server.Port)
	}
	if cfg.Server.Mode != "debug" {
		t.Errorf("默认模式应为 debug，得到 %s", cfg.Server.Mode)
	}
	if cfg.Metrics.Path != "/metrics" {
		t.Errorf("默认指标路径应为 /metrics，得到 %s", cfg.Metrics.Path)
	}
	if cfg.Lease.MaxAttemptsDefault != 3 {
		t.Errorf("默认最大尝试次数应为 3，得到 %d", cfg.Lease.MaxAttemptsDefault)
	}
	if cfg.Auth.Agent.CertValidity != agentca.DefaultValidity {
		t.Errorf("Agent 证书默认有效期应为约 1 年，得到 %s", cfg.Auth.Agent.CertValidity)
	}
}

// TestAgentCAConfigValidation 校验签发 CA 配对与证书有效期范围（16 §4.1）。
func TestAgentCAConfigValidation(t *testing.T) {
	// 只配私钥不配证书 → 启动即拒绝（签发 CA 与机器面 TLS 校验 CA 共用同一套材料）。
	cfg := validConfig()
	cfg.Auth.Agent.CAKeyPath = "/etc/rpa/ca/ca.key"
	if err := cfg.Validate(); err == nil {
		t.Fatal("只配置 ca_key_path 应校验失败")
	}

	// 证书 + 私钥路径齐备（文件存在性由运行时加载校验，配置校验不读文件）。
	cfg = validConfig()
	cfg.Auth.Agent.CACertPath = "/etc/rpa/ca/ca.crt"
	cfg.Auth.Agent.CAKeyPath = "/etc/rpa/ca/ca.key"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("CA 路径齐备应校验通过: %v", err)
	}

	// 有效期过短 / 过长 → 拒绝；默认值本身合法。
	for _, invalid := range []time.Duration{time.Second, agentca.MaxValidity + time.Hour} {
		cfg = validConfig()
		cfg.Auth.Agent.CertValidity = invalid
		if err := cfg.Validate(); err == nil {
			t.Fatalf("非法有效期 %s 应校验失败", invalid)
		}
	}
}

// TestAgentCAEnvOverrides 校验新配置项可被环境变量覆盖（部署时 CA 私钥路径由 secret 注入）。
func TestAgentCAEnvOverrides(t *testing.T) {
	t.Setenv("DGP_AUTH_AGENT_CA_CERT_PATH", "/run/secrets/agent-ca.crt")
	t.Setenv("DGP_AUTH_AGENT_CA_KEY_PATH", "/run/secrets/agent-ca.key")
	t.Setenv("DGP_AUTH_AGENT_CERT_VALIDITY", "720h")
	t.Setenv("DGP_AUTH_AGENT_MTLS_ENABLED", "true")

	cfg, err := Load(writeConfig(t))
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Auth.Agent.CACertPath != "/run/secrets/agent-ca.crt" || cfg.Auth.Agent.CAKeyPath != "/run/secrets/agent-ca.key" {
		t.Fatalf("CA 路径环境变量未生效: cert=%q key=%q", cfg.Auth.Agent.CACertPath, cfg.Auth.Agent.CAKeyPath)
	}
	if cfg.Auth.Agent.CertValidity != 720*time.Hour {
		t.Fatalf("cert_validity 环境变量未生效: %s", cfg.Auth.Agent.CertValidity)
	}
	if !cfg.Auth.Agent.MTLSEnabled {
		t.Fatal("mtls_enabled 环境变量未生效")
	}
}

// TestAgentCredentialAcquisitionConfig 校验目标凭证取用开关默认关闭且可由环境变量开启（task-12）。
func TestAgentCredentialAcquisitionConfig(t *testing.T) {
	// 未配置时默认 false（fail-closed）。
	defaultCfg, err := Load(writeConfig(t))
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if defaultCfg.Auth.Agent.AllowCredentialAcquisition {
		t.Fatal("auth.agent.allow_credential_acquisition 默认必须为 false")
	}

	// DGP_AUTH_AGENT_ALLOW_CREDENTIAL_ACQUISITION 自动映射到新字段。
	t.Setenv("DGP_AUTH_AGENT_ALLOW_CREDENTIAL_ACQUISITION", "true")
	enabledCfg, err := Load(writeConfig(t))
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if !enabledCfg.Auth.Agent.AllowCredentialAcquisition {
		t.Fatal("DGP_AUTH_AGENT_ALLOW_CREDENTIAL_ACQUISITION=true 未生效")
	}

	// 非法布尔值启动即报错（避免误配时静默回退到默认值）。
	t.Setenv("DGP_AUTH_AGENT_ALLOW_CREDENTIAL_ACQUISITION", "not-a-bool")
	if _, err := Load(writeConfig(t)); err == nil {
		t.Fatal("非法布尔值应导致配置加载失败")
	}
}

// TestValidateRejectsInvalidValues 校验非法配置被拒绝。
func TestValidateRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"端口越界", func(c *Config) { c.Server.Port = 70000 }},
		{"非法模式", func(c *Config) { c.Server.Mode = "prod" }},
		{"非法日志级别", func(c *Config) { c.Logger.Level = "trace" }},
		{"DSN 为空", func(c *Config) { c.Database.DSN = " " }},
		{"Redis 地址为空", func(c *Config) { c.Redis.Addr = "" }},
		{"Mongo URI 为空", func(c *Config) { c.Mongo.URI = "" }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mutate(cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("期望校验失败，实际通过")
			}
		})
	}
}

// TestLoadMissingFile 校验配置文件缺失时返回错误。
func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "not-exist.yaml")); err == nil {
		t.Fatal("期望加载失败，实际成功")
	}
}

// TestLoadInvalidYAML 校验 YAML 语法错误被捕获。
func TestLoadInvalidYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(path, []byte("server: [unclosed"), 0o600); err != nil {
		t.Fatalf("写入临时配置失败: %v", err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("期望解析失败，实际成功")
	}
}

// validConfig 返回一份通过校验的最小配置。
func validConfig() *Config {
	cfg := &Config{}
	cfg.applyDefaults()
	cfg.Database.DSN = "postgres://app:app@localhost:5432/rpa_governance?sslmode=disable"
	cfg.Redis.Addr = "localhost:6379"
	cfg.Mongo.URI = "mongodb://app:app@localhost:27017"
	return cfg
}
