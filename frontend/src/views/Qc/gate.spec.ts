/**
 * 发布闸口展示逻辑单测（21 §3.1）。
 */
import { describe, expect, it } from 'vitest'

import type { PublishRuleReport } from '@/api/qcConfig'
import { availableActions, describeGateItem, summarizeGate } from '@/views/Qc/gate'

/** 构造闸口报告。 */
function report(items: PublishRuleReport['items'], passed = false): PublishRuleReport {
  return { passed, items }
}

describe('summarizeGate', () => {
  it('通过时无失败项，跳过项不计入通过数', () => {
    const summary = summarizeGate(
      report(
        [
          { check: '状态为草稿', passed: true },
          { check: '字段合法性', passed: true },
          { check: 'custom_sql 编译校验', passed: true, skipped: true },
        ],
        true,
      ),
    )
    expect(summary.passed).toBe(true)
    expect(summary.passedCount).toBe(2)
    expect(summary.skipped).toHaveLength(1)
    expect(summary.failures).toHaveLength(0)
  })

  it('存在失败项时整体判定为未通过（即使 passed 字段为真）', () => {
    const summary = summarizeGate(
      report([{ check: '字段核验', passed: false, message: '待复核' }], true),
    )
    expect(summary.passed).toBe(false)
    expect(summary.failures[0]?.message).toBe('待复核')
  })

  it('空报告不视为通过', () => {
    expect(summarizeGate(null).passed).toBe(false)
    expect(summarizeGate(undefined).failures).toHaveLength(0)
    expect(summarizeGate(undefined).passedCount).toBe(0)
  })
})

describe('describeGateItem', () => {
  it('区分通过、失败与跳过文案', () => {
    expect(describeGateItem({ check: '状态为草稿', passed: true })).toBe('状态为草稿')
    expect(describeGateItem({ check: '字段合法性', passed: false, message: '类型非法' })).toBe(
      '字段合法性：类型非法',
    )
    expect(
      describeGateItem({ check: '编译校验', passed: true, skipped: true, message: '无引用' }),
    ).toBe('编译校验（已跳过：无引用）')
  })
})

describe('availableActions', () => {
  it('与后端状态机一致', () => {
    expect(availableActions('draft')).toEqual({
      canEdit: true,
      canPublish: true,
      canDeprecate: false,
    })
    expect(availableActions('published')).toEqual({
      canEdit: false,
      canPublish: false,
      canDeprecate: true,
    })
    expect(availableActions('deprecated')).toEqual({
      canEdit: false,
      canPublish: false,
      canDeprecate: false,
    })
  })
})
