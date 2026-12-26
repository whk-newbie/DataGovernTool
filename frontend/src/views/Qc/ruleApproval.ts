/**
 * 规则变更审批纯逻辑（状态文案、动作可用性、必填校验、最新状态索引）——便于单测。
 *
 * 权威口径：000026 状态机（pending → approved/rejected/cancelled）、
 * 19 §二（提交/撤回 = qc_rule:edit；审批/驳回 = qc_rule:publish）、19 §3.2（职责分离：禁止自审）。
 * 注意：这里只做界面可用性与提示；最终校验始终在后端（后端还会按 user id 判定提交人）。
 */
import { enumLabel, type EnumLabels } from '@/utils/enums'

import type { RuleChangeRequest, RuleChangeStatus } from '@/api/qcRuleApproval'

/** 申请状态中文名（000026）。 */
export const RULE_CHANGE_STATUS_LABELS: EnumLabels = {
  pending: '待审批',
  approved: '已通过',
  rejected: '已驳回',
  cancelled: '已撤回',
}

/** 状态文案（未知回退原文）。 */
export function ruleChangeStatusLabel(status: string | null | undefined): string {
  return enumLabel(RULE_CHANGE_STATUS_LABELS, status, '未知')
}

/** 状态色板。 */
export function ruleChangeStatusType(
  status: string | null | undefined,
): 'primary' | 'success' | 'warning' | 'danger' | 'info' {
  switch ((status ?? '').trim()) {
    case 'pending':
      return 'warning'
    case 'approved':
      return 'success'
    case 'rejected':
      return 'danger'
    default:
      return 'info'
  }
}

/** 是否待审。 */
export function isPendingStatus(status: string | null | undefined): boolean {
  return (status ?? '').trim() === 'pending'
}

/** 变更原因最大长度（与后端 dto binding max=500 一致）。 */
export const RULE_CHANGE_MAX_LEN = 500

/** 校验提交原因；返回错误文案或 null（通过）。 */
export function validateSubmitReason(reason: string | null | undefined): string | null {
  const value = (reason ?? '').trim()
  if (value === '') {
    return '请填写变更原因（必填，说明本次修改/发布的原因）'
  }
  if (value.length > RULE_CHANGE_MAX_LEN) {
    return `变更原因不能超过 ${RULE_CHANGE_MAX_LEN} 字`
  }
  return null
}

/** 校验审批意见/驳回原因；返回错误文案或 null（通过）。 */
export function validateDecisionComment(
  comment: string | null | undefined,
  action: 'approve' | 'reject',
): string | null {
  const value = (comment ?? '').trim()
  if (value === '') {
    return action === 'approve' ? '请填写审批意见（必填）' : '请填写驳回原因（必填）'
  }
  if (value.length > RULE_CHANGE_MAX_LEN) {
    return `意见不能超过 ${RULE_CHANGE_MAX_LEN} 字`
  }
  return null
}

/**
 * 是否允许提交变更申请：
 * 需已开启规则变更审批策略、规则为草稿、当前用户具备 qc_rule:edit、
 * 且该版本没有待审或已通过的申请（已驳回/已撤回可重新提交）。
 */
export function canSubmitRuleChange(input: {
  approvalRequired: boolean
  ruleStatus: string | null | undefined
  hasEditPermission: boolean
  latest?: Pick<RuleChangeRequest, 'status'> | null
}): boolean {
  if (!input.approvalRequired || !input.hasEditPermission) {
    return false
  }
  if ((input.ruleStatus ?? '').trim() !== 'draft') {
    return false
  }
  if (!input.latest) {
    return true
  }
  // 只有「已驳回 / 已撤回」才可重新提交；待审中或已通过都不能再提交。
  const latestStatus = (input.latest.status ?? '').trim()
  return latestStatus === 'rejected' || latestStatus === 'cancelled'
}

/**
 * 是否允许撤回：待审 + 本人提交 + 具备 qc_rule:edit。
 * 注意：后端还会按 user id 复核，这里仅控制按钮显隐。
 */
export function canWithdrawRuleChange(
  request: Pick<RuleChangeRequest, 'status' | 'submitted_by'> | null | undefined,
  actorUsername: string,
  hasEditPermission: boolean,
): boolean {
  if (!request || !hasEditPermission || !isPendingStatus(request.status)) {
    return false
  }
  return request.submitted_by === actorUsername
}

/**
 * 是否允许审批（批准/驳回）：待审 + 具备 qc_rule:publish + **不是提交人**（职责分离）。
 */
export function canReviewRuleChange(
  request: Pick<RuleChangeRequest, 'status' | 'submitted_by'> | null | undefined,
  actorUsername: string,
  hasPublishPermission: boolean,
): boolean {
  if (!request || !hasPublishPermission || !isPendingStatus(request.status)) {
    return false
  }
  return request.submitted_by !== actorUsername
}

/** 由申请列表构建「规则版本 id → 最新申请」索引（后端已按版本返回最新一条）。 */
export function latestByVersion(
  items: RuleChangeRequest[] | null | undefined,
): Record<number, RuleChangeRequest> {
  const map: Record<number, RuleChangeRequest> = {}
  for (const item of items ?? []) {
    if (item && Number.isInteger(item.rule_version_id) && item.rule_version_id > 0) {
      map[item.rule_version_id] = item
    }
  }
  return map
}

/** 规则页/详情页的审批状态摘要文案（无申请时返回空串）。 */
export function ruleApprovalSummary(
  request: Pick<RuleChangeRequest, 'status'> | null | undefined,
): string {
  if (!request) {
    return ''
  }
  // 未知状态不猜测（返回空串，由界面按"未提交/未知"处理）。
  return RULE_CHANGE_STATUS_LABELS[(request.status ?? '').trim()] ?? ''
}

/** 状态值是否属于已知枚举（用于列表筛选安全回传）。 */
export function isRuleChangeStatus(value: string | null | undefined): value is RuleChangeStatus {
  switch ((value ?? '').trim()) {
    case 'pending':
    case 'approved':
    case 'rejected':
    case 'cancelled':
      return true
    default:
      return false
  }
}
