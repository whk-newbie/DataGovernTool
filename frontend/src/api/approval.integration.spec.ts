/**
 * 导出审批联调（打真实后端）：覆盖 20 §4.2 状态机与权限语义。
 *
 * 链路：提交申请（含敏感级别声明）→ 我的申请列表命中 → 待审中心（scope=all）→
 *   批准（必填意见）→ 重复决策冲突 → 撤回路径 → 缺少敏感级别被拒。
 *
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import {
  approveExportApproval,
  cancelExportApproval,
  listExportApprovals,
  submitExportApproval,
} from '@/api/approval'
import { http } from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

describe('导出审批联调', () => {
  beforeAll(async () => {
    try {
      reachable = (await fetch(`${ROOT_BASE}/healthz`)).ok
    } catch {
      reachable = false
    }
    if (!reachable) {
      return
    }
    http.defaults.adapter = 'http'
    http.defaults.baseURL = API_BASE
    setActivePinia(createPinia())
    await useAuthStore().login('admin', 'Admin@12345')
  })

  afterAll(() => {
    clearTokens()
  })

  it('提交 → 我的申请 → 待审中心 → 批准 → 重复决策冲突（20 §4.2）', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const name = `联调质控结果导出-${Date.now()}`
    const created = await submitExportApproval({
      resource_type: 'qc_run',
      resource_name: name,
      scope: { qc_run_id: 1, fields: ['person_name'] },
      sensitive_levels: ['confidential'],
      mask_policy: 'mask_confidential',
      reason: '联调用例：监管报送',
    })
    expect(created.approval_id).toBeGreaterThan(0)
    expect(created.status).toBe('pending')
    expect(created.sensitive_levels).toContain('confidential')
    expect(new Date(created.expires_at).getTime()).toBeGreaterThan(Date.now())
    // 对象存储未接入：即使批准也没有产物可下载（界面据此提示）。
    expect(created.download_ready).toBe(false)

    // 我的申请：应能看到刚提交的记录且 requester 是自己。
    const mine = await listExportApprovals({ scope: 'mine', page: 1, page_size: 50 })
    const mineRow = (mine.items ?? []).find((item) => item.approval_id === created.approval_id)
    expect(mineRow?.requester).toBe('admin')

    // 待审中心（scope=all，需 export:approve；admin 具备）。
    const pending = await listExportApprovals({
      scope: 'all',
      status: 'pending',
      page: 1,
      page_size: 50,
    })
    expect((pending.items ?? []).some((item) => item.approval_id === created.approval_id)).toBe(
      true,
    )

    // 批准必须带意见。
    const missingComment = await approveExportApproval(created.approval_id, '').then(
      () => 'ok',
      (error: { code?: string }) => error.code ?? 'error',
    )
    expect(missingComment).not.toBe('ok')
    expect(missingComment).not.toBe('COMMON_INTERNAL')

    const approved = await approveExportApproval(
      created.approval_id,
      '联调用例：范围合规，同意导出',
    )
    expect(approved.status).toBe('approved')
    expect(approved.approver).toBe('admin')
    expect(approved.decided_at).toBeTruthy()

    // 重复决策 → 业务冲突（不是 500）。
    const repeated = await approveExportApproval(created.approval_id, '再批一次').then(
      () => 'ok',
      (error: { code?: string }) => error.code ?? 'error',
    )
    expect(repeated).toBe('COMMON_CONFLICT')
  })

  it('撤回与参数校验：缺少敏感级别被拒（20 §4.2/§4.1）', async () => {
    if (!reachable) {
      return
    }
    const created = await submitExportApproval({
      resource_type: 'task_log',
      sensitive_levels: ['public'],
      reason: '联调撤回用例',
    })
    const cancelled = await cancelExportApproval(created.approval_id)
    expect(cancelled.status).toBe('cancelled')

    // 再次撤回 → 冲突（只能撤回待审申请）。
    const again = await cancelExportApproval(created.approval_id).then(
      () => 'ok',
      (error: { code?: string }) => error.code ?? 'error',
    )
    expect(again).toBe('COMMON_CONFLICT')

    // 缺少敏感级别 → 业务校验失败（400/422 语义，不是 500）。
    const invalid = await submitExportApproval({
      resource_type: 'qc_run',
      sensitive_levels: [],
    }).then(
      () => 'ok',
      (error: { code?: string; message?: string }) => error.code ?? 'error',
    )
    expect(invalid).not.toBe('ok')
    expect(invalid).not.toBe('COMMON_INTERNAL')
  })
})
