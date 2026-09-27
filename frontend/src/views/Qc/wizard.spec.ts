/**
 * 导入向导纯逻辑单测（步骤推导 / 可执行判定 / 冲突汇总 / 令牌时效）。
 */
import { describe, expect, it } from 'vitest'

import type { ImportPreview, PackageConflict } from '@/api/qcPackage'
import {
  canApply,
  deriveWizardStep,
  missingFieldsOf,
  summarizeConflicts,
  tokenRemainingSeconds,
} from '@/views/Qc/wizard'

/** 构造最小预览结果。 */
function batch(overrides: Partial<ImportPreview> = {}): ImportPreview {
  return {
    import_batch_id: 1,
    static_check_status: 'passed',
    field_check_status: 'verified',
    total_rules: 1,
    total_templates: 1,
    ...overrides,
  }
}

describe('deriveWizardStep', () => {
  it('按上传/预览/执行/完成推进步骤', () => {
    expect(
      deriveWizardStep({ fileSelected: false, preview: null, applying: false, applied: false }),
    ).toBe(0)
    expect(
      deriveWizardStep({ fileSelected: true, preview: null, applying: false, applied: false }),
    ).toBe(1)
    expect(
      deriveWizardStep({ fileSelected: true, preview: batch(), applying: false, applied: false }),
    ).toBe(2)
    expect(
      deriveWizardStep({ fileSelected: true, preview: batch(), applying: true, applied: false }),
    ).toBe(3)
    expect(
      deriveWizardStep({ fileSelected: true, preview: batch(), applying: true, applied: true }),
    ).toBe(4)
  })
})

describe('canApply', () => {
  it('静态校验通过才可执行', () => {
    expect(canApply(batch())).toBe(true)
    expect(canApply(batch({ static_check_status: 'failed' }))).toBe(false)
    expect(canApply(null)).toBe(false)
  })

  it('令牌过期或本次已执行过则禁止再次执行', () => {
    expect(canApply(batch(), { tokenExpired: true })).toBe(false)
    expect(canApply(batch(), { alreadyApplied: true })).toBe(false)
  })
})

describe('summarizeConflicts', () => {
  it('按状态归类，并标记需人工复核', () => {
    const conflicts: PackageConflict[] = [
      { object_type: 'rule', object_code: 'R1', status: 'will_create' },
      { object_type: 'rule', object_code: 'R2', status: 'new_version' },
      { object_type: 'template', object_code: 'T1', status: 'skipped' },
    ]
    expect(summarizeConflicts(conflicts)).toEqual({
      create: 1,
      newVersion: 1,
      other: 1,
      needsReview: false,
    })
    expect(summarizeConflicts(conflicts, [{}]).needsReview).toBe(true)
    expect(summarizeConflicts(undefined)).toEqual({
      create: 0,
      newVersion: 0,
      other: 0,
      needsReview: false,
    })
  })
})

describe('missingFieldsOf', () => {
  it('支持直接以资产编码为键与嵌套 missing_fields 两种形态', () => {
    expect(missingFieldsOf({ asset_a: ['f1'], asset_b: ['f2'] })).toEqual({
      asset_a: ['f1'],
      asset_b: ['f2'],
    })
    expect(missingFieldsOf({ missing_fields: { asset_c: ['f3'] } })).toEqual({ asset_c: ['f3'] })
    expect(missingFieldsOf(undefined)).toEqual({})
  })
})

describe('tokenRemainingSeconds', () => {
  it('按过期时间计算剩余秒数，过期返回 0，无值返回 null', () => {
    const now = Date.parse('2026-09-27T00:00:00Z')
    expect(tokenRemainingSeconds('2026-09-27T00:10:00Z', now)).toBe(600)
    expect(tokenRemainingSeconds('2026-09-26T23:59:00Z', now)).toBe(0)
    expect(tokenRemainingSeconds(undefined, now)).toBeNull()
    expect(tokenRemainingSeconds('not-a-date', now)).toBeNull()
  })
})
