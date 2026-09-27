/**
 * 回填管理页纯逻辑（状态机、可回填字段推导、校验摘要、提交载荷）——便于单测。
 *
 * 权威来源：03 §6（补救批次/项、stale 检测、复检结算）与 `internal/domain/fill/rules.go`
 * （状态机 pending → validated → queued → filling → succeeded，另有 failed/stale）。
 */
import { enumLabel, type EnumLabels } from '@/utils/enums'

import type { RemediationItem, ValidationIssue } from '@/api/fill'

/** 补救项/批次状态中文名（fill/rules.go）。 */
export const FILL_STATUS_LABELS: EnumLabels = {
  pending: '待填写',
  validated: '校验通过',
  queued: '排队中',
  filling: '回填中',
  succeeded: '已回填',
  failed: '回填失败',
  stale: '源数据已变化',
}

/** 校验问题类型中文名（fill/rules.go ValidationIssue.kind）。 */
export const VALIDATION_KIND_LABELS: EnumLabels = {
  unknown_field: '契约外字段',
  readonly: '只读字段',
  required: '必填缺失',
  type_mismatch: '类型不匹配',
  too_long: '超长',
  invalid_value: '取值非法',
}

/** 状态中文名（未知回退原文，不隐藏）。 */
export function fillStatusLabel(status: string | null | undefined): string {
  return enumLabel(FILL_STATUS_LABELS, status, '未知')
}

/** 校验问题类型中文名。 */
export function validationKindLabel(kind: string | null | undefined): string {
  return enumLabel(VALIDATION_KIND_LABELS, kind, '校验失败')
}

/** 状态标签色板（与 StatusTag 关注点一致，但回填有专属语义）。 */
export function fillStatusType(
  status: string | null | undefined,
): 'primary' | 'success' | 'warning' | 'danger' | 'info' {
  switch ((status ?? '').trim()) {
    case 'validated':
      return 'primary'
    case 'succeeded':
      return 'success'
    case 'queued':
    case 'filling':
      return 'warning'
    case 'failed':
    case 'stale':
      return 'danger'
    default:
      return 'info'
  }
}

/**
 * 推导某补救项**可回填的字段**。
 *
 * 口径（03 §6.3）：原始值快照的键就是该行的字段集合；`readonly` 字段由后端校验拒绝，
 * 前端把原始值里已存在且非只读的字段列出来，供操作员填写。
 * 注意：这里只做界面引导，**不替代**后端契约校验（后端仍会拒绝契约外字段与只读字段）。
 */
export function fillableFields(item: RemediationItem): string[] {
  const original = item.original_values ?? {}
  const keys = Object.keys(original)
  if (keys.length > 0) {
    return keys.sort()
  }
  // 没有原始值快照时（异常数据），退化为已提交回填值的键，保证界面仍可编辑。
  return Object.keys(item.fill_values ?? {}).sort()
}

/** 单条回填值的草稿（item_id → 字段值）。 */
export type FillDraft = Record<number, Record<string, string>>

/**
 * 用当前批次项初始化草稿：已有回填值优先，其次原始值（便于"改一个字段"而不是整行重填）。
 */
export function buildDraft(items: RemediationItem[] | null | undefined): FillDraft {
  const draft: FillDraft = {}
  for (const item of items ?? []) {
    const values: Record<string, string> = {}
    const original = item.original_values ?? {}
    for (const field of fillableFields(item)) {
      const filled = item.fill_values?.[field]
      const origin = original[field]
      const value = filled !== undefined && filled !== null ? filled : origin
      values[field] = value === undefined || value === null ? '' : String(value)
    }
    draft[item.remediation_item_id] = values
  }
  return draft
}

/**
 * 组装提交载荷：只提交"有变化或尚未校验通过"的项，避免无意义覆盖与重复校验。
 *
 * 空字符串按"不修改该字段"处理（不提交该键）——否则会把可空字段误清空。
 */
export function buildSubmitPayload(
  items: RemediationItem[] | null | undefined,
  draft: FillDraft,
): Array<{ item_id: number; fill_values: Record<string, unknown> }> {
  const payload: Array<{ item_id: number; fill_values: Record<string, unknown> }> = []
  for (const item of items ?? []) {
    if (item.status === 'succeeded' || item.status === 'filling' || item.status === 'queued') {
      continue // 已回填/执行中的项不再重复提交
    }
    const values = draft[item.remediation_item_id] ?? {}
    const changed: Record<string, unknown> = {}
    for (const [field, value] of Object.entries(values)) {
      const trimmed = value.trim()
      if (trimmed === '') {
        continue
      }
      const origin = item.fill_values?.[field] ?? item.original_values?.[field]
      if (origin !== undefined && String(origin) === trimmed) {
        continue // 与现状一致，无需提交
      }
      changed[field] = trimmed
    }
    if (Object.keys(changed).length > 0) {
      payload.push({ item_id: item.remediation_item_id, fill_values: changed })
    }
  }
  return payload
}

/** 批次级的项状态统计（详情页概览）。 */
export interface FillItemStats {
  total: number
  pending: number
  validated: number
  succeeded: number
  failed: number
  stale: number
  /** 有校验错误的项数。 */
  withErrors: number
  /** 可执行回填的项数（validated）。 */
  executable: number
}

/** 统计项状态分布。 */
export function summarizeItems(items: RemediationItem[] | null | undefined): FillItemStats {
  const stats: FillItemStats = {
    total: 0,
    pending: 0,
    validated: 0,
    succeeded: 0,
    failed: 0,
    stale: 0,
    withErrors: 0,
    executable: 0,
  }
  for (const item of items ?? []) {
    stats.total += 1
    switch ((item.status ?? '').trim()) {
      case 'validated':
        stats.validated += 1
        stats.executable += 1
        break
      case 'succeeded':
        stats.succeeded += 1
        break
      case 'failed':
        stats.failed += 1
        break
      case 'stale':
        stats.stale += 1
        break
      default:
        stats.pending += 1
    }
    if ((item.validation_errors?.length ?? 0) > 0) {
      stats.withErrors += 1
    }
  }
  return stats
}

/** 校验问题摘要（"3 项失败：必填缺失 ×2、契约外字段 ×1"）。 */
export function summarizeIssues(issues: ValidationIssue[] | null | undefined): string {
  const list = issues ?? []
  if (list.length === 0) {
    return ''
  }
  const counts = new Map<string, number>()
  for (const issue of list) {
    const label = validationKindLabel(issue.kind)
    counts.set(label, (counts.get(label) ?? 0) + 1)
  }
  const parts = [...counts.entries()].map(([label, count]) => `${label} ×${count}`)
  return `${list.length} 项失败：${parts.join('、')}`
}

/** 是否可执行回填（批次级：至少一项 validated）。 */
export function canExecute(stats: FillItemStats): boolean {
  return stats.executable > 0
}

/** 是否可复检（批次级：已有回填结果才需要复检）。 */
export function canRecheck(stats: FillItemStats): boolean {
  return stats.succeeded > 0 || stats.failed > 0 || stats.stale > 0
}
