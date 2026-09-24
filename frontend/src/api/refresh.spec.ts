/**
 * 令牌刷新单飞与 401 重放单测（14 §4.9）。
 *
 * 用自定义 axios adapter 复现“access token 过期 → 401 → 静默刷新 → 重放原请求”，
 * 不依赖真实后端；单飞语义用并发请求断言只刷新一次。
 */
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { AxiosRequestConfig } from 'axios'

import { http, api, toApiError } from '@/api/client'
import { refreshAccessToken, registerRefresher, resetRefresher } from '@/api/refresh'
import { clearTokens, saveTokens } from '@/utils/token'

/** 记录适配器收到的请求，便于断言重放次数与 Authorization 头。 */
interface Recorded {
  url?: string
  authorization?: string
  retried?: string
}

describe('API 客户端 401 静默刷新', () => {
  let recorded: Recorded[]
  let expired: boolean

  beforeEach(() => {
    clearTokens()
    resetRefresher()
    recorded = []
    expired = true
    http.defaults.adapter = async (config: AxiosRequestConfig) => {
      recorded.push({
        url: config.url,
        authorization: config.headers?.Authorization as string | undefined,
        retried: config.headers?.['X-Retry-After-Refresh'] as string | undefined,
      })
      const status = expired ? 401 : 200
      const data =
        status === 401
          ? { code: 'AUTH_TOKEN_EXPIRED', message: '访问令牌无效或已过期', trace_id: 't-1' }
          : { code: 'OK', message: 'success', data: { items: [] } }
      if (status === 401 && !config.headers?.['X-Retry-After-Refresh']) {
        expired = false // 刷新后放行重放
      }
      return { data, status, statusText: String(status), headers: {}, config } as never
    }
  })

  it('401 触发一次刷新并重放原请求（携带新令牌）', async () => {
    saveTokens('old-token', 'refresh-token')
    const refreshSpy = vi.fn(async () => 'new-token')
    registerRefresher(refreshSpy)

    const result = await api.get<{ items: unknown[] }>('/jobs')
    expect(result).toEqual({ items: [] })
    expect(refreshSpy).toHaveBeenCalledTimes(1)
    expect(recorded).toHaveLength(2)
    expect(recorded[0]?.authorization).toBe('Bearer old-token')
    expect(recorded[1]?.authorization).toBe('Bearer new-token')
    expect(recorded[1]?.retried).toBe('1')
  })

  it('并发 401 只刷新一次（单飞）', async () => {
    saveTokens('old-token', 'refresh-token')
    let resolveRefresh: (token: string) => void = () => {}
    const refreshSpy = vi.fn(
      () =>
        new Promise<string>((resolve) => {
          resolveRefresh = resolve
        }),
    )
    registerRefresher(refreshSpy)

    const pending = [api.get('/jobs'), api.get('/jobs'), api.get('/jobs')]
    // 等三个请求都进入 401 分支（刷新实现已被调用）后再放行刷新结果。
    for (let i = 0; i < 50 && refreshSpy.mock.calls.length === 0; i += 1) {
      await new Promise((resolve) => setTimeout(resolve, 1))
    }
    expect(refreshSpy).toHaveBeenCalledTimes(1)
    resolveRefresh('new-token')
    await Promise.all(pending)
    expect(refreshSpy).toHaveBeenCalledTimes(1)
  })

  it('刷新失败时抛出原始 401 错误（含 trace_id）', async () => {
    saveTokens('old-token', 'refresh-token')
    registerRefresher(async () => null)

    await expect(api.get('/jobs')).rejects.toMatchObject({ code: 'AUTH_TOKEN_EXPIRED' })
  })

  it('登录/刷新接口的 401 不触发刷新（避免死循环）', async () => {
    const refreshSpy = vi.fn(async () => 'new-token')
    registerRefresher(refreshSpy)
    await expect(api.post('/auth/login', {})).rejects.toMatchObject({ status: 401 })
    expect(refreshSpy).not.toHaveBeenCalled()
  })

  it('未注册刷新实现时直接失败', async () => {
    saveTokens('old-token', 'refresh-token')
    await expect(refreshAccessToken()).resolves.toBeNull()
    await expect(api.get('/jobs')).rejects.toBeTruthy()
  })

  it('网络错误归一为 ApiError', () => {
    const error = toApiError(new Error('boom'))
    expect(error.code).toBe('UNKNOWN_ERROR')
  })
})
