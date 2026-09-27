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
