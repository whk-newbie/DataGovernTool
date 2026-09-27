/**
 * SSE 频道组合式函数（24 §6.1）。
 *
 * 把 api/sse.ts 的连接句柄包装成 Vue 生命周期内的响应式状态：
 *   - 组件卸载自动关闭连接（避免泄漏与后台无谓重连）；
 *   - 暴露 status/attempt 供 UI 显示"已断线，正在续传"；
 *   - ready 帧解析出频道/租户信息，便于排障展示。
 */
import { onBeforeUnmount, ref, shallowRef, type Ref } from 'vue'

import {
  createSseClient,
  parseSseData,
  type SseClient,
  type SseEvent,
  type SseStatus,
} from '@/api/sse'
import type { ApiError } from '@/types/api'

/** 订阅选项。 */
export interface UseSseChannelOptions {
  /** 业务事件回调（ready 帧不会回调到这里）。 */
  onData?: (payload: Record<string, unknown>, event: SseEvent) => void
  /** 鉴权失败回调（引导重新登录）。 */
  onAuthError?: (error: ApiError) => void
  /** 订阅参数（task_type/task_id/run_id 等）。 */
  params?: () => Record<string, string | number | undefined>
}

/** 频道订阅句柄。 */
export interface UseSseChannel {
  status: Ref<SseStatus>
  /** 已收到的业务事件数（便于 UI 展示"新增 N 条"）。 */
  received: Ref<number>
  /** 最近一次断线原因。 */
  lastError: Ref<string>
  /** 打开订阅（重复调用忽略）。 */
  open: (channel: string) => void
  /** 关闭订阅。 */
  close: () => void
  /** 当前游标。 */
  cursor: () => string | undefined
}

/** 建立频道订阅（组件卸载自动关闭）。 */
export function useSseChannel(options: UseSseChannelOptions = {}): UseSseChannel {
  const status = ref<SseStatus>('idle')
  const received = ref(0)
  const lastError = ref('')
  const client = shallowRef<SseClient | null>(null)

  /** 打开订阅。 */
  function open(channel: string): void {
    if (client.value) {
      return
    }
    client.value = createSseClient({
      channel,
      params: options.params?.(),
      onStatus: (next, detail) => {
        status.value = next
        if (detail) {
          lastError.value = detail
        }
      },
      onAuthError: (error) => {
        lastError.value = error.message
        options.onAuthError?.(error)
      },
      onEvent: (event) => {
        if (event.event === 'ready') {
          return
        }
        received.value += 1
        options.onData?.(parseSseData(event.data), event)
      },
    })
    client.value.start()
  }

  /** 关闭订阅。 */
  function close(): void {
    client.value?.close()
    client.value = null
  }

  onBeforeUnmount(close)

  return {
    status,
    received,
    lastError,
    open,
    close,
    cursor: () => client.value?.cursor(),
  }
}
