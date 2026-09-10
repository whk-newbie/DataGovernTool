/**
 * 统一响应包络与错误类型（14-command-api-contracts.md §4.9）。
 *
 * 后端所有接口返回 {code, message, trace_id, details, data}，
 * 前端在 api/client.ts 中统一拆包，业务代码只面对 data。
 */
export interface ApiEnvelope<T> {
  code: string
  message: string
  trace_id?: string
  details?: unknown
  data?: T
}

/** 分页列表结构（dto.PageResult）。 */
export interface PageResult<T> {
  items: T[]
  total: number
  page: number
  page_size: number
}

/** 业务错误：保留后端错误码与 trace_id，便于排查与提示。 */
export class ApiError extends Error {
  readonly code: string
  readonly traceId?: string
  readonly details?: unknown
  readonly status?: number

  constructor(code: string, message: string, traceId?: string, details?: unknown, status?: number) {
    super(message)
    this.name = 'ApiError'
    this.code = code
    this.traceId = traceId
    this.details = details
    this.status = status
  }
}

/** 健康检查响应（24 §七）。 */
export interface HealthReport {
  status: string
  version?: string
  details?: Record<string, string>
}
