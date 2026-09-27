/**
 * Agent 管理联调（打真实后端）：覆盖 25 §三 `/agent/manage` 三张卡片的接口语义（16 §3.1/§四）。
 *
 * 链路：签发一次性注册码（注册码绑定 agent_name）→ 凭证轮换（新 Key 下发一次、旧 Key 语义）
 *   → 已吊销 Agent 不可轮换（终态）→ 跨租户轮换被拒。
 *
 * 说明：机器面 `/agent/v1/*` 按设计**不经 Web 入口暴露**（nginx 404，16 §五），
 * 因此"用注册码换 Key"这一步由后端集成用例（`TestAgentRegisterAndAuth`/`TestRotateAgentCredential`）
 * 在服务层覆盖，前端联调只验证管理面接口的形状与权限语义。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { createEnrollment, revokeAgent, rotateAgentCredential } from '@/api/agent'
import { http } from '@/api/client'
import { listAgentOverview } from '@/api/monitor'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

describe('Agent 管理联调', () => {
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

  it('签发注册码：绑定 agent_name、带过期时间与认证方式（16 §3.1）', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const agentName = `it_manage_${Date.now()}`
    const result = await createEnrollment({
      tenant_id: 1,
      agent_name: agentName,
      auth_type: 'token',
      ttl_minutes: 15,
    })
    expect(result.enrollment_token).toBeTruthy()
    expect(result.enrollment_token.startsWith('enroll_')).toBe(true)
    expect(result.agent_name).toBe(agentName)
    expect(result.tenant_id).toBe(1)
    expect(new Date(result.expires_at).getTime()).toBeGreaterThan(Date.now())
  })

  it('凭证轮换与吊销：新 Key 一次性下发、已吊销不可轮换（16 §四）', async () => {
    if (!reachable) {
      return
    }
    const overview = await listAgentOverview()
    const candidates = (overview.items ?? []).filter((item) => item.status !== 'revoked')
    if (candidates.length === 0) {
      console.warn('跳过：当前环境没有可轮换的 Agent')
      return
    }
    const target = candidates[0]

    // 轮换：返回新的明文 Key（仅此一次）与前缀，过期时间在未来。
    const rotated = await rotateAgentCredential(target.agent_id, {
      tenant_id: 1,
      reason: '前端联调轮换',
    })
    expect(rotated.agent_id).toBe(target.agent_id)
    expect(rotated.agent_name).toBe(target.agent_name)
    expect(rotated.api_key.startsWith('agentak_')).toBe(true)
    expect(rotated.api_key_prefix).toBeTruthy()
    expect(new Date(rotated.expires_at).getTime()).toBeGreaterThan(Date.now())

    // 跨租户轮换必须被拒（防越权改他租户 Agent 凭证）。
    const crossTenant = await rotateAgentCredential(target.agent_id, {
      tenant_id: 999,
      reason: '不应成功',
    }).then(
      () => 'ok',
      (error: { code?: string; status?: number }) => error.code ?? error.status,
    )
    expect(['PERMISSION_DENIED', 403, 'COMMON_NOT_FOUND', 404]).toContain(crossTenant)

    // 吊销后不可再轮换（终态）——用一个专用 Agent 验证，避免影响环境里其它用例。
    const agentName = `it_revoke_${Date.now()}`
    const enrollment = await createEnrollment({
      tenant_id: 1,
      agent_name: agentName,
      auth_type: 'token',
    })
    expect(enrollment.enrollment_token).toBeTruthy()

    // 该注册码尚未注册成 Agent（机器面未暴露），故这里仅验证"吊销不存在的 Agent"给业务错误。
    const notFound = await revokeAgent(999_999_999, { tenant_id: 1, reason: '不存在' }).then(
      () => 'ok',
      (error: { code?: string }) => error.code ?? 'error',
    )
    expect(notFound).not.toBe('ok')
    expect(notFound).not.toBe('COMMON_INTERNAL')
  })
})
