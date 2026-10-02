/**
 * QC 配置读取接口（21 §二；25 §3.4 配置页）。
 *
 * 契约来源：后端 `internal/api/dto/qc_config.go` 与 `internal/repository/qc_config_repository.go`。
 * 权限：规则 `qc_rule:view`、模板 `qc_template:view`；
 * **变更历史**读审计接口（`audit:view`，11 §4.5），无该权限时页面隐藏该 Tab（后端仍会拒绝）。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 规则版本视图（dto.RuleVersionResponse）。 */
export interface RuleVersion {
  rule_version_id: number
  rule_code: string
  rule_name: string
  version: string
  rule_type: string
  target_field_code?: string
  rule_config?: Record<string, unknown>
  sql_template?: string
  error_message_template?: string
  severity: string
  category?: string
  score_deduction: number
  remediation_strategy?: string
  status: string
  needs_verify: boolean
  /** 父级链路（模板 › 规则组）：000017 严格父子，列表页展示归属。 */
  parent_group_code?: string
  parent_group_name?: string
  parent_template_code?: string
  parent_template_name?: string
  published_at?: string
  published_by?: string
  deprecated_at?: string
  deprecated_by?: string
  created_at: string
  updated_at: string
  updated_by?: string
  /** 运行期启用开关（000019；与 status 正交，停用不改版本状态）。 */
  is_enabled?: boolean
}

/** 模板版本视图（dto.TemplateVersionResponse）。 */
export interface TemplateVersion {
  template_version_id: number
  template_code: string
  template_name: string
  version: string
  category?: string
  status: string
  rule_count: number
  asset_codes?: string[]
  needs_verify: boolean
  published_at?: string
  published_by?: string
  deprecated_at?: string
  deprecated_by?: string
  created_at: string
  updated_at: string
  updated_by?: string
  /** 运行期启用开关（000019；与 status 正交，停用不改版本状态）。 */
  is_enabled?: boolean
}

/** 规则列表响应（含状态统计）。 */
export interface RuleListResult extends PageResult<RuleVersion> {
  status_stats?: Record<string, number>
}

/** 规则列表查询条件。 */
export interface RuleQuery {
  status?: string
  severity?: string
  category?: string
  rule_type?: string
  rule_code?: string
  keyword?: string
  page?: number
  page_size?: number
}

/** GET /api/v1/qc/rules（需 qc_rule:view）。 */
export function listRules(
  query: {
    status?: string
    severity?: string
    category?: string
    rule_type?: string
    rule_code?: string
    keyword?: string
    /** 启用状态筛选：true=仅启用 / false=仅停用 / 省略=不限（000019）。 */
    enabled?: boolean
    /** 所属规则组筛选（严格父子下规则归属为单值）。 */
    rule_group_version_id?: number
    /** 目标资产筛选。 */
    target_asset_code?: string
    page?: number
    page_size?: number
  } = {},
): Promise<PageResult<RuleVersion> & { status_stats?: Record<string, number> }> {
  return api.get<PageResult<RuleVersion> & { status_stats?: Record<string, number> }>('/qc/rules', {
    ...query,
  })
}

/** GET /api/v1/qc/rules/{rule_version_id}（需 qc_rule:view）。 */
export function getRule(ruleVersionId: number): Promise<RuleVersion> {
  return api.get<RuleVersion>(`/qc/rules/${ruleVersionId}`)
}

/** GET /api/v1/qc/rule-codes/{rule_code}/versions（需 qc_rule:view，新→旧）。 */
export function listRuleVersionsByCode(
  ruleCode: string,
): Promise<{ items: RuleVersion[] | null; total: number }> {
  return api.get(`/qc/rule-codes/${encodeURIComponent(ruleCode)}/versions`)
}

/** GET /api/v1/qc/templates（需 qc_template:view）。 */
export function listTemplates(
  query: {
    status?: string
    category?: string
    keyword?: string
    /** 启用状态：true/false/省略=不限（000019）。 */
    enabled?: boolean
    /** 锁定状态：true/false/省略=不限（000016）。 */
    locked?: boolean
    /** 绑定资产编码。 */
    asset_code?: string
    page?: number
    page_size?: number
  } = {},
): Promise<PageResult<TemplateVersion>> {
  return api.get<PageResult<TemplateVersion>>('/qc/templates', { ...query })
}

