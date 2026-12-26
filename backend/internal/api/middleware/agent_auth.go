// Package middleware 的机器面鉴权（16 §三）。
//
// 与用户面 AuthMiddleware 完全隔离（16 §4.3）：
//   - /api/v1/* 只认用户 JWT；
//   - /agent/v1/* 只认 Agent 凭证（mTLS 或 per-agent token），不接收用户 JWT。
package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
)

// 机器面上下文键。
const (
	ContextAgent     = "agent_identity"
	ContextAgentID   = "agent_id"
	ContextAgentName = "agent_name"
	ContextTenantID  = "tenant_id"
	// ContextAgentAuthMethod 记录本次请求实际使用的认证方式（mtls | token），
	// 供"仅证书认证可续期"等端点做二次判定（16 §4.1）。
	ContextAgentAuthMethod = "agent_auth_method"
)

// 机器面认证方式（ContextAgentAuthMethod 的取值）。
const (
	AgentAuthMethodMTLS  = "mtls"
	AgentAuthMethodToken = "token"
)

// AgentAuthenticator 是 Agent 凭证解析能力（由 service.AgentAuthService 实现）。
type AgentAuthenticator interface {
	AuthenticateAgent(ctx context.Context, apiKey string) (*entity.Agent, error)
	// AuthenticateAgentByCert 按客户端证书指纹解析身份（16 §4.1 mTLS 主方案）。
	AuthenticateAgentByCert(ctx context.Context, fingerprint string) (*entity.Agent, error)
}

// AgentAuthPolicy 是机器面鉴权策略（16 §S-2：mTLS 主 + token 备选）。
type AgentAuthPolicy struct {
	// MTLSPrimary 表示已启用 mTLS：请求带客户端证书时优先按证书解析身份。
	MTLSPrimary bool
	// AllowTokenFallback 表示 mTLS 启用后是否仍允许仅凭 token 认证。
	// 默认 false（fail-closed）：生产容器化环境应只用 mTLS（16 §4.1 注意事项）。
	AllowTokenFallback bool
	// TrustedProxyHeader 允许从 `X-Agent-Cert-Fingerprint` 头读取指纹，
	// 仅在 TLS 由受信前置（nginx/ingress）终止时开启；开启前必须确保后端端口不可被旁路直连。
	TrustedProxyHeader bool
}

// 证书指纹头（受信前置终止 TLS 时使用）。
const HeaderAgentCertFingerprint = "X-Agent-Cert-Fingerprint"

// AgentAuthMiddleware 解析 Agent 凭证并注入身份（16 §3.2/§4.1）。
//
// 解析顺序：① TLS 客户端证书（或受信前置透传的指纹）→ 按指纹查绑定；
// ② Bearer token（仅在策略允许时）。
func AgentAuthMiddleware(authenticator AgentAuthenticator, policy AgentAuthPolicy) gin.HandlerFunc {
	return func(c *gin.Context) {
		if authenticator == nil {
			dto.FailWithCode(c, apperr.CodeAgentUnauthorized, "机器面未启用")
			c.Abort()
			return
		}
		if fingerprint := ClientCertFingerprint(c, policy); fingerprint != "" {
			agent, err := authenticator.AuthenticateAgentByCert(c.Request.Context(), fingerprint)
			if err != nil {
				dto.FailWithCode(c, agentAuthErrorCode(err), agentAuthErrorMessage(err))
				c.Abort()
				return
			}
			SetAgent(c, agent)
			c.Set(ContextAgentAuthMethod, AgentAuthMethodMTLS)
			c.Next()
			return
		}
		if policy.MTLSPrimary && !policy.AllowTokenFallback {
			dto.FailWithCode(c, apperr.CodeAgentUnauthorized,
				"缺少客户端证书：本环境已启用 mTLS（16 §4.1），不接受的 token 回退认证")
			c.Abort()
			return
		}
		raw := extractBearerToken(c)
		if raw == "" {
			dto.FailWithCode(c, apperr.CodeAgentUnauthorized, "缺少 Agent 凭证")
			c.Abort()
			return
		}
		agent, err := authenticator.AuthenticateAgent(c.Request.Context(), raw)
		if err != nil {
			dto.FailWithCode(c, agentAuthErrorCode(err), agentAuthErrorMessage(err))
			c.Abort()
			return
		}
		SetAgent(c, agent)
		c.Set(ContextAgentAuthMethod, AgentAuthMethodToken)
		c.Next()
	}
}

