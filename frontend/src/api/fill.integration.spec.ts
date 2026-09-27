/**
 * 回填管理联调（打真实后端）：覆盖 25 §三 `/fill/*` 两页的数据源与关键约束。
 *
 * 链路：批次列表（分页）→ 由已有 QC 运行生成补救批次（若可用）→ 批次详情（含补救项）
 *   → 提交非法回填值必须被契约校验拒绝并回显 validation_errors（03 §6.3）
 *   → 未 validated 时执行回填应被拒（前置条件校验）。
 *
 * 说明：完整"填写→执行→复检"闭环已由后端集成用例 `TestFillLoop*` 覆盖（含真实建表与写行），
 * 前端联调聚焦"界面依赖的接口形状与错误语义"，避免重复造数据。
 *
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import {
  createFillBatch,
  executeFill,
  getFillBatch,
  listFillBatches,
  submitFillValues,
} from '@/api/fill'
import { listRuns } from '@/api/monitor'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

describe('回填管理联调', () => {
  beforeAll(async () => {
    try {
      reachable = (await fetch(`${ROOT_BASE}/healthz`)).ok
    } catch {
      reachable = false
    }
    if (!reachable) {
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

  it('批次列表：分页与结构', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const page = await listFillBatches({ page: 1, page_size: 10 })
    expect(page.total).toBeGreaterThanOrEqual(0)
    expect(Array.isArray(page.items)).toBe(true)
    for (const batch of page.items ?? []) {
      expect(batch.remediation_batch_id).toBeGreaterThan(0)
      expect(batch.batch_no).toBeTruthy()
      expect(typeof batch.qc_run_id).toBe('number')
      expect(batch.status).toBeTruthy()
    }
  })

  it('生成批次 → 详情 → 契约校验拒绝非法值 → 未通过时不可执行（03 §6.2/§6.3）', async () => {
    if (!reachable) {
      return
    }
    // 找一个可用于生成补救批次的 QC 运行（有问题的运行才可能生成补救项）。
    const runs = await listRuns('', 1, 50)
    const candidates = runs.items ?? []
    if (candidates.length === 0) {
      console.warn('跳过：当前环境没有 QC 运行记录')
      return
    }

    let created: Awaited<ReturnType<typeof createFillBatch>> | null = null
    const failures: string[] = []
    for (const run of candidates) {
      try {
        created = await createFillBatch({
          qc_run_id: run.run_id,
          name: '前端联调补救批次',
          max_items: 5,
        })
        break
      } catch (error) {
        failures.push((error as { code?: string; message?: string }).code ?? String(error))
      }
    }
    let targetBatchID = 0
    if (created) {
      targetBatchID = created.remediation_batch_id
    } else {
      // 没有可生成批次的运行（无未处理问题）是**正常环境状态**；但必须确认失败原因都是业务性的
      // （404 无待补救问题 / 409 采集表或编码缺失），**不能**出现笼统的内部错误——
      // 那正是本切片修复的缺陷（`return err` 吞掉真实错误导致 500「内部错误」）。
      expect(failures.every((code) => code !== 'COMMON_INTERNAL')).toBe(true)
      // 退而用已有批次验证"详情/校验/执行前置条件"链路（容器栈里通常已有历史批次）。
      const existing = (await listFillBatches({ page: 1, page_size: 20 })).items ?? []
      if (existing.length === 0) {
        console.warn(`跳过：既无法生成批次也没有历史批次（生成失败原因：${failures.join(', ')}）`)
        return
      }
      targetBatchID = existing[0].remediation_batch_id
      console.warn(
        `说明：本次无法生成新批次（${failures.join(', ')}），改用已有批次 #${targetBatchID} 验证详情与校验链路`,
      )
    }
    expect(targetBatchID).toBeGreaterThan(0)

    // 详情：批次 + 补救项（原始值快照是界面回填表单的数据源）。
    const detail = await getFillBatch(targetBatchID)
    expect(detail.batch.remediation_batch_id).toBe(targetBatchID)
    const items = detail.items ?? []
    expect(items.length).toBeGreaterThan(0)
    const first = items[0]
    expect(first.remediation_item_id).toBeGreaterThan(0)
    expect(first.original_values).toBeTruthy()

    // 提交契约外字段 → 必须被拒绝（不能静默写入任意列，03 §6.3）。
    // 已完成的批次会被"批次已完成"业务规则拦在最前面——两种拒绝都算正确语义，但不能是 500。
    const submitOutcome = await submitFillValues(targetBatchID, [
      { item_id: first.remediation_item_id, fill_values: { __not_a_contract_field__: 'x' } },
    ]).then(
      (result) => ({ kind: 'result' as const, value: result }),
      (error: { code?: string; message?: string }) => ({ kind: 'error' as const, value: error }),
    )
    if (submitOutcome.kind === 'error') {
      expect(submitOutcome.value.code).not.toBe('COMMON_INTERNAL')
      expect(String(submitOutcome.value.message)).toContain('补救批次')
      console.warn(
        `说明：批次 #${targetBatchID} 为已完成状态，提交被业务规则拒绝：${submitOutcome.value.message}`,
      )
    } else {
      const badResult = (submitOutcome.value.results ?? [])[0]
      expect(badResult).toBeTruthy()
      expect(badResult?.status).not.toBe('validated')
      expect((badResult?.validation_errors ?? []).length).toBeGreaterThan(0)
      expect(badResult?.validation_errors?.[0]?.kind).toBe('unknown_field')
    }

    // 仍无 validated 项 → 执行回填应被拒（避免"点了没反应"），同样不得是内部错误。
    const outcome = await executeFill(targetBatchID).then(
      (result) => `ok:${result.succeeded}`,
      (error: { code?: string; message?: string }) => error.code ?? error.message ?? 'error',
    )
    expect(String(outcome)).not.toBe('ok:0')
    expect(String(outcome)).not.toBe('COMMON_INTERNAL')
  })
})
