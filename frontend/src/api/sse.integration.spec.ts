/**
 * SSE 网关联调用例（24 §6.1、05 §四）——打真实后端。
 *
 * 覆盖：ticket 签发（登录态 + 频道权限）→ 订阅收到 `ready` 首帧 → ticket **一次性**
 * （重复使用被拒）→ 未知频道拒绝。后端不可达时自动跳过。
 */
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import { createSseClient, type SseEvent } from '@/api/sse'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'
import { createPinia, setActivePinia } from 'pinia'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')
const USERNAME = process.env.VITE_E2E_USERNAME ?? 'admin'
const PASSWORD = process.env.VITE_E2E_PASSWORD ?? 'Admin@12345'

let reachable = false
let token = ''

/** 等待某类事件出现（带超时）。 */
function waitForEvent(
  client: ReturnType<typeof createSseClient>,
  events: SseEvent[],
  predicate: (event: SseEvent) => boolean,
  timeoutMs = 5_000,
): Promise<SseEvent> {
  return new Promise((resolve, reject) => {
    const started = Date.now()
    const timer = setInterval(() => {
      const found = events.find(predicate)
      if (found) {
        clearInterval(timer)
        resolve(found)
        return
      }
      if (Date.now() - started > timeoutMs) {
        clearInterval(timer)
        client.close()
        reject(new Error('等待 SSE 事件超时'))
      }
    }, 50)
  })
}

describe('SSE 网关联调', () => {
  beforeAll(async () => {
    try {
      const response = await fetch(`${ROOT_BASE}/healthz`)
      reachable = response.ok
    } catch {
      reachable = false
    }
    if (!reachable) {
      return
    }
    // jsdom 下 axios 默认走 XHR（受 CORS 限制）：联调用例改用 Node HTTP 适配器。
    http.defaults.adapter = 'http'
    http.defaults.baseURL = API_BASE
    setActivePinia(createPinia())
    const store = useAuthStore()
    const result = await store.login(USERNAME, PASSWORD)
    token = result.tokens.access_token
  })

  afterAll(() => {
    clearTokens()
  })

  it('签发 ticket → 订阅 task_logs 收到 ready 首帧', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const events: SseEvent[] = []
    const client = createSseClient({
      channel: 'task_logs',
      params: { task_type: 'qc_run', task_id: 1 },
      baseUrl: API_BASE,
      onEvent: (event) => events.push(event),
    })
    client.start()
    const ready = await waitForEvent(client, events, (event) => event.event === 'ready')
    const payload = JSON.parse(ready.data) as { channel: string; tenant: number }
    expect(payload.channel).toBe('task_logs')
    expect(payload.tenant).toBeGreaterThan(0)
    client.close()
  })

  it('ticket 一次性：重复使用被拒', async () => {
    if (!reachable) {
      return
    }
    const ticketResponse = await fetch(`${API_BASE}/stream/ticket?channel=agent_status`, {
      headers: { Authorization: `Bearer ${token}` },
    })
    const envelope = (await ticketResponse.json()) as { data: { ticket: string } }
    const ticket = envelope.data.ticket
    expect(ticket).toBeTruthy()

    const first = await fetch(
      `${API_BASE}/stream/agent_status?ticket=${encodeURIComponent(ticket)}`,
      {
        headers: { Accept: 'text/event-stream' },
      },
    )
    expect(first.status).toBe(200)
    await first.body?.cancel()

    const second = await fetch(
      `${API_BASE}/stream/agent_status?ticket=${encodeURIComponent(ticket)}`,
      {
        headers: { Accept: 'text/event-stream' },
      },
    )
    expect([400, 401, 403]).toContain(second.status)
  })

  it('未知频道拒绝订阅', async () => {
    if (!reachable) {
      return
    }
    const response = await fetch(`${API_BASE}/stream/ticket?channel=not_a_channel`, {
      headers: { Authorization: `Bearer ${token}` },
    })
    expect(response.status).toBeGreaterThanOrEqual(400)
    expect(response.status).toBeLessThan(500)
  })

  it('无登录态无法签发 ticket', async () => {
    if (!reachable) {
      return
    }
    const response = await fetch(`${API_BASE}/stream/ticket?channel=task_logs`)
    expect(response.status).toBe(401)
  })
})
