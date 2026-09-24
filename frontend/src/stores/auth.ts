/**
 * 认证与权限状态（19-permission-model.md §五、14 §4.9）。
 *
 * 职责：
 *   1. 持有令牌（localStorage，见 utils/token.ts）、用户画像、角色与权限点；
 *   2. login/logout/restoreSession 三个动作，页面与路由守卫只调用这里；
 *   3. 提供 hasPermission/hasAnyPermission 判定，菜单与 v-permission 指令共用。
 */
import { defineStore } from 'pinia'
import { computed, ref } from 'vue'

import { fetchMe, login as loginApi, logout as logoutApi, refresh as refreshApi } from '@/api/auth'
import type { MeResult, RoleBrief, TenantBrief, UserBrief } from '@/api/auth'
import {
  clearTokens,
  readAccessToken,
  readRefreshToken,
  saveTokens,
  writeAccessToken,
} from '@/utils/token'

export const useAuthStore = defineStore('auth', () => {
  const user = ref<UserBrief | null>(null)
  const tenant = ref<TenantBrief | null>(null)
  const roles = ref<RoleBrief[]>([])
  const permissionCodes = ref<string[]>([])
  const orgUnitScopes = ref<number[]>([])
  const accessToken = ref<string | null>(readAccessToken())
  /** 画像是否已从后端装载（决定守卫是否需要拉 /me）。 */
  const profileLoaded = ref(false)

  const isAuthenticated = computed(() => Boolean(accessToken.value))
  const permissions = computed(() => new Set(permissionCodes.value))
  const isPlatformAdmin = computed(() => Boolean(user.value?.is_platform_admin))
  /** 展示名：优先全名，其次用户名。 */
  const displayName = computed(() => user.value?.full_name || user.value?.username || '')
  /** 数据范围：空数组表示无范围（19 §4.2 语义，nil 才代表全租户）。 */
  const hasOrgScope = computed(() => orgUnitScopes.value.length > 0)

  /** 是否具备某个权限点。 */
  function hasPermission(code: string): boolean {
    if (isPlatformAdmin.value) {
      return true
    }
    return permissions.value.has(code)
  }

  /** 是否具备任一权限点（菜单分组常用）。 */
  function hasAnyPermission(codes: string[]): boolean {
    return codes.some((code) => hasPermission(code))
  }

  /** 应用登录/刷新结果。 */
  function applyLoginResult(result: {
    user: UserBrief
    tenant: TenantBrief
    roles: RoleBrief[]
    permissions: string[]
    org_unit_scopes: number[]
    tokens: { access_token: string; refresh_token?: string }
  }): void {
    user.value = result.user
    tenant.value = result.tenant
    roles.value = result.roles ?? []
    permissionCodes.value = result.permissions ?? []
    orgUnitScopes.value = result.org_unit_scopes ?? []
    saveTokens(result.tokens.access_token, result.tokens.refresh_token)
    accessToken.value = result.tokens.access_token
    profileLoaded.value = true
  }

  /** 登录：成功后写入状态并返回结果（租户由后端按用户名关系解析）。 */
  async function login(username: string, password: string, tenantId?: number) {
    const result = await loginApi({ username, password, tenant_id: tenantId })
    applyLoginResult(result)
    return result
  }

  /**
   * 恢复会话：已有令牌但画像未装载时拉取 /me（刷新页面场景）。
   *
   * 返回是否恢复成功；失败时清理本地状态，由守卫跳转登录页。
   */
  async function restoreSession(): Promise<boolean> {
    if (!accessToken.value) {
      return false
    }
    if (profileLoaded.value) {
      return true
    }
    try {
      const me: MeResult = await fetchMe()
      user.value = me.user
      tenant.value = me.tenant
      roles.value = me.roles ?? []
      permissionCodes.value = me.permissions ?? []
      orgUnitScopes.value = me.org_unit_scopes ?? []
      profileLoaded.value = true
      return true
    } catch {
      clearSession()
      return false
    }
  }

  /**
   * 刷新令牌：由 api/client.ts 在 401 时调用（保证单飞，见 client.ts）。
   *
   * 刷新失败即视为会话失效，清理本地状态。
   */
  async function refreshSession(): Promise<string | null> {
    const token = readRefreshToken()
    if (!token) {
      clearSession()
      return null
    }
    try {
      const result = await refreshApi(token)
      applyLoginResult(result)
      return result.tokens.access_token
    } catch {
      clearSession()
      return null
    }
  }

  /** 主动登出：先通知后端吊销会话，再清理本地（后端失败不阻塞前端登出）。 */
  async function logout(): Promise<void> {
    if (accessToken.value) {
      try {
        await logoutApi()
      } catch {
        // 会话可能已失效：忽略错误，本地状态照常清理。
      }
    }
    clearSession()
  }

  /** 仅清理本地状态（令牌失效或登出后调用）。 */
  function clearSession(): void {
    clearTokens()
    accessToken.value = null
    user.value = null
    tenant.value = null
    roles.value = []
    permissionCodes.value = []
    orgUnitScopes.value = []
    profileLoaded.value = false
  }

  /** 仅在 client.ts 刷新成功后同步内存中的 access token。 */
  function syncAccessToken(token: string): void {
    writeAccessToken(token)
    accessToken.value = token
  }

  return {
    user,
    tenant,
    roles,
    permissionCodes,
    orgUnitScopes,
    accessToken,
    profileLoaded,
    isAuthenticated,
    isPlatformAdmin,
    displayName,
    hasOrgScope,
    hasPermission,
    hasAnyPermission,
    applyLoginResult,
    login,
    restoreSession,
    refreshSession,
    logout,
    clearSession,
    syncAccessToken,
  }
})
