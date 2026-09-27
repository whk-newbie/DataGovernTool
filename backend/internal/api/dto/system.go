// Package dto 的系统管理传输对象（19 §五/§六；25 §3.6）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// UserResponse 是系统管理用户视图。
type UserResponse struct {
	UserID          int64      `json:"user_id"`
	Username        string     `json:"username"`
	Email           string     `json:"email,omitempty"`
	FullName        string     `json:"full_name,omitempty"`
	Phone           string     `json:"phone,omitempty"`
	IsActive        bool       `json:"is_active"`
	IsPlatformAdmin bool       `json:"is_platform_admin"`
	Roles           []string   `json:"roles"`
	OrgUnitScopeIDs []int64    `json:"org_unit_scope_ids,omitempty"`
	TenantCode      string     `json:"tenant_code,omitempty"`
	LastLoginAt     *time.Time `json:"last_login_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// NewUserResponse 转换用户视图。
func NewUserResponse(user repository.UserView) UserResponse {
	return UserResponse{
		UserID: user.ID, Username: user.Username, Email: user.Email, FullName: user.FullName,
		Phone: user.Phone, IsActive: user.IsActive, IsPlatformAdmin: user.IsPlatformAdmin,
		Roles: user.Roles, OrgUnitScopeIDs: user.OrgUnitScopeIDs, TenantCode: user.TenantCode,
		LastLoginAt: user.LastLoginAt, CreatedAt: user.CreatedAt, UpdatedAt: user.UpdatedAt,
	}
}

// NewUserResponses 批量转换。
func NewUserResponses(users []repository.UserView) []UserResponse {
	items := make([]UserResponse, 0, len(users))
	for _, user := range users {
		items = append(items, NewUserResponse(user))
	}
	return items
}

// UpdateUserStatusRequest 是 PATCH /api/v1/system/users/{user_id}/status 请求体。
type UpdateUserStatusRequest struct {
	IsActive *bool `json:"is_active" binding:"required"`
}

// RoleResponse 是角色视图（含权限点与绑定用户数）。
type RoleResponse struct {
	RoleID      int64     `json:"role_id"`
	TenantID    *int64    `json:"tenant_id,omitempty"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	IsSystem    bool      `json:"is_system"`
	Permissions []string  `json:"permissions"`
	UserCount   int       `json:"user_count"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// NewRoleResponse 转换角色视图。
func NewRoleResponse(role repository.RoleView) RoleResponse {
	return RoleResponse{
		RoleID: role.ID, TenantID: role.TenantID, Code: role.Code, Name: role.Name,
		Description: role.Description, IsSystem: role.IsSystem, Permissions: role.Permissions,
		UserCount: role.UserCount, CreatedAt: role.CreatedAt, UpdatedAt: role.UpdatedAt,
	}
}

// NewRoleResponses 批量转换。
func NewRoleResponses(roles []repository.RoleView) []RoleResponse {
	items := make([]RoleResponse, 0, len(roles))
	for _, role := range roles {
		items = append(items, NewRoleResponse(role))
	}
	return items
}

// PermissionResponse 是权限点视图。
type PermissionResponse struct {
	PermissionID int64  `json:"permission_id"`
	Code         string `json:"code"`
	Name         string `json:"name"`
	GroupCode    string `json:"group_code,omitempty"`
	Description  string `json:"description,omitempty"`
}

// NewPermissionResponses 批量转换权限点。
func NewPermissionResponses(permissions []repository.PermissionView) []PermissionResponse {
	items := make([]PermissionResponse, 0, len(permissions))
	for _, permission := range permissions {
		items = append(items, PermissionResponse{
			PermissionID: permission.ID, Code: permission.Code, Name: permission.Name,
			GroupCode: permission.GroupCode, Description: permission.Description,
		})
	}
	return items
}

// UpdateRolePermissionsRequest 是 PUT /api/v1/system/roles/{role_id}/permissions 请求体。
type UpdateRolePermissionsRequest struct {
	Permissions []string `json:"permissions"`
}

// TenantResponse 是租户视图。
type TenantResponse struct {
	TenantID    int64     `json:"tenant_id"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	DisplayName string    `json:"display_name,omitempty"`
	Status      string    `json:"status"`
	UserCount   int       `json:"user_count"`
	AssetCount  int       `json:"asset_count"`
	CreatedAt   time.Time `json:"created_at"`
}

