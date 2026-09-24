/**
 * 菜单构建器（25-frontend-page-map.md §三、19-permission-model.md §五）。
 *
 * 纯函数：输入路由表与权限判定，输出按分组排序的菜单结构。
 * 抽成独立模块的原因：① 菜单与路由守卫共用同一份权限口径；② 便于单元测试
 * （不需要挂载组件或真实后端）。
 */
import type { RouteRecordRaw } from 'vue-router'

import { MENU_GROUPS, type MenuGroup } from '@/router'

/** 单个菜单项。 */
export interface MenuItem {
  path: string
  title: string
  icon?: string
  permission?: string
}

/** 菜单分组。 */
export interface MenuSection {
  group: MenuGroup
  items: MenuItem[]
}

/** 权限判定函数签名（由 auth store 提供）。 */
export type PermissionChecker = (code: string) => boolean

/**
 * 构建菜单分组。
 *
 * 规则：
 *   1. `meta.hidden` 的路由不进菜单；无 title 的路由同样跳过；
 *   2. 有 `meta.permission` 的条目按权限点过滤（平台管理员由 checker 内部放行）；
 *   3. 分组顺序固定为 MENU_GROUPS；未声明 menuGroup 的条目归入「总览」前的兜底分组之外——
 *      为避免出现无归属入口，这类条目直接跳过并在开发期可见（新增页面必须显式声明分组）。
 */
export function buildMenuSections(
  routes: RouteRecordRaw[],
  can: PermissionChecker,
  groups: readonly MenuGroup[] = MENU_GROUPS,
): MenuSection[] {
  const sections = new Map<MenuGroup, MenuItem[]>()
  for (const group of groups) {
    sections.set(group, [])
  }

  for (const route of routes) {
    const meta = route.meta ?? {}
    if (meta.hidden || !meta.title || !route.path) {
      continue
    }
    const permission = meta.permission
    if (permission && !can(permission)) {
      continue
    }
    const group = meta.menuGroup
    if (!group || !sections.has(group)) {
      continue
    }
    sections.get(group)?.push({
      path: route.path,
      title: meta.title,
      icon: meta.icon,
      permission,
    })
  }

  return groups
    .map((group) => ({ group, items: sections.get(group) ?? [] }))
    .filter((section) => section.items.length > 0)
}

/** 扁平化菜单项（面包屑、按路径查找标题等场景使用）。 */
export function flattenMenus(sections: MenuSection[]): MenuItem[] {
  return sections.flatMap((section) => section.items)
}
