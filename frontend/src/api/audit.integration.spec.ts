/**
 * 审计检索联调（打真实后端）：覆盖 25 §三 `/system/audit` 两视图的数据源与关键过滤语义。
 *
 * 链路：操作审计（时间倒序、动作过滤、**前缀通配**、结果过滤、追踪号）
 *   → 敏感数据读取口径（20 §4.2：`data.read*` 前缀不报 400 且返回结构正确）
 *   → 对象变更（obj_type 过滤、字段级 diff 与导入批次关联）。
 *
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { listAuditLogs, listObjectChanges } from '@/api/audit'
import { http } from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

describe('审计检索联调', () => {
  beforeAll(async () => {
    try {
      reachable = (await fetch(`${ROOT_BASE}/healthz`)).ok
    } catch {
      reachable = false
    }
    if (!reachable) {
      return
    }
    // jsdom 下 axios 默认走 XHR（受 CORS 限制且 baseURL 为相对路径），改用 Node HTTP 适配器。
    http.defaults.adapter = 'http'
    http.defaults.baseURL = API_BASE
    setActivePinia(createPinia())
    await useAuthStore().login('admin', 'Admin@12345')
  })

  afterAll(() => {
    clearTokens()
  })

  it('操作审计：分页 + 动作精确过滤 + 结果过滤 + 追踪号', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const page = await listAuditLogs({ page: 1, page_size: 5 })
    expect(page.total).toBeGreaterThan(0)
    expect(page.items?.length).toBeLessThanOrEqual(5)
    const first = page.items?.[0]
    expect(first?.action).toBeTruthy()
    expect(first?.created_at).toBeTruthy()

    // 时间倒序（审计检索的主口径）。
    const times = (page.items ?? []).map((item) => new Date(item.created_at).getTime())
    for (let index = 1; index < times.length; index += 1) {
      expect(times[index - 1]).toBeGreaterThanOrEqual(times[index])
    }

    // 精确动作过滤：auth.login 应有记录且动作一致。
    const login = await listAuditLogs({ action: 'auth.login', page: 1, page_size: 5 })
    for (const item of login.items ?? []) {
      expect(item.action).toBe('auth.login')
    }

    // 结果过滤。
    const success = await listAuditLogs({ action_result: 'success', page: 1, page_size: 5 })
    for (const item of success.items ?? []) {
      expect(item.action_result).toBe('success')
    }

    // 追踪号精确过滤：拿一条记录的 trace_id 反查，应能命中它。
    if (first?.trace_id) {
      const byTrace = await listAuditLogs({ trace_id: first.trace_id, page: 1, page_size: 5 })
      expect((byTrace.items ?? []).some((item) => item.trace_id === first.trace_id)).toBe(true)
    }
  })

  it('动作前缀通配（20 §4.2「谁查过敏感数据」= data.read*）', async () => {
    if (!reachable) {
      return
    }
    // 前缀语义：不报 400，且返回的动作都以该前缀开头。
    const sensitive = await listAuditLogs({ action: 'data.read*', page: 1, page_size: 10 })
    for (const item of sensitive.items ?? []) {
      expect(item.action.startsWith('data.read')).toBe(true)
    }
    const downloads = await listAuditLogs({ action: 'artifact.download', page: 1, page_size: 5 })
    for (const item of downloads.items ?? []) {
      expect(item.action).toBe('artifact.download')
    }
    // 全域通配：等价于不过滤（返回"看起来像全部"的结果）。
    //
    // 注意：**不要**断言两次请求的总数相等——联调用例在 vitest 下并行跑，
    // 其它用例（Agent 管理/资产契约等）会在两次请求之间写入审计，计数天然会变（实测踩到）。
    // 这里只断言语义：`*` 返回非空且首条是合法审计记录。
    const all = await listAuditLogs({ action: '*', page: 1, page_size: 1 })
    expect(all.total).toBeGreaterThan(0)
    expect(all.items?.length).toBe(1)
    expect(all.items?.[0]?.action).toBeTruthy()
  })

  it('对象变更：obj_type 过滤 + 字段级 diff/导入批次关联（11 §4.5、12 §11.1）', async () => {
    if (!reachable) {
      return
    }
    const changes = await listObjectChanges({ obj_type: 'qc_rule', page: 1, page_size: 10 })
    expect(changes.total).toBeGreaterThan(0)
    for (const item of changes.items ?? []) {
      expect(item.obj_type).toBe('qc_rule')
      expect(item.obj_code).toBeTruthy()
    }
    // 至少一条带字段级 diff 或快照（时间线渲染依赖其一）。
    const withDetail = (changes.items ?? []).some(
      (item) => (item.diff?.length ?? 0) > 0 || item.after_snapshot,
    )
    expect(withDetail).toBe(true)

    // 契约变更也能检索（M2/M7 资产契约链路写入的变更）。
    const contracts = await listObjectChanges({ obj_type: 'data_contract', page: 1, page_size: 5 })
    for (const item of contracts.items ?? []) {
      expect(item.obj_type).toBe('data_contract')
      expect(item.action).toContain('contract')
    }
  })
})
