/**
 * 资产与契约页纯逻辑（状态机约束、敏感字段掩码、变更摘要）——便于单测。
 *
 * 权威来源：
 *   - 契约状态机与流转约束：`06 §十一/§十二` + `internal/service/asset_service.go`
 *     （draft/review → review；review → published（approve，触发 DDL）；review → draft（reject）；
 *      published → deprecated；submitted → review）；
 *   - 敏感级别与掩码：`20 §4.1`（secret 级字段不展示明文，导出亦然）；
 *   - 变更级别：`06 §十二`（patch 兼容 / minor 兼容 / major 不兼容需审批）。
 */
import { CHANGE_GRADE_LABELS, CONTRACT_STATUS_LABELS, enumLabel } from '@/utils/enums'

import type { ContractField, ContractVersion, SchemaChanges } from '@/api/asset'

/** 契约状态中文名（06 §十一）。 */
export function contractStatusLabel(status: string | null | undefined): string {
  return enumLabel(CONTRACT_STATUS_LABELS, status, '未知')
}

/** 变更级别文案。 */
export function changeGradeLabel(grade: string | null | undefined): string {
  return enumLabel(CHANGE_GRADE_LABELS, grade, '—')
}

/** 敏感级别中文名（20 §4.1）。 */
export const SENSITIVITY_LABELS: Record<string, string> = {
  public: '公开',
  internal: '内部',
  confidential: '机密',
  secret: '绝密',
}

/** 字段类型中文名（06 §十 物理列类型）。 */
export const FIELD_TYPE_LABELS: Record<string, string> = {
  string: '文本',
  text: '长文本',
  integer: '整数',
  bigint: '长整数',
  decimal: '小数',
  boolean: '布尔',
  date: '日期',
  datetime: '日期时间',
  timestamp: '时间戳',
  json: 'JSON',
  uuid: 'UUID',
}

/** 字段类型文案。 */
export function fieldTypeLabel(fieldType: string | null | undefined): string {
  return enumLabel(FIELD_TYPE_LABELS, fieldType, '—')
}

/** 敏感级别文案。 */
export function sensitivityLabel(level: string | null | undefined): string {
  return enumLabel(SENSITIVITY_LABELS, level, '未标注')
}

/**
 * 判断字段值是否需要掩码（20 §4.1）。
 *
 * 口径：`secret` 级**永不**在前端展示明文（导出同样被后端拒绝，见 `compliance.secret_deny_export`）；
 * `confidential` 默认掩码，由页面提供"申请查看"入口（当前实现为只读提示，审批链路属 20 §4.2 后续项）。
 */
export function shouldMaskField(level: string | null | undefined): boolean {
  const normalized = (level ?? '').trim().toLowerCase()
  return normalized === 'secret' || normalized === 'confidential'
}

/** 敏感字段统计（详情页徽标用）。 */
export interface SensitivitySummary {
  total: number
  secret: number
  confidential: number
  /** 需要掩码的字段数（secret + confidential）。 */
  masked: number
}

/** 统计契约字段的敏感级别分布。 */
export function summarizeSensitivity(
  fields: ContractField[] | null | undefined,
): SensitivitySummary {
  const summary: SensitivitySummary = { total: 0, secret: 0, confidential: 0, masked: 0 }
  for (const field of fields ?? []) {
    summary.total += 1
    const level = (field.sensitivity_level ?? '').trim().toLowerCase()
    if (level === 'secret') {
      summary.secret += 1
    }
    if (level === 'confidential') {
      summary.confidential += 1
    }
    if (shouldMaskField(level)) {
      summary.masked += 1
    }
  }
  return summary
}

/** 契约可执行动作（与后端状态机约束一致；后端仍会二次校验，这里只用于界面显隐）。 */
export interface ContractActions {
  /** 送审（draft/submitted → review）。 */
  canReview: boolean
  /** 批准并发布（review → published，必须填意见）。 */
  canApprove: boolean
  /** 驳回（review → draft，必须填原因）。 */
  canReject: boolean
  /** 直接发布（草稿且非 major）。 */
  canPublish: boolean
  /** 停用（published → deprecated）。 */
  canDeprecate: boolean
}

