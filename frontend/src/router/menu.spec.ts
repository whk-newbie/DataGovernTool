/**
 * 菜单构建器单测（19 §五：菜单与守卫同权限口径）。
 */
import { describe, expect, it } from 'vitest'
import type { RouteRecordRaw } from 'vue-router'

import { buildMenuSections, flattenMenus } from '@/router/menu'
import { MENU_GROUPS } from '@/router'

/** 构造测试路由。 */
function route(
  path: string,
  title: string,
  menuGroup?: string,
  permission?: string,
  hidden?: boolean,
): RouteRecordRaw {
  return {
    path,
    component: { template: '<div />' },
    meta: { title, menuGroup: menuGroup as never, permission, hidden },
  }
}

const routes: RouteRecordRaw[] = [
  route('/dashboard', '工作台', '总览'),
  route('/qc/rules', '规则列表', '质控配置', 'qc_rule:view'),
  route('/qc/rules/:code', '规则编辑器', '质控配置', 'qc_rule:edit', true),
  route('/task/dispatch', '任务下发', '任务与批次', 'task:dispatch'),
  route('/no-group', '无分组页面'),
]

describe('buildMenuSections', () => {
  it('按权限点过滤并保持分组顺序', () => {
    const sections = buildMenuSections(routes, (code) => code === 'qc_rule:view')
    expect(sections.map((section) => section.group)).toEqual(['总览', '质控配置'])
    expect(flattenMenus(sections).map((item) => item.title)).toEqual(['工作台', '规则列表'])
  })

  it('hidden 路由不进菜单，未声明分组的路由被跳过', () => {
    const sections = buildMenuSections(routes, () => true)
    const titles = flattenMenus(sections).map((item) => item.title)
    expect(titles).not.toContain('规则编辑器')
    expect(titles).not.toContain('无分组页面')
  })

  it('全权限账号可见全部声明分组', () => {
    const sections = buildMenuSections(routes, () => true)
    expect(sections.map((section) => section.group)).toEqual(
      MENU_GROUPS.filter(
        (group) =>
          group !== '数据资产与契约' && group !== '质控运行与结果' && group !== 'Agent 与系统',
      ),
    )
  })

  it('无权限时对应分组不出现', () => {
    const sections = buildMenuSections(routes, () => false)
    expect(sections.map((section) => section.group)).toEqual(['总览'])
  })

  it('分组内保持路由声明顺序并透传图标与权限点', () => {
    const sections = buildMenuSections(
      [route('/a', 'A', '总览', 'x:view'), route('/b', 'B', '总览')],
      () => true,
    )
    const items = sections[0]?.items ?? []
    expect(items.map((item) => item.path)).toEqual(['/a', '/b'])
    expect(items[0]?.permission).toBe('x:view')
  })
})
