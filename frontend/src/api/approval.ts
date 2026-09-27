/**
 * 导出审批接口（20 §4.2 状态机、20 §4.3 产物与签名 URL）。
 *
 * 路由与权限（backend/internal/api/router/router.go）：
 *   GET  /export-approvals                   登录             我的申请；`?scope=all` 需 `export:approve`
 *   POST /export-approvals                   登录             提交申请
 *   GET  /export-approvals/{id}              登录             详情（非审批人仅限本人）
 *   POST /export-approvals/{id}/approve      export:approve   批准（必须填意见）
 *   POST /export-approvals/{id}/reject       export:approve   驳回（必须填原因）
 *   POST /export-approvals/{id}/cancel       登录             撤回自己的待审申请
 *
 * 设计要点：**审批不授予导出权限**——提交与决策都不会放宽数据范围，实际导出仍走各域导出接口；
 * 批准后应生成"服务端掩码强制"的产物与 5 分钟签名 URL（20 §4.3），当前对象存储未接入，
 * 故 `download_ready=false`，界面据此提示"待对象存储接入后可下载"。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 审批状态（20 §4.2）。 */
export type ApprovalStatus = 'pending' | 'approved' | 'rejected' | 'expired' | 'cancelled'

/** 导出审批记录（dto.ExportApprovalResponse）。 */
export interface ExportApproval {
  approval_id: number
  requester: string
  /** qc_run | task_log | rule_package | artifact | other */
  resource_type: string
  resource_id?: number
  resource_name?: string
  scope: Record<string, unknown>
  /** 涉及敏感级别（20 §4.1）。 */
  sensitive_levels: string[]
  mask_policy: string
  reason?: string
  status: ApprovalStatus | string
  approver?: string
  decision_comment?: string
  artifact_id?: number
  expires_at: string
  decided_at?: string
  created_at: string
  updated_at: string
  /** 产物是否已生成可下载（对象存储未接入时为 false）。 */
  download_ready: boolean
}

/** 提交申请请求体（dto.ExportApprovalRequest）。 */
export interface ExportApprovalRequest {
  resource_type: string
  resource_id?: number
  resource_name?: string
  scope?: Record<string, unknown>
  /** 必填：声明涉及敏感级别（无敏感列填 ["public"]）。 */
  sensitive_levels: string[]
  mask_policy?: string
  reason?: string
}

/** GET /api/v1/export-approvals（scope=all 需 export:approve）。 */
export function listExportApprovals(
  query: { status?: string; scope?: 'mine' | 'all'; page?: number; page_size?: number } = {},
): Promise<PageResult<ExportApproval>> {
  return api.get<PageResult<ExportApproval>>('/export-approvals', { ...query })
}

/** GET /api/v1/export-approvals/{approval_id}。 */
export function getExportApproval(approvalId: number): Promise<ExportApproval> {
  return api.get<ExportApproval>(`/export-approvals/${approvalId}`)
}

/** POST /api/v1/export-approvals。 */
export function submitExportApproval(payload: ExportApprovalRequest): Promise<ExportApproval> {
  return api.post<ExportApproval>('/export-approvals', payload)
}

/** POST /api/v1/export-approvals/{id}/approve（需 export:approve；comment 必填）。 */
export function approveExportApproval(
  approvalId: number,
  comment: string,
): Promise<ExportApproval> {
  return api.post<ExportApproval>(`/export-approvals/${approvalId}/approve`, { comment })
}

/** POST /api/v1/export-approvals/{id}/reject（需 export:approve；comment 必填）。 */
export function rejectExportApproval(approvalId: number, comment: string): Promise<ExportApproval> {
  return api.post<ExportApproval>(`/export-approvals/${approvalId}/reject`, { comment })
}

/** POST /api/v1/export-approvals/{id}/cancel（撤回自己的待审申请）。 */
export function cancelExportApproval(approvalId: number): Promise<ExportApproval> {
  return api.post<ExportApproval>(`/export-approvals/${approvalId}/cancel`)
}
