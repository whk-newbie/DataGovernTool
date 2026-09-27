/**
 * 系统管理页纯逻辑单测（权限点分组 / 授权差异 / 组织树）。
 */
import { describe, expect, it } from 'vitest'

import type { SystemOrgUnit, SystemPermission } from '@/api/systemManage'
import {
  buildOrgTree,
  diffPermissions,
  filterPermissionGroups,
  groupPermissionCodes,
  groupPermissions,
  permissionActionLabel,
  permissionCodeLabel,
  permissionResource,
  permissionGroupLabel,
  permissionLabel,
} from '@/views/System/manage'

/** 构造权限点。 */
function permission(code: string, group: string): SystemPermission {
  return { permission_id: code.length, code, name: code, group_code: group }
}

/** 构造权限点（带中文名/说明，用于权限目录展示用例）。 */
function perm(
  id: number,
  code: string,
  name: string,
  groupCode?: string,
  description?: string,
): SystemPermission {
  return { permission_id: id, code, name, group_code: groupCode, description }
}

/** 构造组织单元。 */
function unit(id: number, code: string, parentId?: number, sortOrder = 0): SystemOrgUnit {
  return {
    org_unit_id: id,
    parent_id: parentId,
    code,
    name: code,
    level: parentId ? 1 : 0,
    status: 'active',
    sort_order: sortOrder,
    user_count: 0,
  }
}

describe('groupPermissions', () => {
  it('分组带中文名，且未登记分组回退为原始 code（不隐藏任何权限点）', () => {
    const groups = groupPermissions([
      perm(1, 'system:user.manage', '用户管理', 'system'),
      perm(2, 'qc_rule:publish', '规则发布', 'qc'),
      perm(3, 'brand_new:act', '新域权限', 'brand_new'),
      perm(4, 'x:y', '无分组权限'),
    ])
    expect(groups.map((group) => group.group)).toEqual(['system', 'qc', 'brand_new', '其它'])
    expect(groups[0].label).toBe('系统管理（用户/角色/租户）')
    expect(groups[1].label).toContain('质控')
    // 未登记分组：显示原始 code 而不是丢失
    expect(groups[2].label).toBe('brand_new')
    expect(groups[3].label).toBe('其它')
  })

  it('按 group_code 分组并排序，空分组归入其它', () => {
    const groups = groupPermissions([
      permission('qc_run:view', 'qc_run'),
      permission('asset:view', 'asset'),
      permission('qc_issue:view', 'qc_run'),
      permission('misc:code', ''),
    ])
    // 具名分组按编码升序在前，兜底分组「其它」固定最后。
    expect(groups.map((group) => group.group)).toEqual(['asset', 'qc_run', '其它'])
    expect(groups[1]?.items.map((item) => item.code)).toEqual(['qc_issue:view', 'qc_run:view'])
  })

  it('空输入返回空数组', () => {
    expect(groupPermissions(null)).toEqual([])
  })
})

describe('diffPermissions', () => {
  it('给出新增/移除/未变集合', () => {
    const diff = diffPermissions(['a', 'b', 'c'], ['b', 'c', 'd'])
    expect(diff).toEqual({ added: ['d'], removed: ['a'], unchanged: ['b', 'c'] })
  })

  it('清空与全新授权', () => {
    expect(diffPermissions(['a'], []).removed).toEqual(['a'])
    expect(diffPermissions([], ['a']).added).toEqual(['a'])
  })
})

describe('buildOrgTree', () => {
  it('按 parent_id 还原层级并排序', () => {
    const tree = buildOrgTree([
      unit(2, 'QC', 1),
      unit(1, 'HQ'),
      unit(3, 'TEAM', 2, 1),
      unit(4, 'TEAM2', 2, 0),
    ])
    expect(tree.map((node) => node.code)).toEqual(['HQ'])
    expect(tree[0]?.children?.map((node) => node.code)).toEqual(['QC'])
    expect(tree[0]?.children?.[0]?.children?.map((node) => node.code)).toEqual(['TEAM2', 'TEAM'])
  })

  it('父节点缺失时作为根节点保留，避免整棵树丢失', () => {
    const tree = buildOrgTree([unit(5, 'ORPHAN', 999)])
    expect(tree.map((node) => node.code)).toEqual(['ORPHAN'])
  })

  it('空输入返回空数组', () => {
    expect(buildOrgTree(undefined)).toEqual([])
  })
})

