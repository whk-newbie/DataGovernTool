/**
 * 字段级 diff 归一化（11 §4.3 before/after 字段级渲染）。
 *
 * 后端 `object_change_logs.diff` 是 `[{field, before, after}, ...]` 形态（见
 * service.RuleDraftDiff / PublishDiff），但也可能为空或含空字段，故统一归一化后再交给组件渲染。
 */

/** 单条字段差异（归一化后）。 */
export interface FieldChange {
  field: string
  before: unknown
  after: unknown
  /** 变更类型：added（新增）/ removed（删除）/ changed（修改）/ unchanged（值相同）。 */
  kind: 'added' | 'removed' | 'changed' | 'unchanged'
}

/** 判定单条差异类型：before 为空视为新增；after 为空视为删除。 */
export function classifyChange(before: unknown, after: unknown): FieldChange['kind'] {
  const beforeEmpty = before === null || before === undefined || before === ''
  const afterEmpty = after === null || after === undefined || after === ''
  if (beforeEmpty && afterEmpty) {
    return 'unchanged'
  }
  if (beforeEmpty) {
    return 'added'
  }
  if (afterEmpty) {
    return 'removed'
  }
  return String(before) === String(after) ? 'unchanged' : 'changed'
}

/**
 * 归一化后端 diff 数组。
 *
 * 兼容三种形态：`{field,before,after}`、`{field_name,...}`、以及无 field 的键值对象
 * （取键为字段名）。无字段名的条目被丢弃，避免渲染空行。
 */
export function normalizeDiff(diff: unknown): FieldChange[] {
  if (!Array.isArray(diff)) {
    return []
  }
  const changes: FieldChange[] = []
  for (const raw of diff) {
    if (!raw || typeof raw !== 'object') {
      continue
    }
    const record = raw as Record<string, unknown>
    const field = String(record.field ?? record.field_name ?? record.name ?? '')
    if (!field) {
      continue
    }
    const before = record.before ?? record.old ?? null
    const after = record.after ?? record.new ?? null
    changes.push({ field, before, after, kind: classifyChange(before, after) })
  }
  return changes
}

/** 是否包含实际变更（用于"仅看变更"过滤与空态判断）。 */
export function hasMeaningfulChange(changes: FieldChange[]): boolean {
  return changes.some((change) => change.kind !== 'unchanged')
}

/** 把值渲染为展示文本（空值显示为 -）。 */
export function displayValue(value: unknown): string {
  if (value === null || value === undefined || value === '') {
    return '-'
  }
  if (typeof value === 'object') {
    return JSON.stringify(value)
  }
  return String(value)
}
