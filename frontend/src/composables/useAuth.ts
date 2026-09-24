/**
 * 认证组合式函数（19-permission-model.md）。
 *
 * 页面通过 useAuth() 访问登录态、权限判定与登出，避免直接依赖 store 细节；
 * 真正的状态与动作在 stores/auth.ts（单一数据源）。
 */
import { storeToRefs } from 'pinia'

import { useAuthStore } from '@/stores/auth'

export function useAuth() {
  const authStore = useAuthStore()
  const { user, tenant, roles, isAuthenticated, isPlatformAdmin, displayName } =
    storeToRefs(authStore)

  /** 是否具备指定权限点。 */
  function can(code: string): boolean {
    return authStore.hasPermission(code)
  }

  /** 是否具备任一权限点。 */
  function canAny(codes: string[]): boolean {
    return authStore.hasAnyPermission(codes)
  }

  return {
    user,
    tenant,
    roles,
    isAuthenticated,
    isPlatformAdmin,
    displayName,
    can,
    canAny,
    login: authStore.login,
    logout: authStore.logout,
  }
}
