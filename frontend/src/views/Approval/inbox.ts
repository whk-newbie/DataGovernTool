/**
 * 导出审批中心纯逻辑（状态机、动作可用性、时限与敏感级别展示）——便于单测。
 *
 * 权威来源：20 §4.2（pending → approved/rejected/expired/cancelled，72h 未审自动过期）、
 * 20 §4.3（批准后产物与短时签名 URL）。
 */
import { enumLabel, type EnumLabels } from '@/utils/enums'

import type { ExportApproval, ExportApprovalRequest } from '@/api/approval'

/** 审批状态中文名（20 §4.2）。 */
export const APPROVAL_STATUS_LABELS: EnumLabels = {
  pending: '待审批',
  approved: '已批准',
  rejected: '已驳回',
  expired: '已过期',
  cancelled: '已撤回',
}

/** 导出对象类型中文名（与审计对象类型口径一致）。 */
export const EXPORT_RESOURCE_LABELS: EnumLabels = {
  qc_run: '质控结果',
  task_log: '运行日志',
  rule_package: '规则包',
  artifact: '文件产物',
  other: '其它',
}

/** 敏感级别中文名（20 §4.1）。 */
export const SENSITIVE_LEVEL_LABELS: EnumLabels = {
  public: '公开',
  internal: '内部',
  confidential: '机密',
  secret: '绝密',
}

/** 掩码策略中文名（20 §4.3）。 */
export const MASK_POLICY_LABELS: EnumLabels = {
  mask_confidential: '掩码机密',
  mask_all: '全部掩码',
  strip_secret: '剔除绝密',
}

/** 状态文案（未知回退原文）。 */
export function approvalStatusLabel(status: string | null | undefined): string {
  return enumLabel(APPROVAL_STATUS_LABELS, status, '未知')
}

/** 状态色板。 */
export function approvalStatusType(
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

/** 对象类型文案。 */
export function exportResourceLabel(resourceType: string | null | undefined): string {
  return enumLabel(EXPORT_RESOURCE_LABELS, resourceType, '—')
}

/** 敏感级别清单文案（如「机密、绝密」）。 */
export function sensitiveLevelsText(levels: string[] | null | undefined): string {
  const list = (levels ?? []).filter((item) => item !== '')
  if (list.length === 0) {
    return '未声明'
  }
  return list.map((item) => enumLabel(SENSITIVE_LEVEL_LABELS, item)).join('、')
}

/** 掩码策略文案。 */
export function maskPolicyLabel(policy: string | null | undefined): string {
  return enumLabel(MASK_POLICY_LABELS, policy, '未指定')
}

/** 是否含需要审批的敏感级别（public/internal 之外即需审批，20 §4.2）。 */
export function requiresApproval(levels: string[] | null | undefined): boolean {
  return (levels ?? []).some((level) => {
    const normalized = level.trim().toLowerCase()
    return normalized === 'confidential' || normalized === 'secret'
  })
}

/** 审批时限剩余（小时，四舍五入；负数表示已超期）。 */
export function hoursLeft(expiresAt: string | null | undefined): number | null {
  const raw = (expiresAt ?? '').trim()
  if (raw === '') {
    return null
  }
  const target = new Date(raw).getTime()
  if (Number.isNaN(target)) {
    return null
  }
  return Math.round((target - Date.now()) / 3_600_000)
}

/** 时限提示文案（20 §4.2：72h 未审自动过期）。 */
export function expiryText(item: ExportApproval | null | undefined): string {
  if (!item) {
    return '—'
  }
  if (item.status !== 'pending') {
    return item.decided_at ? `已于 ${item.decided_at.slice(0, 19).replace('T', ' ')} 决策` : '—'
  }
  const hours = hoursLeft(item.expires_at)
  if (hours === null) {
    return '未登记时限'
  }
  if (hours < 0) {
    return `已超期 ${Math.abs(hours)} 小时（阅读时已置为过期）`
  }
  return `${hours} 小时内需完成审批（超期自动过期）`
}

/** 可用动作（与后端权限/状态机一致；后端仍会二次校验）。 */
export interface ApprovalActions {
  canApprove: boolean
  canReject: boolean
  canCancel: boolean
  /** 产物可下载（对象存储接入后为 true）。 */
  canDownload: boolean
}

/** 由审批记录与当前用户推导可用动作。 */
export function approvalActions(
  item: ExportApproval | null | undefined,
  actorUsername: string,
  canApprovePermission: boolean,
): ApprovalActions {
  const status = (item?.status ?? '').trim()
  const isMine = Boolean(item) && item?.requester === actorUsername
  return {
    canApprove: canApprovePermission && status === 'pending',
    canReject: canApprovePermission && status === 'pending',
    canCancel: isMine && status === 'pending',
    canDownload: status === 'approved' && Boolean(item?.download_ready),
  }
}

/** 审批中心的资源类型预设（页面顶部快捷筛选；值为空表示全部）。 */
export const RESOURCE_PRESETS: Array<{ label: string; value: string }> = [
  { label: '全部', value: '' },
  { label: '质控结果', value: 'qc_run' },
  { label: '运行日志', value: 'task_log' },
  { label: '规则包', value: 'rule_package' },
  { label: '文件产物', value: 'artifact' },
]

/**
 * 组装提交申请载荷（导出向导/审批页共用）。
 *
 * 约束：`sensitive_levels` 必填（后端强校验）——无敏感列也要显式声明 public，
 * 否则审批人无法判断"是否属于需要审批的导出"。
 */
export function buildApprovalRequest(input: {
  resourceType: string
  resourceId?: number
  resourceName?: string
  scopeText?: string
  levels: string[]
  maskPolicy?: string
  reason?: string
}): { payload: ExportApprovalRequest } | { error: string } {
  if (!input.resourceType.trim()) {
    return { error: '请选择导出对象类型' }
  }
  if ((input.levels ?? []).length === 0) {
    return { error: '请声明涉及的敏感级别（无敏感列也需选择「公开」）' }
  }
  let scope: Record<string, unknown> | undefined
  const raw = (input.scopeText ?? '').trim()
  if (raw !== '') {
    try {
      const parsed: unknown = JSON.parse(raw)
      if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
        return { error: '导出范围应为 JSON 对象' }
      }
      scope = parsed as Record<string, unknown>
    } catch (error) {
      return { error: `导出范围 JSON 解析失败：${(error as Error).message}` }
    }
  }
  return {
    payload: {
      resource_type: input.resourceType.trim(),
      resource_id: input.resourceId,
      resource_name: input.resourceName?.trim() || undefined,
      scope,
      sensitive_levels: input.levels,
      mask_policy: input.maskPolicy?.trim() || undefined,
      reason: input.reason?.trim() || undefined,
    },
  }
}
