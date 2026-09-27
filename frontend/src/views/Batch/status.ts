/**
 * 批次页展示逻辑（18 §3.2）——纯函数，便于单测。
 */
import type { CaptureBatch } from '@/api/batch'

/** 任务口径摘要。 */
export interface TaskSummary {
  /** 终态任务数（succeeded+failed）。 */
  terminal: number
  pending: number
  leased: number
  succeeded: number
  failed: number
  /** 总任务数。 */
  total: number
}

/** 汇总任务状态统计（缺省状态按 0 处理）。 */
export function summarizeTasks(stats: Record<string, number> | undefined | null): TaskSummary {
  const read = (status: string): number => stats?.[status] ?? 0
  const succeeded = read('succeeded')
  const failed = read('failed')
  const pending = read('pending')
  const leased = read('leased')
  return {
    succeeded,
    failed,
    pending,
    leased,
    terminal: succeeded + failed,
    total: succeeded + failed + pending + leased,
  }
}

/** 封存就绪判定结果。 */
export interface SealReadiness {
  ready: boolean
  /** 不可封存的原因（就绪时为空串）。 */
  reason: string
}

/**
 * 判断批次是否可封存（18 §3.2 排空闸口 + 状态机约束）。
 *
 * 与后端一致：状态需为 `capture_completed`（或 midway 的 `sealing`）且无 `pending`/`leased` 任务。
 * 前端预判只用于禁用按钮与提示，最终仍由后端闸口裁决。
 */
export function sealReadiness(batch: CaptureBatch | null | undefined): SealReadiness {
  if (!batch) {
    return { ready: false, reason: '批次未加载' }
  }
  if (batch.status === 'sealed') {
    return { ready: false, reason: '批次已封存' }
  }
  if (batch.status !== 'capture_completed' && batch.status !== 'sealing') {
    return { ready: false, reason: `当前状态 ${batch.status} 不可封存（需采集完成）` }
  }
  const summary = summarizeTasks(batch.task_stats)
  const outstanding = batch.outstanding_tasks ?? summary.pending + summary.leased
  if (outstanding > 0) {
    return {
      ready: false,
      reason: `批次未排空（pending=${summary.pending}, leased=${summary.leased}）`,
    }
  }
  return { ready: true, reason: '' }
}

/** 是否可解封（仅已封存批次）。 */
export function canUnseal(batch: CaptureBatch | null | undefined): boolean {
  return batch?.status === 'sealed'
}

/** 任务完成率（百分比，保留 1 位；无任务时返回 0）。 */
export function taskCompletion(batch: CaptureBatch | null | undefined): number {
  const summary = summarizeTasks(batch?.task_stats)
  if (summary.total === 0) {
    return 0
  }
  return Number(((summary.terminal / summary.total) * 100).toFixed(1))
}

/** 批次进度提示文案（SSE batch_progress 的 stage → 中文）。 */
export function describeProgressStage(stage: string): string {
  switch (stage) {
    case 'sealed':
      return '批次已封存'
    case 'capture_completed':
      return '采集完成（可封存）'
    case 'capturing':
      return '采集中'
    case 'failed':
      return '采集失败'
    default:
      return stage || '状态更新'
  }
}