// ClientCertFingerprint 取客户端证书指纹（TLS 终止于本进程，或受信前置透传）。
func ClientCertFingerprint(c *gin.Context, policy AgentAuthPolicy) string {
	if c.Request.TLS != nil && len(c.Request.TLS.PeerCertificates) > 0 {
		sum := sha256.Sum256(c.Request.TLS.PeerCertificates[0].Raw)
		return hex.EncodeToString(sum[:])
	}
	if policy.TrustedProxyHeader {
		raw := strings.ToLower(strings.TrimSpace(c.GetHeader(HeaderAgentCertFingerprint)))
		raw = strings.NewReplacer(":", "", " ", "").Replace(raw)
		if raw != "" {
			return raw
		}
	}
	return ""
}

// agentAuthErrorCode 归一化错误码（内部错误不暴露给机器面，统一按未授权处理）。
func agentAuthErrorCode(err error) apperr.Code {
	code := apperr.CodeOf(err)
	if code == apperr.CodeCommonInternal || code == "" {
		return apperr.CodeAgentUnauthorized
	}
	return code
}

// agentAuthErrorMessage 归一化对外消息。
//
// 实测教训：仅归一化错误码是不够的——内部错误（如"数据库不可用"）的消息会随响应发给 Agent，
// 泄漏后端可用性与组件细节（16 §4.3 要求机器面只回必要信息）。故内部/未知错误统一换成通用文案，
// 业务错误（未授权/已吊销/证书未注册）保留原文案：这些是 Agent 需要据此自愈的提示。
func agentAuthErrorMessage(err error) string {
	// 注意：这里必须按**原始错误码**判断——归一化后内部错误已变成"未授权"，
	// 若按归一化码分支会把内部细节当业务提示发出去（实测踩到）。
	switch apperr.CodeOf(err) {
	case apperr.CodeAgentUnauthorized, apperr.CodeAgentRevoked, apperr.CodePermissionDenied:
		return apperr.MessageOf(err)
	default:
		return "Agent 认证失败：请检查凭证配置或联系平台管理员"
	}
}

// SetAgent 把 Agent 身份注入上下文（供 handler 读取；服务端以凭证为准，16 §3.2 S-3）。
func SetAgent(c *gin.Context, agent *entity.Agent) {
	c.Set(ContextAgent, agent)
	c.Set(ContextAgentID, agent.ID)
	c.Set(ContextAgentName, agent.AgentName)
	c.Set(ContextTenantID, agent.TenantID)
}

// AgentFrom 取出当前 Agent 身份。
func AgentFrom(c *gin.Context) *entity.Agent {
	value, ok := c.Get(ContextAgent)
	if !ok {
		return nil
	}
	agent, _ := value.(*entity.Agent)
	return agent
}

// AgentTenantID 返回当前 Agent 的租户 id（未认证返回 0）。
func AgentTenantID(c *gin.Context) int64 {
	if agent := AgentFrom(c); agent != nil {
		return agent.TenantID
	}
	return 0
}

// AgentAuthMethodFrom 返回本次请求实际使用的机器面认证方式（mtls | token；未认证为空）。
func AgentAuthMethodFrom(c *gin.Context) string {
	value, ok := c.Get(ContextAgentAuthMethod)
	if !ok {
		return ""
	}
	method, _ := value.(string)
	return method
}

// RequireAgentActive 要求 Agent 非 offline（16 §3.3：offline 仅允许 heartbeat/register）。
func RequireAgentActive() gin.HandlerFunc {
	return func(c *gin.Context) {
		agent := AgentFrom(c)
		if agent == nil {
			dto.FailWithCode(c, apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
			c.Abort()
			return
		}
		if agent.Status == entity.AgentOffline {
			dto.FailWithCode(c, apperr.CodePermissionDenied, "Agent 处于 offline，仅允许心跳上报")
			c.Abort()
			return
		}
		c.Next()
	}
}

// RequireAgentNotRevoked 要求凭证未吊销（吊销后仅 heartbeat 可用）。
func RequireAgentNotRevoked() gin.HandlerFunc {
	return func(c *gin.Context) {
		agent := AgentFrom(c)
		if agent == nil {
			dto.FailWithCode(c, apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
			c.Abort()
			return
		}
		if agent.IsRevoked() {
			dto.FailWithCode(c, apperr.CodeAgentRevoked, "Agent 凭证已吊销")
			c.Abort()
			return
		}
		c.Next()
	}
}

// PathRunID 解析路径中的 run_id（机器面端点共用）。
func PathRunID(c *gin.Context) (int64, bool) {
	raw := c.Param("run_id")
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || value <= 0 {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "路径参数 run_id 非正整数")
		return 0, false
	}
	return value, true
}
