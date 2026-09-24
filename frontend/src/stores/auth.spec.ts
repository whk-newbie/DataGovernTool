/**
 * 认证 store 单测（19 §五、14 §4.9）。
 *
 * 通过 vi.mock 替换 api/auth，验证登录、恢复会话、刷新失败清理与会话失效语义。
 */
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import * as authApi from '@/api/auth'
import { useAuthStore } from '@/stores/auth'
import { clearTokens, readAccessToken, readRefreshToken, saveTokens } from '@/utils/token'

vi.mock('@/api/auth', () => ({
  login: vi.fn(),
  logout: vi.fn(),
  refresh: vi.fn(),
  fetchMe: vi.fn(),
}))

/** 构造登录响应。 */
function loginResult(permissions: string[], isPlatformAdmin = false) {
  return {
    user: { user_id: 1, username: 'tester', is_platform_admin: isPlatformAdmin },
    tenant: { tenant_id: 1, code: 'demo', name: '演示租户' },
    roles: [{ role_id: 2, code: 'tenant_admin', name: '租户管理员' }],
    permissions,
    org_unit_scopes: [10, 11],
    tokens: {
      access_token: 'access-1',
      refresh_token: 'refresh-1',
      token_type: 'Bearer',
      expires_in: 900,
    },
  }
}

describe('useAuthStore', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    clearTokens()
  })

  it('登录写入令牌、画像与权限点', async () => {
    vi.mocked(authApi.login).mockResolvedValue(loginResult(['qc_rule:view']))
    const store = useAuthStore()
    await store.login('tester', 'secret')

    expect(store.isAuthenticated).toBe(true)
    expect(store.displayName).toBe('tester')
    expect(store.tenant?.code).toBe('demo')
    expect(store.hasPermission('qc_rule:view')).toBe(true)
    expect(store.hasPermission('qc_rule:publish')).toBe(false)
    expect(readAccessToken()).toBe('access-1')
    expect(readRefreshToken()).toBe('refresh-1')
  })

  it('hasAnyPermission 为“任一满足”', async () => {
    vi.mocked(authApi.login).mockResolvedValue(loginResult(['qc_rule:edit']))
    const store = useAuthStore()
    await store.login('tester', 'secret')
    expect(store.hasAnyPermission(['qc_rule:edit', 'qc_rule:publish'])).toBe(true)
    expect(store.hasAnyPermission(['qc_rule:deprecate', 'qc_rule:publish'])).toBe(false)
  })

  it('平台管理员绕过权限点校验', async () => {
    vi.mocked(authApi.login).mockResolvedValue(loginResult([], true))
    const store = useAuthStore()
    await store.login('admin', 'secret')
    expect(store.hasPermission('system:tenant.manage')).toBe(true)
  })

  it('恢复会话成功后装载画像；失败则清理本地状态', async () => {
    // 场景 1：/me 成功
    vi.mocked(authApi.login).mockResolvedValue(loginResult(['asset:view']))
    const store = useAuthStore()
    await store.login('tester', 'secret')
    store.clearSession()
    saveTokens('stale')
    vi.mocked(authApi.fetchMe).mockResolvedValue({
      user: { user_id: 1, username: 'tester' },
      tenant: { tenant_id: 1, code: 'demo', name: '演示租户' },
      roles: [],
      permissions: ['asset:view'],
      org_unit_scopes: [],
      is_platform_admin: false,
    })
    // clearSession 后令牌由测试直接放回，模拟“刷新页面但令牌仍在”
    useAuthStore().$patch({ accessToken: 'stale', profileLoaded: false })
    await expect(useAuthStore().restoreSession()).resolves.toBe(true)
    expect(useAuthStore().hasPermission('asset:view')).toBe(true)

    // 场景 2：/me 失败（令牌失效）
    vi.mocked(authApi.fetchMe).mockRejectedValue(new Error('token expired'))
    useAuthStore().$patch({ accessToken: 'stale', profileLoaded: false })
    await expect(useAuthStore().restoreSession()).resolves.toBe(false)
    expect(useAuthStore().isAuthenticated).toBe(false)
  })

  it('刷新失败清理会话，刷新成功更新令牌', async () => {
    vi.mocked(authApi.login).mockResolvedValue(loginResult(['asset:view']))
    const store = useAuthStore()
    await store.login('tester', 'secret')

    vi.mocked(authApi.refresh).mockResolvedValue({
      ...loginResult(['asset:view']),
      tokens: {
        access_token: 'access-2',
        refresh_token: 'refresh-2',
        token_type: 'Bearer',
        expires_in: 900,
      },
    })
    await expect(store.refreshSession()).resolves.toBe('access-2')
    expect(readAccessToken()).toBe('access-2')

    vi.mocked(authApi.refresh).mockRejectedValue(new Error('refresh revoked'))
    await expect(store.refreshSession()).resolves.toBeNull()
    expect(store.isAuthenticated).toBe(false)
    expect(readAccessToken()).toBeNull()
  })

  it('登出即使后端失败也清理本地状态', async () => {
    vi.mocked(authApi.login).mockResolvedValue(loginResult(['asset:view']))
    vi.mocked(authApi.logout).mockRejectedValue(new Error('已被吊销'))
    const store = useAuthStore()
    await store.login('tester', 'secret')
    await store.logout()
    expect(store.isAuthenticated).toBe(false)
    expect(store.permissionCodes).toEqual([])
    expect(store.hasPermission('asset:view')).toBe(false)
  })
})
