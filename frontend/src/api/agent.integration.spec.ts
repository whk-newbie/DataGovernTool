/**
 * Agent 监控联调用例（打真实后端）：监控视图 → 指标曲线 → 权限点校验。
 *
 * 说明：签发注册码与吊销属于**写操作**，会在环境留下痕迹，故联调用例只做只读校验；
 * 写路径的权限与参数由后端处理器绑定校验（见 16 §3.1/§3.3）。
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import { listAgentMetrics, listAgentOverview } from '@/api/monitor'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

async function loginAs(username: string, password: string): Promise<boolean> {
  setActivePinia(createPinia())
  try {
    await useAuthStore().login(username, password)
    return true
  } catch {
    return false
  }
}

describe('Agent 监控联调', () => {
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

  it('监控视图字段完整，指标曲线按小时窗查询', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    expect(await loginAs('admin', 'Admin@12345')).toBe(true)
    const overview = await listAgentOverview()
    const agent = overview.items?.[0]
    expect(agent).toBeTruthy()
    if (!agent) {
      return
    }
    for (const key of [
      'agent_id',
      'agent_name',
      'status',
      'cpu_usage_percent',
      'memory_usage_mb',
      'heartbeat_age_seconds',
    ]) {
      expect(Object.keys(agent)).toContain(key)
    }
    const metrics = await listAgentMetrics(agent.agent_id, 1)
    expect(metrics.agent_id).toBe(agent.agent_id)
    expect(Array.isArray(metrics.points)).toBe(true)
    // 有数据时校验字段形状（后端未加 json tag，字段为 PascalCase，前端按此映射）。
    if (metrics.points && metrics.points.length > 0) {
      expect(Object.keys(metrics.points[0])).toEqual(
        expect.arrayContaining(['MetricTime', 'CPUUsagePercent', 'MemoryUsageMB', 'WorkerCount']),
      )
    }
    clearTokens()
  })

  it('无 agent:view 权限的账号被拒绝', async () => {
    if (!reachable) {
      return
    }
    // org_qc_user 无 agent:view（其权限为 asset/batch/dictionary/qc_issue/qc_run/task/task_log）。
    if (!(await loginAs('org_user', 'Admin@12345'))) {
      return
    }
    const store = useAuthStore()
    expect(store.hasPermission('agent:view')).toBe(false)
    const outcome = await listAgentOverview().then(
      () => 'ok',
      (error: { status?: number }) => error.status,
    )
    expect(outcome).toBe(403)
    clearTokens()
  })
})
