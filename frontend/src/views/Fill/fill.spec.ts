/**
 * 回填管理纯逻辑单测（状态机文案、可回填字段推导、草稿初始化、提交载荷、统计与动作可用性）。
 *
 * 两个关键点：
 *   ① 提交载荷必须**跳过已完成项**并**忽略空值**——空值若被提交会把可空字段误清空；
 *   ② 执行/复检按钮的可用性由项状态推导，错了会让用户点了才报错（或误以为无数据）。
 */
import { describe, expect, it } from 'vitest'

import type { RemediationItem } from '@/api/fill'
import {
  buildDraft,
  buildSubmitPayload,
  canExecute,
  canRecheck,
  fillableFields,
  fillStatusLabel,
  fillStatusType,
  summarizeIssues,
  summarizeItems,
  validationKindLabel,
} from '@/views/Fill/fill'

/** 构造补救项。 */
function item(overrides: Partial<RemediationItem> = {}): RemediationItem {
  return {
    remediation_item_id: 1,
    qc_issue_id: 10,
    asset_code: 'resident_archive',
    source_record_id: '1001',
    status: 'pending',
    original_values: { person_name: '张三', phone: '' },
    ...overrides,
  }
}

describe('状态与校验问题文案', () => {
  it('状态中文名（未知回退原文）与色板', () => {
    expect(fillStatusLabel('pending')).toBe('待填写')
    expect(fillStatusLabel('validated')).toBe('校验通过')
    expect(fillStatusLabel('stale')).toBe('源数据已变化')
    expect(fillStatusLabel('brand_new')).toBe('brand_new')
    expect(fillStatusLabel('')).toBe('未知')

    expect(fillStatusType('validated')).toBe('primary')
    expect(fillStatusType('succeeded')).toBe('success')
    expect(fillStatusType('filling')).toBe('warning')
    expect(fillStatusType('stale')).toBe('danger')
    expect(fillStatusType('pending')).toBe('info')
  })

  it('校验问题类型中文名与摘要', () => {
    expect(validationKindLabel('required')).toBe('必填缺失')
    expect(validationKindLabel('unknown_kind')).toBe('unknown_kind')
    const text = summarizeIssues([
      { field_code: 'a', kind: 'required', message: 'x' },
      { field_code: 'b', kind: 'required', message: 'y' },
      { field_code: 'c', kind: 'unknown_field', message: 'z' },
    ])
    expect(text).toContain('3 项失败')
    expect(text).toContain('必填缺失 ×2')
    expect(text).toContain('契约外字段 ×1')
    expect(summarizeIssues([])).toBe('')
  })
})

describe('可回填字段与草稿', () => {
  it('字段集合来自原始值快照，按名排序', () => {
    expect(fillableFields(item({ original_values: { b: 1, a: 2 } }))).toEqual(['a', 'b'])
  })

  it('无原始值时退化为已提交回填值的键', () => {
    expect(fillableFields(item({ original_values: {}, fill_values: { x: '1' } }))).toEqual(['x'])
  })

  it('草稿优先用已提交值，其次原始值，空值为空串', () => {
    const draft = buildDraft([
      item({ remediation_item_id: 1, original_values: { a: 'A', b: null } }),
      item({ remediation_item_id: 2, original_values: { a: 'A' }, fill_values: { a: 'B' } }),
    ])
    expect(draft[1]).toEqual({ a: 'A', b: '' })
    expect(draft[2]).toEqual({ a: 'B' })
  })

  it('空输入返回空草稿', () => {
    expect(buildDraft(null)).toEqual({})
  })
})

describe('提交载荷（跳过已完成项与空值）', () => {
  it('只提交有变化的字段，空值视为不修改', () => {
    const items = [
      item({ remediation_item_id: 1, original_values: { a: 'A', b: 'B' } }),
      item({ remediation_item_id: 2, status: 'succeeded', original_values: { a: 'A' } }),
    ]
    const draft = {
      1: { a: 'A2', b: '' }, // a 变化、b 留空
      2: { a: 'A3' }, // 已完成，跳过
    }
    expect(buildSubmitPayload(items, draft)).toEqual([{ item_id: 1, fill_values: { a: 'A2' } }])
  })

  it('与已提交值相同则不重复提交', () => {
    const items = [
      item({ remediation_item_id: 1, fill_values: { a: 'A2' }, original_values: { a: 'A' } }),
    ]
    expect(buildSubmitPayload(items, { 1: { a: 'A2' } })).toEqual([])
  })

  it('queued/filling 项同样跳过（执行中）', () => {
    const items = [
      item({ remediation_item_id: 1, status: 'queued', original_values: { a: 'A' } }),
      item({ remediation_item_id: 2, status: 'filling', original_values: { a: 'A' } }),
    ]
    expect(buildSubmitPayload(items, { 1: { a: 'X' }, 2: { a: 'Y' } })).toEqual([])
  })

  it('无草稿或空输入不产生载荷', () => {
    expect(buildSubmitPayload(null, {})).toEqual([])
    expect(buildSubmitPayload([item()], {})).toEqual([])
  })
})

describe('统计与动作可用性', () => {
  it('按状态统计并给出可执行项数', () => {
    const stats = summarizeItems([
      item({
        remediation_item_id: 1,
        status: 'pending',
        validation_errors: [{ field_code: 'a', kind: 'required', message: '' }],
      }),
      item({ remediation_item_id: 2, status: 'validated' }),
      item({ remediation_item_id: 3, status: 'succeeded' }),
      item({ remediation_item_id: 4, status: 'failed' }),
      item({ remediation_item_id: 5, status: 'stale' }),
    ])
    expect(stats).toEqual({
      total: 5,
      pending: 1,
      validated: 1,
      succeeded: 1,
      failed: 1,
      stale: 1,
      withErrors: 1,
      executable: 1,
    })
  })

  it('执行需至少一项 validated；复检需已有回填结果', () => {
    expect(canExecute(summarizeItems([item({ status: 'validated' })]))).toBe(true)
    expect(canExecute(summarizeItems([item({ status: 'pending' })]))).toBe(false)
    expect(canRecheck(summarizeItems([item({ status: 'succeeded' })]))).toBe(true)
    expect(canRecheck(summarizeItems([item({ status: 'stale' })]))).toBe(true)
    expect(canRecheck(summarizeItems([item({ status: 'validated' })]))).toBe(false)
  })
})
