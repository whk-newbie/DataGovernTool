/**
 * 任务运行与 Agent 监控接口（09 §5、14 §4.8、18）。
 *
 * 契约来源：后端 `internal/api/dto/agent.go`（RunResponse）与
 * `internal/service/agent_monitor_service.go`（AgentOverview / 指标点）。
 * 权限：run 查询 `task:view`、run 取消 `task:cancel`、Agent 监控 `agent:view`。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 任务运行（dto.RunResponse）。 */
export interface TaskRun {
  run_id: number
  run_no: string
  tenant_id: number
  agent_id: number
  execution_batch_id: number
  status: string
  source_system?: string
  completed_count: number
  failed_count: number
  error_message?: string
  accepted_at?: string
  started_at?: string
  completed_at?: string
  created_at: string
}

/** 告警项（service/alert.Alert，经 Overview 返回）。 */
export interface AgentAlert {
  type: string
  level: string
  message: string
  agent_id?: number
  [key: string]: unknown
}

/** Agent 监控视图（service.AgentOverview）。 */
export interface AgentOverview {
  agent_id: number
  agent_name: string
  status: string
  image_version?: string
  current_run_id?: number
  current_workflow_code?: string
  cpu_usage_percent: number
  memory_usage_mb: number
  memory_total_mb: number
  disk_usage_percent: number
  browser_process_count: number
  last_heartbeat_at?: string
  heartbeat_age_seconds: number
  alerts: AgentAlert[] | null
}

/** Agent 指标点（repository.AgentMetricPoint；后端未加 json tag，字段为 PascalCase）。 */
export interface AgentMetricPoint {
  MetricTime: string
  CPUUsagePercent: number
  MemoryUsageMB: number
  WorkerCount: number
}

/** GET /api/v1/runs（需 task:view）。 */
export function listRuns(status = '', page = 1, pageSize = 20): Promise<PageResult<TaskRun>> {
  const params: Record<string, string | number> = { page, page_size: pageSize }
  if (status) {
    params.status = status
  }
  return api.get<PageResult<TaskRun>>('/runs', params)
}

/** POST /api/v1/runs/{run_id}/cancel（需 task:cancel）。 */
export function cancelRun(runId: number): Promise<unknown> {
  return api.post(`/runs/${runId}/cancel`)
}

/** GET /api/v1/agents/monitor（需 agent:view）。 */
export function listAgentOverview(): Promise<{ items: AgentOverview[] | null; total: number }> {
  return api.get<{ items: AgentOverview[] | null; total: number }>('/agents/monitor')
}

/** GET /api/v1/agents/{agent_id}/metrics?hours=（需 agent:view）。 */
export function listAgentMetrics(
  agentId: number,
  hours = 6,
): Promise<{ agent_id: number; points: AgentMetricPoint[] | null; total: number }> {
  return api.get(`/agents/${agentId}/metrics`, { hours })
}

/** 运行状态枚举（14 §4.8）。 */
export const RUN_STATUSES = [
  'pending',
  'running',
  'completed',
  'failed',
  'cancelled',
  'timed_out',
] as const
