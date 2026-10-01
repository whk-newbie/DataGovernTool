/**
 * 质控配置的父级下拉数据源（21 §二；业务方口径：模板 ← 规则组 ← 规则 严格父子 + 表/字段下拉）。
 *
 * 数据来源（已与后端核对）：
 *   - 模板：`GET /qc/templates`（只列草稿/已发布，供规则组选择所属模板）
 *   - 资产（= "表"）：`GET /assets`（本平台表由契约驱动生成 capture_<asset_code>，故表即资产）
 *   - 字段：`GET /contracts?status=published` 找到该资产的已发布契约 → `GET /contracts/{id}` 取字段
 *     （字段一律从已发布契约取：只有已纳管、能跑质控的字段才应出现在下拉里）
 *   - 规则组：`GET /qc/rule-groups`（按所选模板过滤：组的父模板必须匹配）
 */
import { getContract, listAssets, listContracts, type DataAsset } from '@/api/asset'
import {
  listRuleGroups,
  listTemplates,
  type RuleGroupVersion,
  type TemplateVersion,
} from '@/api/qcConfig'

/** 下拉项。 */
export interface Option {
  label: string
  value: string | number
}

/** 模板下拉（仅草稿/已发布，已停用不参与新建）。 */
export async function loadTemplateOptions(): Promise<Option[]> {
  const page = await listTemplates({ page: 1, page_size: 200 })
  return (page.items ?? [])
    .filter((item: TemplateVersion) => item.status !== 'deprecated')
    .map((item: TemplateVersion) => ({
      label: `${item.template_name}（${item.template_code} v${item.version}）`,
      value: item.template_version_id,
    }))
}

/** 资产下拉（= 表下拉）。 */
export async function loadAssetOptions(): Promise<Option[]> {
  const page = await listAssets({ page: 1, page_size: 200 })
  return (page.items ?? []).map((item: DataAsset) => ({
    label: `${item.name || item.code}（${item.code}）`,
    value: item.code,
  }))
}

/** 规则组下拉；传入模板 id 时只返回该模板下的组（严格父子：组的父模板必须匹配）。 */
export async function loadGroupOptions(templateVersionId?: number): Promise<Option[]> {
  const page = await listRuleGroups({ page: 1, page_size: 200 })
  return (page.items ?? [])
    .filter((item: RuleGroupVersion) => item.status !== 'deprecated')
    .map((item: RuleGroupVersion) => ({
      label: `${item.group_name}（${item.group_code}${item.target_field_code ? ` · ${item.target_field_code}` : ''}）`,
      value: item.rule_group_version_id,
      templateVersionId: item.parent_template_version_id,
    }))
    .filter((item) => !templateVersionId || item.templateVersionId === templateVersionId)
}

/** 字段下拉：取该资产**已发布契约**的字段清单（field_code 为值，显示中文名）。 */
export async function loadFieldOptions(assetCode: string): Promise<Option[]> {
  if (!assetCode) {
    return []
  }
  const contracts = await listContracts({ status: 'published', page: 1, page_size: 50 })
  const matched = (contracts.items ?? []).find((item) => item.asset_code === assetCode)
  if (!matched) {
    return []
  }
  const detail = await getContract(matched.contract_version_id)
  return (detail.fields ?? []).map((field) => ({
    label: `${field.field_name || field.field_code}（${field.field_code}）`,
    value: field.field_code,
  }))
}
