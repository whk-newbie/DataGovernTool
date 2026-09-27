/**
 * 批次页展示逻辑单测（18 §3.2 排空闸口前端预判）。
 */
import { describe, expect, it } from 'vitest'

import type { CaptureBatch } from '@/api/batch'
import {
  canUnseal,
  describeProgressStage,
  sealReadiness,
  summarizeTasks,
  taskCompletion,
} from '@/views/Batch/status'

/** 构造批次。 */
function batch(overrides: Partial<CaptureBatch> = {}): CaptureBatch {
  return {
    batch_id: 1,
    capture_batch_no: 'B-1',
    name: '批次',
    status: 'capture_completed',
    asset_count: 2,
    task_stats: {},
    outstanding_tasks: 0,
    qc_run_count: 0,
    created_at: '2026-09-27T00:00:00Z',
    updated_at: '2026-09-27T00:00:00Z',
    ...overrides,
  }
}

describe('summarizeTasks', () => {
  it('汇总终态与在途任务，缺省状态按 0', () => {
    expect(summarizeTasks({ succeeded: 3, failed: 1, pending: 2 })).toEqual({
      succeeded: 3,
      failed: 1,
      pending: 2,
      leased: 0,
      terminal: 4,
      total: 6,
    })
    expect(summarizeTasks(undefined).total).toBe(0)
  })
})

describe('sealReadiness', () => {
  it('采集完成且排空时可封存', () => {
    expect(sealReadiness(batch({ task_stats: { succeeded: 2 } }))).toEqual({
      ready: true,
      reason: '',
    })
  })

  it('存在 pending/leased 时拒绝并给出明细', () => {
    const readiness = sealReadiness(
      batch({ task_stats: { succeeded: 1, pending: 1, leased: 2 }, outstanding_tasks: 3 }),
    )
    expect(readiness.ready).toBe(false)
    // 文案已中文化（用户反馈英文枚举）：待领取/已领取数字仍要在原因里可见
    expect(readiness.reason).toContain('待领取 1')
    expect(readiness.reason).toContain('已领取 2')
  })

  it('状态不符（draft/capturing/已封存）时拒绝', () => {
    expect(sealReadiness(batch({ status: 'capturing' })).ready).toBe(false)
    expect(sealReadiness(batch({ status: 'sealed' })).reason).toBe('批次已封存')
    expect(sealReadiness(null).ready).toBe(false)
  })
})

describe('canUnseal / taskCompletion / describeProgressStage', () => {
  it('仅已封存批次可解封', () => {
    expect(canUnseal(batch({ status: 'sealed' }))).toBe(true)
    expect(canUnseal(batch({ status: 'capture_completed' }))).toBe(false)
  })

  it('完成率按终态任务占比计算，无任务返回 0', () => {
    expect(taskCompletion(batch({ task_stats: { succeeded: 3, failed: 1, pending: 1 } }))).toBe(80)
    expect(taskCompletion(batch({ task_stats: {} }))).toBe(0)
  })

  it('进度 stage 中文化', () => {
    expect(describeProgressStage('sealed')).toBe('批次已封存')
    expect(describeProgressStage('capture_completed')).toBe('采集完成（可封存）')
    expect(describeProgressStage('')).toBe('状态更新')
  })
})
