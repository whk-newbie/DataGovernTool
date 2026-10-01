/**
 * 平台配置（19 §二 setting:manage；20 §4.2 审批策略 / §4.3 脱敏策略）。
 *
 * 路由与权限：
 *   GET /settings           setting:manage  全部配置项（含元数据，管理页渲染）
 *   PUT /settings           setting:manage  批量更新（服务端写审计 setting.update）
 *   GET /settings/policies  登录            业务策略快照（导出页/契约页据此调整交互）
 *
 * 设计意图：审批与脱敏从"写死在代码里"改为**系统管理员可配置**——
 *   - 关闭审批 → 提交即默认通过（审批人记为 `policy:auto`），审批记录仍留痕；
 *   - 关闭脱敏 → 导出一律不脱敏（`mask_policy=none`），界面不再提供脱敏选项。
 */
import { api } from '@/api/client'

/** enum 型配置的候选项。 */
export interface SettingEnumOption {
  label: string
  value: string
}

/** 一条配置项（含元数据）。 */
export interface PlatformSetting {
  setting_key: string
  setting_value: unknown
  /** bool | int | string | json | enum */
  value_type: string
  /** approval | masking | general */
  category: string
  display_name: string
  description?: string
  enum_options?: SettingEnumOption[]
  updated_by?: string
  updated_at: string
}

/** 业务策略快照（dto/service.Policies）。 */
export interface Policies {
  approval_export_required: boolean
  approval_contract_change_required: boolean
  approval_qc_rule_change_required: boolean
  masking_export_enabled: boolean
  masking_export_default_policy: string
  /** db=来自配置表；default=配置不可用时的回落（界面应提示） */
  source: string
}

/** GET /api/v1/settings（需 setting:manage）。 */
export function listSettings(): Promise<{ items: PlatformSetting[]; total: number }> {
  return api.get<{ items: PlatformSetting[]; total: number }>('/settings')
}

/** PUT /api/v1/settings（需 setting:manage）。 */
export function updateSettings(
  values: Record<string, unknown>,
): Promise<{ items: PlatformSetting[]; total: number }> {
  return api.put<{ items: PlatformSetting[]; total: number }>('/settings', { values })
}

/** GET /api/v1/settings/policies（登录可读）。 */
export function getPolicies(): Promise<Policies> {
  return api.get<Policies>('/settings/policies')
}
