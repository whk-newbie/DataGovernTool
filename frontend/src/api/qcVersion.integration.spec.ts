/**
 * 规则版本写路径端到端联调（打真实后端，21 §二/§三）。
 *
 * 全链路：导出包 → 导入落草稿 → 保存草稿（改名/改分）→ 发布闸口通过 → 变更历史留痕
 * → 重复发布被闸口拒绝（409 + details 明细）→ 废弃（原因必填）→ 变更历史完整。
 *
 * 注意：用例会写入真实数据（草稿规则与其变更历史），使用唯一编码避免相互干扰。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import {
  deprecateRule,
  gateReportFromError,
  listObjectChanges,
  listRules,
  listRuleVersionsByCode,
  publishRule,
  saveRuleDraft,
} from '@/api/qcConfig'
import { applyImport, exportPackage, previewImport } from '@/api/qcPackage'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'
import { summarizeGate } from '@/views/Qc/gate'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

describe('规则版本写路径联调', () => {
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

  it('导入草稿 → 保存 → 发布 → 变更历史 → 重复发布拒绝 → 废弃', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    // 1) 造草稿：导出当前已发布包并重新导入（生成新的 draft 规则）。
    const exported = await exportPackage({ include_dicts: false })
    const preview = await previewImport(exported.content, { strictFieldCheck: false })
    await applyImport(preview.import_batch_id, exported.content, {
      previewToken: preview.preview_token as string,
    })

    const drafts = await listRules({ status: 'draft', page: 1, page_size: 5 })
    const draft = drafts.items.find((item) => item.status === 'draft')
    expect(draft).toBeTruthy()
    if (!draft) {
      return
    }

    // 2) 保存草稿：改名 + 改扣分（仅 draft 可编辑）。
    const saved = await saveRuleDraft(draft.rule_version_id, {
      rule_name: `${draft.rule_name}·E2E`,
      rule_type: draft.rule_type,
      target_field_code: draft.target_field_code,
      severity: 'warning',
      category: draft.category,
      score_deduction: 1.5,
      remediation_strategy: draft.remediation_strategy,
      error_message_template: draft.error_message_template,
      rule_config: { ...(draft.rule_config ?? {}), sql_template: draft.sql_template ?? '' },
    })
    expect(saved.rule_name).toContain('E2E')
    expect(saved.severity).toBe('warning')
    expect(saved.score_deduction).toBe(1.5)

    // 3) 发布：闸口通过（草稿 + 字段合法 + 核验清位）。
    const report = await publishRule(saved.rule_version_id, 'E2E 发布')
    expect(report.passed).toBe(true)
    expect(summarizeGate(report).passed).toBe(true)
    expect(report.version?.status).toBe('published')

    // 4) 变更历史：save_draft 与 publish 都要留痕，且带字段级 diff。
    const changes = await listObjectChanges({
      obj_type: 'qc_rule',
      obj_code: saved.rule_code,
      page: 1,
      page_size: 10,
    })
    const actions = (changes.items ?? []).map((item) => item.action)
    expect(actions).toContain('qc_rule.save_draft')
    expect(actions).toContain('qc_rule.publish')
    const saveChange = (changes.items ?? []).find((item) => item.action === 'qc_rule.save_draft')
    expect(Array.isArray(saveChange?.diff)).toBe(true)
    expect((saveChange?.diff ?? []).length).toBeGreaterThan(0)

    // 5) 重复发布：闸口以 409 + details 明细拒绝（前端据此渲染失败清单）。
    const repeatError = await publishRule(saved.rule_version_id, '重复发布').then(
      () => null,
      (error: { status?: number; details?: unknown }) => error,
    )
    expect(repeatError?.status).toBe(409)
    const gate = gateReportFromError(repeatError?.details)
    expect(gate).toBeTruthy()
    expect(summarizeGate(gate).passed).toBe(false)
    expect(summarizeGate(gate).failures.length).toBeGreaterThan(0)

    // 6) 废弃：原因必填；成功后状态迁移且版本历史可见。
    const noReason = await deprecateRule(saved.rule_version_id, '').then(
      () => 'ok',
      (error: { status?: number }) => error.status,
    )
    expect([400, 422]).toContain(noReason)

    const deprecated = await deprecateRule(saved.rule_version_id, 'E2E 废弃')
    expect(deprecated.status).toBe('deprecated')
    const versions = await listRuleVersionsByCode(saved.rule_code)
    expect((versions.items ?? []).some((item) => item.status === 'deprecated')).toBe(true)
  })
})
