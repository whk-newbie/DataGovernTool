/**
 * 发布闸口展示逻辑（21 §3.1 逐项明细）——纯函数，便于单测。
 */
import type { PublishGateItem, PublishRuleReport } from '@/api/qcConfig'

/** 闸口结果的展示摘要。 */
export interface GateSummary {
  passed: boolean
  /** 失败项（未通过且非跳过）。 */
  failures: PublishGateItem[]
  /** 跳过项（如规则未被模板引用时的编译校验）。 */
  skipped: PublishGateItem[]
  /** 通过项数量。 */
  passedCount: number
}

/** 汇总闸口明细。 */
export function summarizeGate(report: PublishRuleReport | null | undefined): GateSummary {
  const items = report?.items ?? []
  const failures = items.filter((item) => !item.passed && !item.skipped)
  const skipped = items.filter((item) => item.skipped)
  const passedCount = items.filter((item) => item.passed && !item.skipped).length
  return {
    passed: Boolean(report?.passed) && failures.length === 0,
    failures,
    skipped,
    passedCount,
  }
}

/** 逐项展示文案（含跳过说明）。 */
export function describeGateItem(item: PublishGateItem): string {
  if (item.skipped) {
    return `${item.check}（已跳过${item.message ? `：${item.message}` : ''}）`
  }
  return item.passed ? item.check : `${item.check}：${item.message || '未通过'}`
}

/**
 * 判断某状态下的可用动作（与后端状态机一致，21 §2.2）。
 *
 * draft → 可编辑/可发布；published → 可废弃；deprecated → 无动作（reactivate 未实现）。
 */
export function availableActions(status: string): {
  canEdit: boolean
  canPublish: boolean
  canDeprecate: boolean
} {
  return {
    canEdit: status === 'draft',
    canPublish: status === 'draft',
    canDeprecate: status === 'published',
  }
}
