// Package config 负责加载与校验后端配置。
//
// 配置结构对应《24-backend-engineering-ops.md》§三：
// 所有密钥以 *_ref 形式引用（Vault 或挂载的 secret 文件），配置文件中不出现明文。
package config

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/agentca"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/agenttls"
)

// Config 是后端全部配置的根结构。
type Config struct {
	Server       ServerConfig       `yaml:"server"`
	Logger       LoggerConfig       `yaml:"logger"`
	Database     DatabaseConfig     `yaml:"database"`
	Redis        RedisConfig        `yaml:"redis"`
	Mongo        MongoConfig        `yaml:"mongo"`
	RabbitMQ     RabbitMQConfig     `yaml:"rabbitmq"`
	Storage      StorageConfig      `yaml:"storage"`
	Auth         AuthConfig         `yaml:"auth"`
	Lease        LeaseConfig        `yaml:"lease"`
	Archive      ArchiveConfig      `yaml:"archive"`
	Alerts       AlertsConfig       `yaml:"alerts"`
	Executor     ExecutorConfig     `yaml:"executor"`
	Scheduler    SchedulerConfig    `yaml:"scheduler"`
	SSE          SSEConfig          `yaml:"sse"`
	Metrics      MetricsConfig      `yaml:"metrics"`
	Compliance   ComplianceConfig   `yaml:"compliance"`
	Contract     ContractConfig     `yaml:"contract"`
	Qc           QcConfig           `yaml:"qc"`
	Log          LogConfig          `yaml:"log"`
	ImportExport ImportExportConfig `yaml:"import_export"`
	Vault        VaultConfig        `yaml:"vault"`
}

