/**
 * 平台配置页纯逻辑单测（分组、只提交变化项、风险提示、策略摘要）。
 *
 * 重点：① 只提交变化项——全量覆盖会把管理员没碰的开关一起写一遍（审计噪声 + 误改风险）；
 *      ② 关闭类开关必须有风险提示（免审批 / 不脱敏属于合规敏感操作）。
 */
import { describe, expect, it } from 'vitest'

import type { PlatformSetting } from '@/api/settings'
import {
  buildUpdatePayload,
  groupSettings,
  policySummary,
  riskHint,
  toFormValue,
} from '@/views/System/settings'

/** 构造配置项。 */
function setting(overrides: Partial<PlatformSetting> = {}): PlatformSetting {
  return {
    setting_key: 'approval.export.required',
    setting_value: true,
    value_type: 'bool',
    category: 'approval',
    display_name: '数据导出是否需要审批',
    description: '关闭后免审批',
    updated_at: '2026-10-01T00:00:00Z',
    ...overrides,
  }
}

describe('分组', () => {
  it('按 approval → masking → general 顺序分组并组内排序', () => {
    const groups = groupSettings([
      setting({ setting_key: 'general.b', category: 'general' }),
      setting({ setting_key: 'approval.z', category: 'approval' }),
      setting({ setting_key: 'approval.a', category: 'approval' }),
      setting({ setting_key: 'masking.export.enabled', category: 'masking' }),
    ])
    expect(groups.map((g) => g.category)).toEqual(['approval', 'masking', 'general'])
    expect(groups[0].items.map((i) => i.setting_key)).toEqual(['approval.a', 'approval.z'])
    expect(groups[0].title).toBe('审批策略')
    expect(groups[1].hint).toContain('脱敏')
  })

  it('未登记分类追加为独立分组，绝不丢项', () => {
    const groups = groupSettings([setting({ category: 'unknown' })])
    const flattened = groups.flatMap((g) => g.items)
    expect(flattened).toHaveLength(1) // 关键：后端新增分类时管理页不能"什么都看不到"
    expect(groups[groups.length - 1].category).toBe('unknown')
    expect(groups[groups.length - 1].hint).toContain('未登记分类')
  })
})

describe('值转换与提交载荷', () => {
  it('bool 转布尔、enum 转字符串', () => {
    expect(toFormValue(setting())).toBe(true)
    expect(
      toFormValue(setting({ value_type: 'enum', setting_value: 'mask_all', category: 'masking' })),
    ).toBe('mask_all')
  })

  it('只提交变化项', () => {
    const items = [
      setting(),
      setting({
        setting_key: 'masking.export.enabled',
        value_type: 'bool',
        setting_value: true,
        category: 'masking',
      }),
      setting({
        setting_key: 'masking.export.default_policy',
        value_type: 'enum',
        setting_value: 'mask_confidential',
        category: 'masking',
      }),
    ]
    const payload = buildUpdatePayload(items, {
      'approval.export.required': false, // 改了
      'masking.export.enabled': true, // 没改
      'masking.export.default_policy': 'none', // 改了
    })
    expect(payload).toEqual({
      'approval.export.required': false,
      'masking.export.default_policy': 'none',
    })
  })

  it('表单缺项时不提交该键（避免误置空）', () => {
    expect(buildUpdatePayload([setting()], {})).toEqual({})
  })
})

describe('风险提示', () => {
  it('关闭类开关给出提示，收紧类不提示', () => {
    expect(riskHint('masking.export.enabled', false)).toContain('明文导出')
    expect(riskHint('masking.export.enabled', true)).toBe('')
    expect(riskHint('approval.export.required', false)).toContain('提交即通过')
    expect(riskHint('approval.export.required', true)).toBe('')
    expect(riskHint('approval.contract_change.required', false)).toContain('DDL')
    expect(riskHint('masking.export.default_policy', 'none')).toContain('不脱敏')
    expect(riskHint('masking.export.default_policy', 'mask_all')).toBe('')
  })
})

describe('策略摘要', () => {
  it('反映三项关键策略', () => {
    expect(
      policySummary({
        approval_export_required: false,
        approval_contract_change_required: true,
        masking_export_enabled: false,
        masking_export_default_policy: 'none',
      }),
    ).toContain('数据导出免审批')
    const summary = policySummary({
      approval_export_required: true,
      approval_contract_change_required: false,
      masking_export_enabled: true,
      masking_export_default_policy: 'mask_confidential',
    })
    expect(summary).toContain('契约变更免审批')
    expect(summary).toContain('导出可选脱敏')
    expect(summary).toContain('规则变更免审批')
    const ruleApprovalOn = policySummary({
      approval_export_required: true,
      approval_contract_change_required: false,
      approval_qc_rule_change_required: true,
      masking_export_enabled: true,
      masking_export_default_policy: 'mask_confidential',
    })
    expect(ruleApprovalOn).toContain('规则变更需审批')
  })
})
