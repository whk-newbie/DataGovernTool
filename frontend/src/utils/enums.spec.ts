/**
 * 枚举中文化完整性单测（用户反馈"下拉是英文"的防回归门禁）。
 *
 * 核心断言：`@/api/*` 里导出的每个枚举常量、以及后端实体的关键状态常量，
 * 都必须在 {@link ./enums} 里有中文名——**新增枚举忘了配中文，这里直接失败**，
 * 而不是等到业务人员在界面上看到英文。
 *
 * 同时覆盖"回退语义"：未登记的值显示原文而非空白（后端新增枚举时界面不丢项）。
 */
import { describe, expect, it } from 'vitest'

import { BATCH_STATUSES } from '@/api/batch'
import { RUN_STATUSES } from '@/api/monitor'
import { QC_ISSUE_STATUSES, QC_RUN_STATUSES, QC_SEVERITIES } from '@/api/qc'
import { RULE_SEVERITIES, RULE_STATUSES, RULE_TYPES } from '@/api/qcConfig'
import {
  BATCH_STATUS_LABELS,
  CONFLICT_LABELS,
  ENTITY_STATUS_LABELS,
  enumLabel,
  EXECUTION_MODE_LABELS,
  FIELD_CHECK_LABELS,
  HEALTH_STATUS_LABELS,
  IMPORT_STATUS_LABELS,
  ISSUE_STATUS_LABELS,
  JOB_STATUS_LABELS,
  LOG_LEVEL_LABELS,
  LOG_TASK_TYPE_LABELS,
  LOGIC_OPERATOR_LABELS,
  OBJECT_TYPE_LABELS,
  ORG_TYPE_LABELS,
  REMEDIATION_LABELS,
  RULE_CATEGORY_LABELS,
  RULE_STATUS_LABELS,
  RULE_TYPE_LABELS,
  RUN_STATUS_LABELS,
  SEVERITY_LABELS,
  STATUS_TAG_META,
  statusTagMeta,
  type EnumLabels,
} from '@/utils/enums'

/** 断言某枚举常量的每个取值都有中文名（值本身保持后端原文）。 */
function expectTranslated(labels: EnumLabels, values: readonly string[], name: string): void {
  const missing = values.filter((value) => !labels[value])
  expect(missing, `${name} 缺少中文名`).toEqual([])
  for (const value of values) {
    const label = enumLabel(labels, value)
    // 中文名不得等于原文（否则等于没翻译）
    expect(label, `${name}.${value} 未翻译`).not.toBe(value)
    expect(label).toMatch(/[\u4e00-\u9fa5]/)
  }
}

describe('枚举中文化完整性', () => {
  it('规则相关枚举全部有中文名', () => {
    expectTranslated(RULE_STATUS_LABELS, RULE_STATUSES, 'RULE_STATUS_LABELS')
    expectTranslated(RULE_TYPE_LABELS, RULE_TYPES, 'RULE_TYPE_LABELS')
    expectTranslated(SEVERITY_LABELS, RULE_SEVERITIES, 'SEVERITY_LABELS')
    expectTranslated(SEVERITY_LABELS, QC_SEVERITIES, 'SEVERITY_LABELS')
  })

  it('运行/批次/问题枚举全部有中文名', () => {
    expectTranslated(RUN_STATUS_LABELS, RUN_STATUSES, 'RUN_STATUS_LABELS')
    expectTranslated(RUN_STATUS_LABELS, QC_RUN_STATUSES, 'RUN_STATUS_LABELS')
    expectTranslated(BATCH_STATUS_LABELS, BATCH_STATUSES, 'BATCH_STATUS_LABELS')
    expectTranslated(ISSUE_STATUS_LABELS, QC_ISSUE_STATUSES, 'ISSUE_STATUS_LABELS')
  })

  it('批次状态与后端 entity.Batch* 常量一致（值集合，防止再出现 capturing 这类不存在的值）', () => {
    // 后端 internal/domain/entity/agent.go：BatchPending/BatchInProgress/BatchCaptureCompleted/BatchFailed
    // 加上迁移默认值 draft 与封存过程态 sealing/sealed。
    expect([...BATCH_STATUSES].sort()).toEqual(
      [
        'capture_completed',
        'draft',
        'failed',
        'in_progress',
        'pending',
        'sealing',
        'sealed',
      ].sort(),
    )
  })

  it('日志/导入/运行模式等其余映射表本身可用（键值均非空且为中文）', () => {
    for (const [name, labels] of Object.entries({
      LOG_LEVEL_LABELS,
      LOG_TASK_TYPE_LABELS,
      LOGIC_OPERATOR_LABELS,
      RULE_CATEGORY_LABELS,
      REMEDIATION_LABELS,
      ENTITY_STATUS_LABELS,
      JOB_STATUS_LABELS,
      FIELD_CHECK_LABELS,
      CONFLICT_LABELS,
      IMPORT_STATUS_LABELS,
      HEALTH_STATUS_LABELS,
      EXECUTION_MODE_LABELS,
      OBJECT_TYPE_LABELS,
      ORG_TYPE_LABELS,
    })) {
      const entries = Object.entries(labels)
      expect(entries.length, `${name} 为空表`).toBeGreaterThan(0)
      for (const [key, label] of entries) {
        expect(key.trim(), `${name} 存在空键`).not.toBe('')
        expect(label, `${name}.${key} 不是中文`).toMatch(/[\u4e00-\u9fa5]/)
      }
    }
  })
})