// ServerConfig 是 HTTP 服务参数。
type ServerConfig struct {
	Host            string        `yaml:"host"`
	Port            int           `yaml:"port"`
	ReadTimeout     time.Duration `yaml:"read_timeout"`
	WriteTimeout    time.Duration `yaml:"write_timeout"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
	Mode            string        `yaml:"mode"` // debug | release
	// AgentTLSAddr 是机器面 mTLS 监听地址（如 :8443）；为空表示不在进程内终止 Agent TLS
	// （此时 mTLS 由受信前置终止并透传证书指纹，16 §4.1）。
	AgentTLSAddr string `yaml:"agent_tls_addr"`
}

// AgentTLSAddr 返回机器面 TLS 监听地址（未配置返回空）。
func (s ServerConfig) AgentTLSListenAddr() string {
	addr := strings.TrimSpace(s.AgentTLSAddr)
	if addr == "" {
		return ""
	}
	if strings.Contains(addr, ":") {
		return addr
	}
	return s.Host + ":" + addr
}

// Addr 返回监听地址。
func (s ServerConfig) Addr() string {
	return fmt.Sprintf("%s:%d", s.Host, s.Port)
}

// LoggerConfig 是日志参数（24 §三）。
type LoggerConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
	Output string `yaml:"output"`
}

// DatabaseConfig 是 PostgreSQL 连接参数。
type DatabaseConfig struct {
	DSN             string        `yaml:"dsn"`
	MaxOpenConns    int           `yaml:"max_open_conns"`
	MaxIdleConns    int           `yaml:"max_idle_conns"`
	ConnMaxLifetime time.Duration `yaml:"conn_max_lifetime"`
	ConnectTimeout  time.Duration `yaml:"connect_timeout"`
}

// RedisConfig 是 Redis 连接参数（热日志/会话/SSE）。
type RedisConfig struct {
	Addr           string        `yaml:"addr"`
	Password       string        `yaml:"password"`
	DB             int           `yaml:"db"`
	ConnectTimeout time.Duration `yaml:"connect_timeout"`
}

// MongoConfig 是 MongoDB 连接参数（冷日志归档）。
type MongoConfig struct {
	URI            string        `yaml:"uri"`
	Database       string        `yaml:"database"`
	ConnectTimeout time.Duration `yaml:"connect_timeout"`
}

// RabbitMQConfig 是消息队列参数（24 §八）。
type RabbitMQConfig struct {
	URL         string `yaml:"url"`
	Exchange    string `yaml:"exchange"`
	QueuePrefix string `yaml:"queue_prefix"` // 队列名 agent.{agent_name}（14 §R-3）
}

// StorageConfig 是对象存储参数。
type StorageConfig struct {
	Endpoint     string `yaml:"endpoint"`
	Bucket       string `yaml:"bucket"`
	Region       string `yaml:"region"`
	AccessKeyRef string `yaml:"access_key_ref"`
	SecretKeyRef string `yaml:"secret_key_ref"`
}

// AuthConfig 是用户 JWT 与 Agent 机器身份参数（16/19）。
type AuthConfig struct {
	JWT   JWTConfig       `yaml:"jwt"`
	Agent AgentAuthConfig `yaml:"agent"`
}

// JWTConfig 是用户会话令牌参数。
type JWTConfig struct {
	Issuer     string        `yaml:"issuer"`
	AccessTTL  time.Duration `yaml:"access_ttl"`
	RefreshTTL time.Duration `yaml:"refresh_ttl"`
	SecretRef  string        `yaml:"secret_ref"`
}

// AgentAuthConfig 是机器平面认证参数（16 §三）。
type AgentAuthConfig struct {
	MTLSEnabled bool `yaml:"mtls_enabled"`
	// CACertPath 是机器面 TLS 校验客户端证书的信任根，**同时**是内部签发 CA 证书
	// （auth.agent.ca_key_path 为同一套 CA 的私钥）；两者共用一套材料，签发的客户端证书
	// 可直接被 agenttls.ServerTLSConfig 的 ClientCAs 校验（16 §4.1）。
	CACertPath string `yaml:"ca_cert_path"`
	// CAKeyPath 是内部签发 CA 的私钥路径（仅从文件/secret 挂载读取，禁止写入配置正文/数据库）。
	// 未配置（或与 CACertPath 不匹配）时 mTLS 入网不可用，token 模式不受影响。
	CAKeyPath string `yaml:"ca_key_path"`
	// CertValidity 是签发出的 Agent 客户端证书有效期；默认约 1 年（16 §4.1）。
	CertValidity time.Duration `yaml:"cert_validity"`
	// ServerCertPath/ServerKeyPath 是机器面 mTLS 监听用的服务端证书（Agent 校验服务端身份）。
	ServerCertPath string `yaml:"server_cert_path"`
	ServerKeyPath  string `yaml:"server_key_path"`
	// AllowTokenFallback：mTLS 启用后是否仍允许仅 token 认证（默认 false，fail-closed）。
	AllowTokenFallback bool `yaml:"allow_token_fallback"`
	// TrustedProxyHeader：允许受信前置透传 `X-Agent-Cert-Fingerprint`（前置终止 TLS 时使用）。
	TrustedProxyHeader bool `yaml:"trusted_proxy_header"`
	// AllowCredentialAcquisition 是否允许 Agent 运行时通过
	// POST /agent/v1/credentials:acquire 取用目标系统凭证明文（20 §七）。
	// 默认 false（fail-closed，端点返回 503 且不解析任何凭证）；该开关高度敏感：
	// 开启后 Agent 可读取当前租户 active 凭证的解析值；生产环境必须配合 mTLS
	// （mtls_enabled=true 且 allow_token_fallback=false）并限制机器面仅内网可达。
	AllowCredentialAcquisition bool          `yaml:"allow_credential_acquisition"`
	TokenTTL                   time.Duration `yaml:"token_ttl"`
	EnrollmentTTL              time.Duration `yaml:"enrollment_ttl"`
}

// MTLSConfig 组装机器面 TLS 监听配置（16 §4.1）。
func (a AgentAuthConfig) MTLSConfig() agenttls.Config {
	return agenttls.Config{
		CAFile:             a.CACertPath,
		CertFile:           a.ServerCertPath,
		KeyFile:            a.ServerKeyPath,
		OptionalClientCert: a.AllowTokenFallback,
	}
}

// LeaseConfig 是任务租约与回收参数（10 §五、18 §三）。
type LeaseConfig struct {
	TaskTTL            time.Duration `yaml:"task_ttl"`
	RecoveryInterval   time.Duration `yaml:"recovery_interval"`
	MaxAttemptsDefault int           `yaml:"max_attempts_default"`
}

// ArchiveConfig 是日志归档参数（11 §十一）。
type ArchiveConfig struct {
	RedisMaxLenPerTask int           `yaml:"redis_maxlen_per_task"`
	SpoolPath          string        `yaml:"spool_path"`
	LagAlertAfter      time.Duration `yaml:"lag_alert_after"`
}

// AlertsConfig 是告警阈值（09 §6，由 24 号配置化）。
type AlertsConfig struct {
	HeartbeatTimeout time.Duration `yaml:"heartbeat_timeout"`
	CPUWarn          float64       `yaml:"cpu_warn"`
	MemoryWarnMB     int           `yaml:"memory_warn_mb"`
	BrowserWarn      int           `yaml:"browser_warn"`
	FailRateWarn     float64       `yaml:"fail_rate_warn"`
}

// ExecutorConfig 是后台作业池大小（04 §七）。
type ExecutorConfig struct {
	ImportPoolSize  int `yaml:"import_pool_size"`
	QCPoolSize      int `yaml:"qc_pool_size"`
	ExportPoolSize  int `yaml:"export_pool_size"`
	FillPoolSize    int `yaml:"fill_pool_size"`
	ArchivePoolSize int `yaml:"archive_pool_size"`
}

// SchedulerConfig 是周期任务间隔（24 §二，advisory lock 多实例安全）。
type SchedulerConfig struct {
	Enabled                bool          `yaml:"enabled"`
	RecoverExpiredLeases   time.Duration `yaml:"recover_expired_leases"`
	ConvergeOrphanRuns     time.Duration `yaml:"converge_orphan_runs"`
	FinalizeCaptureBatches time.Duration `yaml:"finalize_capture_batches"`
	DispatchOutbox         time.Duration `yaml:"dispatch_outbox"`
	ReconcileAgents        time.Duration `yaml:"reconcile_agents"`
	ArchiveLogs            time.Duration `yaml:"archive_logs"`
}

// SSEConfig 是 SSE 网关参数（24 §六）。
type SSEConfig struct {
	HeartbeatInterval time.Duration `yaml:"heartbeat_interval"`
	IdleTimeout       time.Duration `yaml:"idle_timeout"`
	Buffer            int           `yaml:"buffer"`
	TicketTTL         time.Duration `yaml:"ticket_ttl"`
}

// MetricsConfig 是指标出口参数（24 §五）。
type MetricsConfig struct {
	Enabled bool   `yaml:"enabled"`
	Path    string `yaml:"path"`
}

// ComplianceConfig 是合规参数（20 §四/§八）。
type ComplianceConfig struct {
	SecretDenyExport bool           `yaml:"secret_deny_export"`
	ApprovalTTL      time.Duration  `yaml:"approval_ttl"`
	RetentionDays    map[string]int `yaml:"retention_days"`
}

// ContractConfig 是契约生命周期策略（06 §十五）。
type ContractConfig struct {
	// AutoPublishCompatible 对应 06 §十五 的 auto_publish_patch：
	// 兼容变更（patch/minor）自动发布并执行 DDL；Major 永远需人工 review。
	AutoPublishCompatible bool `yaml:"auto_publish_compatible"`
	// MaxFieldsPerContract 单契约字段上限，防超宽表（15 §3.4 capture 模板）。
	MaxFieldsPerContract int `yaml:"max_fields_per_contract"`
}

// QcConfig 是质控执行策略（05 §六 沙盒 / 02 §5.9 qc_runs）。
type QcConfig struct {
	// DefaultTimeoutSeconds 单次质控执行的语句超时（05 §八 执行层）。
	DefaultTimeoutSeconds int `yaml:"default_timeout_seconds"`
	// DefaultMaxIssues 单次运行问题数上限（超过即截断并告警，02 §5.11）。
	DefaultMaxIssues int `yaml:"default_max_issues"`
	// SandboxSampleLimit 沙盒试跑采样上限（05 §六）。
	SandboxSampleLimit int `yaml:"sandbox_sample_limit"`
}

// LogConfig 是任务运行日志链路参数（11 §5.3/§11.1）。
type LogConfig struct {
	// StreamMaxLen 单任务 Redis Stream 的 MAXLEN 上限（防单任务爆炸）。
	StreamMaxLen int `yaml:"stream_maxlen"`
	// ArchiveBatchSize 单轮归档消费条数（11 §11.2 XREADGROUP COUNT）。
	ArchiveBatchSize int `yaml:"archive_batch_size"`
	// ArchiveInterval 归档周期（11 §三：ArchivePool 定期 XREAD）。
	ArchiveInterval time.Duration `yaml:"archive_interval"`
	// LagAlertAfter 归档滞后告警阈值（11 §11.1：滞后 ≥10min 告警）。
	LagAlertAfter time.Duration `yaml:"lag_alert_after"`
	// IndexTTL 任务索引（任务名 → 热层 key）保留期；冷层才是事实源。
	IndexTTL time.Duration `yaml:"index_ttl"`
}

// ImportExportConfig 是规则包导入导出参数（12 §十三）。
type ImportExportConfig struct {
	MaxFileBytes    int64         `yaml:"max_file_bytes"`
	MaxObjects      int           `yaml:"max_objects"`
	PreviewTokenTTL time.Duration `yaml:"preview_token_ttl"`
}

// VaultConfig 是 Vault KV v2 接入配置（20 §七、24 §三/§十四）。
//
// 约定：
//   - address 留空表示**不启用** vault:// 引用（env:/file:// 不受影响）；
//   - token 本身不写进配置：只写 token_ref（env:变量名 或 file:///绝对路径），
//     由 secret.Resolver 在解析时读取；token 不进入日志/错误/配置；
//   - ca_cert_path 与 insecure_skip_verify 互斥；insecure_skip_verify 默认 false，
//     且仅允许在 debug 模式显式开启（release 模式配置校验拒绝）。
type VaultConfig struct {
	// Address 是 Vault 地址（如 https://vault.internal:8200）；为空表示未配置 Vault。
	Address string `yaml:"address"`
	// TokenRef 是 Vault token 的 secret 引用（env:变量名 或 file:///绝对路径）；
	// 仅配置 address 时缺省为 env:DGP_VAULT_TOKEN。
	TokenRef string `yaml:"token_ref"`
	// Namespace 是可选的 Vault Enterprise namespace。
	Namespace string `yaml:"namespace"`
	// Timeout 是单次 Vault 请求超时（缺省 5s）。
	Timeout time.Duration `yaml:"timeout"`
	// CACertPath 是可选的自定义 CA 证书路径（PEM，绝对路径）。
	CACertPath string `yaml:"ca_cert_path"`
	// InsecureSkipVerify 跳过 Vault 服务端证书校验（默认 false；仅 debug 模式可开启）。
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`
}

