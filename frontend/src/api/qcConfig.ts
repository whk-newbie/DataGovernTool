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
  published_at?: string
  published_by?: string
  deprecated_at?: string
  deprecated_by?: string
  created_at: string
  updated_at: string
  updated_by?: string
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
export function listRules(query: RuleQuery = {}): Promise<RuleListResult> {
  return api.get<RuleListResult>('/qc/rules', { ...query })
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
    page?: number
    page_size?: number
  } = {},
): Promise<PageResult<TemplateVersion>> {
  return api.get<PageResult<TemplateVersion>>('/qc/templates', { ...query })
}

/** 对象变更记录（repository.ObjectChangeRecord，11 §4.5）。 */
export interface ObjectChange {
  id: number
  username: string
  obj_type: string
  obj_code: string
  obj_version_id?: number
  obj_version?: string
  obj_name?: string
  action: string
  action_result: string
  error_message?: string
  before_snapshot?: Record<string, unknown>
  after_snapshot?: Record<string, unknown>
  diff?: Array<Record<string, unknown>> | null
  change_reason?: string
  source?: string
  import_batch_id?: number
  trace_id?: string
  created_at: string
}

/**
 * GET /api/v1/audit/objects（需 audit:view）——对象变更历史（含字段级 diff）。
 *
 * 规则编辑器的"变更历史"Tab 即读此接口（11 §4.5 diff 时间线）。
 */
export function listObjectChanges(query: {
  obj_type?: string
  obj_code?: string
  action?: string
  username?: string
  page?: number
  page_size?: number
}): Promise<PageResult<ObjectChange>> {
  return api.get<PageResult<ObjectChange>>('/audit/objects', { ...query })
}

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
}

/** GET /api/v1/qc/rule-groups（需 qc_rule_group:view）。 */
export function listRuleGroups(
  query: { status?: string; keyword?: string; page?: number; page_size?: number } = {},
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
