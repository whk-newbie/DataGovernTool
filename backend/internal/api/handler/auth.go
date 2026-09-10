// Package handler 的认证接口（04 §四、19 §4.1）。
//
// 路由（挂载见 router.go）：
//
//	POST /api/v1/auth/login     登录（公开）
//	POST /api/v1/auth/refresh   刷新令牌（公开，需有效 refresh_token）
//	POST /api/v1/auth/logout    登出（需 access token）
//	GET  /api/v1/me             当前会话（用户/租户/角色/权限/数据范围）
//	GET  /api/v1/permissions    权限点目录（供角色配置页）
package handler

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// AuthHandler 处理用户会话相关请求。
type AuthHandler struct {
	auth *service.AuthService
	repo *repository.IdentityRepository
	pool *database.Postgres
}

// NewAuthHandler 构造处理器。
func NewAuthHandler(auth *service.AuthService, repo *repository.IdentityRepository, pool *database.Postgres) *AuthHandler {
	return &AuthHandler{auth: auth, repo: repo, pool: pool}
}

// Login 处理 POST /api/v1/auth/login。
func (h *AuthHandler) Login(c *gin.Context) {
	var req dto.LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}

	result, err := h.auth.Login(c.Request.Context(), service.LoginInput{
		Username:  req.Username,
		Password:  req.Password,
		TenantID:  req.TenantID,
		RequestIP: c.ClientIP(),
		UserAgent: c.GetHeader("User-Agent"),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewLoginResponse(result.Session, result.Tokens))
}

// Refresh 处理 POST /api/v1/auth/refresh。
func (h *AuthHandler) Refresh(c *gin.Context) {
	var req dto.RefreshRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}

	result, err := h.auth.Refresh(c.Request.Context(), service.RefreshInput{
		RefreshToken: req.RefreshToken,
		RequestIP:    c.ClientIP(),
		UserAgent:    c.GetHeader("User-Agent"),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewLoginResponse(result.Session, result.Tokens))
}

// Logout 处理 POST /api/v1/auth/logout（撤销 refresh token）。
func (h *AuthHandler) Logout(c *gin.Context) {
	claims := middleware.ClaimsFrom(c)
	if claims == nil {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	if err := h.auth.Logout(c.Request.Context(), claims); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"status": "logged_out"})
}

// Me 处理 GET /api/v1/me：按令牌声明重新装载会话，保证权限/角色变更即时生效。
func (h *AuthHandler) Me(c *gin.Context) {
	claims := middleware.ClaimsFrom(c)
	session, err := h.auth.Session(c.Request.Context(), claims)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewMeResponse(*session))
}

// Permissions 处理 GET /api/v1/permissions：返回权限点目录（19 §二）。
func (h *AuthHandler) Permissions(c *gin.Context) {
	var permissions []dto.PermissionBrief
	if h.pool == nil || h.pool.Pool == nil {
		dto.FailWithCode(c, apperr.CodeCommonUnavailable, "数据库不可用")
		return
	}
	err := database.WithTx(c.Request.Context(), h.pool.Pool, database.PlatformScope(), func(tx pgx.Tx) error {
		list, err := h.repo.ListPermissions(c.Request.Context(), tx)
		if err != nil {
			return err
		}
		permissions = make([]dto.PermissionBrief, 0, len(list))
		for _, p := range list {
			permissions = append(permissions, dto.PermissionBrief{
				Code:     p.Code,
				Name:     p.Name,
				Resource: p.Resource,
				Action:   p.Action,
				Group:    p.Group,
			})
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			dto.FailWithCode(c, apperr.CodeCommonNotFound, "权限点目录为空")
			return
		}
		dto.Fail(c, apperr.Wrap(apperr.CodeCommonInternal, "查询权限点目录失败", err))
		return
	}
	dto.OK(c, gin.H{"items": permissions, "total": len(permissions)})
}