describe('enumLabel 回退语义', () => {
  it('未登记的值回退原文（不隐藏、不猜译）', () => {
    expect(enumLabel(RUN_STATUS_LABELS, 'brand_new_status')).toBe('brand_new_status')
  })

  it('空值/未定义显示占位符，可自定义', () => {
    expect(enumLabel(RUN_STATUS_LABELS, '')).toBe('—')
    expect(enumLabel(RUN_STATUS_LABELS, undefined)).toBe('—')
    expect(enumLabel(RUN_STATUS_LABELS, null, '-')).toBe('-')
  })

  it('前后空白不影响匹配', () => {
    expect(enumLabel(RUN_STATUS_LABELS, ' running ')).toBe('执行中')
  })
})

describe('状态标签覆盖（StatusTag 文案唯一来源）', () => {
  /** 后端实体状态常量（internal/domain/entity：agent.go 的任务/run/批次/Agent、qc.go 的作业）。 */
  const BACKEND_ENTITY_STATUSES = [
    // Agent（14 §4.8）
    'idle',
    'running',
    'draining',
    'offline',
    'error',
    // 任务队列（01 §3.9）
    'pending',
    'leased',
    'succeeded',
    'failed',
    'cancelled',
    // run（18 §6.1）
    'accepted',
    'completed',
    'rejected',
    // 批次（18 §3.2 + 迁移默认值 + 封存过程态）
    'draft',
    'in_progress',
    'capture_completed',
    'sealing',
    'sealed',
    // 后台作业（03 §7.1）
    'queued',
    'retry_wait',
    // 契约（06 §十一：submitted/draft/review/published/deprecated）
    'submitted',
    'review',
    'published',
    'deprecated',
    // 质控问题（02 §5.11）
    'open',
    'resolved',
    'waived',
    'remaining',
  ]

  it('后端实体的每个状态都有中文标签且不是原文', () => {
    const missing = BACKEND_ENTITY_STATUSES.filter((status) => !STATUS_TAG_META[status])
    expect(missing, '状态缺中文标签').toEqual([])
    for (const status of BACKEND_ENTITY_STATUSES) {
      const meta = statusTagMeta(status)
      expect(meta.label, `${status} 未翻译`).not.toBe(status)
      expect(meta.label).toMatch(/[\u4e00-\u9fa5]/)
      expect(['primary', 'success', 'warning', 'danger', 'info']).toContain(meta.type)
    }
  })

  it('API 枚举常量里的状态也都有标签', () => {
    for (const value of [
      ...RUN_STATUSES,
      ...QC_RUN_STATUSES,
      ...BATCH_STATUSES,
      ...QC_ISSUE_STATUSES,
    ]) {
      expect(STATUS_TAG_META[value], `状态 ${value} 缺标签`).toBeTruthy()
    }
  })

  it('未登记状态回退原文；给了兜底文案则用兜底（登记过的状态以字典为准）', () => {
    expect(statusTagMeta('brand_new_status').label).toBe('brand_new_status')
    expect(statusTagMeta('brand_new_status').type).toBe('info')
    expect(statusTagMeta('brand_new_status', '自定义文案').label).toBe('自定义文案')
    // 已登记状态不被兜底覆盖：StatusTag 的 label 属性是"显式覆盖"，在组件里单独生效
    expect(statusTagMeta('failed', '自定义文案').label).toBe('失败')
  })
})
