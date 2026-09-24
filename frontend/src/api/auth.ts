/**
 * 认证接口（14-command-api-contracts.md §4.9、19-permission-model.md §4.2）。
 *
 * 契约来源：后端 `internal/api/dto/auth.go`（LoginResponse / MeResponse / TokenPairResponse）。
 * 字段命名与后端一致（snake_case），此处只做类型声明与薄封装。
 */
import { api } from '@/api/client'

/** 登录用户概要（dto.UserBrief）。 */
export interface UserBrief {
  user_id: number
  username: string
  email?: string
  full_name?: string
  is_platform_admin?: boolean
}

/** 租户概要（dto.TenantBrief）。 */
export interface TenantBrief {
  tenant_id: number
  code: string
  name: string
  display_name?: string
}

/** 角色概要（dto.RoleBrief）。 */
export interface RoleBrief {
  role_id: number
  code: string
  name: string
  is_platform?: boolean
}

/** 令牌对（dto.TokenPairResponse）。 */
export interface TokenPair {
  access_token: string
  refresh_token: string
  token_type: string
  expires_in: number
}

/** 登录/刷新响应（dto.LoginResponse）。 */
export interface LoginResult {
  user: UserBrief
  tenant: TenantBrief
  roles: RoleBrief[]
  permissions: string[]
  org_unit_scopes: number[]
  tokens: TokenPair
}

/** 当前用户档案（dto.MeResponse，路由守卫与菜单生成的数据源）。 */
export interface MeResult {
  user: UserBrief
  tenant: TenantBrief
  roles: RoleBrief[]
  permissions: string[]
  org_unit_scopes: number[]
  is_platform_admin: boolean
}

/** POST /api/v1/auth/login */
export function login(payload: {
  username: string
  password: string
  tenant_id?: number
}): Promise<LoginResult> {
  return api.post<LoginResult>('/auth/login', payload)
}

/** POST /api/v1/auth/refresh */
export function refresh(refreshToken: string): Promise<LoginResult> {
  return api.post<LoginResult>('/auth/refresh', { refresh_token: refreshToken })
}

/** POST /api/v1/auth/logout（需登录态） */
export function logout(): Promise<void> {
  return api.post<void>('/auth/logout')
}

/** GET /api/v1/me（刷新页面后恢复画像与权限点）。 */
export function fetchMe(): Promise<MeResult> {
  return api.get<MeResult>('/me')
}
