/**
 * 格式化工具单测（监控页展示口径）。
 */
import { describe, expect, it } from 'vitest'

import { formatAgeSeconds, formatDateTime, formatDuration, percentOf } from '@/utils/format'

describe('formatAgeSeconds', () => {
  it('按量级选择单位', () => {
    expect(formatAgeSeconds(5)).toBe('5秒前')
    expect(formatAgeSeconds(90)).toBe('1分钟前')
    expect(formatAgeSeconds(7200)).toBe('2小时前')
    expect(formatAgeSeconds(1452004)).toBe('16天前')
  })

  it('空值与负数返回占位符', () => {
    expect(formatAgeSeconds(null)).toBe('-')
    expect(formatAgeSeconds(undefined)).toBe('-')
    expect(formatAgeSeconds(-1)).toBe('-')
  })
})

describe('percentOf', () => {
  it('分母为 0 时返回 0，避免 NaN 渲染', () => {
    expect(percentOf(3, 0)).toBe(0)
    expect(percentOf(1, 3)).toBe(33.3)
  })
})

describe('formatDateTime / formatDuration', () => {
  it('时间与耗时格式化', () => {
    expect(formatDateTime('2026-09-24T22:14:38+08:00')).toContain('2026')
    expect(formatDateTime('')).toBe('-')
    expect(formatDuration(90_000)).toBe('1分30秒')
    expect(formatDuration(null)).toBe('-')
  })
})