describe('permissionLabel / filterPermissionGroups', () => {
  it('分组中文名映射覆盖已知分组，未知回退 code', () => {
    expect(permissionGroupLabel('audit')).toBe('审计')
    expect(permissionGroupLabel('  log  ')).toBe('运行日志')
    expect(permissionGroupLabel('unknown_group')).toBe('unknown_group')
    expect(permissionGroupLabel('')).toBe('其它')
  })

  it('优先中文名，缺失时回退 code', () => {
    expect(permissionLabel(perm(1, 'qc_rule:publish', '规则发布', 'qc'))).toBe('规则发布')
    expect(permissionLabel(perm(2, 'qc_rule:publish', '   ', 'qc'))).toBe('qc_rule:publish')
  })

  it('按中文名/code/说明筛选，并去掉空分组', () => {
    const groups = groupPermissions([
      perm(1, 'qc_rule:publish', '规则发布', 'qc'),
      perm(2, 'qc_rule:test', '规则试跑', 'qc'),
      perm(3, 'system:user.manage', '用户管理', 'system'),
    ])
    // 中文关键字
    expect(filterPermissionGroups(groups, '发布').map((g) => g.items.length)).toEqual([1])
    // code 关键字（大小写不敏感）
    expect(filterPermissionGroups(groups, 'QC_RULE:TEST')[0].items[0].code).toBe('qc_rule:test')
    // 空关键字保持原样
    expect(filterPermissionGroups(groups, '  ')).toHaveLength(2)
    // 无匹配返回空数组（界面显示空状态）
    expect(filterPermissionGroups(groups, '不存在的权限')).toEqual([])
  })
})

describe('groupPermissionCodes（个人中心权限展示）', () => {
  it('按 resource 分组、目录顺序排序，条目用中文名兜底', () => {
    const groups = groupPermissionCodes([
      'qc_rule:publish',
      'system:user.manage',
      'qc_rule:view',
      'brand_new:act',
    ])
    expect(groups.map((group) => group.resource)).toEqual(['system', 'qc_rule', 'brand_new'])
    expect(groups[0].label).toBe('系统管理')
    expect(groups[1].label).toBe('质控规则')
    // 组内按 code 排序，展示名为「资源中文名 · 动作」
    expect(groups[1].items.map((item) => item.code)).toEqual(['qc_rule:publish', 'qc_rule:view'])
    expect(groups[1].items[0].label).toBe('质控规则 · 发布')
    // 未登记 resource 不隐藏，标题回退原始 code
    expect(groups[2].label).toBe('brand_new')
  })

  it('拿到权限目录时优先使用库内中文名', () => {
    const catalog = new Map([['qc_rule:publish', perm(1, 'qc_rule:publish', '规则发布', 'qc')]])
    const groups = groupPermissionCodes(['qc_rule:publish'], catalog)
    expect(groups[0].items[0].label).toBe('规则发布')
  })

  it('action 翻译（含复合段与未知段回退）', () => {
    expect(permissionActionLabel('view')).toBe('查看')
    expect(permissionActionLabel('user.manage')).toBe('用户管理')
    expect(permissionActionLabel('')).toBe('')
    expect(permissionActionLabel('unknown_action')).toBe('unknown_action')
  })

  it('resource 解析与空输入', () => {
    expect(permissionResource('qc_rule:publish')).toBe('qc_rule')
    expect(permissionResource('no_colon')).toBe('no_colon')
    expect(permissionCodeLabel('setting:manage')).toBe('平台配置 · 管理')
    // 复合 action 逐段翻译（system:user.manage → 系统管理 · 用户管理）
    expect(permissionCodeLabel('system:user.manage')).toBe('系统管理 · 用户管理')
    // 未登记的 action 段保留原文（不猜测）
    expect(permissionCodeLabel('qc_rule:frobnicate')).toBe('质控规则 · frobnicate')
    expect(groupPermissionCodes([])).toEqual([])
    expect(groupPermissionCodes(null)).toEqual([])
  })
})
