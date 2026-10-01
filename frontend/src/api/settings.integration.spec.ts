/**
 * 平台配置联调（打真实后端）：覆盖 19 §二 setting:manage 与 20 §4.2/§4.3 策略化行为。
 *
 * 链路：读配置项 → 关闭导出审批 → 提交导出申请**直接通过**（审批人 policy:auto）→
 *   关闭脱敏 → mask_policy 被强制为 none → 恢复配置（避免影响其它用例）。
 *
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { submitExportApproval } from '@/api/approval'
import { http } from '@/api/client'
import { getPolicies, listSettings, updateSettings } from '@/api/settings'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'

/** 切换登录账号（平台管理员配置策略 / 租户管理员提交导出申请）。 */
async function loginAs(username: string, password: string): Promise<void> {
  clearTokens()
  await useAuthStore().login(username, password)
}
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')
const EXPORT_KEY = 'approval.export.required'
const MASK_KEY = 'masking.export.enabled'

let reachable = false

describe('平台配置联调', () => {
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
    // 平台配置是 **平台管理员**（sysadmin）专属：tenant_admin 在设计上不含 setting:manage（19 §二）；
    // 而导出申请是**租户业务动作**（平台管理员无租户上下文，提交会被拒），故用例内按需要切换账号。
    await loginAs('sysadmin', 'Platform@12345')
  })

  afterAll(async () => {
    if (reachable) {
      // 收尾：恢复默认策略（否则影响其它联调用例的预期）；恢复动作同样需要平台管理员。
      try {
        await loginAs('sysadmin', 'Platform@12345')
        await updateSettings({ [EXPORT_KEY]: true, [MASK_KEY]: true })
      } catch {
        // 忽略收尾错误：下次运行前会重新设定
      }
    }
    clearTokens()
  })

  it('读取配置项与策略快照（含元数据与来源）', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const settings = await listSettings()
    const keys = (settings.items ?? []).map((item) => item.setting_key)
    expect(keys).toContain(EXPORT_KEY)
    expect(keys).toContain(MASK_KEY)
    const masking = (settings.items ?? []).find((item) => item.setting_key === MASK_KEY)
    expect(masking?.value_type).toBe('bool')
    expect(masking?.category).toBe('masking')

    const policies = await getPolicies()
    expect(policies.source).toBe('db')
    expect(typeof policies.approval_export_required).toBe('boolean')
    expect(typeof policies.masking_export_enabled).toBe('boolean')
  })

  it('关闭导出审批 → 提交即通过；关闭脱敏 → mask_policy=none', async () => {
    if (!reachable) {
      return
    }
    await updateSettings({ [EXPORT_KEY]: false, [MASK_KEY]: false })

    // 策略是平台级：切回租户管理员验证"平台管理员关掉审批后，租户侧提交直接通过"。
    await loginAs('admin', 'Admin@12345')
    const policies = await getPolicies()
    expect(policies.approval_export_required).toBe(false)
    expect(policies.masking_export_enabled).toBe(false)

    const created = await submitExportApproval({
      resource_type: 'qc_run',
      resource_name: `联调策略免审批-${Date.now()}`,
      sensitive_levels: ['secret'],
      mask_policy: 'mask_all', // 提交方选择应被服务端忽略（脱敏已关闭）
      reason: '联调用例：策略免审批',
    })
    expect(created.status).toBe('approved')
    expect(created.approver).toBe('policy:auto')
    expect(created.mask_policy).toBe('none')
    expect(created.decided_at).toBeTruthy()

    // 恢复后提交应回到 pending（策略确实生效，而不是永久放开）。
    await loginAs('sysadmin', 'Platform@12345')
    await updateSettings({ [EXPORT_KEY]: true, [MASK_KEY]: true })
    await loginAs('admin', 'Admin@12345')
    const pending = await submitExportApproval({
      resource_type: 'qc_run',
      sensitive_levels: ['confidential'],
      reason: '联调用例：恢复需审批',
    })
    expect(pending.status).toBe('pending')
    expect(pending.mask_policy).toBe('mask_confidential')
  })

  it('非法配置被拒（未知键与非法枚举都不会静默生效）', async () => {
    if (!reachable) {
      return
    }
    // 上个用例结束时已切回租户管理员；配置写操作需要平台管理员。
    await loginAs('sysadmin', 'Platform@12345')
    const unknown = await updateSettings({ 'approval.unknown.key': true }).then(
      () => 'ok',
      (error: { code?: string }) => error.code ?? 'error',
    )
    expect(unknown).not.toBe('ok')
    expect(unknown).not.toBe('COMMON_INTERNAL')

    const badEnum = await updateSettings({
      'masking.export.default_policy': 'mask_everything',
    }).then(
      () => 'ok',
      (error: { code?: string; message?: string }) => error.message ?? 'error',
    )
    expect(String(badEnum)).toContain('可选')
  })
})
