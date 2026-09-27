/**
 * 运行日志接口（11 §5.6、23）。
 *
 * 列表接口要求按任务维度检索（task_id / task_name / run_id 三者之一），
 * 与后端 handler 的入参约束一致；实时增量走 SSE `task_logs` 频道（api/sse.ts）。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 日志条目（后端 logentry.Entry）。 */
export interface TaskLogEntry {
  task_type: string
  task_id: number
  task_name?: string
  run_id?: number
  execution_batch_id?: number
  capture_batch_id?: number
  agent_id?: number
  worker_id?: number
  workflow_code?: string
  workflow_version?: string
  level: string
  message: string
  process_name?: string
  ts: string
  seq?: number
  metadata?: Record<string, unknown>
}

/** 日志分页结果（含数据来源：hot | hot+cold）。 */
export interface TaskLogPage extends PageResult<TaskLogEntry> {
  source: string
}

/** 检索条件。 */
export interface TaskLogQuery {
  task_type?: string
  task_id?: number
  task_name?: string
  run_id?: number
  level?: string
  keyword?: string
  from?: string
  to?: string
  page?: number
  page_size?: number
}

/** GET /api/v1/task-logs（需 task_log:view）。 */
export function listTaskLogs(query: TaskLogQuery): Promise<TaskLogPage> {
  return api.get<TaskLogPage>('/task-logs', { ...query })
}

/**
 * 导出运行日志（11 §5.6，需 task_log:export）。
 *
 * 返回下载地址：带认证头的请求无法直接用 <a href>，故由调用方带令牌下载
 * （见 utils/download.ts），避免把令牌拼进 URL。
 */
export const TASK_LOG_EXPORT_PATH = '/task-logs/export'
