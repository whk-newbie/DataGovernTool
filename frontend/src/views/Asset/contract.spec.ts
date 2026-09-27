/**
 * 资产与契约页纯逻辑单测（状态机动作可用性、敏感掩码统计、变更摘要、当前契约挑选）。
 *
 * 重点覆盖"界面显隐与后端状态机是否一致"——动作显隐错了会让用户点了才报错，
 * 掩码口径错了则可能在前端暴露敏感字段（20 §4.1）。
 */
import { describe, expect, it } from 'vitest'

import type { ContractField, ContractVersion, SchemaChanges } from '@/api/asset'
import {
  changeGradeLabel,
  contractActions,
  contractStatusLabel,
  fieldChangeLabel,
  fieldTypeLabel,
  isPendingReview,
  pickCurrentContract,
  sensitivityLabel,
  shouldMaskField,
  summarizeChanges,
  summarizeSensitivity,
} from '@/views/Asset/contract'

/** 构造契约版本。 */
function contract(overrides: Partial<ContractVersion> = {}): ContractVersion {
  return {
    contract_version_id: 1,
    asset_id: 10,
    version: '1.0.0',
    status: 'draft',
    created_at: '2026-09-01T00:00:00Z',
    updated_at: '2026-09-01T00:00:00Z',
    ...overrides,
  }
}

/** 构造契约字段。 */
function field(overrides: Partial<ContractField> = {}): ContractField {
  return {
    field_code: 'person_name',
    field_type: 'string',
    is_nullable: true,
    is_natural_key: false,
    is_indexed: false,
    is_qc_enabled: true,
    is_exportable: true,
    is_fillable: false,
    field_order: 1,
    ...overrides,
  }
}

describe('contractActions（对齐 06 §十一 状态机）', () => {
  it('draft：可送审、可直接发布（兼容变更）、不可批准/停用', () => {
    const actions = contractActions(contract({ status: 'draft' }))
    expect(actions.canReview).toBe(true)
    expect(actions.canPublish).toBe(true)
    expect(actions.canApprove).toBe(false)
    expect(actions.canReject).toBe(false)
    expect(actions.canDeprecate).toBe(false)
  })

  it('review：可批准/驳回；已批准（reviewed_by 非空）则改为等待发布', () => {
    const pending = contractActions(contract({ status: 'review' }))
    expect(pending.canApprove).toBe(true)
    expect(pending.canReject).toBe(true)
    expect(pending.canPublish).toBe(false)

    const reviewed = contractActions(contract({ status: 'review', reviewed_by: 'owner' }))
    expect(reviewed.canApprove).toBe(false)
    expect(reviewed.canPublish).toBe(true)
  })

  it('major 变更不允许直接发布（必须先 review 并由 owner 批准）', () => {
    const actions = contractActions(contract({ status: 'draft', change_grade: 'major' }))
    expect(actions.canPublish).toBe(false)
    expect(actions.canReview).toBe(true)
  })

  it('published 不可变：只能停用', () => {
    const actions = contractActions(contract({ status: 'published' }))
    expect(actions.canDeprecate).toBe(true)
    expect(actions.canReview).toBe(false)
    expect(actions.canApprove).toBe(false)
    expect(actions.canPublish).toBe(false)
  })

  it('deprecated 无可用动作；空值不抛错', () => {
    const deprecated = contractActions(contract({ status: 'deprecated' }))
    expect(Object.values(deprecated).every((value) => value === false)).toBe(true)
    expect(Object.values(contractActions(null)).every((value) => value === false)).toBe(true)
  })

  it('submitted（Agent 刚上报）可送审、可直接发布', () => {
    const actions = contractActions(contract({ status: 'submitted' }))
    expect(actions.canReview).toBe(true)
    expect(actions.canPublish).toBe(true)
  })
})

