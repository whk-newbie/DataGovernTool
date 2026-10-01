/**
 * Axios 实例与统一拆包（24-backend-engineering-ops.md §四）。
 *
 * 约定：
 *   1. 每个请求携带 X-Request-ID，后端以其作为 trace_id 回填，便于全链路定位；
 *   2. 响应按 {code,message,trace_id,details,data} 包络拆包，业务代码直接拿 data；
 *   3. 非 OK 错误码统一抛出 ApiError，由页面决定提示方式。
 */
import axios, { AxiosError, type AxiosInstance, type AxiosRequestConfig } from 'axios'

import { refreshAccessToken } from '@/api/refresh'
import { ApiError, type ApiEnvelope } from '@/types/api'
import { useAuthStore } from '@/stores/auth'
import { targetTenantHeader, useTenantStore } from '@/stores/tenant'
import { clearTokens, readAccessToken } from '@/utils/token'

/** 与后端 middleware.HeaderTraceID 保持一致。 */
export const TRACE_ID_HEADER = 'X-Request-ID'

/** 生成请求追踪号：优先使用浏览器原生 UUID。 */
function newRequestId(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID()
  }
  return `web-${Date.now()}-${Math.random().toString(16).slice(2)}`
}

/** 业务接口实例：前缀 /api/v1，由 Nginx 或 Vite 代理到后端。 */
export const http: AxiosInstance = axios.create({
  baseURL: import.meta.env.VITE_API_BASE_URL ?? '/api/v1',
  timeout: Number(import.meta.env.VITE_API_TIMEOUT ?? 30000),
})

/** 根路径实例：用于 /healthz、/readyz 等不在 /api/v1 下的探针。 */
export const rootHttp: AxiosInstance = axios.create({
  baseURL: '',
  timeout: 10000,
})

for (const instance of [http, rootHttp]) {
  /** 目标租户头（懒引用 store，避免初始化顺序问题）。 */
  const currentTargetTenantHeader = (): Record<string, string> => {
    try {
      // 动态 import 会异步化拦截器，故此处同步取已初始化的 store 实例。
      return targetTenantHeader(useAuthStore().isPlatformAdmin, useTenantStore().targetTenantId)
    } catch {
      return {}
    }
  }

  instance.interceptors.request.use((config) => {
    config.headers.set(TRACE_ID_HEADER, newRequestId())
    // 显式 Authorization 优先：401 重放时由调用方写入刷新后的令牌，
    // 不能被存储中的旧令牌覆盖（否则重放仍带过期令牌 → 再次 401）。
    const token = readAccessToken()
    const hasExplicitAuth = Boolean(config.headers.get?.('Authorization'))
    if (token && !hasExplicitAuth && !isAuthFreeUrl(config.url)) {
      config.headers.set('Authorization', `Bearer ${token}`)
    }
    // 平台管理员跨租户操作（19 §4.4）：按用户选择附加目标租户头。
    // 注意运行时**懒引用** store：client 在 Pinia 之前被 import，顶层取值会拿到未初始化的 store。
    if (token && !isAuthFreeUrl(config.url)) {
      for (const [name, value] of Object.entries(currentTargetTenantHeader())) {
        if (!config.headers.get?.(name)) {
          config.headers.set(name, value)
        }
      }
    }
    return config
  })
}

/** 登录与刷新接口不需要（也不应）携带旧令牌：过期令牌会污染这两条路径。 */
function isAuthFreeUrl(url?: string): boolean {
  if (!url) {
    return false
  }
  return url.includes('/auth/login') || url.includes('/auth/refresh')
}

/** 把任意异常归一为 ApiError，保留后端错误码与 trace_id。 */
export function toApiError(error: unknown): ApiError {
  if (error instanceof ApiError) {
    return error
  }
  if (error instanceof AxiosError) {
    const envelope = error.response?.data as ApiEnvelope<unknown> | undefined
    if (envelope && typeof envelope === 'object' && typeof envelope.code === 'string') {
      return new ApiError(
        envelope.code,
        envelope.message || error.message,
        envelope.trace_id,
        envelope.details,
        error.response?.status,
      )
    }
    // 401：令牌失效，清理本地会话（跳转登录由路由守卫负责，M1 接入）。
    if (error.response?.status === 401) {
      clearTokens()
    }
    return new ApiError(
      'NETWORK_ERROR',
      error.message,
      undefined,
      undefined,
      error.response?.status,
    )
  }
  return new ApiError('UNKNOWN_ERROR', String(error))
}

/**
 * 发起请求并拆包，返回业务数据。
 *
 * 401 处理（14 §4.9 / 04 §四）：access token 15 分钟失效属常态，收到 401 时
 * 用 refresh token 静默换新令牌并**重放原请求一次**；刷新失败则清理会话，
 * 由路由守卫把用户送回登录页。登录/刷新接口本身的 401 不重放（避免死循环）。
 */
async function request<T>(config: AxiosRequestConfig): Promise<T> {
  try {
    const response = await http.request<ApiEnvelope<T>>(config)
    const envelope = response.data
    if (envelope && typeof envelope === 'object' && 'code' in envelope) {
      if (envelope.code !== 'OK') {
        throw new ApiError(
          envelope.code,
          envelope.message,
          envelope.trace_id,
          envelope.details,
          response.status,
        )
      }
      return envelope.data as T
    }
    return envelope as unknown as T
  } catch (error) {
    const apiError = toApiError(error)
    if (
      apiError.status === 401 &&
      !isAuthFreeUrl(config.url) &&
      !config.headers?.['X-Retry-After-Refresh']
    ) {
      const newToken = await refreshAccessToken()
      if (newToken) {
        const headers = { ...(config.headers ?? {}) } as Record<string, string>
        headers.Authorization = `Bearer ${newToken}`
        headers['X-Retry-After-Refresh'] = '1'
        return request<T>({ ...config, headers })
      }
    }
    throw apiError
  }
}

/** 业务接口封装，覆盖常见 HTTP 方法。 */
export const api = {
  get: <T>(url: string, params?: Record<string, unknown>) =>
    request<T>({ method: 'GET', url, params }),
  post: <T>(url: string, data?: unknown, headers?: Record<string, string>) =>
    request<T>({ method: 'POST', url, data, headers }),
  put: <T>(url: string, data?: unknown) => request<T>({ method: 'PUT', url, data }),
  patch: <T>(url: string, data?: unknown) => request<T>({ method: 'PATCH', url, data }),
  delete: <T>(url: string, params?: Record<string, unknown>) =>
    request<T>({ method: 'DELETE', url, params }),
}
