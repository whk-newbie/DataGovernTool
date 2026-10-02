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

/** 工作台待办项（dto/summary.todos）。 */
export interface DashboardTodo {
  key: string
  label: string
  count: number
  /** 直达路径（含筛选条件），点击后直接进入对应列表。 */
  route: string
}

/** 工作台质控概览。 */
export interface DashboardQc {
  runs_in_range: number
  issues_in_range: number
  failed_runs: number
  open_issues: number
  avg_pass_rate: number
  issues_error: number
  issues_warning: number
  issues_info: number
}

/** 工作台数据概览。 */
export interface DashboardData {
  assets_total: number
  contracts_published: number
  contracts_in_review: number
}

/** 工作台配置概览。 */
export interface DashboardConfig {
  rules_enabled: number
  rules_disabled: number
  draft_rules: number
  templates_total: number
  categories_total: number
}

/** 合格率趋势点（一次运行）。 */
export interface DashboardTrendPoint {
  run_id: number
  run_no: string
  pass_rate: number
}

/** 异常提示（每条都有可点击的处理入口）。 */
export interface DashboardHint {
  key: string
  label: string
  count: number
  route: string
  /** warning=需要处理 / info=知悉即可 */
  severity: string
}

/** 运行中概览（进行中的质控与采集任务）。 */
export interface DashboardRunning {
  qc_runs_running: number
  tasks_running: number
  tasks_pending: number
}

/** 工作台汇总响应（各块按权限可选返回）。 */
export interface DashboardSummary {
  range_days: number
  todos: DashboardTodo[]
  qc?: DashboardQc
  data?: DashboardData
  config?: DashboardConfig
  /** 最近若干次运行的合格率（正序）。 */
  trend?: DashboardTrendPoint[]
  /** 异常提示（只在真的有问题时返回）。 */
  hints?: DashboardHint[]
  /** 运行中卡片。 */
  running?: DashboardRunning
}

/**
 * GET /api/v1/dashboard/summary —— 工作台聚合（25 §三）。
 *
 * 一次请求返回待办/质控/数据/配置多块：避免前端打 6~8 个接口拼数字
 * （既慢，各块还可能来自不同瞬间导致口径不一致）。内容已按权限裁剪。
 */
export function fetchDashboardSummary(rangeDays = 7): Promise<DashboardSummary> {
  return api.get<DashboardSummary>('/dashboard/summary', { range_days: rangeDays })
}

/** 场景菜单项（workflow 侧上报，25 §三）。 */
export interface SceneMenuItem {
  scene_code: string
  title: string
  group_title?: string
  icon?: string
  /** internal_route=平台内路由 | external_url=外部地址 */
  target_kind: string
  target: string
  sort_order: number
  source?: string
}

/**
 * GET /api/v1/scene-menus —— 场景菜单（业务场景，由 workflow 侧上报）。
 *
 * 后端已按当前用户权限过滤；平台管理员未选租户时返回空列表（菜单渲染失败不该让整页崩掉）。
 */
export function fetchSceneMenus(): Promise<{ items: SceneMenuItem[] | null }> {
  return api.get<{ items: SceneMenuItem[] | null }>('/scene-menus')
}