// Configured 返回是否启用了 Vault（以 address 是否为空判定）。
func (v VaultConfig) Configured() bool {
	return strings.TrimSpace(v.Address) != ""
}

// vaultEnvNamePattern 是 token_ref 中 env: 变量名的格式（与 secret 包一致）。
var vaultEnvNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Load 从指定路径读取并校验配置。
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件失败 %s: %w", path, err)
	}

	cfg := &Config{}
	if err := yaml.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败 %s: %w", path, err)
	}

	// 环境变量优先于配置文件，便于同一镜像在多环境部署（见 env.go）。
	if err := applyEnv(cfg); err != nil {
		return nil, err
	}

	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// applyDefaults 填充缺省值，保证最小配置即可启动。
func (c *Config) applyDefaults() {
	if c.Server.Port == 0 {
		c.Server.Port = 8080
	}
	if c.Server.ShutdownTimeout == 0 {
		c.Server.ShutdownTimeout = 10 * time.Second
	}
	if c.Server.Mode == "" {
		c.Server.Mode = "debug"
	}
	if c.Logger.Level == "" {
		c.Logger.Level = "info"
	}
	if c.Logger.Format == "" {
		c.Logger.Format = "json"
	}
	if c.Logger.Output == "" {
		c.Logger.Output = "stdout"
	}
	if c.Database.ConnectTimeout == 0 {
		c.Database.ConnectTimeout = 3 * time.Second
	}
	if c.Redis.ConnectTimeout == 0 {
		c.Redis.ConnectTimeout = 2 * time.Second
	}
	if c.Mongo.ConnectTimeout == 0 {
		c.Mongo.ConnectTimeout = 3 * time.Second
	}
	if c.Lease.TaskTTL == 0 {
		c.Lease.TaskTTL = 5 * time.Minute
	}
	if c.Lease.MaxAttemptsDefault == 0 {
		c.Lease.MaxAttemptsDefault = 3
	}
	if c.Metrics.Path == "" {
		c.Metrics.Path = "/metrics"
	}
	if c.RabbitMQ.QueuePrefix == "" {
		c.RabbitMQ.QueuePrefix = "agent."
	}
	if c.Auth.JWT.Issuer == "" {
		c.Auth.JWT.Issuer = "rpa-governance"
	}
	if c.Auth.JWT.AccessTTL == 0 {
		c.Auth.JWT.AccessTTL = 15 * time.Minute
	}
	if c.Auth.JWT.RefreshTTL == 0 {
		c.Auth.JWT.RefreshTTL = 7 * 24 * time.Hour
	}
	if c.Log.StreamMaxLen == 0 {
		c.Log.StreamMaxLen = 50000
	}
	if c.Log.ArchiveBatchSize == 0 {
		c.Log.ArchiveBatchSize = 500
	}
	if c.Log.ArchiveInterval == 0 {
		c.Log.ArchiveInterval = 30 * time.Second
	}
	if c.Log.LagAlertAfter == 0 {
		c.Log.LagAlertAfter = 10 * time.Minute
	}
	if c.Log.IndexTTL == 0 {
		c.Log.IndexTTL = 7 * 24 * time.Hour
	}
	if c.Qc.DefaultTimeoutSeconds == 0 {
		c.Qc.DefaultTimeoutSeconds = 300
	}
	if c.Qc.DefaultMaxIssues == 0 {
		c.Qc.DefaultMaxIssues = 10000
	}
	if c.Qc.SandboxSampleLimit == 0 {
		c.Qc.SandboxSampleLimit = 100
	}
	if c.Contract.MaxFieldsPerContract == 0 {
		c.Contract.MaxFieldsPerContract = 300
	}
	if c.Auth.Agent.CertValidity == 0 {
		// 16 §4.1：Agent 客户端证书有效期默认 1 年。
		c.Auth.Agent.CertValidity = agentca.DefaultValidity
	}
	if c.Auth.JWT.SecretRef == "" {
		// 缺省从环境变量读取：既是容器友好形态，也避免把密钥写进配置文件。
		c.Auth.JWT.SecretRef = "env:DGP_JWT_SECRET"
	}
	if c.Vault.Timeout == 0 {
		c.Vault.Timeout = 5 * time.Second
	}
	if c.Vault.Address != "" && strings.TrimSpace(c.Vault.TokenRef) == "" {
		// 只配置了地址时给一个容器友好的缺省引用；token 本身仍由 env:/file:// 提供。
		c.Vault.TokenRef = "env:DGP_VAULT_TOKEN"
	}
}

