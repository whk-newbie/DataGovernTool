/**
 * 路由表与权限守卫（25-frontend-page-map.md §三、19-permission-model.md §五）。
 *
 * 约定：
 *   - `meta.permission` 为访问该页所需权限点（19 §二 清单），缺省表示仅需登录；
 *   - `meta.menuGroup` 用于侧边菜单分组；`meta.hidden` 表示不进菜单；
 *   - 守卫顺序：未登录 → /login?redirect=；已登录但画像未装载 → 拉 /me；无权限 → /403。
 */
import { createRouter, createWebHistory, type RouteRecordRaw } from 'vue-router'

import AppLayout from '@/components/Layout/AppLayout.vue'
import { useAuthStore } from '@/stores/auth'

/** 菜单分组顺序（与 25 号 §三 的表分组一致）。 */
export const MENU_GROUPS = [
  '总览',
  '任务与批次',
  '数据资产与契约',
  '质控配置',
  '质控运行与结果',
  'Agent 与系统',
] as const

/** 菜单分组类型。 */
export type MenuGroup = (typeof MENU_GROUPS)[number]

/** 路由 meta 约定。 */
declare module 'vue-router' {
  interface RouteMeta {
    title?: string
    /** 访问所需权限点；为空仅要求登录。 */
    permission?: string
    /** 侧边菜单分组。 */
    menuGroup?: MenuGroup
    /** 不进菜单（详情页、抽屉页等）。 */
    hidden?: boolean
    /** Element Plus 图标组件名。 */
    icon?: string
  }
}

/**
 * 主框架下的业务路由（侧边菜单数据源）。
 *
 * 导出供菜单构建器（router/menu.ts）与单测使用；新增页面在此登记即可进菜单，
 * 权限点写在 `meta.permission`（19 §二）。
 */