/**
 * 对象变更历史（审计模块的 `@/api/audit` 统一维护）。
 *
 * 这里 re-export 是为了保持既有导入路径可用（规则编辑器与既有联调用例），
 * 新代码请直接从 `@/api/audit` 引入。
 */
export { listObjectChanges, type ObjectChange, type ObjectChangeQuery } from '@/api/audit'

/** 规则状态枚举（21 §二）。 */
export const RULE_STATUSES = ['draft', 'published', 'deprecated'] as const
/** 规则类型枚举（05 编译器支持的规则类型）。 */
export const RULE_TYPES = [
  'custom_sql',
  'field_regex',
  'field_range',
  'uniqueness',
  'not_null',
  'enum',
] as const
/** 严重度（02 §5）。 */
export const RULE_SEVERITIES = ['error', 'warning', 'info'] as const

/** 规则草稿保存请求（PUT /qc/rules/{id}/draft，21 §四 DraftRequest 子集）。 */
export interface RuleDraftPayload {
  rule_name: string
  rule_type: string
  target_field_code?: string
  rule_config?: Record<string, unknown>
  error_message_template?: string
  severity: string
  category?: string
  score_deduction: number
  remediation_strategy?: string
}

/** 发布闸口单项结果（21 §3.1 逐项明细）。 */
export interface PublishGateItem {
  check: string
  passed: boolean
  message?: string
  skipped?: boolean
}

/** 规则发布结果（含闸口明细）。 */
export interface PublishRuleReport {
  passed: boolean
  items: PublishGateItem[]
  version?: RuleVersion
}

/** PUT /api/v1/qc/rules/{rule_version_id}/draft（需 qc_rule:edit）。 */
export function saveRuleDraft(
  ruleVersionId: number,
  payload: RuleDraftPayload,
): Promise<RuleVersion> {
  return api.put<RuleVersion>(`/qc/rules/${ruleVersionId}/draft`, payload)
}

/**
 * POST /api/v1/qc/rules/{rule_version_id}/publish（需 qc_rule:publish）。
 *
 * 闸口未通过时后端返回 409，且 `details` 即闸口报告（`passed=false` + 逐项明细）；
 * 调用方捕获 ApiError 后从 `details` 取明细渲染失败清单。
 */
export function publishRule(ruleVersionId: number, reason = ''): Promise<PublishRuleReport> {
  return api.post<PublishRuleReport>(`/qc/rules/${ruleVersionId}/publish`, { reason })
}

/** POST /api/v1/qc/rules/{rule_version_id}/deprecate（需 qc_rule:deprecate，原因必填）。 */
export function deprecateRule(ruleVersionId: number, reason: string): Promise<RuleVersion> {
  return api.post<RuleVersion>(`/qc/rules/${ruleVersionId}/deprecate`, { reason })
}

/**
 * 从发布失败的 ApiError 中提取闸口报告。
 *
 * 后端在 409 的 `details` 里返回报告（见 handler.PublishRule），故这里做一次安全提取：
 * 拿不到结构化明细时返回 null，由页面回退为展示错误消息。
 */
export function gateReportFromError(details: unknown): PublishRuleReport | null {
  if (!details || typeof details !== 'object') {
    return null
  }
  const candidate = details as Partial<PublishRuleReport>
  if (!Array.isArray(candidate.items)) {
    return null
  }
  return { passed: Boolean(candidate.passed), items: candidate.items }
}

/** 规则组版本视图（dto.RuleGroupVersionResponse）。 */
export interface RuleGroupVersion {
  rule_group_version_id: number
  group_code: string
  group_name: string
  version: string
  logic_operator?: string
  /** 字段级规则组的目标字段（000016 新增；参考实现 FieldRuleGroup 经验）。 */
  target_field_code?: string
  /** 所属模板（000017 严格父子：规则组必属一个模板）。 */
  parent_template_version_id?: number
  /** 目标资产（"表"维度，000017 新增）。 */
  target_asset_code?: string
  group_score_deduction: number
  status: string
  needs_verify: boolean
  rule_count: number
  enabled_rule_count: number
  published_at?: string
  published_by?: string
  deprecated_at?: string
  deprecated_by?: string
  created_at: string
  updated_at: string
  updated_by?: string
  /** 运行期启用开关（000019；与 status 正交，停用不改版本状态）。 */
  is_enabled?: boolean
}