// Validate 校验必填项与关键枚举。
func (c *Config) Validate() error {
	var problems []string

	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		problems = append(problems, "server.port 必须在 1-65535 之间")
	}
	switch c.Server.Mode {
	case "debug", "release":
	default:
		problems = append(problems, "server.mode 只能是 debug 或 release")
	}
	switch c.Logger.Level {
	case "debug", "info", "warn", "error":
	default:
		problems = append(problems, "logger.level 只能是 debug/info/warn/error")
	}
	switch c.Logger.Format {
	case "json", "text":
	default:
		problems = append(problems, "logger.format 只能是 json 或 text")
	}
	if strings.TrimSpace(c.Database.DSN) == "" {
		problems = append(problems, "database.dsn 不能为空")
	}
	if strings.TrimSpace(c.Redis.Addr) == "" {
		problems = append(problems, "redis.addr 不能为空")
	}
	if strings.TrimSpace(c.Mongo.URI) == "" {
		problems = append(problems, "mongo.uri 不能为空")
	}
	if c.ImportExport.MaxFileBytes < 0 || c.ImportExport.MaxObjects < 0 {
		problems = append(problems, "import_export 上限不能为负数")
	}
	problems = append(problems, c.validateVault()...)
	// 签发 CA 与机器面 TLS 校验 CA 共用同一套材料（ca_cert_path + ca_key_path）：
	// 只配私钥不配证书属于明显误配，启动即拒绝。
	if strings.TrimSpace(c.Auth.Agent.CAKeyPath) != "" && strings.TrimSpace(c.Auth.Agent.CACertPath) == "" {
		problems = append(problems, "auth.agent.ca_key_path 需要同时配置 auth.agent.ca_cert_path（签发 CA 与机器面 TLS 校验 CA 共用同一套证书/私钥）")
	}
	if c.Auth.Agent.CertValidity < agentca.MinValidity || c.Auth.Agent.CertValidity > agentca.MaxValidity {
		problems = append(problems, fmt.Sprintf("auth.agent.cert_validity 应在 %s 到 %s 之间（默认 %s）",
			agentca.MinValidity, agentca.MaxValidity, agentca.DefaultValidity))
	}

	if len(problems) > 0 {
		return fmt.Errorf("配置校验失败: %s", strings.Join(problems, "; "))
	}
	return nil
}

