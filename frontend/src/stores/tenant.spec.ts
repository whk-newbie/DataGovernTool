/**
 * 目标租户选择单测（19 §4.4：平台管理员跨租户操作）。
 *
 * 重点：租户头**只能给平台管理员加**——给租户账号加上会被后端按"越权指定他人租户"拒绝（403）。
 */
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { targetTenantHeader } from '@/stores/tenant'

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

describe('targetTenantHeader', () => {
  it('平台管理员且已选租户 → 附加请求头', () => {
    expect(targetTenantHeader(true, 1)).toEqual({ 'X-Dgp-Tenant': '1' })
  })

  it('平台管理员未选租户 → 不附加（由后端给出"请先选择目标租户"的可操作提示）', () => {
    expect(targetTenantHeader(true, 0)).toEqual({})
  })

  it('租户账号一律不附加（带了会被判越权 403）', () => {
    expect(targetTenantHeader(false, 1)).toEqual({})
    expect(targetTenantHeader(false, 2)).toEqual({})
  })

  it('非法租户值不附加', () => {
    expect(targetTenantHeader(true, -1)).toEqual({})
  })
})
