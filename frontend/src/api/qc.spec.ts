/**
 * 质控问题检索条件归一化单测（与后端 query 约束对齐）。
 */
import { describe, expect, it } from 'vitest'

import { normalizeIssueQuery } from '@/api/qc'

describe('normalizeIssueQuery', () => {
  it('剔除空串与非法 run_id，避免把空条件当过滤条件下发', () => {
    expect(
      normalizeIssueQuery({
        run_id: 0,
        asset_code: '  ',
        status: '',
        severity: '',
        page: 0,
        page_size: 0,
      }),
    ).toEqual({ page: 1, page_size: 20 })
  })

  it('保留有效条件并 trim 字符串', () => {
    expect(
      normalizeIssueQuery({
        run_id: 12,
        asset_code: ' pkg_asset_1 ',
        status: 'open',
        severity: 'error',
        page: 3,
        page_size: 50,
      }),
    ).toEqual({
      run_id: 12,
      asset_code: 'pkg_asset_1',
      status: 'open',
      severity: 'error',
      page: 3,
      page_size: 50,
    })
  })
})
