/**
 * 存储访问层单测：localStorage 可用时用浏览器存储，不可用时退回内存且不抛错。
 */
import { afterEach, describe, expect, it, vi } from 'vitest'

import { getStorage, resetStorage } from '@/utils/storage'

describe('getStorage', () => {
  afterEach(() => {
    resetStorage()
    vi.unstubAllGlobals()
  })

  it('localStorage 可用时读写走浏览器存储', () => {
    const written: Record<string, string> = {}
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => written[key] ?? null,
      setItem: (key: string, value: string) => {
        written[key] = value
      },
      removeItem: (key: string) => {
        delete written[key]
      },
    })
    resetStorage()
    const storage = getStorage()
    storage.setItem('k', 'v')
    expect(storage.getItem('k')).toBe('v')
    expect(written.k).toBe('v')
    storage.removeItem('k')
    expect(storage.getItem('k')).toBeNull()
  })

  it('localStorage 缺失时退回内存且不抛错', () => {
    vi.stubGlobal('localStorage', undefined)
    resetStorage()
    const storage = getStorage()
    expect(() => storage.setItem('k', 'v')).not.toThrow()
    expect(storage.getItem('k')).toBe('v')
  })

  it('localStorage 写入抛异常（隐私模式）时退回内存', () => {
    vi.stubGlobal('localStorage', {
      getItem: () => null,
      setItem: () => {
        throw new Error('QuotaExceededError')
      },
      removeItem: () => {},
    })
    resetStorage()
    const storage = getStorage()
    expect(() => storage.setItem('k', 'v')).not.toThrow()
    expect(storage.getItem('k')).toBe('v')
  })
})
