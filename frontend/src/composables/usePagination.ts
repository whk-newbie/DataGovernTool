/**
 * 列表分页的统一实现（25 §三；口径 2026-10-01 业务方确认）。
 *
 * 约定（与参考实现 Django 那套对齐，但按我们的组件体系改写）：
 *   - 默认 **每页 20 条**，可选 [10, 20, 50, 100]（与后端 `page_size` 上限 100 一致）；
 *   - 用户选择的每页条数**记忆在 localStorage**（按页面 key 隔离：日志页选 50 不该影响审计页）；
 *   - 筛选条件变化时**回到第 1 页**（否则会出现"筛选后当前页超出范围 → 空列表"的困惑）；
 *   - 状态可整体写入 URL 查询串（`toQuery`），支持刷新保持与链接分享。
 *
 * 为什么做成 composable 而不是每页各写一份：分页状态有三处易错点（页大小记忆、
 * 筛选变化重置页码、越界钳制），分散实现必然出现"有的页面切筛选不重置页码"这类不一致。
 */
import { computed, ref, watch } from 'vue'

/** 可选每页条数（与后端 page_size 上限一致）。 */
export const PAGE_SIZE_OPTIONS = [10, 20, 50, 100] as const

/** 默认每页条数（业务方确认：与 Django 那套一致取 20）。 */
export const DEFAULT_PAGE_SIZE = 20

const STORAGE_PREFIX = 'dgp:page-size:'

/** 读取记忆的每页条数（非法值回落默认）。 */
export function readStoredPageSize(key: string): number {
  try {
    if (typeof window === 'undefined' || !window.localStorage) {
      return DEFAULT_PAGE_SIZE
    }
    const raw = window.localStorage.getItem(STORAGE_PREFIX + key)
    const value = Number(raw)
    if (PAGE_SIZE_OPTIONS.includes(value as (typeof PAGE_SIZE_OPTIONS)[number])) {
      return value
    }
  } catch {
    // 隐私模式/禁用 localStorage：忽略，用默认值
  }
  return DEFAULT_PAGE_SIZE
}

/** 记忆每页条数。 */
export function storePageSize(key: string, size: number): void {
  try {
    if (typeof window === 'undefined' || !window.localStorage) {
      return
    }
    window.localStorage.setItem(STORAGE_PREFIX + key, String(size))
  } catch {
    // 同上：存不了就算了，不影响功能
  }
}

/** 分页状态与操作。 */
export interface PaginationState {
  page: import('vue').Ref<number>
  pageSize: import('vue').Ref<number>
  total: import('vue').Ref<number>
  /** 总页数（至少 1，避免 total=0 时出现"第 0 页"）。 */
  pageCount: import('vue').ComputedRef<number>
  /** 当前页条数区间（用于"显示 A-B 条"摘要）。 */
  range: import('vue').ComputedRef<{ start: number; end: number }>
  setTotal: (value: number) => void
  onPageChange: (value: number) => void
  onSizeChange: (value: number) => void
  /** 筛选条件变化时调用：回到第 1 页。 */
  resetToFirstPage: () => void
  /** 分页参数（直接并入接口查询）。 */
  query: import('vue').ComputedRef<{ page: number; page_size: number }>
  /** 写入 URL 的查询对象（键名与后端一致，便于刷新/分享复现）。 */
  toQuery: () => Record<string, string>
}

/**
 * 创建分页状态。
 *
 * @param storageKey 记忆每页条数的键（按页面隔离，如 'qc-rules'）
 */
export function usePagination(storageKey: string): PaginationState {
  const page = ref(1)
  const pageSize = ref(readStoredPageSize(storageKey))
  const total = ref(0)

  const pageCount = computed(() => Math.max(1, Math.ceil(total.value / pageSize.value)))
  const range = computed(() => {
    const start = total.value === 0 ? 0 : (page.value - 1) * pageSize.value + 1
    const end = Math.min(page.value * pageSize.value, total.value)
    return { start, end }
  })
  const query = computed(() => ({ page: page.value, page_size: pageSize.value }))

  // 越界钳制：总数变小（如筛选后）导致当前页超出范围时自动回退，避免"空白页"。
  watch([total, pageSize], () => {
    if (page.value > pageCount.value) {
      page.value = pageCount.value
    }
  })

  return {
    page,
    pageSize,
    total,
    pageCount,
    range,
    setTotal: (value: number) => {
      total.value = Math.max(0, value)
      // 同步钳制（而不是只靠 watcher）：watcher 是异步的，等它触发时可能已经用越界页码
      // 发过一次请求（列表闪一下空白）。这里立即回退到最后一页。
      const pages = Math.max(1, Math.ceil(total.value / pageSize.value))
      if (page.value > pages) {
        page.value = pages
      }
    },
    onPageChange: (value: number) => {
      page.value = value
    },
    onSizeChange: (value: number) => {
      pageSize.value = value
      storePageSize(storageKey, value)
      page.value = 1 // 换每页条数后回到第 1 页：否则当前记录会跳到别的位置
    },
    resetToFirstPage: () => {
      page.value = 1
    },
    query,
    toQuery: () => ({ page: String(page.value), page_size: String(pageSize.value) }),
  }
}