/** GET /api/v1/qc/rule-groups（需 qc_rule_group:view）。 */
export function listRuleGroups(
  query: {
    status?: string
    keyword?: string
    /** 启用状态：true/false/省略=不限（000019）。 */
    enabled?: boolean
    /** 所属模板（严格父子下组归属为单值）。 */
    template_version_id?: number
    /** 目标资产。 */
    target_asset_code?: string
    /** 组内逻辑（AND/OR）。 */
    logic_operator?: string
    page?: number
    page_size?: number
  } = {},
): Promise<PageResult<RuleGroupVersion>> {
  return api.get<PageResult<RuleGroupVersion>>('/qc/rule-groups', { ...query })
}

/** GET /api/v1/qc/rule-groups/{group_version_id}/rules（需 qc_rule_group:view）。 */
export function listRuleGroupMembers(
  groupVersionId: number,
): Promise<{ items: RuleVersion[] | null; total: number }> {
  return api.get(`/qc/rule-groups/${groupVersionId}/rules`)
}

/** 规则组逻辑运算枚举（21 §二）。 */
export const GROUP_LOGIC_OPERATORS = ['AND', 'OR'] as const

// ---------------------------------------------------------------------------
// 质控配置"可新增"写路径（21 §二；后端 handler/qc_config_edit.go）
//
// 此前规则/规则组/模板只能靠规则包导入产生，界面只读；这里补齐创建/编辑/删除与成员管理。
// 关键约定：
//   - **编号可留空**：服务端生成 `R0001/G0001/T0001`（人工编号易冲突且不可读）；
//   - **规则类型接受业务别名**：required/regex/range/unique/enum 等会被服务端归一化为
//     规范类型（not_null/field_regex/field_range/...），界面直接给业务叫法；
//   - 只有 **draft** 可编辑/删除；已发布版本需发布新版本（21 §二 C-1）。
// ---------------------------------------------------------------------------

/** 规则新建/编辑请求体。 */
export interface SaveRuleInput {
  rule_code?: string
  rule_name: string
  /** 业务规则类型（required/regex/range/enum/not_in/eq/ne/unique/custom_sql），服务端翻译为规范类型。 */
  rule_type: string
  /** 所属规则组（000017：规则必属一个规则组，父子必选）。 */
  rule_group_version_id?: number
  /** 目标资产（"表"维度）。 */
  target_asset_code?: string
  target_field_code?: string
  rule_config: Record<string, unknown>
  error_message_template?: string
  severity?: string
  category?: string
  score_deduction?: number
  remediation_strategy?: string
}

/** 规则组新建/编辑请求体。 */
export interface SaveRuleGroupInput {
  group_code?: string
  group_name: string
  /** 所属模板（000017：规则组必属一个模板，父子必选）。 */
  template_version_id?: number
  logic_operator?: string
  /** 字段级规则组的目标字段（参考实现经验：组绑定字段，组级扣分与提示才有落点）。 */
  target_field_code?: string
  /** 目标资产（"表"维度，000017 新增）。 */
  target_asset_code?: string
  group_score_deduction?: number
}

/** 模板新建/编辑请求体。 */
export interface SaveTemplateInput {
  template_code?: string
  template_name: string
  category?: string
  description?: string
}

/** 业务侧规则类型（含别名说明，界面下拉用）。 */
export const RULE_TYPE_OPTIONS: Array<{ label: string; value: string; hint: string }> = [
  { label: '非空检查', value: 'required', hint: '字段必须有值' },
  { label: '空检查', value: 'is_empty', hint: '字段必须为空' },
  { label: '等于固定值', value: 'eq', hint: '必须等于指定值' },
  { label: '不等于固定值', value: 'ne', hint: '不得等于指定值' },
  { label: '范围检查', value: 'range', hint: '数值上下界' },
  { label: '时间范围检查', value: 'date_range', hint: '日期上下界' },
  { label: '格式检查', value: 'regex', hint: '正则表达式' },
  { label: '枚举检查', value: 'enum', hint: '只允许列出的值' },
  { label: '禁止值检查', value: 'not_in', hint: '不得出现列出的值' },
  { label: '唯一性检查', value: 'unique', hint: '字段值不得重复' },
  { label: '自定义 SQL', value: 'custom_sql', hint: '高级：单条 SELECT/WITH' },
]

