/**
 * 采集批次接口（18 §3.2；25 §3.2 批次页）。
 *
 * 契约来源：后端 `internal/api/dto/batch.go`。
 * 权限：查询 `batch:view`、封存 `batch:seal`、解封 `batch:unseal`（原因必填）。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 采集批次视图（dto.CaptureBatchResponse）。 */
export interface CaptureBatch {
  batch_id: number
  capture_batch_no: string
  name: string
  status: string
  org_unit_id?: number
  business_batch_id?: number
  source_systems?: string[]
  scope_definition?: Record<string, unknown>
  asset_count: number
  /** 任务状态统计（task_queue 按状态聚合）。 */
  task_stats: Record<string, number>
  /** 未达终态（pending+leased）任务数——封存闸口依据。 */
  outstanding_tasks: number
  qc_run_count: number
  started_at?: string
  capture_completed_at?: string
  sealed_at?: string
  created_by?: string
  created_at: string
  updated_at: string
}

/** 批次内资产执行情况（dto.BatchAssetResponse）。 */
export interface BatchAsset {
  asset_id: number
  asset_code: string
  required_for_qc: boolean
  expected_task_count: number
  succeeded_task_count: number
  failed_task_count: number
  captured_record_count: number
  status: string
}

/** 批次详情响应（GET /batches/{id}）。 */
export interface BatchDetail {
  batch: CaptureBatch
  assets: BatchAsset[] | null
}

/** GET /api/v1/batches（需 batch:view）。 */
export function listBatches(
  query: {
    status?: string
    keyword?: string
    page?: number
    page_size?: number
  } = {},
): Promise<PageResult<CaptureBatch>> {
  return api.get<PageResult<CaptureBatch>>('/batches', { ...query })
}

/** GET /api/v1/batches/{batch_id}（需 batch:view）。 */
export function getBatch(batchId: number): Promise<BatchDetail> {
  return api.get<BatchDetail>(`/batches/${batchId}`)
}

/** POST /api/v1/batches/{batch_id}/seal（需 batch:seal；存在未完成任务时后端 409）。 */
export function sealBatch(batchId: number): Promise<CaptureBatch> {
  return api.post<CaptureBatch>(`/batches/${batchId}/seal`)
}

/** POST /api/v1/batches/{batch_id}/unseal（需 batch:unseal，原因必填）。 */
export function unsealBatch(batchId: number, reason: string): Promise<CaptureBatch> {
  return api.post<CaptureBatch>(`/batches/${batchId}/unseal`, { reason })
}

/** 批次状态枚举（000002 迁移注释：draft, capturing, capture_completed, sealing, sealed, failed）。 */
export const BATCH_STATUSES = [
  'draft',
  'capturing',
  'capture_completed',
  'sealing',
  'sealed',
  'failed',
] as const
