// Package dto 的认证与审计传输对象。
//
// 字段命名与 04 §四（TokenPair/TokenClaims）、14 §4.9（统一包络）、19 §4.2（数据范围）对齐；
// JSON 使用 snake_case，与后端其它接口保持一致。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// LoginRequest 是 POST /api/v1/auth/login 请求体。
type LoginRequest struct {
	Username string `json:"username" binding:"required,max=150"`
	Password string `json:"password" binding:"required,max=72"`
	// TenantID 可选：多租户用户显式指定登录租户（0 表示取第一个有效关系）。
	TenantID int64 `json:"tenant_id"`
}

// RefreshRequest 是 POST /api/v1/auth/refresh 请求体。
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token" binding:"required"`
}

// TokenPairResponse 是令牌对响应（04 §四 TokenPair）。
type TokenPairResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
}

// TenantBrief 是租户概要。
type TenantBrief struct {
	ID          int64  `json:"tenant_id"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
}

// RoleBrief 是角色概要。
type RoleBrief struct {
	ID         int64  `json:"role_id"`
	Code       string `json:"code"`
	Name       string `json:"name"`
	IsPlatform bool   `json:"is_platform"`
}

// UserBrief 是用户概要。
type UserBrief struct {
	ID              int64  `json:"user_id"`
	Username        string `json:"username"`
	Email           string `json:"email"`
	FullName        string `json:"full_name,omitempty"`
	IsPlatformAdmin bool   `json:"is_platform_admin"`
}

// LoginResponse 是登录/刷新成功响应。
type LoginResponse struct {
	User          UserBrief         `json:"user"`
	Tenant        TenantBrief       `json:"tenant"`
	Roles         []RoleBrief       `json:"roles"`
	Permissions   []string          `json:"permissions"`
	OrgUnitScopes []int64           `json:"org_unit_scopes"`
	Tokens        TokenPairResponse `json:"tokens"`
}

// MeResponse 是 GET /api/v1/me 响应（前端路由守卫与菜单生成的数据源，19 §五）。
type MeResponse struct {
	User            UserBrief   `json:"user"`
	Tenant          TenantBrief `json:"tenant"`
	Roles           []RoleBrief `json:"roles"`
	Permissions     []string    `json:"permissions"`
	OrgUnitScopes   []int64     `json:"org_unit_scopes"`
	IsPlatformAdmin bool        `json:"is_platform_admin"`
}

// NewLoginResponse 把领域会话与令牌对转换为响应 DTO。
func NewLoginResponse(session entity.Session, tokens entity.TokenPair) LoginResponse {
	return LoginResponse{
		User:          NewUserBrief(session.User),
		Tenant:        NewTenantBrief(session.Tenant),
		Roles:         NewRoleBriefs(session.Roles),
		Permissions:   emptyIfNil(session.Permissions),
		OrgUnitScopes: session.OrgUnitScopes,
		Tokens: TokenPairResponse{
			AccessToken:  tokens.AccessToken,
			RefreshToken: tokens.RefreshToken,
			TokenType:    tokens.TokenType,
			ExpiresIn:    tokens.ExpiresIn,
		},
	}
}

// NewMeResponse 把会话转换为 /me 响应。
func NewMeResponse(session entity.Session) MeResponse {
	return MeResponse{
		User:            NewUserBrief(session.User),
		Tenant:          NewTenantBrief(session.Tenant),
		Roles:           NewRoleBriefs(session.Roles),
		Permissions:     emptyIfNil(session.Permissions),
		OrgUnitScopes:   session.OrgUnitScopes,
		IsPlatformAdmin: session.IsPlatformAdmin(),
	}
}

// NewUserBrief 转换用户概要。
func NewUserBrief(user entity.User) UserBrief {
	return UserBrief{
		ID:              user.ID,
		Username:        user.Username,
		Email:           user.Email,
		FullName:        user.FullName,
		IsPlatformAdmin: user.IsPlatformAdmin,
	}
}

// NewTenantBrief 转换租户概要。
func NewTenantBrief(tenant entity.Tenant) TenantBrief {
	return TenantBrief{
		ID:          tenant.ID,
		Code:        tenant.Code,
		Name:        tenant.Name,
		DisplayName: tenant.DisplayName,
	}
}

// NewRoleBriefs 转换角色概要列表。
func NewRoleBriefs(roles []entity.Role) []RoleBrief {
	result := make([]RoleBrief, 0, len(roles))
	for _, role := range roles {
		result = append(result, RoleBrief{
			ID:         role.ID,
			Code:       role.Code,
			Name:       role.Name,
			IsPlatform: role.TenantID == 0,
		})
	}
	return result
}

// PermissionBrief 是权限点目录条目（19 §二）。
type PermissionBrief struct {
	Code     string `json:"code"`
	Name     string `json:"name"`
	Resource string `json:"resource"`
	Action   string `json:"action"`
	Group    string `json:"group,omitempty"`
}

// AuditLogQuery 是 GET /api/v1/audit/logs 查询参数（11 §4.5）。
type AuditLogQuery struct {
	Action       string `form:"action"`
	Username     string `form:"username"`
	ResourceType string `form:"resource_type"`
	ActionResult string `form:"action_result"`
	TraceID      string `form:"trace_id"`
	TimeFrom     string `form:"time_from"` // RFC3339
	TimeTo       string `form:"time_to"`   // RFC3339
	Page         int    `form:"page"`
	PageSize     int    `form:"page_size"`
}

// AuditObjectQuery 是 GET /api/v1/audit/objects 查询参数。
type AuditObjectQuery struct {
	ObjType  string `form:"obj_type"`
	ObjCode  string `form:"obj_code"`
	Action   string `form:"action"`
	Username string `form:"username"`
	TimeFrom string `form:"time_from"`
	TimeTo   string `form:"time_to"`
	Page     int    `form:"page"`
	PageSize int    `form:"page_size"`
}

// ParseTime 解析 RFC3339 时间参数，空串返回 nil。
func ParseTime(value string) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

// NewAuditPage 组装审计分页响应。
func NewAuditPage(items []repository.AuditRecord, total int64, page, pageSize int) PageResult {
	if items == nil {
		items = []repository.AuditRecord{}
	}
	return PageResult{Items: items, Total: total, Page: page, PageSize: pageSize}
}

// NewObjectChangePage 组装对象变更分页响应。
func NewObjectChangePage(items []repository.ObjectChangeRecord, total int64, page, pageSize int) PageResult {
	if items == nil {
		items = []repository.ObjectChangeRecord{}
	}
	return PageResult{Items: items, Total: total, Page: page, PageSize: pageSize}
}

// emptyIfNil 保证 JSON 输出空数组而非 null，便于前端直接遍历。
func emptyIfNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
