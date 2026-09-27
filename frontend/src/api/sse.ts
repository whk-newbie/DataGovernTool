/**
 * SSE 客户端（24 §6.1、23 断线按游标续传）。
 *
 * 为什么不用浏览器原生 EventSource：
 *   1. 网关用**一次性 ticket**鉴权（落在 query），ticket 60s 过期后必须重新签发；
 *      EventSource 无法在重连时改写 URL，只能用同一个过期 ticket 反复失败；
 *   2. 断线续传需要携带 `since` 游标，且游标要随收到的帧推进，EventSource 只读 lastEventId；
 *   3. 同一套实现要能在 Node（集成测试）中运行，便于对真实后端做端到端验证。
 *
 * 因此这里基于 fetch + ReadableStream 自行解析 SSE 帧，重连、退避、游标、ticket 重签全部显式可控。
 */
import { ApiError, type ApiEnvelope } from '@/types/api'
import { readAccessToken } from '@/utils/token'

/** 连接状态：idle（未启动）| connecting | connected | reconnecting | closed。 */
export type SseStatus = 'idle' | 'connecting' | 'connected' | 'reconnecting' | 'closed'

/** 一帧 SSE 事件。 */
export interface SseEvent {
  /** 事件名（缺省为 message）。 */
  event: string
  /** data 字段（多行以 \n 连接）。 */
  data: string
  /** id 字段（服务端未给 id 时为 undefined）。 */
  id?: string
}

/** 创建客户端时的选项。 */
export interface SseClientOptions {
  /** 频道名（task_logs / agent_status / qc_run_progress / pkg_import_progress / batch_progress）。 */
  channel: string
  /** 订阅查询参数（如 task_type/task_id/run_id）。 */
  params?: Record<string, string | number | undefined>
  /** 事件回调（ready 帧也会以 event='ready' 透传）。 */
  onEvent: (event: SseEvent) => void
  /** 状态变化回调（UI 据此显示"已断线，正在续传"）。 */
  onStatus?: (status: SseStatus, detail?: string) => void
  /** 鉴权失败回调（ticket 签发或订阅被拒）：UI 应引导重新登录。 */
  onAuthError?: (error: ApiError) => void
  /** 事件序号提取器：从帧中算出新的续传游标（默认取 data.seq / data.id）。 */
  cursorOf?: (event: SseEvent) => string | undefined
  /** 覆盖 API 基址（测试用）。 */
  baseUrl?: string
  /** 覆盖 fetch 实现（测试用）。 */
  fetchImpl?: typeof fetch
  /** 最大重连退避（默认 30s，05 §四"断线 30s 内重连补拉无缺"）。 */
  maxBackoffMs?: number
}

/** SSE 连接句柄。 */
export interface SseClient {
  /** 启动连接（幂等：重复调用忽略）。 */
  start: () => void
  /** 主动关闭（不再重连）。 */
  close: () => void
  /** 当前状态。 */
  status: () => SseStatus
  /** 当前续传游标。 */
  cursor: () => string | undefined
}

const DEFAULT_MAX_BACKOFF = 30_000
/** SSE 规范：服务端 retry 字段缺省 3s；此处作为退避起点。 */
const INITIAL_BACKOFF = 1_000

/** 解析 SSE 文本块为事件列表（仅处理完整帧，末尾残帧由调用方保留）。 */
export function parseSseChunk(chunk: string): { events: SseEvent[]; rest: string } {
  const normalized = chunk.replace(/\r\n/g, '\n')
  const blocks = normalized.split('\n\n')
  const rest = blocks.pop() ?? ''
  const events: SseEvent[] = []

  for (const block of blocks) {
    let event = 'message'
    let id: string | undefined
    const dataLines: string[] = []
    for (const rawLine of block.split('\n')) {
      const line = rawLine.trimEnd()
      if (!line || line.startsWith(':')) {
        continue // 注释/心跳行
      }
      const separator = line.indexOf(':')
      const field = separator === -1 ? line : line.slice(0, separator)
      const value = separator === -1 ? '' : line.slice(separator + 1).replace(/^ /, '')
      switch (field) {
        case 'event':
          event = value
          break
        case 'data':
          dataLines.push(value)
          break
        case 'id':
          id = value
          break
        default:
          break // retry 等字段暂不消费
      }
    }
    if (dataLines.length === 0 && event === 'message') {
      continue
    }
    events.push({ event, data: dataLines.join('\n'), id })
  }
  return { events, rest }
}

