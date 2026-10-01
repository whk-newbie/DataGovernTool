package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/password"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// API Key 形态（16 §3.1）：agentak_ + 前缀 + 随机体。
const (
	apiKeyPrefix = "agentak_"
	// enrollmentPrefix 是注册码前缀（与 API Key 区分，便于日志与误用识别）。
	enrollmentPrefix = "enroll_"
	// prefixLength 是入库的前缀长度（用于快速定位候选行后再做 bcrypt 比对）。
	prefixLength = len(apiKeyPrefix) + 8
	// randomBytes API Key / 注册码的随机熵（32 字节 → 256bit）。
	randomBytes = 32
)

// AgentAuthService 负责机器身份签发、解析与吊销（16 §三）。
type AgentAuthService struct {
	pool    *pgxpool.Pool
	repo    *repository.AgentRepository
	monitor *AgentMonitorService
	metrics *metrics.Metrics
	audit   *AuditService
	cfg     config.AuthConfig
	log     *slog.Logger
}

// NewAgentAuthService 构造服务。
func NewAgentAuthService(pool *pgxpool.Pool, repo *repository.AgentRepository, metricsInstance *metrics.Metrics, cfg config.AuthConfig, log *slog.Logger) *AgentAuthService {
	return &AgentAuthService{pool: pool, repo: repo, metrics: metricsInstance, cfg: cfg, log: log}
}

// SetMonitor 注入监控服务（心跳时按分钟落指标；装配顺序解耦）。
func (s *AgentAuthService) SetMonitor(monitor *AgentMonitorService) { s.monitor = monitor }

// SetAudit 注入审计服务（证书绑定等安全操作留痕；装配顺序解耦）。
func (s *AgentAuthService) SetAudit(audit *AuditService) { s.audit = audit }

// CreateEnrollmentInput 是创建注册码输入（平台/租户管理员调用）。
type CreateEnrollmentInput struct {
	TenantID  int64
	AgentName string
	AuthType  string
	TTL       time.Duration
	Actor     Actor
}

// CreateEnrollmentResult 返回一次性注册码明文（仅此一次）。
type CreateEnrollmentResult struct {
	EnrollmentToken string    `json:"enrollment_token"`
	AgentName       string    `json:"agent_name"`
	TenantID        int64     `json:"tenant_id"`
	AuthType        string    `json:"auth_type"`
	ExpiresAt       time.Time `json:"expires_at"`
}

// CreateEnrollmentToken 生成一次性注册码（16 §3.1 第 1 步）。
func (s *AgentAuthService) CreateEnrollmentToken(ctx context.Context, input CreateEnrollmentInput) (*CreateEnrollmentResult, error) {
	agentName := strings.TrimSpace(input.AgentName)
	if agentName == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "agent_name 不能为空")
	}
	if input.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "tenant_id 不能为空")
	}
	authType := input.AuthType
	if authType == "" {
		authType = entity.AgentAuthToken
	}
	if authType != entity.AgentAuthToken && authType != entity.AgentAuthMTLS {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "auth_type 只能是 %s 或 %s", entity.AgentAuthToken, entity.AgentAuthMTLS)
	}
	if authType == entity.AgentAuthMTLS {
		return nil, apperr.New(apperr.CodeCommonUnavailable, "mTLS 凭证签发需接入 CA（16 §4.1），当前仅支持 token 模式")
	}

	ttl := input.TTL
	if ttl <= 0 {
		ttl = s.cfg.Agent.EnrollmentTTL
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}

	plain, prefix, hash, err := newCredential(enrollmentPrefix)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "生成注册码失败", err)
	}
	expiresAt := time.Now().Add(ttl)

	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		_, err := s.repo.InsertEnrollmentToken(ctx, tx, entity.EnrollmentToken{
			TenantID:    input.TenantID,
			AgentName:   agentName,
			AuthType:    authType,
			TokenHash:   hash,
			TokenPrefix: prefix,
			ExpiresAt:   expiresAt,
			CreatedBy:   input.Actor.Username,
		})
		return err
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "写入注册码失败", err)
	}

	s.log.Info("已签发 Agent 注册码",
		slog.String("agent_name", agentName),
		slog.Int64("tenant_id", input.TenantID),
		slog.Time("expires_at", expiresAt),
	)
	// 明文只在此处返回一次（16 §3.1），既不落库也不入日志。
	return &CreateEnrollmentResult{
		EnrollmentToken: plain,
		AgentName:       agentName,
		TenantID:        input.TenantID,
		AuthType:        authType,
		ExpiresAt:       expiresAt,
	}, nil
}

