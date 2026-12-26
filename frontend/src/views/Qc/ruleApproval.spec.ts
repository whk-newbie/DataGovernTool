/**
 * 规则变更审批纯逻辑单测（000026；19 §二/§3.2、21 §二/§三）。
 *
 * 重点：① 状态中文名/色板完整；② 审批原因与意见必填校验；③ 动作可用性（提交/撤回/审批）
 * 同时受策略、权限、状态与职责分离（提交人不能审批自己的申请）约束——错了会让用户点到后端必然拒绝的按钮。
 */
import { describe, expect, it } from 'vitest'

import { RULE_CHANGE_STATUSES, type RuleChangeRequest } from '@/api/qcRuleApproval'
import {
  canReviewRuleChange,
  canSubmitRuleChange,
  canWithdrawRuleChange,
  isPendingStatus,
  isRuleChangeStatus,
  latestByVersion,
  ruleApprovalSummary,
  RULE_CHANGE_STATUS_LABELS,
  ruleChangeStatusLabel,
  ruleChangeStatusType,
  validateDecisionComment,
  validateSubmitReason,
} from '@/views/Qc/ruleApproval'

/** 构造申请记录。 */
function request(overrides: Partial<RuleChangeRequest> = {}): RuleChangeRequest {
  return {
    request_id: 1,
    rule_version_id: 11,
    rule_code: 'R0001',
    rule_name: '姓名非空',
    rule_version: 'v1',
    status: 'pending',
    reason: '修订触发条件',
    submitted_by: 'alice',
    submitted_at: '2026-10-03T10:00:00Z',
    created_at: '2026-10-03T10:00:00Z',
    updated_at: '2026-10-03T10:00:00Z',
    ...overrides,
  }
}

describe('状态与文案', () => {
  it('状态枚举均有中文名（且不等于英文原文）', () => {
    for (const status of RULE_CHANGE_STATUSES) {
      const label = ruleChangeStatusLabel(status)
      expect(label).not.toBe(status)
      expect(label).toMatch(/[\u4e00-\u9fa5]/)
      expect(RULE_CHANGE_STATUS_LABELS[status]).toBe(label)
    }
  })

  it('状态文案与色板（未知回退原文）', () => {
    expect(ruleChangeStatusLabel('pending')).toBe('待审批')
    expect(ruleChangeStatusLabel('approved')).toBe('已通过')
    expect(ruleChangeStatusLabel('rejected')).toBe('已驳回')
    expect(ruleChangeStatusLabel('cancelled')).toBe('已撤回')
    expect(ruleChangeStatusLabel('brand_new')).toBe('brand_new')
    expect(ruleChangeStatusLabel('')).toBe('未知')
    expect(ruleChangeStatusType('pending')).toBe('warning')
    expect(ruleChangeStatusType('approved')).toBe('success')
    expect(ruleChangeStatusType('rejected')).toBe('danger')
    expect(ruleChangeStatusType('cancelled')).toBe('info')
    expect(ruleChangeStatusType('unknown')).toBe('info')
  })

  it('isPendingStatus / isRuleChangeStatus', () => {
    expect(isPendingStatus('pending')).toBe(true)
    expect(isPendingStatus(' PENDING ')).toBe(false)
    expect(isPendingStatus('approved')).toBe(false)
    expect(isRuleChangeStatus('pending')).toBe(true)
    expect(isRuleChangeStatus('approved')).toBe(true)
    expect(isRuleChangeStatus('rejected')).toBe(true)
    expect(isRuleChangeStatus('cancelled')).toBe(true)
    expect(isRuleChangeStatus('other')).toBe(false)
    expect(isRuleChangeStatus(undefined)).toBe(false)
  })

  it('申请摘要（无申请返回空串）', () => {
    expect(ruleApprovalSummary(request())).toBe('待审批')
    expect(ruleApprovalSummary(request({ status: 'approved' }))).toBe('已通过')
    expect(ruleApprovalSummary(null)).toBe('')
    expect(ruleApprovalSummary(request({ status: 'brand_new' }))).toBe('')
  })
})

