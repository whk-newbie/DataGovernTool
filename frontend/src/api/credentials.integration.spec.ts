/**
 * 目标系统凭证联调（打真实后端；20 §七、25 §3.6；迁移 000027）。
 *
 * 链路：引用可用性检查（明文被拒且不回显）→ 登记（只传引用）→ 列表/详情（版本 1）
 * → 轮换（版本 2、旧版本退役保留）→ 吊销（终态）→ 吊销后轮换被拒 → 确认响应不含明文字段。
 *
 * 权限：setting:manage 仅平台管理员（sysadmin）拥有；凭证按租户隔离，需先选目标租户（demo=1）。
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import {
  checkCredentialRef,
  createCredential,
  getCredential,
  listCredentials,
  revokeCredential,
  rotateCredential,
} from '@/api/credentials'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

describe('目标系统凭证联调', () => {
  beforeAll(async () => {
    try {
      reachable = (await fetch(`${ROOT_BASE}/healthz`)).ok
    } catch {
      reachable = false
    }
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    http.defaults.adapter = 'http'
    http.defaults.baseURL = API_BASE
    setActivePinia(createPinia())
    await useAuthStore().login('sysadmin', 'Platform@12345')
    // 凭证按租户隔离：平台管理员必须先选目标租户（演示租户 demo=1）。
    useTenantStore().setTarget(1, '演示租户')
  })

  afterAll(() => {
    clearTokens()
  })

  it('引用可用性检查只返回布尔/原因，不回显明文', async () => {
    if (!reachable) {
      return
    }
    const rawPlain = 'raw-pasted-password-should-not-echo'
    const invalid = await checkCredentialRef(rawPlain)
    expect(invalid.format_valid).toBe(false)
    expect(invalid.resolvable).toBe(false)
    expect(JSON.stringify(invalid)).not.toContain(rawPlain)

    // vault:// 已接入解析器：格式合法；是否可解析取决于后端是否配置了 Vault 连接，
    // 未配置时 reason 应给出可操作提示（且不含密钥值/回显整条引用之外的内容）。
    const vault = await checkCredentialRef('vault://secret/target#password')
    expect(vault.format_valid).toBe(true)
    expect(vault.prefix).toBe('vault')
    if (!vault.resolvable) {
      expect(vault.reason ?? '').not.toBe('')
      expect(vault.reason ?? '').not.toContain('尚未接入')
    }

    const malformedVault = await checkCredentialRef('vault://secret/target')
    expect(malformedVault.format_valid).toBe(false)
    expect(malformedVault.resolvable).toBe(false)
    expect(JSON.stringify(malformedVault)).not.toContain('尚未接入')

    const env = await checkCredentialRef('env:DGP_NOT_CONFIGURED_FOR_TEST')
    expect(env.format_valid).toBe(true)
    expect(env.resolvable).toBe(false)
  })

  it('登记 → 列表/详情 → 轮换 → 吊销（不可恢复）', async () => {
    if (!reachable) {
      return
    }
    const suffix = `${Date.now()}`
    const name = `fe_cred_${suffix}`
    const refV1 = `env:DGP_FE_CRED_V1_${suffix}`
    const refV2 = `env:DGP_FE_CRED_V2_${suffix}`

    // 登记：只传 secret 引用。
    const created = await createCredential({
      name,
      target_system: 'fe_test',
      description: '前端联调用例',
      secret_ref: refV1,
      next_rotation_at: null,
    })
    expect(created.current_version).toBe(1)
    expect(created.status).toBe('active')
    expect(created.secret_ref).toBe(refV1)
    // 响应不得包含明文字段（只应有引用）。
    expect(JSON.stringify(created)).not.toMatch(/secret_value|password|plaintext/i)

    // 列表：可按关键字检索到。
    const listed = await listCredentials({ keyword: name, page: 1, page_size: 20 })
    expect(listed.total).toBeGreaterThanOrEqual(1)
    expect((listed.items ?? []).some((item) => item.credential_id === created.credential_id)).toBe(
      true,
    )

    // 详情：版本历史 1 条且为 active。
    const before = await getCredential(created.credential_id)
    expect(before.versions).toHaveLength(1)
    expect(before.versions[0]?.version).toBe(1)
    expect(before.versions[0]?.status).toBe('active')

    // 轮换：版本推进到 2；旧版本退役保留。
    const rotated = await rotateCredential(created.credential_id, {
      secret_ref: refV2,
      reason: '联调轮换',
      next_rotation_at: null,
    })
    expect(rotated.current_version).toBe(2)
    expect(rotated.secret_ref).toBe(refV2)

    const afterRotate = await getCredential(created.credential_id)
    expect(afterRotate.versions).toHaveLength(2)
    const byVersion = new Map(afterRotate.versions.map((item) => [item.version, item]))
    expect(byVersion.get(1)?.status).toBe('retired')
    expect(byVersion.get(1)?.secret_ref).toBe(refV1)
    expect(byVersion.get(2)?.status).toBe('active')

    // 吊销：终态；版本历史仍保留。
    const revoked = await revokeCredential(created.credential_id, { reason: '联调吊销' })
    expect(revoked.status).toBe('revoked')
    expect(revoked.revoked_at).toBeTruthy()

    // 吊销不可恢复：再轮换被后端拒绝（409 CONFLICT）。
    await expect(
      rotateCredential(created.credential_id, {
        secret_ref: `env:DGP_FE_CRED_V3_${suffix}`,
        reason: '吊销后尝试轮换',
      }),
    ).rejects.toMatchObject({ code: 'COMMON_CONFLICT' })
  })
})