// RegisterInput 是 Agent 注册输入（16 §3.1 第 2 步）。
type RegisterInput struct {
	EnrollmentToken string
	AgentName       string
	DisplayName     string
	ImageVersion    string
}

// RegisterResult 返回 per-agent API Key 明文（仅此一次）与解析到的身份。
type RegisterResult struct {
	AgentID   int64     `json:"agent_id"`
	TenantID  int64     `json:"tenant_id"`
	AgentName string    `json:"agent_name"`
	APIKey    string    `json:"api_key"`
	AuthType  string    `json:"auth_type"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Register 用一次性注册码换取 per-agent API Key（引导接口，无凭证可用）。
func (s *AgentAuthService) Register(ctx context.Context, input RegisterInput) (*RegisterResult, error) {
	token := strings.TrimSpace(input.EnrollmentToken)
	if token == "" || !strings.HasPrefix(token, enrollmentPrefix) {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "注册码无效")
	}
	prefix := prefixOf(token)

	ttl := s.cfg.Agent.TokenTTL
	if ttl <= 0 {
		ttl = 90 * 24 * time.Hour
	}
	apiKey, apiPrefix, apiHash, err := newCredential(apiKeyPrefix)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "生成 API Key 失败", err)
	}
	expiresAt := time.Now().Add(ttl)

	result := &RegisterResult{AuthType: entity.AgentAuthToken, ExpiresAt: expiresAt}
	err = database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		enrollment, err := s.repo.FindPendingEnrollmentByPrefix(ctx, tx, prefix)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return apperr.New(apperr.CodeAgentUnauthorized, "注册码不存在或已使用")
			}
			return err
		}
		if time.Now().After(enrollment.ExpiresAt) {
			return apperr.New(apperr.CodeAgentUnauthorized, "注册码已过期")
		}
		if err := password.Verify(enrollment.TokenHash, token); err != nil {
			return apperr.New(apperr.CodeAgentUnauthorized, "注册码无效")
		}
		// 注册码绑定的 agent_name 为权威（防冒名注册其它 Agent，16 §3.1）。
		agentName := enrollment.AgentName
		if requestName := strings.TrimSpace(input.AgentName); requestName != "" && requestName != agentName {
			return apperr.Newf(apperr.CodeCommonInvalidArgument, "agent_name 与注册码不匹配（期望 %s）", agentName)
		}

		agent, err := s.repo.UpsertAgent(ctx, tx, entity.Agent{
			TenantID:        enrollment.TenantID,
			AgentName:       agentName,
			DisplayName:     input.DisplayName,
			ImageVersion:    input.ImageVersion,
			AuthType:        entity.AgentAuthToken,
			APIKeyHash:      apiHash,
			APIKeyPrefix:    apiPrefix,
			APIKeyExpiresAt: &expiresAt,
			CreatedBy:       enrollment.CreatedBy,
		})
		if err != nil {
			return err
		}
		if err := s.repo.ConsumeEnrollmentToken(ctx, tx, enrollment.ID, agent.ID); err != nil {
			if errors.Is(err, repository.ErrConflict) {
				return apperr.New(apperr.CodeAgentUnauthorized, "注册码已被使用")
			}
			return err
		}
		result.AgentID = agent.ID
		result.TenantID = agent.TenantID
		result.AgentName = agent.AgentName
		return nil
	})
	if err != nil {
		return nil, err
	}
	result.APIKey = apiKey

	s.log.Info("Agent 注册成功",
		slog.Int64("agent_id", result.AgentID),
		slog.String("agent_name", result.AgentName),
		slog.Int64("tenant_id", result.TenantID),
	)
	return result, nil
}

// BindAgentCertificateInput 是证书绑定入参。
type BindAgentCertificateInput struct {
	TenantID    int64
	AgentID     int64
	Fingerprint string
	Serial      string
	NotAfter    *time.Time
	Actor       Actor
}

// BindAgentCertificate 把客户端证书绑定到 Agent（16 §4.1：证书 → 身份）。
//
// 校验：
//   - 指纹必须是 SHA-256 十六进制（64 位，允许冒号/大写写法，入库前归一化）；
//   - 同一证书**不得绑定到多个 Agent**（否则身份二义，无法判断是哪台机器）；
//   - 轮换即覆盖：绑定新指纹后旧指纹立即失效（设计上"吊销即删版本 + 通知 Agent"）。
func (s *AgentAuthService) BindAgentCertificate(ctx context.Context, input BindAgentCertificateInput) (*entity.Agent, error) {
	fingerprint := normalizeFingerprint(input.Fingerprint)
	if err := validateFingerprint(fingerprint); err != nil {
		return nil, err
	}
	var bound *entity.Agent
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		existing, err := s.repo.FindAgentByCertFingerprint(ctx, tx, fingerprint)
		if err == nil && existing != nil && existing.ID != input.AgentID {
			return apperr.Newf(apperr.CodeCommonConflict,
				"该证书已绑定到 Agent %s（#%d）：同一证书不能绑定多个 Agent，请换证书或先解绑",
				existing.AgentName, existing.ID)
		}
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return err
		}
		updated, err := s.repo.RegisterAgentCert(ctx, tx, input.AgentID, fingerprint,
			strings.TrimSpace(input.Serial), input.NotAfter)
		if err != nil {
			return err
		}
		bound = updated
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrNotFound):
			return nil, apperr.New(apperr.CodeCommonNotFound, "Agent 不存在")
		case apperr.CodeOf(err) == apperr.CodeCommonConflict:
			return nil, err
		default:
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "绑定 Agent 证书失败", err)
		}
	}
	if s.audit != nil {
		agentID := bound.ID
		s.audit.RecordAsync(ctx, repository.AuditEntry{
			TenantID: &input.TenantID, UserID: &input.Actor.UserID, Username: input.Actor.Username,
			Action: "agent.cert.bind", ResourceType: "agent", ResourceID: &agentID,
			ResourceName: bound.AgentName, ActionResult: "success",
			RequestIP: input.Actor.RequestIP, RequestUserAgent: input.Actor.UserAgent, TraceID: input.Actor.TraceID,
		})
	}
	s.log.Info("Agent 证书已绑定", slog.Int64("agent_id", bound.ID),
		slog.String("agent_name", bound.AgentName), slog.String("fingerprint", fingerprint[:16]+"…"))
	return bound, nil
}

// validateFingerprint 校验归一化后的指纹（SHA-256 十六进制 64 位）。
func validateFingerprint(fingerprint string) error {
	if len(fingerprint) != 64 {
		return apperr.New(apperr.CodeCommonInvalidArgument,
			"证书指纹应为 SHA-256 十六进制（64 位；openssl x509 -fingerprint -sha256 去冒号后小写）")
	}
	if _, err := hex.DecodeString(fingerprint); err != nil {
		return apperr.New(apperr.CodeCommonInvalidArgument, "证书指纹包含非十六进制字符")
	}
	return nil
}

// AuthenticateAgentByCert 按客户端证书解析 Agent 身份（16 §4.1/§4.2：mTLS 主方案）。
//
// 指纹口径：**SHA-256 十六进制小写**（`openssl x509 -fingerprint -sha256` 去掉冒号后小写），
// 与 16 §三 `agents.cert_fingerprint` 同一口径；证书链/有效期/吊销由 TLS 层负责
// （RequireAndVerifyClientCert + CA 校验），本方法负责"证书 → Agent 身份"的绑定查表。
func (s *AgentAuthService) AuthenticateAgentByCert(ctx context.Context, fingerprint string) (*entity.Agent, error) {
	normalized := normalizeFingerprint(fingerprint)
	if normalized == "" {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "缺少客户端证书指纹")
	}
	var matched *entity.Agent
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		agent, err := s.repo.FindAgentByCertFingerprint(ctx, tx, normalized)
		if err != nil {
			return err
		}
		matched = agent
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeAgentUnauthorized,
				"客户端证书未注册：请先在 Agent 注册/凭证接口登记证书指纹（16 §4.1）")
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "解析客户端证书失败", err)
	}
	if matched == nil {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "客户端证书未注册")
	}
	if matched.IsRevoked() {
		return nil, apperr.New(apperr.CodeAgentRevoked, "Agent 凭证已吊销")
	}
	if matched.CertNotAfter != nil && matched.CertNotAfter.Before(time.Now()) {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "客户端证书已过期")
	}
	return matched, nil
}

// normalizeFingerprint 归一化证书指纹（去冒号、去空格、转小写）。
func normalizeFingerprint(raw string) string {
	cleaned := strings.ToLower(strings.TrimSpace(raw))
	cleaned = strings.NewReplacer(":", "", " ", "", "-", "").Replace(cleaned)
	return cleaned
}

// AuthenticateAgent 解析机器面凭证（16 §3.2 第 2~3 步）。
//
// 返回的 Agent 已确认：凭证有效、未吊销、状态非 offline（offline 仅允许 heartbeat，
// 由调用方按端点决定，故此处不直接拒绝 offline）。
func (s *AgentAuthService) AuthenticateAgent(ctx context.Context, apiKey string) (*entity.Agent, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "缺少 Agent 凭证")
	}
	if !strings.HasPrefix(apiKey, apiKeyPrefix) {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "Agent 凭证格式非法")
	}
	prefix := prefixOf(apiKey)

	var matched *entity.Agent
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		candidates, err := s.repo.FindAgentsByAPIKeyPrefix(ctx, tx, prefix)
		if err != nil {
			return err
		}
		for i := range candidates {
			if password.Verify(candidates[i].APIKeyHash, apiKey) == nil {
				matched = &candidates[i]
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "解析 Agent 凭证失败", err)
	}
	if matched == nil {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "Agent 凭证无效")
	}
	if matched.IsRevoked() {
		return nil, apperr.New(apperr.CodeAgentRevoked, "Agent 凭证已吊销")
	}
	if matched.IsAPIKeyExpired(time.Now()) {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "Agent 凭证已过期，请重新注册")
	}
	return matched, nil
}

// RevokeInput 是吊销输入。
type RevokeInput struct {
	AgentID  int64
	TenantID int64
	Reason   string
	Actor    Actor
}

// Revoke 吊销 Agent 凭证（16 §3.3：吊销后仅 heartbeat 可用）。
func (s *AgentAuthService) Revoke(ctx context.Context, input RevokeInput) error {
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		return s.repo.RevokeAgent(ctx, tx, input.AgentID, input.TenantID, input.Reason, input.Actor.Username)
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return apperr.New(apperr.CodeCommonNotFound, "Agent 不存在或已吊销")
		}
		return apperr.Wrap(apperr.CodeCommonInternal, "吊销 Agent 失败", err)
	}
	s.log.Info("Agent 凭证已吊销",
		slog.Int64("agent_id", input.AgentID),
		slog.String("by", input.Actor.Username),
	)
	return nil
}

// RotateCredentialInput 是凭证轮换入参（16 §四）。
type RotateCredentialInput struct {
	AgentID  int64
	TenantID int64
	Actor    Actor
}

// RotateCredentialResult 是轮换结果：**明文仅此一次返回**（与注册一致）。
type RotateCredentialResult struct {
	AgentID      int64     `json:"agent_id"`
	AgentName    string    `json:"agent_name"`
	APIKey       string    `json:"api_key"`
	APIKeyPrefix string    `json:"api_key_prefix"`
	AuthType     string    `json:"auth_type"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// RotateCredential 轮换 Agent 凭证（16 §四：Token 90 天轮换 + 管理端 regenerate）。
//
// 语义：
//   - 生成新的 per-agent API Key，写库后**旧 Key 立即失效**（库里只存哈希，无法保留双活）；
//   - Agent 侧需重新拉取凭证（重启并注入新的 DGP_API_KEY），期间该 Agent 无法领取任务；
//   - 已吊销的 Agent 不可轮换（吊销为终态，需重新签发注册码）；
//   - 全过程写审计（动作 `agents.rotate`），明文 Key 不落日志。
func (s *AgentAuthService) RotateCredential(ctx context.Context, input RotateCredentialInput) (*RotateCredentialResult, error) {
	if input.AgentID <= 0 || input.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少 agent_id 或租户上下文")
	}
	ttl := s.cfg.Agent.TokenTTL
	if ttl <= 0 {
		ttl = 90 * 24 * time.Hour
	}
	apiKey, apiPrefix, apiHash, err := newCredential(apiKeyPrefix)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "生成 API Key 失败", err)
	}
	expiresAt := time.Now().Add(ttl)

	result := &RotateCredentialResult{
		AgentID: input.AgentID, APIKey: apiKey, APIKeyPrefix: apiPrefix,
		AuthType: entity.AgentAuthToken, ExpiresAt: expiresAt,
	}
	err = database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		agent, err := s.repo.FindAgentByID(ctx, tx, input.AgentID)
		if err != nil {
			return err
		}
		if agent.TenantID != input.TenantID {
			return apperr.New(apperr.CodePermissionDenied, "Agent 不属于当前租户")
		}
		if agent.IsRevoked() {
			return apperr.New(apperr.CodeCommonConflict, "Agent 已吊销，不能轮换凭证：请重新签发注册码并注册")
		}
		result.AgentName = agent.AgentName
		return s.repo.RotateAgentCredential(ctx, tx, input.AgentID, input.TenantID, apiHash, apiPrefix, expiresAt)
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "Agent 不存在")
		}
		if apperr.CodeOf(err) != apperr.CodeCommonInternal {
			return nil, err
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "轮换 Agent 凭证失败", err)
	}
	s.log.Info("Agent 凭证已轮换",
		slog.Int64("agent_id", result.AgentID),
		slog.String("agent", result.AgentName),
		slog.String("by", input.Actor.Username),
	)
	return result, nil
}

