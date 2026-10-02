/**
 * 系统管理接口（19 §五/§六；25 §3.6 系统管理页）。
 *
 * 契约来源：后端 `internal/api/dto/system.go`。
 * 权限：用户 `system:user.manage`、角色与权限点 `system:role.manage`、
 * 租户 `system:tenant.manage`（仅平台管理员）、组织 `org:view`、字典 `dictionary:view`。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 用户视图（dto.UserResponse，含角色聚合与机构范围）。 */
export interface SystemUser {
  user_id: number
  username: string
  email?: string
  full_name?: string
  phone?: string
  is_active: boolean
  is_platform_admin: boolean
  roles: string[]
  org_unit_scope_ids?: number[]
  tenant_code?: string
  last_login_at?: string
  created_at: string
  updated_at: string
}

/** 角色视图（dto.RoleResponse）。 */
export interface SystemRole {
  role_id: number
  tenant_id?: number
  code: string
  name: string
  description?: string
  is_system: boolean
  permissions: string[]
  user_count: number
  created_at: string
  updated_at: string
}

/** 权限点视图（dto.PermissionResponse）。 */
export interface SystemPermission {
  permission_id: number
  code: string
  name: string
  group_code?: string
  description?: string
}

/** 租户视图（dto.TenantResponse）。 */
export interface SystemTenant {
  tenant_id: number
  code: string
  name: string
  display_name?: string
  status: string
  user_count: number
  asset_count: number
  created_at: string
}

/** 组织单元视图（dto.OrgUnitResponse）。 */
export interface SystemOrgUnit {
  org_unit_id: number
  parent_id?: number
  code: string
  name: string
  path?: string
  level: number
  org_type?: string
  status: string
  sort_order: number
  user_count: number
}

/** 字典视图（dto.DictionaryResponse）。 */
export interface SystemDictionary {
  dictionary_id: number
  dict_code: string
  dict_name: string
  dict_type?: string
  version?: string
  description?: string
  entry_count: number
  created_at: string
  updated_at: string
}

/** 字典条目视图（dto.DictionaryEntryResponse）。 */
export interface SystemDictionaryEntry {
  entry_id: number
  entry_code: string
  entry_value?: string
  entry_label?: string
  parent_code?: string
  sort_order: number
  is_enabled: boolean
}

/** GET /api/v1/system/users。 */
export function listUsers(
  query: {
    keyword?: string
    is_active?: boolean
    page?: number
    page_size?: number
  } = {},
): Promise<PageResult<SystemUser>> {
  const params: Record<string, string | number | boolean> = {
    page: query.page ?? 1,
    page_size: query.page_size ?? 20,
  }
  if (query.keyword) {
    params.keyword = query.keyword
  }
  if (query.is_active !== undefined) {
    params.is_active = query.is_active
  }
  return api.get<PageResult<SystemUser>>('/system/users', params)
}

/** PATCH /api/v1/system/users/{user_id}/status（平台管理员账号不可停用，后端 409）。 */
export function updateUserStatus(
  userId: number,
  isActive: boolean,
): Promise<{ user_id: number; is_active: boolean }> {
  return api.patch(`/system/users/${userId}/status`, { is_active: isActive })
}

/** GET /api/v1/system/roles。 */
export function listRoles(
  platformOnly = false,
): Promise<{ items: SystemRole[] | null; total: number }> {
  return api.get('/system/roles', platformOnly ? { platform_only: true } : {})
}

/** GET /api/v1/system/permissions（权限点目录）。 */
export function listPermissions(): Promise<{ items: SystemPermission[] | null; total: number }> {
  return api.get('/system/permissions')
}

/** PUT /api/v1/system/roles/{role_id}/permissions（替换式授权；未知编码后端拒绝）。 */
export function updateRolePermissions(
  roleId: number,
  permissions: string[],
): Promise<{ role_id: number; permission_count: number }> {
  return api.put(`/system/roles/${roleId}/permissions`, { permissions })
}

/** GET /api/v1/system/tenants（仅平台管理员）。 */
export function listTenants(): Promise<{ items: SystemTenant[] | null; total: number }> {
  return api.get('/system/tenants')
}

/** GET /api/v1/system/orgs。 */
export function listOrgUnits(): Promise<{ items: SystemOrgUnit[] | null; total: number }> {
  return api.get('/system/orgs')
}

/** GET /api/v1/system/dicts。 */
export function listDictionaries(
  keyword = '',
): Promise<{ items: SystemDictionary[] | null; total: number }> {
  return api.get('/system/dicts', keyword ? { keyword } : {})
}

/** GET /api/v1/system/dicts/{dict_id}/entries。 */
export function listDictionaryEntries(
  dictId: number,
): Promise<{ items: SystemDictionaryEntry[] | null; total: number }> {
  return api.get(`/system/dicts/${dictId}/entries`)
}

/** 新建/更新角色请求（19 §二；编码创建后不可改）。 */
export interface SaveRoleInput {
  code?: string
  name: string
  description?: string
  /** 初始权限点（新建时可选；创建后另有"配置权限"入口）。 */
  permission_codes?: string[]
}

/** POST /api/v1/system/roles（新建自定义角色，需 system:role.manage）。 */
export function createRole(payload: SaveRoleInput): Promise<SystemRole> {
  return api.post<SystemRole>('/system/roles', payload)
}

/** PUT /api/v1/system/roles/{id}（改名/说明；编码不可改，需 system:role.manage）。 */
export function updateRole(roleId: number, payload: SaveRoleInput): Promise<SystemRole> {
  return api.put<SystemRole>(`/system/roles/${roleId}`, payload)
}

/** DELETE /api/v1/system/roles/{id}（系统角色/被引用角色会被后端拒绝）。 */
export function deleteRole(roleId: number): Promise<{ deleted: boolean }> {
  return api.delete<{ deleted: boolean }>(`/system/roles/${roleId}`)
}

/** GET /api/v1/system/roles/{id}/permissions（回显勾选状态）。 */
export function listRolePermissions(roleId: number): Promise<{ permission_codes: string[] }> {
  return api.get<{ permission_codes: string[] }>(`/system/roles/${roleId}/permissions`)
}