// NewTenantResponses 批量转换租户。
func NewTenantResponses(tenants []repository.TenantView) []TenantResponse {
	items := make([]TenantResponse, 0, len(tenants))
	for _, tenant := range tenants {
		items = append(items, TenantResponse{
			TenantID: tenant.ID, Code: tenant.Code, Name: tenant.Name,
			DisplayName: tenant.DisplayName, Status: tenant.Status, UserCount: tenant.UserCount,
			AssetCount: tenant.AssetCount, CreatedAt: tenant.CreatedAt,
		})
	}
	return items
}

// OrgUnitResponse 是组织单元视图（前端按 parent_id/path 还原层级）。
type OrgUnitResponse struct {
	OrgUnitID int64  `json:"org_unit_id"`
	ParentID  *int64 `json:"parent_id,omitempty"`
	Code      string `json:"code"`
	Name      string `json:"name"`
	Path      string `json:"path,omitempty"`
	Level     int    `json:"level"`
	OrgType   string `json:"org_type,omitempty"`
	Status    string `json:"status"`
	SortOrder int    `json:"sort_order"`
	UserCount int    `json:"user_count"`
}

// NewOrgUnitResponses 批量转换组织单元。
func NewOrgUnitResponses(units []repository.OrgUnitView) []OrgUnitResponse {
	items := make([]OrgUnitResponse, 0, len(units))
	for _, unit := range units {
		items = append(items, OrgUnitResponse{
			OrgUnitID: unit.ID, ParentID: unit.ParentID, Code: unit.Code, Name: unit.Name,
			Path: unit.Path, Level: unit.Level, OrgType: unit.OrgType, Status: unit.Status,
			SortOrder: unit.SortOrder, UserCount: unit.UserCount,
		})
	}
	return items
}

// DictionaryResponse 是字典视图。
type DictionaryResponse struct {
	DictionaryID int64     `json:"dictionary_id"`
	DictCode     string    `json:"dict_code"`
	DictName     string    `json:"dict_name"`
	DictType     string    `json:"dict_type,omitempty"`
	Version      string    `json:"version,omitempty"`
	Description  string    `json:"description,omitempty"`
	EntryCount   int       `json:"entry_count"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// NewDictionaryResponses 批量转换字典。
func NewDictionaryResponses(dicts []repository.DictionaryView) []DictionaryResponse {
	items := make([]DictionaryResponse, 0, len(dicts))
	for _, dict := range dicts {
		items = append(items, DictionaryResponse{
			DictionaryID: dict.ID, DictCode: dict.DictCode, DictName: dict.DictName,
			DictType: dict.DictType, Version: dict.Version, Description: dict.Description,
			EntryCount: dict.EntryCount, CreatedAt: dict.CreatedAt, UpdatedAt: dict.UpdatedAt,
		})
	}
	return items
}

// DictionaryEntryResponse 是字典条目视图。
type DictionaryEntryResponse struct {
	EntryID    int64  `json:"entry_id"`
	EntryCode  string `json:"entry_code"`
	EntryValue string `json:"entry_value,omitempty"`
	EntryLabel string `json:"entry_label,omitempty"`
	ParentCode string `json:"parent_code,omitempty"`
	SortOrder  int    `json:"sort_order"`
	IsEnabled  bool   `json:"is_enabled"`
}

// NewDictionaryEntryResponses 批量转换字典条目。
func NewDictionaryEntryResponses(entries []repository.DictionaryEntryView) []DictionaryEntryResponse {
	items := make([]DictionaryEntryResponse, 0, len(entries))
	for _, entry := range entries {
		items = append(items, DictionaryEntryResponse{
			EntryID: entry.ID, EntryCode: entry.EntryCode, EntryValue: entry.EntryValue,
			EntryLabel: entry.EntryLabel, ParentCode: entry.ParentCode, SortOrder: entry.SortOrder,
			IsEnabled: entry.IsEnabled,
		})
	}
	return items
}
