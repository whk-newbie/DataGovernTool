/**
 * 采集批次联调（打真实后端，18 §3.2）。
 *
 * 覆盖：列表（含任务统计/未完成数）→ 详情（含资产执行情况）→ 封存（就绪批次）→
 * 重复封存被拒 → 解封（原因必填 + 状态回退）。用例会把批次封存后再解封，恢复原状态。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { getBatch, listBatches, sealBatch, unsealBatch } from '@/api/batch'
import { http } from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'
import { sealReadiness, summarizeTasks } from '@/views/Batch/status'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

describe('采集批次联调', () => {
  beforeAll(async () => {
    try {
      reachable = (await fetch(`${ROOT_BASE}/healthz`)).ok
    } catch {
      reachable = false
    }
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    http.defaults.adapter = 'http'
    http.defaults.baseURL = API_BASE
    setActivePinia(createPinia())
    await useAuthStore().login('admin', 'Admin@12345')
  })

  afterAll(() => {
    clearTokens()
  })

  it('列表与详情返回统计与资产执行情况', async () => {
    if (!reachable) {
      return
    }
    const batches = await listBatches({ page: 1, page_size: 10 })
    expect(batches.total).toBeGreaterThan(0)
    const first = batches.items[0]
    expect(first?.capture_batch_no).toBeTruthy()
    expect(typeof first?.outstanding_tasks).toBe('number')
    expect(summarizeTasks(first?.task_stats).total).toBeGreaterThanOrEqual(0)

    const detail = await getBatch(first.batch_id)
    expect(detail.batch.batch_id).toBe(first.batch_id)
    expect(Array.isArray(detail.assets)).toBe(true)
    expect(sealReadiness(detail.batch).ready).toBe(
      detail.batch.status === 'capture_completed' && detail.batch.outstanding_tasks === 0,
    )
  })

  it('封存已排空批次 → 重复封存被拒 → 解封恢复状态', async () => {
    if (!reachable) {
      return
    }
    const batches = await listBatches({ page: 1, page_size: 20 })
    const candidate = (batches.items ?? []).find(
      (item) => item.status === 'capture_completed' && item.outstanding_tasks === 0,
    )
    if (!candidate) {
      console.warn('跳过：环境内没有"采集完成且已排空"的批次可供封存')
      return
    }

    const sealed = await sealBatch(candidate.batch_id)
    expect(sealed.status).toBe('sealed')
    expect(sealed.sealed_at).toBeTruthy()

    // 重复封存：状态约束（sealed 不在可封存集合内）→ 409。
    const repeat = await sealBatch(candidate.batch_id).then(
      () => 'ok',
      (error: { status?: number }) => error.status,
    )
    expect(repeat).toBe(409)

    // 解封：原因必填；成功后状态回退、sealed_at 清空（恢复原状态）。
    const noReason = await unsealBatch(candidate.batch_id, '   ').then(
      () => 'ok',
      (error: { status?: number }) => error.status,
    )
    expect([400, 422]).toContain(noReason)

    const unsealed = await unsealBatch(candidate.batch_id, 'E2E 恢复原状态')
    expect(unsealed.status).toBe('capture_completed')
    expect(unsealed.sealed_at).toBeUndefined()
  })
})
