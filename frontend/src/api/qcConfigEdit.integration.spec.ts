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
      await deleteTemplate(templateID).catch(() => undefined)
      await deleteRuleGroup(groupID).catch(() => undefined)
      await deleteRule(ruleID).catch(() => undefined)
    }
    clearTokens()
  })

  it('新建规则：业务别名归一化 + 服务端生成编号', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const created = await createRule({
      rule_name: `联调规则-${Date.now()}`,
      rule_type: 'required', // 业务叫法
      target_field_code: 'person_name',
      rule_config: { field: 'person_name' },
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
    expect((listed.items ?? []).some((item) => item.rule_version_id === created.rule_version_id)).toBe(true)

    const edited = await updateRule(created.rule_version_id, {
      rule_name: `${created.rule_name}-改`,
      rule_type: 'regex',
      rule_config: { pattern: '^\\d{18}$' },
    })
    expect(edited.rule_name.endsWith('-改')).toBe(true)
    expect(edited.rule_type).toBe('field_regex')
  })

  it('新建规则组（字段级）+ 加成员 + 新建/复制模板', async () => {
    if (!reachable || ruleID === 0) {
      return
    }
    const group = await createRuleGroup({
      group_name: `联调规则组-${Date.now()}`,
      logic_operator: 'or',
      target_field_code: 'person_name',
      group_score_deduction: 2,
    })
    groupID = group.rule_group_version_id
    expect(group.logic_operator).toBe('OR')
    expect(group.target_field_code).toBe('person_name')

    await addRuleGroupMember(groupID, ruleID, 1)
    const groups = await listRuleGroups({ keyword: group.group_code, page: 1, page_size: 10 })
    const row = (groups.items ?? []).find((item) => item.rule_group_version_id === groupID)
    expect(Number(row?.rule_count ?? 0)).toBeGreaterThanOrEqual(1)

    const template = await createTemplate({
      template_name: `联调模板-${Date.now()}`,
      category: '居民档案',
      description: '联调用例',
    })
    templateID = template.template_version_id
    expect(template.template_code).toMatch(/^T\d+$/)

    const copied = await duplicateTemplate(templateID, {})
    expect(copied.template_version_id).not.toBe(templateID)
    await deleteTemplate(copied.template_version_id)

    const templates = await listTemplates({ keyword: template.template_code, page: 1, page_size: 10 })
    expect((templates.items ?? []).some((item) => item.template_version_id === templateID)).toBe(true)
  })

  it('非法输入被拒（不产生半成品数据）', async () => {
    if (!reachable) {
      return
    }
    const badType = await createRule({
      rule_name: 'bad',
      rule_type: 'not_a_type',
      rule_config: { a: 1 },
    }).then(
      () => 'ok',
      (error: { code?: string; message?: string }) => error.message ?? 'error',
    )
    expect(String(badType)).toContain('规则类型非法')

    const badLogic = await createRuleGroup({ group_name: 'bad', logic_operator: 'XOR' }).then(
      () => 'ok',
      (error: { message?: string }) => error.message ?? 'error',
    )
    expect(String(badLogic)).toContain('AND 或 OR')
  })
})