/** 业务类型 ↔ 规范类型（后端翻译层的逆映射，用于编辑时回填）。 */
export const CANONICAL_TO_BUSINESS: Record<string, string> = {
  not_null: 'required',
  field_regex: 'regex',
  field_range: 'range',
  enum: 'enum',
  uniqueness: 'unique',
  custom_sql: 'custom_sql',
}

/** 规则类型分组：决定表单渲染哪些参数控件（学习参考实现的按类型渲染）。 */
export type RuleParamKind = 'none' | 'value' | 'range' | 'pattern' | 'list' | 'sql'

export function ruleParamKind(businessType: string): RuleParamKind {
  switch (businessType) {
    case 'eq':
    case 'ne':
      return 'value'
    case 'range':
    case 'date_range':
      return 'range'
    case 'regex':
      return 'pattern'
    case 'enum':
    case 'not_in':
      return 'list'
    case 'custom_sql':
      return 'sql'
    default:
      return 'none'
  }
}

/** 新建规则（POST /qc/rules，需 qc_rule:create）。 */
export function createRule(payload: SaveRuleInput): Promise<RuleVersion> {
  return api.post<RuleVersion>('/qc/rules', payload)
}

/** 编辑规则草稿（PUT /qc/rules/{id}，需 qc_rule:edit）。 */
export function updateRule(ruleVersionId: number, payload: SaveRuleInput): Promise<RuleVersion> {
  return api.put<RuleVersion>(`/qc/rules/${ruleVersionId}`, payload)
}

/** 删除规则草稿（DELETE /qc/rules/{id}，仅 draft）。 */
export function deleteRule(ruleVersionId: number): Promise<{ deleted: boolean }> {
  return api.delete<{ deleted: boolean }>(`/qc/rules/${ruleVersionId}`)
}

/** 新建规则组（POST /qc/rule-groups，需 qc_rule_group:edit）。 */
export function createRuleGroup(payload: SaveRuleGroupInput): Promise<RuleGroupVersion> {
  return api.post<RuleGroupVersion>('/qc/rule-groups', payload)
}

/** 编辑规则组草稿。 */
export function updateRuleGroup(
  groupVersionId: number,
  payload: SaveRuleGroupInput,
): Promise<RuleGroupVersion> {
  return api.put<RuleGroupVersion>(`/qc/rule-groups/${groupVersionId}`, payload)
}

/** 删除规则组草稿。 */
export function deleteRuleGroup(groupVersionId: number): Promise<{ deleted: boolean }> {
  return api.delete<{ deleted: boolean }>(`/qc/rule-groups/${groupVersionId}`)
}

/** 规则组加入成员（规则）。 */
export function addRuleGroupMember(
  groupVersionId: number,
  ruleVersionId: number,
  ruleOrder = 0,
): Promise<unknown> {
  return api.post(`/qc/rule-groups/${groupVersionId}/rules`, {
    rule_version_id: ruleVersionId,
    rule_order: ruleOrder,
  })
}

/** 规则组移除成员。 */
export function removeRuleGroupMember(
  groupVersionId: number,
  ruleVersionId: number,
): Promise<unknown> {
  return api.delete(`/qc/rule-groups/${groupVersionId}/rules/${ruleVersionId}`)
}

/** 新建模板（POST /qc/templates，需 qc_template:edit）。 */
export function createTemplate(payload: SaveTemplateInput): Promise<TemplateVersion> {
  return api.post<TemplateVersion>('/qc/templates', payload)
}

/** 编辑模板草稿。 */
export function updateTemplate(
  templateVersionId: number,
  payload: SaveTemplateInput,
): Promise<TemplateVersion> {
  return api.put<TemplateVersion>(`/qc/templates/${templateVersionId}`, payload)
}

/** 删除模板草稿。 */
export function deleteTemplate(templateVersionId: number): Promise<{ deleted: boolean }> {
  return api.delete<{ deleted: boolean }>(`/qc/templates/${templateVersionId}`)
}

