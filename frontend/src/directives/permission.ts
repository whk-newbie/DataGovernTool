/**
 * v-permission 指令（19 §五）：按钮级权限控制。
 *
 * 用法：
 *   <el-button v-permission="'qc_rule:publish'">发布</el-button>
 *   <el-button v-permission="['qc_rule:edit', 'qc_rule:publish']">编辑或发布</el-button>
 *
 * 语义：无权限时**移除元素**（而非禁用）——避免泄漏"此处存在一个操作"的信息；
 * 判定口径与路由守卫、菜单完全一致（同一 hasPermission 实现）。
 */
import type { Directive, DirectiveBinding } from 'vue'

import { useAuthStore } from '@/stores/auth'

/** 归一化为权限点数组。 */
function codesOf(binding: DirectiveBinding<string | string[]>): string[] {
  const value = binding.value
  if (!value) {
    return []
  }
  return Array.isArray(value) ? value : [value]
}

/** 若任一权限点不满足则移除元素。 */
function apply(el: HTMLElement, binding: DirectiveBinding<string | string[]>): void {
  const codes = codesOf(binding)
  if (codes.length === 0) {
    return
  }
  const authStore = useAuthStore()
  const allowed = codes.some((code) => authStore.hasPermission(code))
  if (!allowed) {
    el.parentNode?.removeChild(el)
  }
}

export const permission: Directive<HTMLElement, string | string[]> = {
  mounted: apply,
}
