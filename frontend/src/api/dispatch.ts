/**
 * 任务下发与下发模板接口（14 §4.1 下发契约、08 §六 配置模板）。
 *
 * 路由与权限：
 *   GET    /workflows                      workflow:view    可用工作流（下发目标）
 *   POST   /tasks/dispatch                 task:dispatch    下发（幂等键 + 执行配置 + 数据源）
 *   GET    /dispatch-templates             task:dispatch    模板列表
 *   POST   /dispatch-templates             task:dispatch    新建模板
 *   GET    /dispatch-templates/{id}        task:dispatch    模板详情
 *   PUT    /dispatch-templates/{id}        task:dispatch    更新模板
 *   DELETE /dispatch-templates/{id}        task:dispatch    删除模板
 *
 * 契约要点（14 §4.1）：
 *   - `idempotency_key` 必填且全局唯一：重放同一键返回 `reused=true` 的原结果，不重复建批次；
 *   - `agent_execution_config` 为统一执行配置（process_count 1~32 / task_timeout_seconds ≥30 / max_retries ≤10）；
 *   - 数据源 `items` 由前端按 payload 列表提供（目标系统 URL 与凭证不进 payload，08 §五）。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 工作流版本（dto.WorkflowVersionResponse）。 */
export interface WorkflowVersion {
  workflow_code: string
  workflow_name: string
  version: string
  status: string
  execution_mode?: string
  published_at?: string
}

/** 统一执行配置（14 §4.1 R-4；与模板里的 agent_execution_config 同构）。 */
export interface AgentExecutionConfig {
  process_count: number
  task_timeout_seconds: number
  max_retries?: number
}

/** 下发数据源（14 §4.1）。 */
export interface DispatchDataSource {
  /** query | file | manual（当前实现支持 query/manual 的 items 直传）。 */
  type: string
  file_id?: number
  query_params?: Record<string, unknown>
  source_system?: string
  items: Array<{ task_name?: string; payload: Record<string, unknown> }>
}

/** 下发请求（dto.DispatchRequest）。 */
export interface DispatchRequest {
  idempotency_key: string
  workflow_code: string
  workflow_version: string
  agent_id: number
  business_batch_name: string
  capture_batch_name: string
  agent_execution_config: AgentExecutionConfig
  workflow_runtime_config?: Record<string, unknown>
  data_source: DispatchDataSource
}

/** 下发结果（service.DispatchResult 的 handler 视图）。 */
export interface DispatchResult {
  task_run_id: number
  run_no: string
  execution_batch_id?: number
  capture_batch_id?: number
  total_tasks: number
  estimated_time?: string
  idempotency_key: string
  /** true 表示命中幂等键，复用了既有结果（未新建批次）。 */
  reused: boolean
}

/** 下发模板（dto.DispatchTemplateResponse，08 §六）。 */
export interface DispatchTemplate {
  template_id: number
  template_name: string
  workflow_code: string
  agent_execution_config: Record<string, unknown>
  workflow_runtime_config: Record<string, unknown>
  data_source_type?: string
  created_by?: string
  created_at: string
  updated_at: string
}

/** 模板创建/更新请求（dto.DispatchTemplateRequest）。 */
export interface DispatchTemplateRequest {
  template_name: string
  workflow_code: string
  agent_execution_config: AgentExecutionConfig
  workflow_runtime_config?: Record<string, unknown>
  data_source_type?: string
}

/** GET /api/v1/workflows（需 workflow:view）。 */
export function listWorkflows(
  query: { status?: string; keyword?: string; page?: number; page_size?: number } = {},
): Promise<PageResult<WorkflowVersion>> {
  return api.get<PageResult<WorkflowVersion>>('/workflows', { ...query })
}

/** POST /api/v1/tasks/dispatch（需 task:dispatch）。 */
export function dispatchTask(payload: DispatchRequest): Promise<DispatchResult> {
  return api.post<DispatchResult>('/tasks/dispatch', payload)
}

/** GET /api/v1/dispatch-templates（需 task:dispatch）。 */
export function listDispatchTemplates(
  query: { page?: number; page_size?: number } = {},
): Promise<PageResult<DispatchTemplate>> {
  return api.get<PageResult<DispatchTemplate>>('/dispatch-templates', { ...query })
}

/** GET /api/v1/dispatch-templates/{template_id}（需 task:dispatch）。 */
export function getDispatchTemplate(templateId: number): Promise<DispatchTemplate> {
  return api.get<DispatchTemplate>(`/dispatch-templates/${templateId}`)
}

/** POST /api/v1/dispatch-templates（需 task:dispatch）。 */
export function createDispatchTemplate(
  payload: DispatchTemplateRequest,
): Promise<DispatchTemplate> {
  return api.post<DispatchTemplate>('/dispatch-templates', payload)
}

/** PUT /api/v1/dispatch-templates/{template_id}（需 task:dispatch）。 */
export function updateDispatchTemplate(
  templateId: number,
  payload: DispatchTemplateRequest,
): Promise<DispatchTemplate> {
  return api.put<DispatchTemplate>(`/dispatch-templates/${templateId}`, payload)
}

/** DELETE /api/v1/dispatch-templates/{template_id}（需 task:dispatch）。 */
export function deleteDispatchTemplate(templateId: number): Promise<{ deleted: boolean }> {
  return api.delete<{ deleted: boolean }>(`/dispatch-templates/${templateId}`)
}
