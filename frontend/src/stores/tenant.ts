/**
 * 目标租户选择（19 §4.4 权限层级：平台管理员跨租户操作）。
 *
 * 背景：平台管理员（sysadmin）的会话是**平台范围**（TenantID=0），而绝大多数接口是租户级操作
 * （写 `tenant_id` 外键）。后端约定用请求头 `X-Dgp-Tenant` 指定目标租户；本 store 负责：
 *   1. 记住平台管理员选择的目标租户（localStorage，刷新/重登后仍生效）；
 *   2. 供 API 客户端在**平台管理员**的请求上自动附加该请求头（普通租户账号不受影响）；
 *   3. 提供"未选择"状态给界面提示（未选择时租户级操作会被后端拒绝并给出指引）。
 */
import { computed, ref } from 'vue'
import { defineStore } from 'pinia'

const STORAGE_KEY = 'dgp:target-tenant'

/** 读取记忆的目标租户（非法值回落 0 = 未选择）。 */
function readStored(): number {
  try {
    if (typeof window === 'undefined' || !window.localStorage) {
      return 0
    }
    const value = Number(window.localStorage.getItem(STORAGE_KEY))
    return Number.isFinite(value) && value > 0 ? value : 0
  } catch {
    return 0
  }
}

export const useTenantStore = defineStore('tenant', () => {
  const targetTenantId = ref<number>(readStored())
  /** 目标租户名称（仅用于界面展示，来自最近的租户列表/接口回显）。 */
  const targetTenantName = ref<string>('')

  const hasTarget = computed(() => targetTenantId.value > 0)

  /** 设置目标租户（写记忆）。 */
  function setTarget(tenantId: number, tenantName = ''): void {
    targetTenantId.value = tenantId > 0 ? tenantId : 0
    targetTenantName.value = tenantId > 0 ? tenantName : ''
    try {
      if (typeof window !== 'undefined' && window.localStorage) {
        if (tenantId > 0) {
          window.localStorage.setItem(STORAGE_KEY, String(tenantId))
        } else {
          window.localStorage.removeItem(STORAGE_KEY)
        }
      }
    } catch {
      // 隐私模式/存储不可用：仅内存生效，不影响功能
    }
  }

  /** 清空（退出登录时调用，避免下一个账号继承租户选择）。 */
  function clear(): void {
    setTarget(0)
  }

  return { targetTenantId, targetTenantName, hasTarget, setTarget, clear }
})

/**
 * 计算某次请求应附加的目标租户头（供 API 客户端拦截器调用）。
 *
 * 只在**平台管理员**且已选择目标租户时附加：
 *   - 租户账号带上该头反而会被后端按"越权指定他人租户"拒绝（403），必须不附加；
 *   - 平台管理员未选择时不附加，由后端返回"请先选择目标租户"的可操作提示。
 */
export function targetTenantHeader(
  isPlatformAdmin: boolean,
  tenantId: number,
): Record<string, string> {
  if (!isPlatformAdmin || tenantId <= 0) {
    return {}
  }
  return { 'X-Dgp-Tenant': String(tenantId) }
}