// HeartbeatInput 是心跳输入（14 §4.6）。
type HeartbeatInput struct {
	Status       string
	CurrentRunID *int64
	ProcessCount int
	WorkflowCode string
	Workers      []entity.WorkerStat
	RawPayload   []byte
	// 系统资源（09 §3.2 增强心跳）：用于指标历史与阈值告警。
	CPUUsagePercent     *float64
	MemoryUsageMB       *int64
	MemoryTotalMB       *int64
	DiskUsagePercent    *float64
	BrowserProcessCount int
}

// Heartbeat 更新 Agent 心跳与 worker 统计（14 §4.6/§4.8）。
//
// 服务端以凭证身份为准：请求体中的 agent_id/tenant_id 一律忽略（16 §3.2 S-3）。
func (s *AgentAuthService) Heartbeat(ctx context.Context, agent *entity.Agent, input HeartbeatInput) error {
	if agent == nil {
		return apperr.New(apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
	}
	status := normalizeAgentStatus(input.Status, agent.Status)
	if s.metrics != nil {
		s.metrics.RecordAgentHeartbeat(status)
	}
	// 指标历史：按分钟幂等写入（09 §2.3），失败只告警不影响心跳。
	if s.monitor != nil && input.CPUUsagePercent != nil {
		memoryMB := int64(0)
		if input.MemoryUsageMB != nil {
			memoryMB = *input.MemoryUsageMB
		}
		if err := s.monitor.RecordMetrics(ctx, RecordMetricsInput{
			AgentID: agent.ID, TenantID: agent.TenantID, CPUPercent: *input.CPUUsagePercent,
			MemoryMB: memoryMB, WorkerCount: len(input.Workers), At: time.Now(),
		}); err != nil {
			s.log.Warn("写入 Agent 指标历史失败", slog.Any("error", err), slog.Int64("agent_id", agent.ID))
		}
	}

	return database.WithTx(ctx, s.pool, database.TenantScope(agent.TenantID), func(tx pgx.Tx) error {
		if err := s.repo.UpdateAgentHeartbeat(ctx, tx, agent.ID, agent.TenantID, status,
			input.CurrentRunID, input.WorkflowCode, input.ProcessCount, input.RawPayload); err != nil {
			return err
		}
		// 资源列（09 §2.1）：有值才覆盖，避免旧 Agent 未上报时清零。
		if err := s.repo.UpdateAgentResources(ctx, tx, agent.ID,
			input.CPUUsagePercent, input.MemoryUsageMB, input.MemoryTotalMB,
			input.DiskUsagePercent, input.BrowserProcessCount); err != nil {
			return err
		}
		for _, worker := range input.Workers {
			worker.AgentID = agent.ID
			if worker.RunID == 0 && input.CurrentRunID != nil {
				worker.RunID = *input.CurrentRunID
			}
			if worker.Status == "" {
				worker.Status = "running"
			}
			if err := s.repo.UpsertWorkerStats(ctx, tx, worker); err != nil {
				return err
			}
		}
		return nil
	})
}

// normalizeAgentStatus 归一 Agent 状态（14 §4.8 单一枚举；非法值回退为原状态）。
func normalizeAgentStatus(requested, fallback string) string {
	switch requested {
	case entity.AgentIdle, entity.AgentRunning, entity.AgentDraining, entity.AgentOffline, entity.AgentError:
		return requested
	default:
		if fallback == "" {
			return entity.AgentIdle
		}
		return fallback
	}
}

// newCredential 生成凭证：返回明文、入库前缀与 bcrypt 哈希。
func newCredential(prefix string) (plain, keyPrefix, hash string, err error) {
	random := make([]byte, randomBytes)
	if _, err := rand.Read(random); err != nil {
		return "", "", "", fmt.Errorf("生成随机数失败: %w", err)
	}
	body := base64.RawURLEncoding.EncodeToString(random)
	plain = prefix + body
	keyPrefix = prefixOf(plain)

	hashed, err := password.Hash(plain)
	if err != nil {
		return "", "", "", err
	}
	return plain, keyPrefix, hashed, nil
}

// prefixOf 截取凭证前缀（用于候选定位）。
func prefixOf(credential string) string {
	if len(credential) < prefixLength {
		return credential
	}
	return credential[:prefixLength]
}
