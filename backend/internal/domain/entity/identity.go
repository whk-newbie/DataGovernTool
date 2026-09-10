// Package entity 定义领域实体（与 01/15/19 号表结构一一对应）。
//
// 命名约定：结构体字段用 Go 风格命名，SQL 扫描处显式列出列名，
// 不做 ORM 映射，避免隐藏的 N+1 与列漂移。
package entity

import "time"

// User 是全局身份用户（users 表，无 tenant_id）。
type User struct {
	ID              int64
	Username        string
	Email           string
	PasswordHash    string
	FullName        string
	Phone           string
	IsActive        bool
	IsPlatformAdmin bool
	LastLoginAt     *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Tenant 是租户（tenants 表）。
type Tenant struct {
	ID          int64
	Code        string
	Name        string
	DisplayName string
	Status      string
}

// Membership 是用户-租户关系及其租户概要（user_tenant_memberships）。
type Membership struct {
	ID         int64
	UserID     int64
	TenantID   int64
	TenantCode string
	TenantName string
	Status     string
}

// Role 是角色（roles 表；TenantID 为 0 表示平台级角色，对应库中 tenant_id IS NULL）。
type Role struct {
	ID       int64
	TenantID int64
	Code     string
	Name     string
}

// Permission 是权限点（permissions 表，平台级目录）。
type Permission struct {
	ID       int64
	Code     string
	Name     string
	Resource string
	Action   string
	Group    string
}

// OrgUnit 是组织单元（org_units 表）。
type OrgUnit struct {
	ID       int64
	TenantID int64
	ParentID *int64
	Code     string
	Name     string
	Path     string
	Level    int
	Status   string
}

// Session 是登录会话的“有效身份”快照：用户 + 当前租户 + 角色 + 权限点 + 数据范围。
//
// 该结构同时用于签发 JWT（04 §四 TokenClaims）与 /api/v1/me 响应。
type Session struct {
	User         User
	Tenant       Tenant
	MembershipID int64
	Roles        []Role
	// Permissions 是权限点 code 去重平铺集合（19 §4.1：角色 → role_permissions → permissions.code）。
	Permissions []string
	// OrgUnitScopes 为 nil 表示全租户（19 §4.2）；非 nil 表示仅可见这些机构。
	OrgUnitScopes []int64
}

// IsPlatformAdmin 判断会话是否具备平台管理员身份。
//
// 依据：users.is_platform_admin（平台管理员账号）或持有平台级角色 platform_admin。
func (s Session) IsPlatformAdmin() bool {
	if s.User.IsPlatformAdmin {
		return true
	}
	for _, role := range s.Roles {
		if role.TenantID == 0 && role.Code == "platform_admin" {
			return true
		}
	}
	return false
}

// TokenPair 是登录/刷新返回的令牌对（04 §四）。
type TokenPair struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int // access token 剩余秒数
	TokenType    string
}