// validateVault 校验 Vault 配置（未启用 Vault 时允许 address/token_ref 为空）。
func (c *Config) validateVault() []string {
	var problems []string
	address := strings.TrimSpace(c.Vault.Address)
	tokenRef := strings.TrimSpace(c.Vault.TokenRef)
	namespace := strings.TrimSpace(c.Vault.Namespace)
	caCertPath := strings.TrimSpace(c.Vault.CACertPath)

	if address == "" {
		if tokenRef != "" || namespace != "" || caCertPath != "" || c.Vault.InsecureSkipVerify {
			problems = append(problems, "vault.address 不能为空（已设置 vault.token_ref/namespace/ca_cert_path/insecure_skip_verify）")
		}
		return problems
	}

	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		problems = append(problems, "vault.address 必须是合法的 http(s) 地址（如 https://vault.internal:8200）")
	} else {
		if parsed.User != nil {
			problems = append(problems, "vault.address 不能包含用户信息：Vault token 请通过 vault.token_ref 提供")
		}
		if parsed.RawQuery != "" || parsed.Fragment != "" {
			problems = append(problems, "vault.address 不能包含查询参数或片段")
		}
	}

	switch {
	case strings.HasPrefix(tokenRef, "env:"):
		name := strings.TrimSpace(strings.TrimPrefix(tokenRef, "env:"))
		if !vaultEnvNamePattern.MatchString(name) {
			problems = append(problems, "vault.token_ref 的 env: 变量名非法：应以字母或下划线开头，只含字母、数字、下划线")
		}
	case strings.HasPrefix(tokenRef, "file://"):
		path := strings.TrimSpace(strings.TrimPrefix(tokenRef, "file://"))
		if path == "" || !strings.HasPrefix(path, "/") {
			problems = append(problems, "vault.token_ref 的 file:// 引用必须使用绝对路径（示例：file:///run/secrets/vault_token）")
		}
	default:
		problems = append(problems, "vault.token_ref 必须是 env:变量名 或 file:///绝对路径 的 secret 引用（禁止写明文 token，也不支持 vault://）")
	}

	for _, r := range namespace {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			problems = append(problems, "vault.namespace 不能包含空白或控制字符")
			break
		}
	}
	if c.Vault.Timeout < 0 {
		problems = append(problems, "vault.timeout 不能为负数")
	}
	if caCertPath != "" {
		if !strings.HasPrefix(caCertPath, "/") {
			problems = append(problems, "vault.ca_cert_path 必须是绝对路径")
		}
		if c.Vault.InsecureSkipVerify {
			problems = append(problems, "vault.ca_cert_path 与 vault.insecure_skip_verify 不能同时设置")
		}
	}
	if c.Vault.InsecureSkipVerify && c.Server.Mode == "release" {
		problems = append(problems, "vault.insecure_skip_verify 仅允许在 debug 模式显式开启（release 模式请配置 vault.ca_cert_path 校验服务端证书）")
	}
	return problems
}
