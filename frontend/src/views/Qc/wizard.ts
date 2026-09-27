/**
 * 导入向导的纯逻辑（步骤推导与冲突汇总）——与组件分离便于单测。
 *
 * 步骤模型（把设计文档 02 §六 的六步映射到 M5 合并后的接口）：
 *   1 上传 → 2 预览校验（静态 + 字段核验 + 冲突，同一次响应）→ 3 策略与令牌确认 →
 *   4 执行（同步或异步作业）→ 5 结果。
 */
import type { ImportPreview, PackageConflict } from '@/api/qcPackage'

/** 向导步骤索引。 */
export const WIZARD_STEPS = ['上传规则包', '校验与冲突', '确认执行', '执行进度', '结果'] as const
export type WizardStep = (typeof WIZARD_STEPS)[number]

/** 步骤推导输入。 */
export interface WizardState {
  /** 是否已选择文件。 */
  fileSelected: boolean
  /** 预览结果（未预览为 null）。 */
  preview: ImportPreview | null
  /** 是否已提交执行。 */
  applying: boolean
  /** 异步作业状态（未使用异步为 null）。 */
  jobStatus?: string | null
  /** 执行是否成功完成。 */
  applied: boolean
  /** 预览令牌是否已过期（前端按 expires_at 预判，服务端仍会校验）。 */
  tokenExpired?: boolean
}

/**
 * 推导当前所处步骤索引（0~4）。
 *
 * 不变量：已上传才能校验；预览通过（parse+static）才能进入确认执行；已提交才显示进度；
 * 完成（同步返回或异步作业 succeeded）才算结果。
 */
export function deriveWizardStep(state: WizardState): number {
  if (state.applied) {
    return 4
  }
  if (state.applying) {
    return 3
  }
  if (state.preview) {
    return 2
  }
  if (state.fileSelected) {
    return 1
  }
  return 0
}

/**
 * 是否允许进入确认执行。
 *
 * 判定口径：已有预览结果（说明解析成功，失败时后端直接报错）且静态校验通过，
 * 预览令牌未过期、且本次尚未执行过。
 */
export function canApply(
  preview: ImportPreview | null,
  options: { tokenExpired?: boolean; alreadyApplied?: boolean } = {},
): boolean {
  if (!preview) {
    return false
  }
  if (options.tokenExpired || options.alreadyApplied) {
    return false
  }
  return preview.static_check_status === 'passed'
}

/** 冲突统计（按状态归类，用于"绿/黄/灰"结论条）。 */
export interface ConflictSummary {
  /** will_create（绿：新建）。 */
  create: number
  /** new_version（黄：产生新版本）。 */
  newVersion: number
  /** 其它/跳过（灰）。 */
  other: number
  /** 是否存在需要人工复核的对象。 */
  needsReview: boolean
}

/** 汇总冲突分析。 */
export function summarizeConflicts(
  conflicts: PackageConflict[] | undefined | null,
  needsVerify: unknown[] = [],
): ConflictSummary {
  const summary: ConflictSummary = {
    create: 0,
    newVersion: 0,
    other: 0,
    needsReview: needsVerify.length > 0,
  }
  for (const conflict of conflicts ?? []) {
    if (conflict.status === 'will_create') {
      summary.create += 1
    } else if (conflict.status === 'new_version') {
      summary.newVersion += 1
    } else {
      summary.other += 1
    }
  }
  return summary
}

/** 字段核验报告中的缺失字段清单（后端 map[string][]string，键为资产编码）。 */
export function missingFieldsOf(
  report: Record<string, unknown> | undefined | null,
): Record<string, string[]> {
  if (!report) {
    return {}
  }
  // 后端可能把缺失清单放在 missing_fields 键下，或直接以资产编码为键。
  const candidate = (report.missing_fields ?? report) as Record<string, unknown>
  const result: Record<string, string[]> = {}
  for (const [key, value] of Object.entries(candidate)) {
    if (Array.isArray(value)) {
      result[key] = value.map((item) => String(item))
    }
  }
  return result
}

/** 预览令牌剩余秒数（无过期时间返回 null）。 */
export function tokenRemainingSeconds(
  expiresAt: string | undefined | null,
  now = Date.now(),
): number | null {
  if (!expiresAt) {
    return null
  }
  const diff = new Date(expiresAt).getTime() - now
  if (Number.isNaN(diff)) {
    return null
  }
  return Math.max(Math.floor(diff / 1000), 0)
}
