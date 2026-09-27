/**
 * 字段级 diff 归一化单测（11 §4.3）。
 */
import { describe, expect, it } from 'vitest'

import { classifyChange, displayValue, hasMeaningfulChange, normalizeDiff } from '@/utils/diff'

describe('classifyChange', () => {
  it('按 before/after 空值判定新增、删除、修改、未变', () => {
    expect(classifyChange(null, 'published')).toBe('added')
    expect(classifyChange('draft', null)).toBe('removed')
    expect(classifyChange('draft', 'published')).toBe('changed')
    expect(classifyChange('error', 'error')).toBe('unchanged')
    expect(classifyChange(null, null)).toBe('unchanged')
    expect(classifyChange(2, '2')).toBe('unchanged')
  })
})

describe('normalizeDiff', () => {
  it('解析后端 {field,before,after} 形态并分类', () => {
    const changes = normalizeDiff([
      { field: 'rule_code', before: null, after: 'R_1' },
      { field: 'status', before: 'draft', after: 'published' },
    ])
    expect(changes).toEqual([
      { field: 'rule_code', before: null, after: 'R_1', kind: 'added' },
      { field: 'status', before: 'draft', after: 'published', kind: 'changed' },
    ])
  })

  it('兼容 field_name/old/new 与无字段名条目', () => {
    const changes = normalizeDiff([
      { field_name: 'severity', old: 'warning', new: 'error' },
      { before: 'x', after: 'y' },
      'not-an-object',
    ])
    expect(changes).toHaveLength(1)
    expect(changes[0]?.field).toBe('severity')
  })

  it('非数组输入返回空列表', () => {
    expect(normalizeDiff(undefined)).toEqual([])
    expect(normalizeDiff({ field: 'x' })).toEqual([])
  })
})

describe('hasMeaningfulChange / displayValue', () => {
  it('只有未变字段时视为无实际变更', () => {
    expect(hasMeaningfulChange(normalizeDiff([{ field: 'a', before: '1', after: '1' }]))).toBe(
      false,
    )
    expect(hasMeaningfulChange(normalizeDiff([{ field: 'a', before: '1', after: '2' }]))).toBe(true)
  })

  it('空值显示占位符，对象转 JSON', () => {
    expect(displayValue(null)).toBe('-')
    expect(displayValue('')).toBe('-')
    expect(displayValue({ a: 1 })).toBe('{"a":1}')
    expect(displayValue(0)).toBe('0')
  })
})
