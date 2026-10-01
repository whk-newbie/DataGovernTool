/**
 * 回填（补救）接口（03 §6、frontend-design/03 §五）。
 *
 * 路由与权限（backend/internal/api/router/router.go）：
 *   POST /fill/batches                      qc_issue:resolve  由 QC 运行的未处理问题生成补救批次
 *   GET  /fill/batches                      qc_issue:view     批次列表
 *   GET  /fill/batches/{id}                 qc_issue:view     批次详情（含补救项）
 *   POST /fill/batches/{id}/values          qc_issue:resolve  提交回填值（契约校验）
 *   POST /fill/batches/{id}/execute         qc_issue:resolve  执行回填（stale 检测 + 写采集表）
 *   POST /fill/batches/{id}/recheck         qc_run:execute    复检（重跑质控并结算已解决/剩余）
 *
 * 状态机（internal/domain/fill/rules.go）：pending → validated → queued → filling → succeeded；
 * 校验失败留在 pending（带 validation_errors），stale 表示源行在回填前已被采集批次更新。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 补救批次（dto.RemediationBatchResponse）。 */
export interface RemediationBatch {
  remediation_batch_id: number
  qc_run_id: number
  batch_no: string
  name?: string
  /** pending | validated | queued | filling | succeeded | failed | stale …（批次级状态）。 */
  status: string
  created_by?: string
  created_at: string
  updated_at: string
}

/** 补救项（dto.RemediationItemResponse）。 */
export interface RemediationItem {
  remediation_item_id: number
  qc_issue_id: number
  asset_code: string
  source_record_id: string
  source_version?: string
  natural_key_value?: string
  /** 生成补救项时快照的原始值（03 §6.3：供 stale 检测与比对）。 */
  original_values?: Record<string, unknown>
  /** 已提交的回填值（未提交为空）。 */
  fill_values?: Record<string, unknown>
  /** 契约校验错误（03 §6.3）。 */
  validation_errors?: ValidationIssue[]
  /** pending | validated | queued | filling | succeeded | failed | stale */
  status: string
  filled_at?: string
}

/** 校验问题（fill.ValidationIssue）。 */
export interface ValidationIssue {
  field_code: string
  /** unknown_field | readonly | required | type_mismatch | too_long | invalid_value */
  kind: string
  message: string
}

/** 生成补救批次结果（service.CreateBatchResult）。 */
export interface CreateFillBatchResult {
  remediation_batch_id: number
  batch_no: string
  item_count: number
  status: string
  capture_batch_id: number
}

/** 提交单条回填值的结果（service.SubmitValuesResult）。 */
export interface SubmitFillValueResult {
  remediation_item_id: number
  status: string
  validation_errors?: ValidationIssue[]
}

/** 执行回填结果（service.ExecuteResult）。 */
export interface ExecuteFillResult {
  remediation_batch_id: number
  succeeded: number
  failed: number
  /** 源行在回填前已变化（03 §6.3 stale 检测）。 */
  stale: number
  status: string
}

/** 复检结果（service.RecheckResult，03 §6.4）。 */
export interface FillRecheckResult {
  recheck_run_id: number
  run_no: string
  status: string
  resolved_issue_count: number
  remaining_issue_count: number
  recheck_qc_run_id: number
}

/** GET /api/v1/fill/batches（需 qc_issue:view）。 */
export function listFillBatches(
  query: {
    /** 关键字：批次名 / 批次号 / QC 运行 ID（服务端筛选，跨页有效）。 */
    keyword?: string
    page?: number
    page_size?: number
  } = {},
): Promise<PageResult<RemediationBatch>> {
  return api.get<PageResult<RemediationBatch>>('/fill/batches', { ...query })
}

/** GET /api/v1/fill/batches/{batch_id}（需 qc_issue:view，含补救项）。 */
export function getFillBatch(
  batchId: number,
): Promise<{ batch: RemediationBatch; items: RemediationItem[] | null }> {
  return api.get<{ batch: RemediationBatch; items: RemediationItem[] | null }>(
    `/fill/batches/${batchId}`,
  )
}

/** POST /api/v1/fill/batches（需 qc_issue:resolve）。 */
export function createFillBatch(payload: {
  qc_run_id: number
  name?: string
  max_items?: number
}): Promise<CreateFillBatchResult> {
  return api.post<CreateFillBatchResult>('/fill/batches', payload)
}

/** POST /api/v1/fill/batches/{batch_id}/values（需 qc_issue:resolve）。 */
export function submitFillValues(
  batchId: number,
  items: Array<{ item_id: number; fill_values: Record<string, unknown> }>,
): Promise<{ results: SubmitFillValueResult[] | null }> {
  return api.post<{ results: SubmitFillValueResult[] | null }>(`/fill/batches/${batchId}/values`, {
    items,
  })
}

/** POST /api/v1/fill/batches/{batch_id}/execute（需 qc_issue:resolve）。 */
export function executeFill(batchId: number): Promise<ExecuteFillResult> {
  return api.post<ExecuteFillResult>(`/fill/batches/${batchId}/execute`)
}

/** POST /api/v1/fill/batches/{batch_id}/recheck（需 qc_run:execute）。 */
export function recheckFill(batchId: number): Promise<FillRecheckResult> {
  return api.post<FillRecheckResult>(`/fill/batches/${batchId}/recheck`)
}