/**
 * 由契约版本推导可用动作。
 *
 * 约束（对齐 `asset_service.go`）：
 *   - `published` 不可变，只能停用；
 *   - `major` 变更必须先 review，不能直接 publish；
 *   - `review` 且已有评审记录（`reviewed_by` 非空）说明已批准，等待发布。
 */
export function contractActions(contract: ContractVersion | null | undefined): ContractActions {
  const status = (contract?.status ?? '').trim()
  const grade = (contract?.change_grade ?? '').trim()
  const reviewed = Boolean(contract?.reviewed_by)
  return {
    canReview: status === 'draft' || status === 'submitted' || status === 'review',
    canApprove: status === 'review' && !reviewed,
    canReject: status === 'review',
    canPublish:
      (status === 'draft' || status === 'submitted' || (status === 'review' && reviewed)) &&
      grade !== 'major',
    canDeprecate: status === 'published',
  }
}

/** 是否待审（审批页筛选用）。 */
export function isPendingReview(contract: ContractVersion | null | undefined): boolean {
  return (contract?.status ?? '').trim() === 'review'
}

/** 变更摘要（审批页展示"这次改了什么"，用后端返回的 SchemaChanges）。 */
export interface ChangeSummaryText {
  text: string
  added: number
  removed: number
  modified: number
  renamed: number
  isInitial: boolean
}

/** 把 SchemaChanges 汇总成一句可读文案。 */
export function summarizeChanges(changes: SchemaChanges | null | undefined): ChangeSummaryText {
  const added = changes?.added?.length ?? 0
  const removed = changes?.removed?.length ?? 0
  const modified = changes?.modified?.length ?? 0
  const renamed = changes?.renamed?.length ?? 0
  const isInitial = Boolean(changes?.is_initial)
  if (isInitial) {
    return { text: `首次建表（${added} 个字段）`, added, removed, modified, renamed, isInitial }
  }
  const parts: string[] = []
  if (added > 0) {
    parts.push(`新增 ${added}`)
  }
  if (removed > 0) {
    parts.push(`删除 ${removed}`)
  }
  if (modified > 0) {
    parts.push(`修改 ${modified}`)
  }
  if (renamed > 0) {
    parts.push(`重命名 ${renamed}`)
  }
  return {
    text: parts.length > 0 ? parts.join(' / ') : '无字段结构变化',
    added,
    removed,
    modified,
    renamed,
    isInitial,
  }
}

/** 字段变更级别文案（contract.FieldModification.kind）。 */
export const FIELD_CHANGE_LABELS: Record<string, string> = {
  type_widen: '类型放宽',
  type_narrow: '类型收窄',
  type_change: '类型变更',
  nullable_relax: '允许为空',
  nullable_tighten: '改为非空',
  default_change: '默认值变更',
  rule_change: '校验规则变更',
}

/** 字段变更级别文案（未登记的 kind 回退原文；空值显示「变更」）。 */
export function fieldChangeLabel(kind: string | null | undefined): string {
  return enumLabel(FIELD_CHANGE_LABELS, kind, '变更')
}

/**
 * 资产列表的"当前契约"摘要（列表列展示：版本 + 状态 + 字段数）。
 *
 * 取版本优先级：published > review > draft > 其它（最新创建）；都没有则返回 null。
 */
export function pickCurrentContract(
  contracts: ContractVersion[] | null | undefined,
): ContractVersion | null {
  const list = contracts ?? []
  if (list.length === 0) {
    return null
  }
  const priority: Record<string, number> = { published: 0, review: 1, draft: 2, submitted: 3 }
  return [...list].sort((left, right) => {
    const leftRank = priority[left.status] ?? 9
    const rightRank = priority[right.status] ?? 9
    if (leftRank !== rightRank) {
      return leftRank - rightRank
    }
    return right.contract_version_id - left.contract_version_id
  })[0]
}
