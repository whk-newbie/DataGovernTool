/**
 * 质控配置"可新增"联调（打真实后端）：21 §二；参考实现 RPA_web_manage_template/qc_rules 经验。
 *
 * 链路：新建规则（业务别名 required → 规范类型 + 自动编号）→ 列表可见 → 编辑草稿 →
 * 新建规则组（字段级）→ 加成员 → 新建模板 → 复制模板 → 删除草稿收尾。
 *
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import {
  addRuleGroupMember,
  createRule,
  createRuleGroup,
  createTemplate,
  deleteRule,
  deleteRuleGroup,
  deleteTemplate,
  duplicateTemplate,
  listRuleGroups,
  listRules,
  listTemplates,
  updateRule,
} from '@/api/qcConfig'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false
let ruleID = 0
let groupID = 0
let templateID = 0

describe('质控配置可新增联调', () => {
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

  afterAll(async () => {
    if (reachable) {
      // 收尾：删除本轮创建的草稿（已发布的留档）。
      await deleteRule(ruleID).catch(() => undefined)
      await deleteRuleGroup(groupID).catch(() => undefined)
      await deleteTemplate(templateID).catch(() => undefined)
    }
    clearTokens()
  })

  it('新建规则：业务别名归一化 + 服务端生成编号', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    // 父必选（业务方口径：模板 ← 规则组 ← 规则）：先建模板与规则组。
    const template = await createTemplate({ template_name: `联调模板-${Date.now()}` })
    templateID = template.template_version_id
    const group = await createRuleGroup({
      group_name: `联调规则组-${Date.now()}`,
      template_version_id: templateID,
      target_asset_code: 'demo_asset',
      target_field_code: 'person_name',
    })
    groupID = group.rule_group_version_id
    expect(group.parent_template_version_id).toBe(templateID)
    expect(group.target_asset_code).toBe('demo_asset')

    const created = await createRule({
      rule_name: `联调规则-${Date.now()}`,
      rule_type: 'required', // 业务叫法
      rule_group_version_id: groupID,
      target_asset_code: 'demo_asset',
      target_field_code: 'person_name',
      rule_config: {},
      error_message_template: '姓名不能为空',
      category: '非空校验',
      score_deduction: 1,
    })
    ruleID = created.rule_version_id
    expect(created.rule_version_id).toBeGreaterThan(0)
    expect(created.status).toBe('draft')
    expect(created.rule_code).toMatch(/^R\d+$/) // 服务端生成 R0001 形态
    expect(created.rule_type).toBe('not_null') // required → not_null

    const listed = await listRules({ keyword: created.rule_code, page: 1, page_size: 10 })
    expect(
      (listed.items ?? []).some((item) => item.rule_version_id === created.rule_version_id),
    ).toBe(true)

    const edited = await updateRule(created.rule_version_id, {
      rule_name: `${created.rule_name}-改`,
      rule_type: 'regex',
      rule_config: { pattern: '^\\d{18}$', allow_empty: false },
      target_field_code: 'id_card_no',
    })
    expect(edited.rule_name.endsWith('-改')).toBe(true)
    expect(edited.rule_type).toBe('field_regex')
  })

  it('新建规则组（字段级）+ 加成员 + 新建/复制模板', async () => {
    if (!reachable || ruleID === 0) {
      return
    }
    // 规则在创建时已自动加入父组（连接表同步），这里直接校验列表里的成员数。
    const groups = await listRuleGroups({ page: 1, page_size: 50 })
    const row = (groups.items ?? []).find((item) => item.rule_group_version_id === groupID)
    expect(row).toBeTruthy()
    expect(Number(row?.rule_count ?? 0)).toBeGreaterThanOrEqual(1)
    await addRuleGroupMember(groupID, ruleID, 1).catch(() => undefined)

    expect(templateID).toBeGreaterThan(0)
    const copied = await duplicateTemplate(templateID, {})
    expect(copied.template_version_id).not.toBe(templateID)
    await deleteTemplate(copied.template_version_id)

    const templates = await listTemplates({ page: 1, page_size: 50 })
    expect((templates.items ?? []).some((item) => item.template_version_id === templateID)).toBe(
      true,
    )
  })

  it('非法输入被拒（不产生半成品数据）', async () => {
    if (!reachable) {
      return
    }
    const badType = await createRule({
      rule_name: 'bad',
      rule_type: 'not_a_type',
      rule_group_version_id: groupID,
      target_field_code: 'person_name',
      rule_config: {},
    }).then(
      () => 'ok',
      (error: { code?: string; message?: string }) => error.message ?? 'error',
    )
    expect(String(badType)).toContain('未知规则类型')

    const badLogic = await createRuleGroup({
      group_name: 'bad',
      logic_operator: 'XOR',
      template_version_id: templateID,
      target_asset_code: 'demo_asset',
      target_field_code: 'person_name',
    }).then(
      () => 'ok',
      (error: { message?: string }) => error.message ?? 'error',
    )
    expect(String(badLogic)).toContain('AND 或 OR')
  })
})