/** 锁定/解锁模板（锁定后不可编辑与增删成员）。 */
export function lockTemplate(templateVersionId: number, locked: boolean): Promise<TemplateVersion> {
  return api.post<TemplateVersion>(`/qc/templates/${templateVersionId}/lock`, { locked })
}

/** 复制模板（含成员关系）为新草稿。 */
export function duplicateTemplate(
  templateVersionId: number,
  payload: { template_name?: string; version?: string } = {},
): Promise<TemplateVersion> {
  return api.post<TemplateVersion>(`/qc/templates/${templateVersionId}/duplicate`, payload)
}

/** 模板加入成员（规则或规则组二选一）。 */
export function addTemplateMember(
  templateVersionId: number,
  payload: { rule_version_id?: number; rule_group_version_id?: number; rule_order?: number },
): Promise<unknown> {
  return api.post(`/qc/templates/${templateVersionId}/members`, payload)
}

/** 模板移除成员（按成员行 id）。 */
export function removeTemplateMember(
  templateVersionId: number,
  memberId: number,
): Promise<unknown> {
  return api.delete(`/qc/templates/${templateVersionId}/members/${memberId}`)
}

/**
 * PATCH /api/v1/qc/rules/{id}/enabled —— 规则启用/停用（000019，需 qc_rule:edit）。
 *
 * 注意：**停用不改版本状态**（仍是 published），只是不参与执行；因此随时可恢复。
 */
export function setRuleEnabled(ruleVersionId: number, enabled: boolean): Promise<RuleVersion> {
  return api.patch<RuleVersion>(`/qc/rules/${ruleVersionId}/enabled`, { enabled })
}

/** PATCH /api/v1/qc/rule-groups/{id}/enabled —— 规则组启用/停用（需 qc_rule_group:edit）。 */
export function setRuleGroupEnabled(
  ruleGroupVersionId: number,
  enabled: boolean,
): Promise<RuleGroupVersion> {
  return api.patch<RuleGroupVersion>(`/qc/rule-groups/${ruleGroupVersionId}/enabled`, { enabled })
}

/** PATCH /api/v1/qc/templates/{id}/enabled —— 模板启用/停用（需 qc_template:edit）。 */
export function setTemplateEnabled(
  templateVersionId: number,
  enabled: boolean,
): Promise<TemplateVersion> {
  return api.patch<TemplateVersion>(`/qc/templates/${templateVersionId}/enabled`, { enabled })
}

/** 规则模板类别（dto.QcTemplateCategoryResponse，25 §三 / 迁移 000022）。 */
export interface QcTemplateCategory {
  category_id: number
  code: string
  name: string
  description?: string
  sort_order: number
  is_enabled: boolean
  created_at?: string
  updated_at?: string
}

/** GET /api/v1/qc/template-categories（需 qc_template:view）。 */
export function listTemplateCategories(
  enabledOnly = false,
): Promise<{ items: QcTemplateCategory[] }> {
  return api.get<{ items: QcTemplateCategory[] }>('/qc/template-categories', {
    enabled_only: enabledOnly ? 'true' : undefined,
  })
}

/** 新建/更新请求（编码新建时可空，服务端生成 CAT###；更新时忽略编码）。 */
export interface SaveTemplateCategoryInput {
  code?: string
  name: string
  description?: string
  sort_order?: number
  is_enabled?: boolean
}

/** POST /api/v1/qc/template-categories（新建，需 qc_template:edit）。 */
export function createTemplateCategory(
  payload: SaveTemplateCategoryInput,
): Promise<QcTemplateCategory> {
  return api.post<QcTemplateCategory>('/qc/template-categories', payload)
}

/** PUT /api/v1/qc/template-categories/{id}（更新，需 qc_template:edit）。 */
export function updateTemplateCategory(
  categoryId: number,
  payload: SaveTemplateCategoryInput,
): Promise<QcTemplateCategory> {
  return api.put<QcTemplateCategory>(`/qc/template-categories/${categoryId}`, payload)
}

/** DELETE /api/v1/qc/template-categories/{id}（删除；被模板引用时后端拒绝）。 */
export function deleteTemplateCategory(categoryId: number): Promise<{ deleted: boolean }> {
  return api.delete<{ deleted: boolean }>(`/qc/template-categories/${categoryId}`)
}