export const layoutChildren: RouteRecordRaw[] = [
  {
    path: '/dashboard',
    name: 'Dashboard',
    component: () => import('@/views/Dashboard/index.vue'),
    meta: { title: '工作台', icon: 'Odometer', menuGroup: '总览' },
  },
  {
    path: '/system/health',
    name: 'SystemHealth',
    component: () => import('@/views/System/HealthCheck.vue'),
    meta: {
      title: '系统健康',
      icon: 'Monitor',
      menuGroup: 'Agent 与系统',
      permission: 'system:role.manage',
    },
  },
  {
    path: '/system/settings',
    name: 'SystemSettings',
    component: () => import('@/views/System/Settings.vue'),
    meta: {
      title: '平台配置',
      icon: 'SetUp',
      menuGroup: 'Agent 与系统',
      permission: 'setting:manage',
    },
  },
  {
    // 目标系统凭证（20 §七、25 §3.6）：只登记 secret 引用、不显示明文；权限 setting:manage。
    path: '/system/credentials',
    name: 'SystemCredentials',
    component: () => import('@/views/System/Credentials.vue'),
    meta: {
      title: '凭证管理',
      icon: 'Lock',
      menuGroup: 'Agent 与系统',
      permission: 'setting:manage',
    },
  },
  {
    path: '/system/audit',
    name: 'SystemAudit',
    component: () => import('@/views/System/Audit.vue'),
    meta: {
      title: '审计检索',
      icon: 'Document',
      menuGroup: 'Agent 与系统',
      permission: 'audit:view',
    },
  },
  {
    path: '/agent/list',
    name: 'AgentList',
    component: () => import('@/views/Agent/List.vue'),
    meta: {
      title: 'Agent 监控',
      icon: 'Cpu',
      menuGroup: 'Agent 与系统',
      permission: 'agent:view',
    },
  },
  {
    path: '/system/users',
    name: 'SystemUsers',
    component: () => import('@/views/System/Users.vue'),
    meta: {
      title: '用户管理',
      icon: 'User',
      menuGroup: 'Agent 与系统',
      permission: 'system:user.manage',
    },
  },
  {
    path: '/system/roles',
    name: 'SystemRoles',
    component: () => import('@/views/System/Roles.vue'),
    meta: {
      title: '角色与权限',
      icon: 'Key',
      menuGroup: 'Agent 与系统',
      permission: 'system:role.manage',
    },
  },
  {
    path: '/system/orgs',
    name: 'SystemOrgs',
    component: () => import('@/views/System/Orgs.vue'),
    meta: {
      title: '组织机构',
      icon: 'OfficeBuilding',
      menuGroup: 'Agent 与系统',
      permission: 'org:view',
    },
  },
  {
    path: '/system/dicts',
    name: 'SystemDicts',
    component: () => import('@/views/System/Dicts.vue'),
    meta: {
      title: '字典管理',
      icon: 'Notebook',
      menuGroup: 'Agent 与系统',
      permission: 'dictionary:view',
    },
  },
  {
    path: '/system/tenants',
    name: 'SystemTenants',
    component: () => import('@/views/System/Tenants.vue'),
    meta: {
      title: '租户管理',
      icon: 'School',
      menuGroup: 'Agent 与系统',
      permission: 'system:tenant.manage',
    },
  },
  {
    path: '/system/task-logs',
    name: 'SystemTaskLogs',
    component: () => import('@/views/System/TaskLogs.vue'),
    meta: {
      title: '运行日志',
      icon: 'Tickets',
      menuGroup: 'Agent 与系统',
      permission: 'task_log:view',
    },
  },
  {
    path: '/agent/manage',
    name: 'AgentManage',
    component: () => import('@/views/Agent/Manage.vue'),
    meta: {
      title: 'Agent 管理',
      icon: 'Key',
      menuGroup: 'Agent 与系统',
      permission: 'agent:view',
    },
  },
  {
    path: '/agent/:id',
    name: 'AgentDetail',
    component: () => import('@/views/Agent/Detail.vue'),
    meta: {
      title: 'Agent 详情',
      menuGroup: 'Agent 与系统',
      hidden: true,
      permission: 'agent:view',
    },
  },
  {
    path: '/task/dispatch',
    name: 'TaskDispatch',
    component: () => import('@/views/Task/Dispatch.vue'),
    meta: {
      title: '任务下发',
      icon: 'Promotion',
      menuGroup: '任务与批次',
      permission: 'task:dispatch',
    },
  },
  {
    path: '/task/templates',
    name: 'TaskTemplates',
    component: () => import('@/views/Task/Templates.vue'),
    meta: {
      title: '下发模板',
      icon: 'Files',
      menuGroup: '任务与批次',
      permission: 'task:dispatch',
    },
  },
  {
    path: '/task/monitor',
    name: 'TaskMonitor',
    component: () => import('@/views/Task/Monitor.vue'),
    meta: {
      title: '任务监控',
      icon: 'Cpu',
      menuGroup: '任务与批次',
      permission: 'task:view',
    },
  },
  {
    path: '/batch/list',
    name: 'BatchList',
    component: () => import('@/views/Batch/List.vue'),
    meta: {
      title: '采集批次',
      icon: 'Files',
      menuGroup: '任务与批次',
      permission: 'batch:view',
    },
  },
  {
    path: '/batch/:id',
    name: 'BatchDetail',
    component: () => import('@/views/Batch/Detail.vue'),
    meta: { title: '批次详情', menuGroup: '任务与批次', hidden: true, permission: 'batch:view' },
  },
  // ---------- 数据资产与契约（25 §三「资产与契约」组；19 §二 asset:* 权限）----------
  {
    path: '/asset/contracts/review',
    name: 'AssetContractReview',
    component: () => import('@/views/Asset/ContractReview.vue'),
    meta: {
      title: '表配置与契约',
      icon: 'Stamp',
      menuGroup: '质控配置',
      permission: 'asset:view',
    },
  },
  {
    path: '/asset/list',
    name: 'AssetList',
    component: () => import('@/views/Asset/List.vue'),
    meta: {
      title: '数据源',
      icon: 'Coin',
      menuGroup: '质控配置',
      permission: 'asset:view',
    },
  },
  {
    path: '/asset/:code',
    name: 'AssetDetail',
    component: () => import('@/views/Asset/Detail.vue'),
    meta: {
      title: '资产详情',
      menuGroup: '数据资产与契约',
      hidden: true,
      permission: 'asset:view',
    },
  },
  {
    path: '/asset/:code/contracts',
    name: 'AssetContracts',
    component: () => import('@/views/Asset/Contracts.vue'),
    meta: {
      title: '契约版本管理',
      menuGroup: '数据资产与契约',
      hidden: true,
      permission: 'asset:view',
    },
  },
  {
    path: '/qc/rules',
    name: 'QcRules',
    component: () => import('@/views/Qc/Rules.vue'),
    meta: {
      title: '质控规则',
      icon: 'Collection',
      menuGroup: '质控配置',
      permission: 'qc_rule:view',
    },
  },
  {
    path: '/qc/rules/:code',
    name: 'QcRuleDetail',
    component: () => import('@/views/Qc/RuleDetail.vue'),
    meta: { title: '规则详情', menuGroup: '质控配置', hidden: true, permission: 'qc_rule:view' },
  },
  {
    path: '/qc/rule-approvals',
    name: 'QcRuleApprovals',
    component: () => import('@/views/Qc/RuleApproval.vue'),
    meta: {
      title: '规则变更审批',
      icon: 'Stamp',
      menuGroup: '质控配置',
      permission: 'qc_rule:view',
    },
  },
  {
    path: '/qc/packages/import/:id',
    name: 'QcPackageRecheck',
    component: () => import('@/views/Qc/PackageRecheck.vue'),
    meta: {
      title: '导入批次复核',
      menuGroup: '质控配置',
      hidden: true,
      permission: 'qc_package:preview',
    },
  },
  {
    path: '/qc/groups',
    name: 'QcRuleGroups',
    component: () => import('@/views/Qc/RuleGroups.vue'),
    meta: {
      title: '字段规则组',
      icon: 'Grid',
      menuGroup: '质控配置',
      permission: 'qc_rule_group:view',
    },
  },
  {
    path: '/qc/templates',
    name: 'QcTemplates',
    component: () => import('@/views/Qc/Templates.vue'),
    meta: {
      title: '规则模板',
      icon: 'Document',
      menuGroup: '质控配置',
      permission: 'qc_template:view',
    },
  },

  {
    path: '/qc/template-categories',
    name: 'QcTemplateCategories',
    component: () => import('@/views/Qc/TemplateCategories.vue'),
    meta: {
      title: '模板类别',
      icon: 'Collection',
      menuGroup: '质控配置',
      permission: 'qc_template:view',
    },
  },
  {
    path: '/qc/packages/import',
    name: 'QcPackageImport',
    component: () => import('@/views/Qc/PackageImport.vue'),
    meta: {
      title: '规则包导入',
      icon: 'UploadFilled',
      menuGroup: '质控配置',
      permission: 'qc_package:import',
    },
  },
  {
    path: '/qc/exports/approvals',
    name: 'QcExportApprovals',
    component: () => import('@/views/Approval/Inbox.vue'),
    meta: {
      title: '导出审批中心',
      icon: 'Stamp',
      menuGroup: '质控运行与结果',
      permission: 'qc_run:view',
    },
  },
  {
    path: '/system/export-approvals',
    name: 'SystemExportApprovals',
    component: () => import('@/views/Approval/Inbox.vue'),
    meta: {
      title: '数据导出审批',
      icon: 'Stamp',
      menuGroup: 'Agent 与系统',
      permission: 'audit:view',
    },
  },
  {
    path: '/qc/runs',
    name: 'QcRuns',
    component: () => import('@/views/Qc/Runs.vue'),
    meta: {
      title: '质控运行',
      icon: 'DataAnalysis',
      menuGroup: '质控运行与结果',
      permission: 'qc_run:view',
    },
  },
  {
    path: '/qc/runs/:id/result',
    name: 'QcRunResult',
    component: () => import('@/views/Qc/RunDetail.vue'),
    meta: {
      title: '质控结果',
      menuGroup: '质控运行与结果',
      hidden: true,
      permission: 'qc_run:view',
    },
  },
  {
    path: '/qc/issues',
    name: 'QcIssues',
    component: () => import('@/views/Qc/Issues.vue'),
    meta: {
      title: '质控问题',
      icon: 'WarnTriangleFilled',
      menuGroup: '质控运行与结果',
      permission: 'qc_issue:view',
    },
  },
  {
    path: '/profile',
    name: 'Profile',
    component: () => import('@/views/Profile/index.vue'),
    meta: { title: '个人中心', hidden: true },
  },
]