/** 解析 data 为 JSON 对象；非 JSON 时返回空对象（服务端约定 data 为 JSON）。 */
export function parseSseData(data: string): Record<string, unknown> {
  if (!data) {
    return {}
  }
  try {
    const parsed: unknown = JSON.parse(data)
    return parsed && typeof parsed === 'object' ? (parsed as Record<string, unknown>) : {}
  } catch {
    return {}
  }
}

/** 默认游标提取：优先 data.seq，其次帧 id，最后 data.id。 */
function defaultCursor(event: SseEvent): string | undefined {
  const payload = parseSseData(event.data)
  const seq = payload.seq ?? payload.id
  if (typeof seq === 'string' && seq) {
    return seq
  }
  if (typeof seq === 'number') {
    return String(seq)
  }
  return event.id && event.id !== '' ? event.id : undefined
}

/** 组装订阅 URL 查询串（跳过空值）。 */
function buildQuery(params: Record<string, string | number | undefined>): string {
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === '') {
      continue
    }
    search.set(key, String(value))
  }
  return search.toString()
}

/**
 * 创建 SSE 客户端。
 *
 * 生命周期：start() → 签发 ticket → 打开流 → 收帧（推进游标）→ 流结束/出错 →
 * 退避后**重新签发 ticket**并以最新游标重连（ticket 一次性且 60s 过期，必须重签）。
 */
