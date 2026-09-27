/**
 * 任务监控联调用例（打真实后端）：运行列表 + Agent 监控视图 + 指标接口形状。
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import { listAgentMetrics, listAgentOverview, listRuns } from '@/api/monitor'
import { listTaskLogs } from '@/api/taskLog'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

describe('任务监控联调', () => {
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

  it('运行列表返回运行号/状态/计数，且可按运行检索日志', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const runs = await listRuns('', 1, 5)
    expect(runs.total).toBeGreaterThan(0)
    const first = runs.items[0]
    expect(first?.run_no).toBeTruthy()
    expect(typeof first?.completed_count).toBe('number')

    // 抽屉用：按 run_id 检索该运行日志（可能为空，但必须成功返回分页结构）
    const logs = await listTaskLogs({ run_id: first.run_id, page: 1, page_size: 10 })
    expect(Array.isArray(logs.items)).toBe(true)
    expect(logs.source).toBeTruthy()
  })

  it('Agent 监控视图包含心跳年龄与告警数组', async () => {
    if (!reachable) {
      return
    }
    const overview = await listAgentOverview()
    expect(overview.total).toBeGreaterThan(0)
    const agent = overview.items?.[0]
    expect(agent).toBeTruthy()
    if (!agent) {
      return
    }
    expect(agent.agent_name).toBeTruthy()
    expect(typeof agent.heartbeat_age_seconds).toBe('number')
    expect(Array.isArray(agent.alerts)).toBe(true)

    // 指标曲线接口（M6 新增）：返回形状稳定，离线 Agent 点数可为 0。
    const metrics = await listAgentMetrics(agent.agent_id, 6)
    expect(metrics.agent_id).toBe(agent.agent_id)
    expect(Array.isArray(metrics.points)).toBe(true)
    clearTokens()
  })
})
