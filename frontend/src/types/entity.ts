/**
 * 领域实体类型（M1 起按 13/15/22 等设计文档逐步补齐）。
 *
 * 仅声明跨页面复用的最小字段集，页面私有结构放在各自组件内。
 */
export interface TenantBrief {
  tenant_id: string
  name: string
  status: string
}

export interface OrgUnitBrief {
  org_unit_id: string
  tenant_id: string
  parent_id?: string
  name: string
  path: string
}
