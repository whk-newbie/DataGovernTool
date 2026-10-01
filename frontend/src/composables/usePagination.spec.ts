/**
 * 分页 composable 单测（默认 20、记忆、重置、越界钳制）。
 */
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { DEFAULT_PAGE_SIZE, PAGE_SIZE_OPTIONS, readStoredPageSize, usePagination } from '@/composables/usePagination'

// 用内存实现替换 localStorage：单测不依赖 jsdom 环境，行为也与浏览器一致。
const memoryStore = new Map<string, string>()
beforeEach(() => {
  memoryStore.clear()
  vi.stubGlobal('window', {
    localStorage: {
      getItem: (key: string) => memoryStore.get(key) ?? null,
      setItem: (key: string, value: string) => memoryStore.set(key, value),
      removeItem: (key: string) => memoryStore.delete(key),
      clear: () => memoryStore.clear(),
    },
  })
})

describe('每页条数记忆', () => {

  it('无记忆时用默认 20（业务方确认口径）', () => {
    expect(DEFAULT_PAGE_SIZE).toBe(20)
    expect(readStoredPageSize('qc-rules')).toBe(20)
  })

  it('记忆合法值，非法值回落默认', () => {
    memoryStore.set('dgp:page-size:qc-rules', '50')
    expect(readStoredPageSize('qc-rules')).toBe(50)
    memoryStore.set('dgp:page-size:qc-rules', '999')
    expect(readStoredPageSize('qc-rules')).toBe(20)
    memoryStore.set('dgp:page-size:qc-rules', 'abc')
    expect(readStoredPageSize('qc-rules')).toBe(20)
  })

  it('按页面 key 隔离：日志页的选择不影响审计页', () => {
    const logs = usePagination('task-logs')
    logs.onSizeChange(100)
    expect(readStoredPageSize('task-logs')).toBe(100)
    expect(readStoredPageSize('audit')).toBe(20)
  })
})

describe('分页行为', () => {
  it('切换每页条数回到第 1 页并落记忆', () => {
    const pager = usePagination('qc-rules')
    pager.page.value = 5
    pager.onSizeChange(50)
    expect(pager.page.value).toBe(1)
    expect(readStoredPageSize('qc-rules')).toBe(50)
  })

  it('总数变小导致当前页越界时自动回退（避免空白页）', () => {
    const pager = usePagination('qc-rules')
    pager.setTotal(100)
    pager.page.value = 5 // 20/页 → 5 页
    pager.setTotal(25) // 变 2 页
    expect(pager.pageCount.value).toBe(2)
    expect(pager.page.value).toBe(2)
  })

  it('区间摘要与查询参数正确', () => {
    const pager = usePagination('qc-rules')
    pager.setTotal(0)
    expect(pager.range.value).toEqual({ start: 0, end: 0 })
    pager.setTotal(45)
    pager.page.value = 2
    expect(pager.range.value).toEqual({ start: 21, end: 40 })
    expect(pager.query.value).toEqual({ page: 2, page_size: 20 })
    expect(pager.toQuery()).toEqual({ page: '2', page_size: '20' })
  })

  it('可供 el-pagination 使用的选项集合与后端上限一致', () => {
    expect([...PAGE_SIZE_OPTIONS]).toEqual([10, 20, 50, 100])
  })
})
