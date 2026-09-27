/**
 * 导出审批中心纯逻辑单测（状态机、动作可用性、时限提示、敏感级别与请求组装）。
 *
 * 重点：① 需要审批的判定必须与后端口径一致（机密/绝密触发审批，公开/内部不触发）；
 *      ② 动作可用性错了会让用户在界面上点到后端必然拒绝的按钮。
 */
import { describe, expect, it } from 'vitest'

import type { ExportApproval } from '@/api/approval'
import {
  approvalActions,
  approvalStatusLabel,
  approvalStatusType,
  buildApprovalRequest,
  expiryText,
  exportResourceLabel,
  hoursLeft,
  maskPolicyLabel,
  requiresApproval,
  RESOURCE_PRESETS,
  sensitiveLevelsText,
} from '@/views/Approval/inbox'

/** 构造审批记录。 */
function approval(overrides: Partial<ExportApproval> = {}): ExportApproval {
  return {
    approval_id: 1,
    requester: 'admin',
    resource_type: 'qc_run',
    scope: {},
    sensitive_levels: ['confidential'],
    mask_policy: 'mask_confidential',
    status: 'pending',
    expires_at: new Date(Date.now() + 48 * 3_600_000).toISOString(),
    created_at: '2026-09-27T10:00:00Z',
    updated_at: '2026-09-27T10:00:00Z',
    download_ready: false,
    ...overrides,
  }
}

describe('状态与文案', () => {
  it('状态中文名与色板（未知回退原文）', () => {
    expect(approvalStatusLabel('pending')).toBe('待审批')
    expect(approvalStatusLabel('approved')).toBe('已批准')
    expect(approvalStatusLabel('brand_new')).toBe('brand_new')
    expect(approvalStatusLabel('')).toBe('未知')
    expect(approvalStatusType('pending')).toBe('warning')
    expect(approvalStatusType('approved')).toBe('success')
    expect(approvalStatusType('rejected')).toBe('danger')
    expect(approvalStatusType('expired')).toBe('info')
  })

  it('对象类型/敏感级别/掩码策略文案', () => {
    expect(exportResourceLabel('qc_run')).toBe('质控结果')
    expect(exportResourceLabel('unknown')).toBe('unknown')
    expect(sensitiveLevelsText(['confidential', 'secret'])).toBe('机密、绝密')
    expect(sensitiveLevelsText([])).toBe('未声明')
    expect(maskPolicyLabel('mask_all')).toBe('全部掩码')
  })
})

describe('是否需要审批（20 §4.2）', () => {
  it('机密/绝密触发审批，公开/内部不触发', () => {
    expect(requiresApproval(['confidential'])).toBe(true)
    expect(requiresApproval(['secret'])).toBe(true)
    expect(requiresApproval([' SECRET '])).toBe(true)
    expect(requiresApproval(['public', 'internal'])).toBe(false)
    expect(requiresApproval([])).toBe(false)
    expect(requiresApproval(null)).toBe(false)
  })
})

describe('时限提示（72h）', () => {
  it('待审显示剩余小时，已决策显示决策时间', () => {
    const pending = expiryText(
      approval({ expires_at: new Date(Date.now() + 72 * 3_600_000).toISOString() }),
    )
    expect(pending).toContain('小时内需完成审批')

    const decided = expiryText(approval({ status: 'approved', decided_at: '2026-09-27T12:34:56Z' }))
    expect(decided).toContain('2026-09-27 12:34:56')

    expect(expiryText(null)).toBe('—')
  })

  it('超期在文案中明示（后端阅读时会置为过期）', () => {
    const expired = expiryText(
      approval({ expires_at: new Date(Date.now() - 2 * 3_600_000).toISOString() }),
    )
    expect(expired).toContain('已超期')
  })

  it('剩余小时计算容错', () => {
    expect(hoursLeft('')).toBeNull()
    expect(hoursLeft('not-a-date')).toBeNull()
    expect(hoursLeft(new Date(Date.now() + 3_600_000).toISOString())).toBeGreaterThanOrEqual(0)
  })
})

describe('动作可用性', () => {
  it('有审批权限且待审时可批准/驳回', () => {
    const actions = approvalActions(approval(), 'someone-else', true)
    expect(actions.canApprove).toBe(true)
    expect(actions.canReject).toBe(true)
    expect(actions.canCancel).toBe(false) // 不是自己的申请
  })

  it('无审批权限时不能批准/驳回；申请人本人只能撤回', () => {
    const actions = approvalActions(approval(), 'admin', false)
    expect(actions.canApprove).toBe(false)
    expect(actions.canReject).toBe(false)
    expect(actions.canCancel).toBe(true)
  })

  it('已决策的记录不可再操作；只有批准且产物就绪才可下载', () => {
    expect(approvalActions(approval({ status: 'approved' }), 'admin', true).canApprove).toBe(false)
    expect(approvalActions(approval({ status: 'expired' }), 'admin', true).canCancel).toBe(false)
    expect(approvalActions(approval({ status: 'approved' }), 'admin', true).canDownload).toBe(false)
    expect(
      approvalActions(approval({ status: 'approved', download_ready: true }), 'admin', true)
        .canDownload,
    ).toBe(true)
  })
})

describe('提交申请载荷组装', () => {
  it('合法输入生成载荷（含敏感级别与掩码策略）', () => {
    const built = buildApprovalRequest({
      resourceType: 'qc_run',
      resourceId: 12,
      resourceName: '质控结果导出',
      scopeText: '{"qc_run_id": 12}',
      levels: ['confidential'],
      maskPolicy: 'mask_confidential',
      reason: '监管报送',
    })
    if ('error' in built) {
      throw new Error(built.error)
    }
    expect(built.payload.resource_type).toBe('qc_run')
    expect(built.payload.resource_id).toBe(12)
    expect(built.payload.scope).toEqual({ qc_run_id: 12 })
    expect(built.payload.sensitive_levels).toEqual(['confidential'])
  })

  it('缺少敏感级别必须被拦（后端同样必填）', () => {
    expect(buildApprovalRequest({ resourceType: 'qc_run', levels: [] })).toEqual({
      error: '请声明涉及的敏感级别（无敏感列也需选择「公开」）',
    })
  })

  it('对象类型必填、范围必须为 JSON 对象', () => {
    expect(buildApprovalRequest({ resourceType: '  ', levels: ['public'] })).toEqual({
      error: '请选择导出对象类型',
    })
    const badScope = buildApprovalRequest({
      resourceType: 'qc_run',
      levels: ['public'],
      scopeText: '[1,2]',
    })
    expect('error' in badScope && badScope.error).toContain('JSON 对象')
    const brokenJSON = buildApprovalRequest({
      resourceType: 'qc_run',
      levels: ['public'],
      scopeText: '{oops',
    })
    expect('error' in brokenJSON && brokenJSON.error).toContain('JSON 解析失败')
  })

  it('资源类型预设覆盖设计与后端认可的取值', () => {
    const values = RESOURCE_PRESETS.map((item) => item.value)
    for (const expected of ['', 'qc_run', 'task_log', 'rule_package', 'artifact']) {
      expect(values).toContain(expected)
    }
  })
})