export function createSseClient(options: SseClientOptions): SseClient {
  const baseUrl = options.baseUrl ?? import.meta.env.VITE_API_BASE_URL ?? '/api/v1'
  const doFetch = options.fetchImpl ?? globalThis.fetch.bind(globalThis)
  const maxBackoff = options.maxBackoffMs ?? DEFAULT_MAX_BACKOFF
  const cursorOf = options.cursorOf ?? defaultCursor

  let state: SseStatus = 'idle'
  let cursor: string | undefined
  // 用 reader.cancel() 结束连接而非 AbortController：fetch 的 signal 必须是**同 realm** 的
  // AbortSignal（jsdom 环境与 undici 不兼容会直接抛错），而 cancel 在浏览器与 Node 下语义一致
  // （浏览器取消 body 流即中止请求）。
  let reader: ReadableStreamDefaultReader<Uint8Array> | null = null
  let timer: ReturnType<typeof setTimeout> | null = null
  let backoff = INITIAL_BACKOFF
  let stopped = false

  /** 更新状态并通知订阅者（状态未变化时不重复通知）。 */
  function setStatus(next: SseStatus, detail?: string): void {
    if (state === next && !detail) {
      return
    }
    state = next
    options.onStatus?.(next, detail)
  }

  /** 签发一次性 ticket；鉴权失败抛 401（由 run 停止重试），其它失败抛对应错误。 */
  async function issueTicket(): Promise<string> {
    const response = await doFetch(
      `${baseUrl}/stream/ticket?channel=${encodeURIComponent(options.channel)}`,
      {
        method: 'GET',
        headers: authHeaders(),
      },
    )
    if (response.status === 401 || response.status === 403) {
      // 鉴权类失败必须**抛出**（而非返回空）：否则 run() 会把它当成正常结束并无限重连。
      const error = new ApiError(
        'AUTH_UNAUTHORIZED',
        'SSE 票据签发被拒（登录态失效或无频道权限）',
        undefined,
        undefined,
        response.status,
      )
      options.onAuthError?.(error)
      throw error
    }
    if (!response.ok) {
      throw new ApiError(
        'SSE_TICKET_FAILED',
        `票据签发失败（HTTP ${response.status}）`,
        undefined,
        undefined,
        response.status,
      )
    }
    const envelope = (await response.json()) as ApiEnvelope<{ ticket?: string }>
    if (envelope.code !== 'OK' || !envelope.data?.ticket) {
      throw new ApiError(envelope.code, envelope.message || '票据签发失败', envelope.trace_id)
    }
    return envelope.data.ticket
  }

  /** 带登录态的请求头（ticket 签发走登录态 + 频道权限校验）。 */
  function authHeaders(): Record<string, string> {
    const token = readAccessToken()
    return token ? { Authorization: `Bearer ${token}` } : {}
  }

  /** 打开一次订阅流并消费到结束。 */
  async function openStream(ticket: string): Promise<void> {
    const query = buildQuery({ ...(options.params ?? {}), ticket, since: cursor })
    const response = await doFetch(
      `${baseUrl}/stream/${encodeURIComponent(options.channel)}?${query}`,
      {
        method: 'GET',
        headers: { Accept: 'text/event-stream' },
      },
    )
    if (response.status === 401 || response.status === 403) {
      options.onAuthError?.(
        new ApiError(
          'SSE_UNAUTHORIZED',
          'SSE 订阅被拒（ticket 无效/过期或越权）',
          undefined,
          undefined,
          response.status,
        ),
      )
      throw new ApiError('SSE_UNAUTHORIZED', 'SSE 订阅被拒', undefined, undefined, response.status)
    }
    if (!response.ok || !response.body) {
      throw new ApiError(
        'SSE_STREAM_FAILED',
        `订阅失败（HTTP ${response.status}）`,
        undefined,
        undefined,
        response.status,
      )
    }

    reader = response.body.getReader()
    const decoder = new TextDecoder()
    let buffer = ''
    for (;;) {
      const { value, done } = await reader.read()
      if (done || stopped) {
        break
      }
      buffer += decoder.decode(value, { stream: true })
      const { events, rest } = parseSseChunk(buffer)
      buffer = rest
      for (const event of events) {
        if (event.event === 'ready') {
          setStatus('connected')
        }
        const next = cursorOf(event)
        if (next) {
          cursor = next
        }
        options.onEvent(event)
      }
    }
  }

  /** 单次连接尝试（签发 + 订阅）。 */
  async function connectOnce(): Promise<void> {
    await openStream(await issueTicket())
  }

  /** 计划下一次重连（指数退避，上限 maxBackoff）。 */
  function scheduleReconnect(reason: string): void {
    if (stopped) {
      return
    }
    setStatus('reconnecting', reason)
    const delay = backoff
    backoff = Math.min(backoff * 2, maxBackoff)
    timer = setTimeout(() => {
      timer = null
      void run()
    }, delay)
  }

  /** 连接主循环：成功后重置退避；失败或流结束即按退避重连。 */
  async function run(): Promise<void> {
    if (stopped) {
      return
    }
    setStatus(state === 'idle' ? 'connecting' : 'reconnecting')
    try {
      await connectOnce()
      backoff = INITIAL_BACKOFF
      // 服务端空闲 60s 回收会正常结束流，此时按"断线续传"处理。
      scheduleReconnect('连接已结束，正在续传')
    } catch (error) {
      if (stopped) {
        return
      }
      if (error instanceof ApiError && error.status === 401) {
        // 鉴权类失败：已通知 onAuthError，停止无意义重试风暴。
        setStatus('closed', error.message)
        return
      }
      scheduleReconnect(error instanceof Error ? error.message : String(error))
    }
  }

  return {
    start(): void {
      if (state !== 'idle') {
        return
      }
      stopped = false
      void run()
    },
    close(): void {
      stopped = true
      if (timer) {
        clearTimeout(timer)
        timer = null
      }
      void reader?.cancel().catch(() => undefined)
      reader = null
      setStatus('closed')
    },
    status: () => state,
    cursor: () => cursor,
  }
}
