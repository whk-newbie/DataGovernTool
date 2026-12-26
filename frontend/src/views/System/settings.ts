/**
 * 平台配置页纯逻辑（分组、文案、风险提示、值归一化）——便于单测。
 *
 * 权威来源：19 §二（setting:manage）、20 §4.2（审批策略）/§4.3（脱敏策略，已改为可配置）。
 */
import type { PlatformSetting } from '@/api/settings'

/** 分类中文名与说明。 */
export const CATEGORY_META: Record<string, { title: string; hint: string }> = {
  approval: {
    title: '审批策略',
    hint: '关闭后对应流程"直接下一步、默认通过审核"；审批记录仍完整留痕（标记为"策略自动通过"）。',
  },
  masking: {
    title: '导出脱敏策略',
    hint: '控制导出时是否提供脱敏选项；关闭后导出一律不脱敏。',
  },
  general: { title: '通用', hint: '' },
}

/** 脱敏策略值 → 中文标签（界面不展示 mask_confidential 这类内部值）。 */
export function maskPolicyLabel(value: string): string {
  switch (value) {
    case 'none':
      return '不脱敏'
    case 'mask_confidential':
      return '脱敏机密及以上'
    case 'mask_all':
      return '全部脱敏'
    case 'strip_secret':
      return '移除绝密字段'
    default:
      return value
  }
}

/** 高风险配置项：关闭/放宽前需要二次确认（合规留痕）。 */
export const RISKY_KEYS: Record<string, string> = {
  'masking.export.enabled':
    '关闭后【所有导出都不脱敏，机密与绝密字段将以明文导出】。该操作会写入审计（setting.update），请确认已获得合规授权。',
  'approval.export.required':
    '关闭后【导出申请不再需要审批人操作，提交即通过】。请确认这符合当前合规要求。',
  'approval.contract_change.required':
    '关闭后【契约/字段的不兼容变更将自动通过并直接执行建表 DDL】，不再有人工评审环节。',
}

/** 按分类分组（保持 approval → masking → general 的展示顺序）。 */
export function groupSettings(
  items: PlatformSetting[],
): Array<{ category: string; title: string; hint: string; items: PlatformSetting[] }> {
  const order = ['approval', 'masking', 'general']
  const buckets = new Map<string, PlatformSetting[]>()
  for (const item of items) {
    const key = item.category || 'general'
    buckets.set(key, [...(buckets.get(key) ?? []), item])
  }
  // 已知分类按固定顺序在前；**未知分类追加在后**——不能静默丢项，
  // 否则后端新增一个分类时管理页会"什么都看不到"，而配置项其实存在（实测踩到）。
  const known = order.filter((category) => (buckets.get(category) ?? []).length > 0)
  const extra = [...buckets.keys()].filter((category) => !order.includes(category)).sort()
  return [...known, ...extra].map((category) => ({
    category,
    title: CATEGORY_META[category]?.title ?? category,
    hint: CATEGORY_META[category]?.hint ?? '（未登记分类：请在后端迁移中补充 CATEGORY_META 文案）',
    items: (buckets.get(category) ?? []).sort((a, b) => a.setting_key.localeCompare(b.setting_key)),
  }))
}

/** 把配置项值转成表单初值（bool 原样、enum 取字符串）。 */
export function toFormValue(item: PlatformSetting): boolean | string {
  if (item.value_type === 'bool') {
    return item.setting_value === true
  }
  return typeof item.setting_value === 'string' ? item.setting_value : ''
}

/** 提交前归一化（只提交发生变化的项，避免"全量覆盖"造成误改）。 */
export function buildUpdatePayload(
  items: PlatformSetting[],
  form: Record<string, boolean | string>,
): Record<string, unknown> {
  const values: Record<string, unknown> = {}
  for (const item of items) {
    const next = form[item.setting_key]
    if (next === undefined) {
      continue
    }
    const current = toFormValue(item)
    if (current === next) {
      continue
    }
    values[item.setting_key] = next
  }
  return values
}

/** 变更风险提示（无风险返回空串）。 */
export function riskHint(key: string, next: boolean | string): string {
  // 关闭类开关才提示（打开/收紧不需要额外确认）。
  if (key === 'masking.export.enabled' && next === false) {
    return RISKY_KEYS[key]
  }
  if (key === 'approval.export.required' && next === false) {
    return RISKY_KEYS[key]
  }
  if (key === 'approval.contract_change.required' && next === false) {
    return RISKY_KEYS[key]
  }
  if (key === 'masking.export.default_policy' && next === 'none') {
    return '默认策略设为"不脱敏"：导出默认以明文生成（含机密/绝密字段），请确认合规授权。'
  }
  if (key === 'approval.qc_rule_change.required' && next === true) {
    return '开启后：质控规则发布需先提交变更申请，在「规则变更审批」页由其他具备 qc_rule:publish 权限的用户审批通过后自动发布；提交人不能审批自己的申请。'
  }
  return ''
}

/** 配置生效说明（供页面顶部展示"当前策略"一句话摘要）。 */
export function policySummary(policies: {
  approval_export_required: boolean
  approval_contract_change_required: boolean
  /** 规则变更是否需要审批（approval.qc_rule_change.required；旧调用方可省略）。 */
  approval_qc_rule_change_required?: boolean
  masking_export_enabled: boolean
  masking_export_default_policy: string
}): string {
  const parts = [
    policies.approval_export_required ? '数据导出需审批' : '数据导出免审批（提交即通过）',
    policies.approval_contract_change_required ? '契约变更需审批' : '契约变更免审批（自动通过）',
    policies.approval_qc_rule_change_required
      ? '规则变更需审批（提交申请，获批后自动发布）'
      : '规则变更免审批（可直接发布）',
    policies.masking_export_enabled
      ? `导出可选脱敏（默认${maskPolicyLabel(policies.masking_export_default_policy)}）`
      : '导出不脱敏',
  ]
  return parts.join('；')
}
