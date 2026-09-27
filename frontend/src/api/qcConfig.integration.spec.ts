/**
 * 规则配置读取与变更历史联调（打真实后端）。
 *
 * 覆盖：规则列表（含状态统计）→ 规则详情 → 按编码的版本历史 → 变更历史
 * （object_change_logs：action + 字段级 diff + 导入批次关联）。
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import {
  listObjectChanges,
  listRuleGroupMembers,
  listRuleGroups,
  listRules,
  listRuleVersionsByCode,
  listTemplates,
} from '@/api/qcConfig'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'
import { hasMeaningfulChange, normalizeDiff } from '@/utils/diff'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

describe('规则配置读取与变更历史联调', () => {
  afterAll(() => {
    clearTokens()
  })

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

  it('规则列表 → 详情 → 版本历史', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const rules = await listRules({ page: 1, page_size: 5 })
    expect(rules.total).toBeGreaterThan(0)
    expect(rules.status_stats).toBeTruthy()
    const first = rules.items[0]
    expect(first?.rule_code).toBeTruthy()
    expect(first?.rule_version_id).toBeGreaterThan(0)

    const versions = await listRuleVersionsByCode(first.rule_code)
    expect(versions.total).toBeGreaterThan(0)
    // 同一编码：版本历史里每条的 rule_code 必须一致（详情页按编码聚合的前提）。
    for (const version of versions.items ?? []) {
      expect(version.rule_code).toBe(first.rule_code)
    }
  })

  it('模板列表带绑定规则数与资产', async () => {
    if (!reachable) {
      return
    }
    const templates = await listTemplates({ page: 1, page_size: 5 })
    expect(templates.total).toBeGreaterThan(0)
    const template = templates.items[0]
    expect(typeof template?.rule_count).toBe('number')
    expect(Array.isArray(template?.asset_codes)).toBe(true)
  })

  it('变更历史含字段级 diff 与导入批次关联', async () => {
    if (!reachable) {
      return
    }
    const changes = await listObjectChanges({ obj_type: 'qc_rule', page: 1, page_size: 10 })
    expect(changes.total).toBeGreaterThan(0)
    const items = changes.items ?? []
    // ① 时间线里必须存在带字段级 diff 的变更。
    const withDiff = items.find((item) => hasMeaningfulChange(normalizeDiff(item.diff)))
    expect(withDiff).toBeTruthy()
    if (!withDiff) {
      return
    }
    expect(withDiff.obj_type).toBe('qc_rule')
    expect(withDiff.action).toContain('qc_rule')
    // ② 快照与批次关联按"导入草稿"这一条验证：不依赖列表首条是哪种 action
    //（11 §4.5 要求逐条带 after_snapshot，12 §11.1 要求导入变更带批次号）。
    const importEntry = items.find((item) => item.action.includes('import'))
    expect(importEntry).toBeTruthy()
    if (importEntry) {
      expect(importEntry.after_snapshot).toBeTruthy()
      expect(importEntry.import_batch_id).toBeGreaterThan(0)
    }
    // 变更历史里出现的规则编码，应能查到版本历史（详情页联动前提）。
    const versions = await listRuleVersionsByCode(withDiff.obj_code)
    expect(versions.total).toBeGreaterThan(0)
  })

  it('规则组列表与成员读取（无数据时仅校验响应形状）', async () => {
    if (!reachable) {
      return
    }
    const groups = await listRuleGroups({ page: 1, page_size: 10 })
    expect(Array.isArray(groups.items)).toBe(true)
    expect(typeof groups.total).toBe('number')
    const group = groups.items?.[0]
    if (!group) {
      console.warn('跳过成员断言：环境中暂无规则组（规则组随规则包导入落库）')
      return
    }
    expect(group.group_code).toBeTruthy()
    expect(group.rule_count).toBeGreaterThanOrEqual(group.enabled_rule_count)

    const members = await listRuleGroupMembers(group.rule_group_version_id)
    expect(Array.isArray(members.items)).toBe(true)
    expect(members.total).toBe(group.rule_count)
  })
})