describe('状态与级别文案', () => {
  it('契约状态中文名（含未知回退）', () => {
    expect(contractStatusLabel('review')).toBe('评审中')
    expect(contractStatusLabel('published')).toBe('已发布')
    expect(contractStatusLabel('unknown_status')).toBe('unknown_status')
    expect(contractStatusLabel('')).toBe('未知')
  })

  it('变更级别/字段变更类型/字段类型中文名', () => {
    expect(changeGradeLabel('major')).toContain('不兼容')
    expect(changeGradeLabel('patch')).toContain('兼容')
    expect(fieldChangeLabel('type_narrow')).toBe('类型收窄')
    // 未登记的变更类型回退原文（与全站 enumLabel 口径一致：不隐藏、不猜译）
    expect(fieldChangeLabel('unknown_kind')).toBe('unknown_kind')
    expect(fieldChangeLabel('')).toBe('变更')
    expect(fieldTypeLabel('datetime')).toBe('日期时间')
    expect(fieldTypeLabel('')).toBe('—')
  })

  it('isPendingReview 只认 review', () => {
    expect(isPendingReview(contract({ status: 'review' }))).toBe(true)
    expect(isPendingReview(contract({ status: 'draft' }))).toBe(false)
    expect(isPendingReview(null)).toBe(false)
  })
})

describe('敏感字段掩码（20 §4.1）', () => {
  it('secret 与 confidential 需要掩码，public/internal 不需要', () => {
    expect(shouldMaskField('secret')).toBe(true)
    expect(shouldMaskField('SECRET')).toBe(true)
    expect(shouldMaskField(' confidential ')).toBe(true)
    expect(shouldMaskField('public')).toBe(false)
    expect(shouldMaskField('internal')).toBe(false)
    expect(shouldMaskField(undefined)).toBe(false)
  })

  it('统计敏感级别分布', () => {
    const summary = summarizeSensitivity([
      field({ sensitivity_level: 'secret' }),
      field({ sensitivity_level: 'confidential' }),
      field({ sensitivity_level: 'internal' }),
      field({ sensitivity_level: 'public' }),
      field({}),
    ])
    expect(summary).toEqual({ total: 5, secret: 1, confidential: 1, masked: 2 })
    expect(summarizeSensitivity(null)).toEqual({ total: 0, secret: 0, confidential: 0, masked: 0 })
  })

  it('敏感级别文案（未标注回退）', () => {
    expect(sensitivityLabel('secret')).toBe('绝密')
    expect(sensitivityLabel('confidential')).toBe('机密')
    expect(sensitivityLabel('')).toBe('未标注')
  })
})

describe('summarizeChanges（字段集变化摘要）', () => {
  it('首次建表单独文案', () => {
    const changes: SchemaChanges = { is_initial: true, added: [field()] }
    expect(summarizeChanges(changes).text).toContain('首次建表')
  })

  it('新增/删除/修改/重命名分别计数并拼接', () => {
    const changes: SchemaChanges = {
      is_initial: false,
      added: [field(), field({ field_code: 'b' })],
      removed: [field({ field_code: 'c' })],
      modified: [
        { field_code: 'd', kind: 'type_widen', before: 'varchar(10)', after: 'varchar(50)' },
      ],
      renamed: [{ from_code: 'e', to_code: 'f', column: 'e_col' }],
    }
    const summary = summarizeChanges(changes)
    expect(summary.added).toBe(2)
    expect(summary.removed).toBe(1)
    expect(summary.modified).toBe(1)
    expect(summary.renamed).toBe(1)
    expect(summary.text).toBe('新增 2 / 删除 1 / 修改 1 / 重命名 1')
  })

  it('空变化给出明确文案', () => {
    expect(summarizeChanges(null).text).toBe('无字段结构变化')
  })
})

describe('pickCurrentContract（列表页"当前契约"列）', () => {
  it('published 优先，其次 review/draft，最后取最新 id', () => {
    const picked = pickCurrentContract([
      contract({ contract_version_id: 3, status: 'draft' }),
      contract({ contract_version_id: 1, status: 'published' }),
      contract({ contract_version_id: 2, status: 'review' }),
    ])
    expect(picked?.contract_version_id).toBe(1)
  })

  it('同级取 id 最大者；空输入返回 null（列表显示"未上报契约"）', () => {
    const picked = pickCurrentContract([
      contract({ contract_version_id: 5, status: 'draft' }),
      contract({ contract_version_id: 9, status: 'draft' }),
    ])
    expect(picked?.contract_version_id).toBe(9)
    expect(pickCurrentContract([])).toBeNull()
    expect(pickCurrentContract(null)).toBeNull()
  })
})
