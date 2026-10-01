/**
 * 系统与探针接口（24 §七 健康与降级）。
 *
 * /api/v1/ping 为纯文本探活，/healthz 与 /readyz 不在 /api/v1 前缀下，
 * 故分别使用业务实例与根路径实例。
 */
import { api, rootHttp, toApiError } from '@/api/client'
import type { ApiEnvelope, HealthReport } from '@/types/api'
import type { PageResult } from '@/types/api'

/** 业务探活：返回 "pong" 表示 API 路由可达。 */
export function ping(): Promise<string> {
  return api.get<string>('/ping')
}

/** 存活探针（进程级，不含依赖状态）。 */
export async function fetchLiveness(): Promise<Record<string, string>> {
  try {
    const response = await rootHttp.get<ApiEnvelope<Record<string, string>>>('/healthz')
    return response.data.data ?? {}
  } catch (error) {
    throw toApiError(error)
  }
}

/** 就绪探针：任一依赖异常时后端返回 503，details 内含失败原因。 */
export async function fetchReadiness(): Promise<HealthReport> {
  try {
    const response = await rootHttp.get<ApiEnvelope<Record<string, unknown>>>('/readyz')
    return toReport(response.data, true)
  } catch (error) {
    const apiError = toApiError(error)
    // 503 也携带依赖明细，转成正向报告供页面展示具体故障项。
    if (apiError.details && typeof apiError.details === 'object') {
      return {
        status: 'not_ready',
        version: apiError.code,
        details: apiError.details as Record<string, string>,
      }
    }
    throw apiError
  }
}

/** 把后端包络转换为健康报告。 */
function toReport(envelope: ApiEnvelope<Record<string, unknown>>, ready: boolean): HealthReport {
  const data = envelope.data ?? {}
  const dependencies = (data.dependencies ?? {}) as Record<string, string>
  return {
    status: ready ? 'ready' : 'not_ready',
    version: typeof data.version === 'string' ? data.version : undefined,
    details: dependencies,
  }
}

/** 租户列表项（dto.TenantResponse）。 */
export interface TenantItem {
  tenant_id: number
  tenant_code: string
  tenant_name: string
  status?: string
}

/**
 * GET /api/v1/system/tenants（需 system:tenant.manage）——平台管理员选择目标租户用。
 *
 * 注意路径前缀是 `/system`（系统管理组），不是 `/tenants`：实测写错会得到 404，
 * 而 404 与"权限不足"在界面上表现相似（都是下拉为空），故在此写明。
 */
export function listTenants(
  query: { page?: number; page_size?: number } = {},
): Promise<PageResult<TenantItem>> {
  return api.get<PageResult<TenantItem>>('/system/tenants', { ...query })
}
