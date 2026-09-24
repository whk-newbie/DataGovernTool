/**
 * 前端 ↔ 后端联调用例（M7 基座验收）。
 *
 * 与单测的区别：**打真实后端**（登录、/me、401 静默刷新），验证前后端契约一致
 * （字段名、包络、权限点清单）。后端不可达时自动跳过，便于在纯前端环境执行。
 *
 * 运行：
 *   VITE_E2E_API_BASE=http://127.0.0.1:18080/api/v1 npx vitest run src/stores/auth.integration.spec.ts
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import axios from 'axios'

import { api, http } from '@/api/client'
import { registerRefresher, resetRefresher } from '@/api/refresh'
import { useAuthStore } from '@/stores/auth'
import { clearTokens, readAccessToken, readRefreshToken, saveTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')
const USERNAME = process.env.VITE_E2E_USERNAME ?? 'admin'
const PASSWORD = process.env.VITE_E2E_PASSWORD ?? 'Admin@12345'

/** 探测后端是否可达（不可达则跳过整套联调用例）。 */
async function backendReachable(): Promise<boolean> {
  try {
    const response = await fetch(`${ROOT_BASE}/healthz`)
    return response.ok
  } catch {
    return false
  }
}

let reachable = false

describe('认证基座前后端联调', () => {
  beforeAll(async () => {
    reachable = await backendReachable()
    if (!reachable) {
      return
    }
    // jsdom 环境下 axios 默认走 XHR（受 CORS 限制），联调用例改用 Node HTTP 适配器。
    http.defaults.adapter = 'http'
    http.defaults.baseURL = API_BASE
  })

  afterAll(() => {
    resetRefresher()
    clearTokens()
  })

  it('真实登录：返回租户、角色与权限点并写入令牌', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    setActivePinia(createPinia())
    const store = useAuthStore()
    const result = await store.login(USERNAME, PASSWORD)

    expect(result.tenant.code).toBeTruthy()
    expect(result.permissions.length).toBeGreaterThan(0)
    expect(result.permissions).toContain('task:view')
    expect(result.tokens.access_token).toBeTruthy()
    expect(result.tokens.refresh_token).toBeTruthy()
    expect(store.isAuthenticated).toBe(true)
    expect(store.hasPermission('task:view')).toBe(true)
    expect(readAccessToken()).toBe(result.tokens.access_token)
  })

  it('刷新页面场景：/me 恢复画像与权限点', async () => {
    if (!reachable) {
      return
    }
    setActivePinia(createPinia())
    const store = useAuthStore()
    await store.login(USERNAME, PASSWORD)
    store.$patch({ profileLoaded: false, user: null, permissionCodes: [] })

    await expect(store.restoreSession()).resolves.toBe(true)
    expect(store.user?.username).toBe(USERNAME)
    expect(store.hasPermission('task:view')).toBe(true)
  })

  it('access token 失效：401 自动刷新并重放请求', async () => {
    if (!reachable) {
      return
    }
    setActivePinia(createPinia())
    const store = useAuthStore()
    await store.login(USERNAME, PASSWORD)

    // 伪造失效的 access token（保留有效 refresh token）：先把原令牌改写为不可验签的值。
    const validToken = readAccessToken() as string
    const staleToken = `${validToken.slice(0, -4)}AAAA`
    saveTokens(staleToken, readRefreshToken() as string)

    // 前提校验：该失效令牌确实被后端拒绝（否则本用例没有意义）。
    const raw = axios.create({ baseURL: API_BASE, adapter: 'http' })
    const unauthorized = await raw
      .get('/me', { headers: { Authorization: `Bearer ${staleToken}` } })
      .then(() => null)
      .catch((error) => error)
    expect(unauthorized?.response?.status).toBe(401)

    // 客户端应自动刷新令牌并重放原请求。
    registerRefresher(() => store.refreshSession())
    const me = await api.get<{ user: { username: string } }>('/me')
    expect(me.user.username).toBe(USERNAME)
    expect(readAccessToken()).not.toBe(staleToken)
  })
})
