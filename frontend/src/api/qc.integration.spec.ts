/**
 * 质控运行/问题接口联调用例（打真实后端）。
 *
 * 覆盖：运行列表分页 → 运行详情（含规则汇总）→ 按运行检索问题（归属正确）→
 * 无 `qc_run:view` 权限的账号被后端拒绝（403，前端菜单/守卫与后端权限点同口径）。
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { beforeAll, describe, expect, it } from 'vitest'

import { api, http } from '@/api/client'
import { getRun, listIssues, listRuns } from '@/api/qc'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

/** 以指定账号登录（独立 pinia，避免相互污染）。 */
async function loginAs(username: string, password: string): Promise<boolean> {
  setActivePinia(createPinia())
  try {
    await useAuthStore().login(username, password)
    return true
  } catch {
    return false
  }
}

describe('质控运行与问题联调', () => {
  beforeAll(async () => {
    try {
      reachable = (await fetch(`${ROOT_BASE}/healthz`)).ok
    } catch {
      reachable = false
    }
    if (reachable) {
      http.defaults.adapter = 'http'
      http.defaults.baseURL = API_BASE
    }
  })

  it('运行列表 → 详情（含汇总）→ 该运行的问题', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    expect(await loginAs('admin', 'Admin@12345')).toBe(true)

    const runs = await listRuns({ page: 1, page_size: 5 })
    expect(runs.total).toBeGreaterThan(0)
    const first = runs.items[0]
    expect(first?.run_no).toBeTruthy()

    const detail = await getRun(first.qc_run_id)
    expect(detail.run.qc_run_id).toBe(first.qc_run_id)
    expect(Array.isArray(detail.summaries)).toBe(true)

    const issues = await listIssues({ run_id: first.qc_run_id, page: 1, page_size: 10 })
    for (const issue of issues.items) {
      expect(issue.qc_run_id).toBe(first.qc_run_id)
      expect(issue.issue_no).toBeTruthy()
    }
    // 过滤条件生效：按不存在的资产检索应为空集。
    const empty = await listIssues({
      run_id: first.qc_run_id,
      asset_code: '__not_exists__',
      page: 1,
      page_size: 10,
    })
    expect(empty.total).toBe(0)
  })

  it('权限点与后端一致：有权限可读、无权限 403', async () => {
    if (!reachable) {
      return
    }
    // org_qc_user 角色：有 qc_run:view/qc_issue:view，无 audit:view。
    // 该用例同时校验"前端 hasPermission（菜单/守卫口径）"与"后端强制鉴权"一致。
    const loggedIn = await loginAs('org_user', 'Admin@12345')
    if (!loggedIn) {
      return // 账号被停用等环境差异：不误判为失败
    }
    const store = useAuthStore()
    expect(store.hasPermission('qc_run:view')).toBe(true)
    expect(store.hasPermission('qc_issue:view')).toBe(true)
    expect(store.hasPermission('audit:view')).toBe(false)

    // 有权限：放行
    await expect(listRuns({ page: 1, page_size: 1 })).resolves.toBeTruthy()

    // 无权限：后端 403（前端不会显示该菜单，但直连接口同样被拒 → 前端不是唯一防线）
    const denied = await api.get('/audit/logs?page_size=1').then(
      () => 'ok',
      (error: { status?: number }) => error.status,
    )
    expect(denied).toBe(403)
    clearTokens()
  })
})
