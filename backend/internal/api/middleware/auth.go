package middleware

import (
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
)

// 上下文键（供 handler 读取当前会话）。
const (
	ContextClaims = "auth_claims"
)

// TokenValidator 是中间件所需的令牌校验能力（由 token.Manager 实现）。
type TokenValidator interface {
	ParseAccess(raw string) (*token.Claims, error)
}

// AuthMiddleware 校验用户面 Bearer 令牌并注入会话声明（04 §五）。
//
// 机器面 /agent/v1/* **不得**挂载本中间件（16 §4.3 双通道隔离）。
func AuthMiddleware(validator TokenValidator) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw := extractBearerToken(c)
		if raw == "" {
			dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "缺少访问令牌")
			c.Abort()
			return
		}
		claims, err := validator.ParseAccess(raw)
		if err != nil {
			code := apperr.CodeAuthUnauthorized
			if strings.Contains(err.Error(), "expired") {
				code = apperr.CodeAuthTokenExpired
			}
			dto.FailWithCode(c, code, "访问令牌无效或已过期")
			c.Abort()
			return
		}

		c.Set(ContextClaims, claims)
		c.Next()
	}
}

// ClaimsFrom 从上下文取出会话声明；未认证返回 nil。
func ClaimsFrom(c *gin.Context) *token.Claims {
	value, ok := c.Get(ContextClaims)
	if !ok {
		return nil
	}
	claims, _ := value.(*token.Claims)
	return claims
}

// RequirePermission 校验指定权限点（19 §4.1）。
//
// 权限来源为令牌声明中的权限集合（登录/刷新时由服务端装载），
// 前端隐藏按钮只是体验优化，越权判断一律以后端为准（19 §三.2）。
func RequirePermission(code string) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := ClaimsFrom(c)
		if claims == nil {
			dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
			c.Abort()
			return
		}
		if !HasPermission(claims, code) {
			dto.FailWithCode(c, apperr.CodePermissionDenied, "缺少权限: "+code)
			c.Abort()
			return
		}
		c.Next()
	}
}

// RequireAnyPermission 校验多个权限点中的任意一个。
func RequireAnyPermission(codes ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := ClaimsFrom(c)
		if claims == nil {
			dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
			c.Abort()
			return
		}
		for _, code := range codes {
			if HasPermission(claims, code) {
				c.Next()
				return
			}
		}
		dto.FailWithCode(c, apperr.CodePermissionDenied, "缺少权限: "+strings.Join(codes, " | "))
		c.Abort()
	}
}

// HasPermission 判断声明中是否含指定权限点（平台管理员默认全权）。
func HasPermission(claims *token.Claims, code string) bool {
	if claims == nil {
		return false
	}
	if claims.IsPlatformAdmin {
		return true
	}
	for _, permission := range claims.Permissions {
		if permission == code {
			return true
		}
	}
	return false
}

// RequirePlatformAdmin 限制仅平台管理员可访问（跨租户运维接口）。
func RequirePlatformAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := ClaimsFrom(c)
		if claims == nil {
			dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
			c.Abort()
			return
		}
		if !claims.IsPlatformAdmin {
			dto.FailWithCode(c, apperr.CodePermissionDenied, "需要平台管理员权限")
			c.Abort()
			return
		}
		c.Next()
	}
}

// extractBearerToken 从 Authorization 头解析 Bearer 令牌。
func extractBearerToken(c *gin.Context) string {
	header := c.GetHeader("Authorization")
	if header == "" {
		return ""
	}
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}
