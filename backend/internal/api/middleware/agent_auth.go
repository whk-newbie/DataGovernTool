// Package middleware 的机器面鉴权（16 §三）。
//
// 与用户面 AuthMiddleware 完全隔离（16 §4.3）：
//   - /api/v1/* 只认用户 JWT；
//   - /agent/v1/* 只认 Agent 凭证（mTLS 或 per-agent token），不接收用户 JWT。
package middleware

import (
	"context"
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
)

// AgentAuthenticator 是 Agent 凭证解析能力（由 service.AgentAuthService 实现）。
type AgentAuthenticator interface {
	AuthenticateAgent(ctx context.Context, apiKey string) (*entity.Agent, error)
}

// AgentAuthMiddleware 解析 Agent 凭证并注入身份（16 §3.2）。
func AgentAuthMiddleware(authenticator AgentAuthenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		if authenticator == nil {
			dto.FailWithCode(c, apperr.CodeAgentUnauthorized, "机器面未启用")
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
			code := apperr.CodeOf(err)
			if code == apperr.CodeCommonInternal || code == "" {
				code = apperr.CodeAgentUnauthorized
			}
			dto.FailWithCode(c, code, apperr.MessageOf(err))
			c.Abort()
			return
		}
		SetAgent(c, agent)
		c.Next()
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
