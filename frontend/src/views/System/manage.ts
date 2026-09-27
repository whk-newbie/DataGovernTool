/**
 * 系统管理页纯逻辑（权限点分组、授权差异、组织树）——便于单测。
 */
import type { SystemOrgUnit, SystemPermission } from '@/api/systemManage'

/** 无分组权限点的兜底分组名（固定排在最后）。 */
export const FALLBACK_GROUP = '其它'

/**
 * 权限分组的中文名（键为后端 `permissions.group_code`，19 §2.2 权限点目录）。
 *
 * 为什么在前端维护映射：`group_code` 是**授权判断用的机器标识**（随 code 一起入库、
 * 参与 RBAC 计算），不适合改成中文；而授权界面是给管理员看的，必须显示中文。
 * 未登记的新分组不会被隐藏——`permissionGroupLabel` 会回退为原始 code（宁可显示英文也不丢项）。
 */
export const PERMISSION_GROUP_LABELS: Record<string, string> = {
  system: '系统管理（用户/角色/租户）',
  org: '组织机构',
  workflow: '工作流',
  agent: 'Agent 管理',
  asset: '资产与契约',
  task: '任务下发',
  batch: '采集批次',
  qc: '质控（规则/模板/运行/问题/规则包）',
  dictionary: '数据字典',
  audit: '审计',
  log: '运行日志',
  artifact: '文件与产物',
  setting: '平台配置',
}

/** 分组展示顺序（与 19 §2.2 目录顺序一致；未登记的分组排在已登记之后）。 */
const PERMISSION_GROUP_ORDER = Object.keys(PERMISSION_GROUP_LABELS)

/** 取分组中文名；未登记时回退为原始 code。 */
export function permissionGroupLabel(groupCode: string | null | undefined): string {
  const code = (groupCode ?? '').trim()
  if (!code) {
    return FALLBACK_GROUP
  }
  return PERMISSION_GROUP_LABELS[code] ?? code
}

/** 权限点展示名：优先中文名，缺失时回退为 code（保证任何情况下都点得清楚）。 */
export function permissionLabel(permission: SystemPermission): string {
  const name = permission.name?.trim()
  return name && name.length > 0 ? name : permission.code
}

/** 权限点分组（按 group_code 聚合，组内按编码排序，组间按目录顺序排序）。 */
export interface PermissionGroup {
  group: string
  /** 分组中文名（用于界面标题）。 */
  label: string
  items: SystemPermission[]
}

/**
 * 按 group_code 分组权限点目录（供授权界面渲染 checkbox 组）。
 *
 * 排序：组内按 `code` 升序（稳定、与后端目录一致）；组间按 19 §2.2 的目录顺序，
 * 未登记的分组按 code 升序排在后面，兜底分组「其它」固定最后。
 */
export function groupPermissions(
  permissions: SystemPermission[] | null | undefined,
): PermissionGroup[] {
  const groups = new Map<string, SystemPermission[]>()
  for (const permission of permissions ?? []) {
    const group = permission.group_code?.trim() || FALLBACK_GROUP
    const list = groups.get(group) ?? []
    list.push(permission)
    groups.set(group, list)
  }
  return [...groups.entries()]
    .map(([group, items]) => ({
      group,
      label: permissionGroupLabel(group),
      items: [...items].sort((left, right) => left.code.localeCompare(right.code)),
    }))
    .sort((left, right) => {
      const leftIndex = PERMISSION_GROUP_ORDER.indexOf(left.group)
      const rightIndex = PERMISSION_GROUP_ORDER.indexOf(right.group)
      // 兜底分组固定最后
      if (left.group === FALLBACK_GROUP) {
        return 1
      }
      if (right.group === FALLBACK_GROUP) {
        return -1
      }
      if (leftIndex >= 0 && rightIndex >= 0) {
        return leftIndex - rightIndex
      }
      if (leftIndex >= 0) {
        return -1
      }
      if (rightIndex >= 0) {
        return 1
      }
      return left.group.localeCompare(right.group)
    })
}

/**
 * 按关键字过滤权限分组（匹配中文名、code 或说明，大小写不敏感）。
 *
 * 65 个权限点平铺勾选很难找，故提供筛选；过滤后空分组直接去掉，避免留一堆空标题。
 */
export function filterPermissionGroups(
  groups: PermissionGroup[],
  keyword: string,
): PermissionGroup[] {
  const needle = keyword.trim().toLowerCase()
  if (needle === '') {
    return groups
  }
  const result: PermissionGroup[] = []
  for (const group of groups) {
    const items = group.items.filter(
      (item) =>
        permissionLabel(item).toLowerCase().includes(needle) ||
        item.code.toLowerCase().includes(needle) ||
        (item.description ?? '').toLowerCase().includes(needle),
    )
    if (items.length > 0) {
      result.push({ ...group, items })
    }
  }
  return result
}

