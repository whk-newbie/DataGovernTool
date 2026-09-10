/**
 * 租户与组织范围状态（15 §多租户、19 §数据范围）。
 *
 * M0 仅保存当前租户与可选组织范围，用于请求头与列表过滤；
 * 多租户切换与 RLS 联调在 M1/M2 落地。
 */
import { defineStore } from 'pinia'
import { computed, ref } from 'vue'

export const useTenantStore = defineStore('tenant', () => {
  const tenantId = ref<string>('')
  const orgUnitIds = ref<string[]>([])

  /** 是否已选择租户。 */
  const hasTenant = computed(() => tenantId.value !== '')

  /** 设置当前租户并重置组织范围。 */
  function setTenant(value: string): void {
    tenantId.value = value
    orgUnitIds.value = []
  }

  /** 设置组织数据范围（空数组表示不限制到具体组织）。 */
  function setOrgUnits(values: string[]): void {
    orgUnitIds.value = values
  }

  return { tenantId, orgUnitIds, hasTenant, setTenant, setOrgUnits }
})