/**
 * 路由表（导出供单测构造内存路由实例：避免"页面存在但没接上路由"这类问题逃过测试）。
 */
export const routes: RouteRecordRaw[] = [
  {
    path: '/login',
    name: 'Login',
    component: () => import('@/views/Login/index.vue'),
    meta: { title: '登录' },
  },
  {
    path: '/',
    component: AppLayout,
    redirect: '/dashboard',
    children: layoutChildren,
  },
  {
    path: '/403',
    name: 'Forbidden',
    component: () => import('@/views/Forbidden.vue'),
    meta: { title: '无访问权限' },
  },
  {
    // 25 §三：404 为公开路由（便于从告警/文档直接跳转），与通配兜底共用同一页面。
    path: '/404',
    name: 'HttpNotFound',
    component: () => import('@/views/NotFound.vue'),
    meta: { title: '页面不存在' },
  },
  {
    path: '/:pathMatch(.*)*',
    name: 'NotFound',
    component: () => import('@/views/NotFound.vue'),
    meta: { title: '页面不存在' },
  },
]

const router = createRouter({
  history: createWebHistory(),
  routes,
})

router.beforeEach(async (to) => {
  const authStore = useAuthStore()

  // 1) 登录页：已登录直接回工作台（避免重复登录）。
  if (to.name === 'Login') {
    return authStore.isAuthenticated ? { path: '/dashboard' } : true
  }

  // 2) 未登录：跳登录页并记录回跳地址。
  if (!authStore.isAuthenticated) {
    return { path: '/login', query: { redirect: to.fullPath } }
  }

  // 3) 刷新页面后画像为空：先恢复画像与权限点（失败即会话失效）。
  if (!authStore.profileLoaded) {
    const restored = await authStore.restoreSession()
    if (!restored) {
      return { path: '/login', query: { redirect: to.fullPath } }
    }
  }

  // 4) 权限不足：跳 403（带来源路径与缺失权限点，便于排障）。
  const permission = to.meta.permission
  if (permission && !authStore.hasPermission(permission)) {
    return { path: '/403', query: { from: to.fullPath, permission } }
  }
  return true
})

router.afterEach((to) => {
  const title = to.meta.title as string | undefined
  document.title = title ? `${title} · RPA 数据治理平台` : 'RPA 数据治理平台'
})

export default router