/**
 * 权限点 **resource 段**的中文名（19 §2.2 权限点目录）。
 *
 * 用途：个人中心等**普通用户也能看到**的位置只有权限 code（`/auth/me` 返回 code 列表，
 * 而权限点目录 `/system/permissions` 需要 `system:role.manage`）。此时按 resource 分组并显示中文，
 * 比一排 `qc_rule:publish` 可读得多；拿到目录（管理员）时优先用库里的中文名。
 * 未登记的 resource 回退为原始 code——不隐藏、不猜测。
 */
export const PERMISSION_RESOURCE_LABELS: Record<string, string> = {
  system: '系统管理',
  user: '用户',
  role: '角色',
  tenant: '租户',
  org: '组织机构',
  workflow: '工作流',
  task: '任务',
  batch: '采集批次',
  agent: 'Agent',
  asset: '资产',
  contract: '契约',
  qc_rule: '质控规则',
  qc_rule_group: '规则组',
  qc_template: '质控模板',
  qc_run: '质控运行',
  qc_issue: '质控问题',
  qc_export_profile: '导出配置',
  qc_package: '规则包',
  dictionary: '数据字典',
  audit: '审计',
  task_log: '运行日志',
  artifact: '文件与产物',
  setting: '平台配置',
}

/** 权限点 **action 段**的中文名（19 §2.1 action 约定 + seed 实际用例）。 */
export const PERMISSION_ACTION_LABELS: Record<string, string> = {
  view: '查看',
  create: '新建',
  edit: '编辑',
  update: '编辑',
  delete: '删除',
  publish: '发布',
  deprecate: '停用',
  import: '导入',
  export: '导出',
  review: '复核',
  recheck: '复核',
  test: '试跑',
  download: '下载',
  manage: '管理',
  execute: '执行',
  run: '执行',
  cancel: '取消',
  dispatch: '下发',
  seal: '封存',
  unseal: '解封',
  bind: '绑定',
  resolve: '处理',
  waive: '豁免',
  register: '注册',
  revoke: '吊销',
  assign: '分配',
  preview: '预览',
  user: '用户',
  role: '角色',
  tenant: '租户',
  contract: '契约',
}

/**
 * 翻译 action 段（支持 `user.manage`、`contract.review` 这类复合写法：逐段翻译后拼接）。
 *
 * 未登记的段保留原文——宁可显示英文也不显示错的中文。
 */
export function permissionActionLabel(action: string): string {
  if (action === '') {
    return ''
  }
  return action
    .split('.')
    .map((segment) => PERMISSION_ACTION_LABELS[segment] ?? segment)
    .join('')
}

/** 权限 code 的 resource 段（`qc_rule:publish` → `qc_rule`）。 */
export function permissionResource(code: string): string {
  const index = code.indexOf(':')
  return index > 0 ? code.slice(0, index) : code
}

/** 权限点展示名（无目录数据时的兜底）：resource 中文名 + action 中文名。 */
export function permissionCodeLabel(code: string): string {
  const resource = permissionResource(code)
  const action = code.includes(':') ? code.slice(code.indexOf(':') + 1) : ''
  const label = PERMISSION_RESOURCE_LABELS[resource] ?? resource
  const actionLabel = permissionActionLabel(action)
  return actionLabel ? `${label} · ${actionLabel}` : label
}

/** 权限点展示分组（个人中心按 resource 聚合）。 */
export interface PermissionCodeGroup {
  resource: string
  label: string
  /** 组内权限项：code + 展示名（有目录时为库内中文名）。 */
  items: { code: string; label: string }[]
}

/**
 * 把权限 code 列表按 resource 分组，并按 19 §2.2 的目录顺序排序。
 *
 * `catalog` 为可选的权限目录（管理员可读）；命中时优先使用库里的中文名。
 */
export function groupPermissionCodes(
  codes: string[] | null | undefined,
  catalog?: Map<string, SystemPermission> | null,
): PermissionCodeGroup[] {
  const groups = new Map<string, { code: string; label: string }[]>()
  for (const code of codes ?? []) {
    const resource = permissionResource(code)
    const item = {
      code,
      label: catalog?.get(code)?.name?.trim() || permissionCodeLabel(code),
    }
    const list = groups.get(resource) ?? []
    list.push(item)
    groups.set(resource, list)
  }
  const ordered = Object.keys(PERMISSION_RESOURCE_LABELS)
  return [...groups.entries()]
    .map(([resource, items]) => ({
      resource,
      label: PERMISSION_RESOURCE_LABELS[resource] ?? resource,
      items: [...items].sort((left, right) => left.code.localeCompare(right.code)),
    }))
    .sort((left, right) => {
      const leftIndex = ordered.indexOf(left.resource)
      const rightIndex = ordered.indexOf(right.resource)
      if (leftIndex >= 0 && rightIndex >= 0) {
        return leftIndex - rightIndex
      }
      if (leftIndex >= 0) {
        return -1
      }
      if (rightIndex >= 0) {
        return 1
      }
      return left.resource.localeCompare(right.resource)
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
