/**
 * 系统管理页纯逻辑单测（权限点分组 / 授权差异 / 组织树）。
 */
import { describe, expect, it } from 'vitest'

import type { SystemOrgUnit, SystemPermission } from '@/api/systemManage'
import { buildOrgTree, diffPermissions, groupPermissions } from '@/views/System/manage'

/** 构造权限点。 */
function permission(code: string, group: string): SystemPermission {
  return { permission_id: code.length, code, name: code, group_code: group }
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