describe('必填校验', () => {
  it('提交原因必填、去空白、限长 500', () => {
    expect(validateSubmitReason('')).toContain('变更原因')
    expect(validateSubmitReason('   ')).toContain('变更原因')
    expect(validateSubmitReason('修订触发条件')).toBeNull()
    expect(validateSubmitReason('x'.repeat(500))).toBeNull()
    expect(validateSubmitReason('x'.repeat(501))).toContain('500')
  })

  it('审批意见/驳回原因必填且限长', () => {
    expect(validateDecisionComment('', 'approve')).toContain('审批意见')
    expect(validateDecisionComment('  ', 'approve')).toContain('审批意见')
    expect(validateDecisionComment('', 'reject')).toContain('驳回原因')
    expect(validateDecisionComment('同意', 'approve')).toBeNull()
    expect(validateDecisionComment('理由不充分', 'reject')).toBeNull()
    expect(validateDecisionComment('x'.repeat(501), 'approve')).toContain('500')
  })
})

describe('提交/撤回/审批动作可用性', () => {
  it('提交：需策略开启 + 草稿 + qc_rule:edit + 无待审申请', () => {
    const base = {
      approvalRequired: true,
      ruleStatus: 'draft',
      hasEditPermission: true,
      latest: null,
    }
    expect(canSubmitRuleChange(base)).toBe(true)
    expect(canSubmitRuleChange({ ...base, approvalRequired: false })).toBe(false)
    expect(canSubmitRuleChange({ ...base, ruleStatus: 'published' })).toBe(false)
    expect(canSubmitRuleChange({ ...base, ruleStatus: 'deprecated' })).toBe(false)
    expect(canSubmitRuleChange({ ...base, hasEditPermission: false })).toBe(false)
    expect(canSubmitRuleChange({ ...base, latest: request({ status: 'pending' }) })).toBe(false)
    // 已驳回/已撤回后可重新提交。
    expect(canSubmitRuleChange({ ...base, latest: request({ status: 'rejected' }) })).toBe(true)
    expect(canSubmitRuleChange({ ...base, latest: request({ status: 'cancelled' }) })).toBe(true)
    // 已通过不可再提交（正常流程下规则此时已发布，这里同时验证最新申请状态的约束）。
    expect(canSubmitRuleChange({ ...base, latest: request({ status: 'approved' }) })).toBe(false)
    expect(canSubmitRuleChange({ ...base, ruleStatus: 'published', latest: request({ status: 'approved' }) })).toBe(false)
  })

  it('撤回：仅本人的待审申请且具备 qc_rule:edit', () => {
    const pending = request({ submitted_by: 'alice', status: 'pending' })
    expect(canWithdrawRuleChange(pending, 'alice', true)).toBe(true)
    expect(canWithdrawRuleChange(pending, 'bob', true)).toBe(false)
    expect(canWithdrawRuleChange(pending, 'alice', false)).toBe(false)
    expect(canWithdrawRuleChange(request({ submitted_by: 'alice', status: 'approved' }), 'alice', true)).toBe(false)
    expect(canWithdrawRuleChange(null, 'alice', true)).toBe(false)
  })

  it('审批：需 qc_rule:publish + 待审 + 不是提交人（职责分离）', () => {
    const pending = request({ submitted_by: 'alice', status: 'pending' })
    expect(canReviewRuleChange(pending, 'bob', true)).toBe(true)
    // 提交人本人即使有 publish 权限也不能自审。
    expect(canReviewRuleChange(pending, 'alice', true)).toBe(false)
    // 无 publish 权限不能审批。
    expect(canReviewRuleChange(pending, 'bob', false)).toBe(false)
    // 非待审不可审批。
    expect(canReviewRuleChange(request({ submitted_by: 'alice', status: 'approved' }), 'bob', true)).toBe(false)
    expect(canReviewRuleChange(request({ submitted_by: 'alice', status: 'rejected' }), 'bob', true)).toBe(false)
    expect(canReviewRuleChange(null, 'bob', true)).toBe(false)
  })

  it('latestByVersion 按版本建索引并忽略非法项', () => {
    const map = latestByVersion([
      request({ request_id: 1, rule_version_id: 11, status: 'pending' }),
      request({ request_id: 2, rule_version_id: 12, status: 'rejected' }),
      request({ request_id: 3, rule_version_id: 0 }),
    ])
    expect(Object.keys(map).sort()).toEqual(['11', '12'])
    expect(map[11]?.request_id).toBe(1)
    expect(map[12]?.status).toBe('rejected')
    expect(latestByVersion(null)).toEqual({})
  })
})
