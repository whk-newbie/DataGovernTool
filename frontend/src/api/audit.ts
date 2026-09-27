/**
 * 审计检索接口（11 §4.x 审计与对象变更、20 §4.2 读取审计面）。
 *
 * 路由与权限（backend/internal/api/router/router.go）：
 *   GET /audit/logs      audit:view   操作审计（登录、下发、执行、导入导出…）
 *   GET /audit/objects   audit:view   对象变更历史（规则/模板/契约的字段级 diff）
 *
 * 敏感数据读取口径（20 §4.2）：`action` 支持**前缀匹配**——值以 `*` 结尾时按前缀过滤
 * （后端 `buildAuditFilters` 用 LIKE 实现，元字符已转义），因此"谁查过敏感数据"
 * 即 `action=data.read.*`（含 `artifact.download` 的下载审计）。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 操作审计记录（repository.AuditRecord）。 */
export interface AuditLog {
  id: number
  tenant_id?: number
  user_id?: number
  username: string
  /** 审计动作，如 auth.login / qc.run.execute / data.read（11 §4.1 命名：域.对象.动作）。 */
  action: string
  resource_type?: string
  resource_id?: number
  resource_name?: string
  /** success | failure（失败也留痕）。 */
  action_result?: string
  request_method?: string
  request_path?: string
  request_ip?: string
  response_status?: number
  error_message?: string
  execution_time_ms?: number
  trace_id?: string
  created_at: string
}

/** 操作审计查询参数（dto.AuditLogQuery）。 */
export interface AuditLogQuery {
  /** 精确匹配；以 `*` 结尾时按前缀匹配（20 §4.2）。 */
  action?: string
  username?: string
  resource_type?: string
  action_result?: string
  trace_id?: string
  /** RFC3339。 */
  time_from?: string
  time_to?: string
  page?: number
  page_size?: number
}

/** 对象变更记录（repository.ObjectChangeRecord，11 §4.5）。 */
export interface ObjectChange {
  id: number
  username: string
  obj_type: string
  obj_code: string
  obj_version_id?: number
  obj_version?: string
  obj_name?: string
  action: string
  action_result: string
  error_message?: string
  before_snapshot?: Record<string, unknown>
  after_snapshot?: Record<string, unknown>
  diff?: Array<Record<string, unknown>> | null
  change_reason?: string
  source?: string
  import_batch_id?: number
  trace_id?: string
  created_at: string
}

/** 对象变更查询参数（dto.AuditObjectQuery）。 */
export interface ObjectChangeQuery {
  obj_type?: string
  obj_code?: string
  action?: string
  username?: string
  /** RFC3339。 */
  time_from?: string
  time_to?: string
  page?: number
  page_size?: number
}

/** GET /api/v1/audit/logs（需 audit:view）。 */
export function listAuditLogs(query: AuditLogQuery = {}): Promise<PageResult<AuditLog>> {
  return api.get<PageResult<AuditLog>>('/audit/logs', { ...query })
}

/**
 * GET /api/v1/audit/objects（需 audit:view）——对象变更历史（含字段级 diff）。
 *
 * 规则编辑器的"变更历史"Tab 也读此接口（11 §4.5 diff 时间线），故放在审计模块统一维护，
 * `@/api/qcConfig` 继续 re-export 以保持既有导入路径可用。
 */
export function listObjectChanges(
  query: ObjectChangeQuery = {},
): Promise<PageResult<ObjectChange>> {
  return api.get<PageResult<ObjectChange>>('/audit/objects', { ...query })
}
