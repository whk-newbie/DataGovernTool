/**
 * 审计检索纯逻辑单测（动作中文化、敏感读取口径、变更摘要）。
 *
 * 重点：动作回退链不能"猜错"（宁可显示英文原文），敏感数据读取口径必须与 20 §4.2 一致
 * （`data.read*` + `artifact.download`）——这是"谁查过敏感数据"这一合规问询的唯一入口。
 */
import { describe, expect, it } from 'vitest'

import type { AuditLog, ObjectChange } from '@/api/audit'
import {
  AUDIT_PRESETS,
  actionResultLabel,
  actionResultType,
  auditActionLabel,
  auditSummary,
  diffChangeCount,
  isImportSourced,
  isSensitiveRead,
  objectChangeSummary,
  objectTypeLabel,
} from '@/views/System/audit'

/** 构造审计记录。 */
function log(overrides: Partial<AuditLog> = {}): AuditLog {
  return {
    id: 1,
    username: 'admin',
    action: 'auth.login',
    created_at: '2026-09-27T10:00:00Z',
    ...overrides,
  }
}

/** 构造对象变更记录。 */
function change(overrides: Partial<ObjectChange> = {}): ObjectChange {
  return {
    id: 1,
    username: 'admin',
    obj_type: 'qc_rule',
    obj_code: 'R_001',
    action: 'qc_rule.publish',
    action_result: 'success',
    created_at: '2026-09-27T10:00:00Z',
    ...overrides,
  }
}

describe('auditActionLabel', () => {
  it('已登记动作显示中文名', () => {
    expect(auditActionLabel('auth.login')).toBe('登录')
    expect(auditActionLabel('qc.run.execute')).toBe('执行质控')
    expect(auditActionLabel('artifact.download')).toBe('下载文件')
    expect(auditActionLabel('credential.use')).toBe('Agent 取用目标系统凭证')
    expect(auditActionLabel('credential.rotate')).toBe('轮换凭证引用')
    expect(auditActionLabel('agent.workflow.register')).toBe('注册 Agent 工作流')
  })

  it('未登记动作按域前缀回退，且保留原文便于排障', () => {
    expect(auditActionLabel('qc.something.new')).toBe('质控·qc.something.new')
    expect(auditActionLabel('unknown.domain.act')).toBe('unknown.domain.act')
  })

  it('空值显示占位符', () => {
    expect(auditActionLabel('')).toBe('—')
    expect(auditActionLabel(null)).toBe('—')
  })
})

describe('敏感数据读取口径',() =>  {
  it('data.read 系列与文件下载属于读取审计面', () => {
    expect(isSensitiveRead('data.read')).toBe(true)
    expect(isSensitiveRead('data.read.person_name')).toBe(true)
    expect(isSensitiveRead('artifact.download')).toBe(true)
  })

  it('其它动作不属于（避免误报合规问询结果）', () => {
    expect(isSensitiveRead('auth.login')).toBe(false)
    expect(isSensitiveRead('qc.run.execute')).toBe(false)
    expect(isSensitiveRead('data.export')).toBe(false)
    expect(isSensitiveRead('')).toBe(false)
  })

  it('快捷筛选预设里敏感读取使用前缀通配（后端按 LIKE 前缀匹配）', () => {
    const preset = AUDIT_PRESETS.find((item) => item.label === '敏感数据读取')
    expect(preset?.action).toBe('data.read*')
    // 所有前缀型预设都以 * 结尾，后端依此走前缀匹配
    for (const item of AUDIT_PRESETS) {
      if (item.action.includes('*')) {
        expect(item.action.endsWith('*')).toBe(true)
      }
    }
  })
})

describe('结果与摘要展示', () => {
  it('结果色板与文案', () => {
    expect(actionResultType('success')).toBe('success')
    expect(actionResultType('failure')).toBe('danger')
    expect(actionResultType('')).toBe('info')
    expect(actionResultLabel('success')).toBe('成功')
    expect(actionResultLabel('failure')).toBe('失败')
    expect(actionResultLabel(undefined)).toBe('—')
  })

  it('审计摘要拼接对象/请求/耗时', () => {
    const text = auditSummary(
      log({
        action: 'qc.run.execute',
        resource_type: 'qc_run',
        resource_name: 'QC-1',
        request_method: 'POST',
        request_path: '/api/v1/qc/runs',
        response_status: 200,
        execution_time_ms: 42,
      }),
    )
    expect(text).toContain('QC-1')
    expect(text).toContain('POST /api/v1/qc/runs')
    expect(text).toContain('HTTP 200')
    expect(text).toContain('42ms')
  })

  it('无附加信息时摘要为空串（界面显示 —）', () => {
    expect(auditSummary(log())).toBe('')
  })

  it('对象类型中文化（未知回退原文）', () => {
    expect(objectTypeLabel('qc_rule')).toBe('质控规则')
    expect(objectTypeLabel('data_contract')).toBe('数据契约')
    expect(objectTypeLabel('unknown_type')).toBe('unknown_type')
  })
})

describe('对象变更摘要与来源', () => {
  it('统计真实发生变化的字段数（before === after 不计）', () => {
    const diff = [
      { field: 'rule_name', before: 'A', after: 'B' },
      { field: 'status', before: 'draft', after: 'draft' },
      { field: 'severity', before: null, after: 'error' },
    ]
    expect(diffChangeCount(diff)).toBe(2)
    expect(diffChangeCount(null)).toBe(0)
    expect(diffChangeCount('not-an-array')).toBe(0)
  })

 it('导入来源可反查批次',() =>  {
    expect(isImportSourced(change({ source: 'import' }))).toBe(true)
    expect(isImportSourced(change({ import_batch_id: 42 }))).toBe(true)
    expect(isImportSourced(change())).toBe(false)
  })

  it('变更摘要包含字段数/来源/批次/原因', () => {
    const text = objectChangeSummary(
      change({
        source: 'import',
        import_batch_id: 7,
        change_reason: '规则包导入',
        diff: [{ field: 'rule_name', before: 'A', after: 'B' }],
      }),
    )
    expect(text).toContain('字段变更 1 项')
    expect(text).toContain('来源 规则包导入')
    expect(text).toContain('导入批次 #7')
    expect(text).toContain('规则包导入')
  })

  it('无差异时给出明确文案', () => {
    expect(objectChangeSummary(change())).toContain('无字段级差异')
  })
})
