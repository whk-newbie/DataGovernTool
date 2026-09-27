/**
 * SSE 客户端单测（24 §6.1、23 游标续传）。
 *
 * 用可编排的假 fetch 复现：ticket 签发 → 收 ready 帧 → 收事件并推进游标 →
 * 流结束（服务端空闲回收）→ 重新签发 ticket 并以 since 游标续传 → 鉴权失败停止重试。
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  createSseClient,
  parseSseChunk,
  parseSseData,
  type SseEvent,
  type SseStatus,
} from '@/api/sse'
import { saveTokens } from '@/utils/token'

/** 把字符串包装成 fetch Response（含可读流）。 */
function streamResponse(body: string, status = 200): Response {
  const encoder = new TextEncoder()
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => JSON.parse(body),
    body: new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(encoder.encode(body))
        controller.close()
      },
    }),
  } as unknown as Response
}

describe('parseSseChunk', () => {
  it('解析事件名、data 与 id，并保留残帧', () => {
    const { events, rest } = parseSseChunk(
      'event: ready\ndata: {"channel":"task_logs"}\n\nid: 7\ndata: {"seq":7',
    )
    expect(events).toHaveLength(1)
    expect(events[0]).toMatchObject({ event: 'ready', data: '{"channel":"task_logs"}' })
    expect(rest).toBe('id: 7\ndata: {"seq":7')
  })

  it('支持多行 data、注释心跳与 CRLF', () => {
    const { events } = parseSseChunk(': keep-alive\n\r\nevent: x\r\ndata: a\r\ndata: b\r\n\r\n')
    expect(events).toHaveLength(1)
    expect(events[0]?.data).toBe('a\nb')
  })

  it('parseSseData 对非 JSON 返回空对象', () => {
    expect(parseSseData('not-json')).toEqual({})
    expect(parseSseData('{"a":1}')).toEqual({ a: 1 })
  })
})

describe('createSseClient', () => {
  beforeEach(() => {
    saveTokens('test-token')
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('签发 ticket → 收 ready 与事件 → 流结束后带游标重连', async () => {
    const calls: string[] = []
    const events: SseEvent[] = []
    const statuses: SseStatus[] = []
    let attempt = 0

    const fetchImpl = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      calls.push(url)
      if (url.includes('/stream/ticket')) {
        attempt += 1
        return streamResponse(
          JSON.stringify({ code: 'OK', message: 'success', data: { ticket: `t-${attempt}` } }),
        )
      }
      if (attempt === 1) {
        // 第一轮流：ready + 两条事件（带 seq），随后流结束（模拟服务端空闲回收）。
        return streamResponse(
          [
            'event: ready\ndata: {"channel":"task_logs","tenant":1}\n\n',
            'event: task_logs\ndata: {"seq":10,"message":"第一条"}\n\n',
            'event: task_logs\ndata: {"seq":11,"message":"第二条"}\n\n',
          ].join(''),
        )
      }
      // 第二轮：仅 ready，保持连接（不结束）。
      return {
        ok: true,
        status: 200,
        body: new ReadableStream<Uint8Array>({
          start(controller) {
            controller.enqueue(
              new TextEncoder().encode('event: ready\ndata: {"channel":"task_logs"}\n\n'),
            )
          },
        }),
      } as unknown as Response
    })

    const client = createSseClient({
      channel: 'task_logs',
      params: { task_id: 42 },
      onEvent: (event) => events.push(event),
      onStatus: (status) => statuses.push(status),
      fetchImpl: fetchImpl as unknown as typeof fetch,
      baseUrl: 'http://backend/api/v1',
    })
    client.start()

    // 让第一轮流跑完并触发重连定时器
    await vi.advanceTimersByTimeAsync(0)
    expect(calls[0]).toContain('/stream/ticket?channel=task_logs')
    expect(calls[1]).toContain('task_id=42')
    expect(calls[1]).toContain('ticket=t-1')
    expect(events.map((event) => event.event)).toEqual(['ready', 'task_logs', 'task_logs'])
    expect(client.cursor()).toBe('11')

    // 退避 1s 后重连：重新签发 ticket（t-2）并以 since=11 续传
    await vi.advanceTimersByTimeAsync(1_000)
    expect(calls[2]).toContain('/stream/ticket?channel=task_logs')
    expect(calls[3]).toContain('ticket=t-2')
    expect(calls[3]).toContain('since=11')
    expect(statuses).toContain('connected')
    expect(statuses).toContain('reconnecting')
    client.close()
    expect(client.status()).toBe('closed')
  })

  it('票据签发 401 时回调鉴权错误并停止重试', async () => {
    const onAuthError = vi.fn()
    const fetchImpl = vi.fn(async () => streamResponse('{"code":"AUTH_UNAUTHORIZED"}', 401))
    const client = createSseClient({
      channel: 'agent_status',
      onEvent: () => {},
      onAuthError,
      fetchImpl: fetchImpl as unknown as typeof fetch,
      baseUrl: 'http://backend/api/v1',
    })
    client.start()
    await vi.advanceTimersByTimeAsync(0)
    expect(onAuthError).toHaveBeenCalledTimes(1)
    expect(fetchImpl).toHaveBeenCalledTimes(1)
    expect(client.status()).toBe('closed')
  })

  it('close() 后不再重连', async () => {
    const fetchImpl = vi.fn(async () => streamResponse('event: ready\ndata: {}\n\n'))
    const client = createSseClient({
      channel: 'task_logs',
      onEvent: () => {},
      fetchImpl: fetchImpl as unknown as typeof fetch,
      baseUrl: 'http://backend/api/v1',
    })
    client.start()
    await vi.advanceTimersByTimeAsync(0)
    const callsBeforeClose = fetchImpl.mock.calls.length
    client.close()
    await vi.advanceTimersByTimeAsync(60_000)
    expect(fetchImpl.mock.calls.length).toBe(callsBeforeClose)
  })
})
