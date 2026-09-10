/**
 * 认证组合式函数（19-permission-model.md）。
 *
 * 页面通过 useAuth() 判断登录态与权限点，避免直接依赖 store 细节；
 * M1 接入登录接口后在此补充 login/logout 的接口调用。
 */
import { storeToRefs } from 'pinia'

import { useUserStore } from '@/stores/user'

export function useAuth() {
  const userStore = useUserStore()
  const { profile, isAuthenticated } = storeToRefs(userStore)

  /** 是否具备指定权限点。 */
  function can(code: string): boolean {
    return userStore.hasPermission(code)
  }

  return { profile, isAuthenticated, can, logout: userStore.logout }
}
