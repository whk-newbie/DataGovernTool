/**
 * 系统管理页纯逻辑（权限点分组、授权差异、组织树）——便于单测。
 */
import type { SystemOrgUnit, SystemPermission } from '@/api/systemManage'

/** 无分组权限点的兜底分组名（固定排在最后）。 */
export const FALLBACK_GROUP = '其它'

/** 权限点分组（按 group_code 聚合，组内按编码排序，组间按编码排序）。 */
export interface PermissionGroup {
  group: string
  items: SystemPermission[]
}

/** 按 group_code 分组权限点目录（供授权界面渲染 checkbox 组）。 */
export function groupPermissions(
  permissions: SystemPermission[] | null | undefined,
): PermissionGroup[] {
  const groups = new Map<string, SystemPermission[]>()
  for (const permission of permissions ?? []) {
    const group = permission.group_code?.trim() || '其它'
    const list = groups.get(group) ?? []
    list.push(permission)
    groups.set(group, list)
  }
  // 排序：具名分组按编码升序在前，兜底分组「其它」固定排最后（不依赖 locale 行为）。
  return [...groups.entries()]
    .map(([group, items]) => ({
      group,
      items: [...items].sort((left, right) => left.code.localeCompare(right.code)),
    }))
    .sort((left, right) => {
      if (left.group === FALLBACK_GROUP) {
        return 1
      }
      if (right.group === FALLBACK_GROUP) {
        return -1
      }
      return left.group.localeCompare(right.group)
    })
}

/** 授权差异（保存前预览与审计展示）。 */
export interface PermissionDiff {
  added: string[]
  removed: string[]
  unchanged: string[]
}

/** 计算权限集合差异（before → after）。 */
export function diffPermissions(before: string[], after: string[]): PermissionDiff {
  const beforeSet = new Set(before)
  const afterSet = new Set(after)
  const added = [...afterSet].filter((code) => !beforeSet.has(code)).sort()
  const removed = [...beforeSet].filter((code) => !afterSet.has(code)).sort()
  const unchanged = [...afterSet].filter((code) => beforeSet.has(code)).sort()
  return { added, removed, unchanged }
}

/** 组织树节点（Element Plus el-table 的 tree-props 结构）。 */
export interface OrgTreeNode extends SystemOrgUnit {
  children?: OrgTreeNode[]
}

/**
 * 由扁平组织单元还原层级树。
 *
 * 规则：`parent_id` 指向父节点即挂载；父节点缺失（NULL/0/不在列表）视为根节点，
 * 避免因数据不完整导致整棵树丢失；同级按 sort_order、再按 code 排序。
 */
export function buildOrgTree(units: SystemOrgUnit[] | null | undefined): OrgTreeNode[] {
  const list = units ?? []
  const nodes = new Map<number, OrgTreeNode>()
  for (const unit of list) {
    nodes.set(unit.org_unit_id, { ...unit })
  }

  const roots: OrgTreeNode[] = []
  for (const unit of list) {
    const node = nodes.get(unit.org_unit_id) as OrgTreeNode
    const parentId = unit.parent_id ?? 0
    const parent = parentId > 0 ? nodes.get(parentId) : undefined
    if (parent && parent.org_unit_id !== node.org_unit_id) {
      parent.children = parent.children ?? []
      parent.children.push(node)
    } else {
      roots.push(node)
    }
  }

  const sortNodes = (items: OrgTreeNode[]): void => {
    items.sort(
      (left, right) => left.sort_order - right.sort_order || left.code.localeCompare(right.code),
    )
    for (const item of items) {
      if (item.children) {
        sortNodes(item.children)
      }
    }
  }
  sortNodes(roots)
  return roots
}
