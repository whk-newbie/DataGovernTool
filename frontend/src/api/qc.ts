/**
 * 质控运行与问题接口（02 §5、05 §六、19 §二）。
 *
 * 契约来源：后端 `internal/api/dto/qc.go`。
 * 权限：run 查询 `qc_run:view`、问题查询 `qc_issue:view`、运行发起 `qc_run:execute`。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 运行概要（dto.QcRunBrief）。 */
export interface QcRunBrief {
  qc_run_id: number
  tenant_id: number
  qc_snapshot_id: number
  run_no: string
  status: string
  execution_mode: string
  timeout_seconds: number
  max_issues: number
  started_at?: string
  completed_at?: string
  created_by?: string
  created_at: string
}

/** 规则汇总（dto.QcSummaryBrief）。 */
export interface QcSummaryBrief {
  summary_id: number
  rule_version_id: number
  rule_code?: string
  rule_name?: string
  severity?: string
  total_checked: number
  issue_count: number
  pass_count: number
  pass_rate: number
  total_score_deduction: number
  execution_time_ms: number
}

/** 质控问题（dto.QcIssueBrief，02 §5.11）。 */
export interface QcIssueBrief {
  issue_id: number
  issue_no: string
  qc_run_id: number
  asset_code: string
  record_id: number
  natural_key_value?: string
  rule_version_id: number
  field_code?: string
  field_value?: string
  error_message?: string
  severity?: string
  category?: string
  score_deduction: number
  status: string
  created_at: string
}

/** 运行详情响应（GET /qc/runs/{id}）。 */
export interface QcRunDetail {
  run: QcRunBrief
  summaries: QcSummaryBrief[]
}

/** 问题检索条件（与后端 query 参数一致）。 */
export interface QcIssueQuery {
  run_id?: number
  asset_code?: string
  status?: string
  severity?: string
  page?: number
  page_size?: number
}

/**
 * 归一化问题检索条件：剔除空值，避免把空串当作过滤条件传给后端。
 *
 * 抽成纯函数便于单测（页面与导出/抽屉复用同一口径）。
 */
export function normalizeIssueQuery(query: QcIssueQuery): Record<string, string | number> {
  const normalized: Record<string, string | number> = {}
  if (query.run_id !== undefined && query.run_id > 0) {
    normalized.run_id = query.run_id
  }
  for (const key of ['asset_code', 'status', 'severity'] as const) {
    const value = query[key]
    if (typeof value === 'string' && value.trim() !== '') {
      normalized[key] = value.trim()
    }
  }
  normalized.page = query.page && query.page > 0 ? query.page : 1
  normalized.page_size = query.page_size && query.page_size > 0 ? query.page_size : 20
  return normalized
}

/** GET /api/v1/qc/runs（需 qc_run:view）。 */
export function listRuns(
  query: {
    /** 运行状态筛（精确匹配）。 */
    status?: string
    /** 关键字：运行号 / 执行人（服务端筛选，跨页有效）。 */
    keyword?: string
    page?: number
    page_size?: number
  } = {},
): Promise<PageResult<QcRunBrief>> {
  return api.get<PageResult<QcRunBrief>>('/qc/runs', { ...query })
}

/** GET /api/v1/qc/runs/{run_id}（需 qc_run:view）。 */
export function getRun(runId: number): Promise<QcRunDetail> {
  return api.get<QcRunDetail>(`/qc/runs/${runId}`)
}

/** GET /api/v1/qc/issues（需 qc_issue:view）。 */
export function listIssues(query: QcIssueQuery): Promise<PageResult<QcIssueBrief>> {
  return api.get<PageResult<QcIssueBrief>>('/qc/issues', normalizeIssueQuery(query))
}

/** 运行状态色板（与 StatusTag 保持一致的状态枚举）。 */
export const QC_RUN_STATUSES = [
  'pending',
  'running',
  'completed',
  'failed',
  'cancelled',
  'timed_out',
] as const

/** 问题状态枚举（02 §5.11）。 */
export const QC_ISSUE_STATUSES = ['open', 'resolved', 'waived', 'remaining'] as const

/** 严重度枚举。 */
export const QC_SEVERITIES = ['error', 'warning', 'info'] as const

/** 发起质控运行请求（dto.QcRunRequest）。 */
export interface QcRunRequest {
  /** 质控模板版本（已发布；未传表示用批次默认模板？后端要求 >0）。 */
  template_version_id: number
  /** 采集批次（需已封存）。 */
  capture_batch_id: number
  max_issues?: number
  timeout_seconds?: number
  /** async=正式运行（落库）/ sandbox=试跑（只回样本统计）。 */
  mode?: 'async' | 'sandbox'
}

/**
 * POST /api/v1/qc/runs —— **发起质控运行**（需 qc_run:execute）。
 *
 * 说明：此前该接口只有后端，前端没有任何入口（"质控运行"页只能看历史运行），
 * 故在此补上调用封装，供运行页的「发起运行」对话框使用。
 */
export function runQc(payload: QcRunRequest): Promise<Record<string, unknown>> {
  return api.post<Record<string, unknown>>('/qc/runs', payload)
}
