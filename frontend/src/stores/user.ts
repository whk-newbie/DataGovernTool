/**
 * 当前用户与权限状态（19-permission-model.md）。
 *
 * M0 仅落地骨架：令牌读写与权限判断函数；
 * M1 接入 /api/v1/auth/login 后由 login() 填充 profile 与权限点。
 */
import { defineStore } from 'pinia'
import { computed, ref } from 'vue'

import { clearTokens, readAccessToken, saveTokens } from '@/utils/token'

/** 登录用户档案（字段与后端 /api/v1/me 对齐，M1 落地）。 */
export interface UserProfile {
  user_id: string
  username: string
  display_name: string
  tenant_id: string
  org_unit_id?: string
  roles: string[]
  permissions: string[]
}

export const useUserStore = defineStore('user', () => {
  const profile = ref<UserProfile | null>(null)
  const accessToken = ref<string | null>(readAccessToken())

  /** 是否已登录（存在令牌即视为已登录，有效性由后端校验）。 */
  const isAuthenticated = computed(() => Boolean(accessToken.value))

  /** 当前用户拥有的权限点集合。 */
  const permissions = computed(() => new Set(profile.value?.permissions ?? []))

  /** 判断是否具备指定权限点，例如 hasPermission('asset:read')。 */
  function hasPermission(code: string): boolean {
    return permissions.value.has(code)
  }

  /** 保存登录结果（M1 由登录页调用）。 */
  function applyLogin(result: { access_token: string; refresh_token?: string }): void {
    saveTokens(result.access_token, result.refresh_token)
    accessToken.value = result.access_token
  }

  /** 写入用户档案（登录后拉取 /me）。 */
  function applyProfile(value: UserProfile): void {
    profile.value = value
  }

  /** 登出：清理本地状态（服务端令牌吊销由 M1 接口负责）。 */
  function logout(): void {
    clearTokens()
    accessToken.value = null
    profile.value = null
  }

  return { profile, accessToken, isAuthenticated, permissions, hasPermission, applyLogin, applyProfile, logout }
})
