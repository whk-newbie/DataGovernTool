/**
 * 规则变更审批接口（000026；19 §二、21 §二/§三）。
 *
 * 路由与权限（backend/internal/api/router/router.go）：
 *   GET  /qc/rule-change-requests                   qc_rule:view     列表（状态/规则/关键字/版本/scope 筛选 + 分页）
 *   GET  /qc/rule-change-requests/latest            qc_rule:view     批量读取规则版本最新申请状态
 *   GET  /qc/rule-change-requests/{id}              qc_rule:view     详情
 *   POST /qc/rule-change-requests                   qc_rule:edit     提交变更申请（原因必填）
 *   POST /qc/rule-change-requests/{id}/approve      qc_rule:publish  批准（意见必填；通过后自动发布）
 *   POST /qc/rule-change-requests/{id}/reject       qc_rule:publish  驳回（原因必填）
 *   POST /qc/rule-change-requests/{id}/withdraw     qc_rule:edit     撤回自己的待审申请
 *
 * 策略：approval.qc_rule_change.required 开启时，规则直接发布被后端拒绝（QC_RULE_APPROVAL_REQUIRED），
 * 必须走"提交申请 → 审批/驳回 → 获批后自动发布"；关闭时保持原有直接发布行为。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 申请状态（000026 状态机）。 */
export type RuleChangeStatus = 'pending' | 'approved' | 'rejected' | 'cancelled'

/** 状态枚举（与后端 000026 CHECK 约束一致）。 */
export const RULE_CHANGE_STATUSES: readonly RuleChangeStatus[] = [
  'pending',
  'approved',
  'rejected',
  'cancelled',
] as const

/** 规则变更申请（dto.RuleChangeRequestResponse）。 */
export interface RuleChangeRequest {
  request_id: number
  rule_version_id: number
  rule_code: string
  rule_name?: string
  rule_version?: string
  status: RuleChangeStatus | string
  reason: string
  submitted_by: string
  submitted_at: string
  reviewed_by?: string
  reviewed_at?: string
  review_comment?: string
  published_at?: string
  created_at: string
  updated_at: string
}

/** 提交申请请求体。 */
export interface RuleChangeSubmitPayload {
  rule_version_id: number
  reason: string
}

/** 列表查询条件。 */
export interface RuleChangeQuery {
  status?: string
  /** 规则编码（精确匹配）。 */
  rule_code?: string
  /** 关键字（规则编码/名称模糊匹配）。 */
  keyword?: string
  rule_version_id?: number
  /** all=租户内全部（默认）；mine=我的申请。 */
  scope?: 'all' | 'mine'
  page?: number
  page_size?: number
}

/** GET /api/v1/qc/rule-change-requests（需 qc_rule:view）。 */
export function listRuleChangeRequests(
  query: RuleChangeQuery = {},
): Promise<PageResult<RuleChangeRequest>> {
  return api.get<PageResult<RuleChangeRequest>>('/qc/rule-change-requests', { ...query })
}

/** GET /api/v1/qc/rule-change-requests/{request_id}（需 qc_rule:view）。 */
export function getRuleChangeRequest(requestId: number): Promise<RuleChangeRequest> {
  return api.get<RuleChangeRequest>(`/qc/rule-change-requests/${requestId}`)
}

/**
 * GET /api/v1/qc/rule-change-requests/latest（需 qc_rule:view）。
 *
 * 批量读取若干规则版本各自最新的一条申请（规则页展示审批状态用）。
 * 空列表直接返回空结果，避免无意义的空查询请求。
 */
export function latestRuleChangeRequests(
  ruleVersionIds: number[],
): Promise<{ items: RuleChangeRequest[] }> {
  const ids = (ruleVersionIds ?? []).filter(
    (id) => Number.isInteger(id) && id > 0,
  )
  if (ids.length === 0) {
    return Promise.resolve({ items: [] })
  }
  return api.get<{ items: RuleChangeRequest[] }>('/qc/rule-change-requests/latest', {
    rule_version_ids: ids.join(','),
  })
}

/** POST /api/v1/qc/rule-change-requests（需 qc_rule:edit；reason 必填）。 */
export function submitRuleChangeRequest(
  payload: RuleChangeSubmitPayload,
): Promise<RuleChangeRequest> {
  return api.post<RuleChangeRequest>('/qc/rule-change-requests', payload)
}

/** POST /api/v1/qc/rule-change-requests/{id}/approve（需 qc_rule:publish；comment 必填）。 */
export function approveRuleChangeRequest(
  requestId: number,
  comment: string,
): Promise<RuleChangeRequest> {
  return api.post<RuleChangeRequest>(`/qc/rule-change-requests/${requestId}/approve`, { comment })
}

/** POST /api/v1/qc/rule-change-requests/{id}/reject（需 qc_rule:publish；comment 必填）。 */
export function rejectRuleChangeRequest(
  requestId: number,
  comment: string,
): Promise<RuleChangeRequest> {
  return api.post<RuleChangeRequest>(`/qc/rule-change-requests/${requestId}/reject`, { comment })
}

/** POST /api/v1/qc/rule-change-requests/{id}/withdraw（需 qc_rule:edit；仅本人待审申请）。 */
export function withdrawRuleChangeRequest(requestId: number): Promise<RuleChangeRequest> {
  return api.post<RuleChangeRequest>(`/qc/rule-change-requests/${requestId}/withdraw`)
}
