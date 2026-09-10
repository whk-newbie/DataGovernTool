/**
 * 路由表（frontend-design 各页面设计的落点）。
 *
 * meta.requiresAuth 暂不拦截（M1 接入登录后启用守卫），
 * meta.permission 与后端权限点（19 §二清单）一致，用于菜单与按钮级控制。
 */
import { createRouter, createWebHistory, type RouteRecordRaw } from 'vue-router'

import AppLayout from '@/components/Layout/AppLayout.vue'

/** 侧边菜单使用的路由（子路由 path 为绝对路径）。 */
export const menuRoutes: RouteRecordRaw[] = [
  {
    path: '/dashboard',
    name: 'Dashboard',
    component: () => import('@/views/Dashboard/index.vue'),
    meta: { title: '总览', icon: 'Odometer', requiresAuth: true },
  },
  {
    path: '/system/health',
    name: 'SystemHealth',
    component: () => import('@/views/System/HealthCheck.vue'),
    meta: { title: '系统健康', icon: 'Monitor', requiresAuth: true, permission: 'system:monitor:read' },
  },
]

const routes: RouteRecordRaw[] = [
  {
    path: '/',
    component: AppLayout,
    redirect: '/dashboard',
    children: menuRoutes,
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

router.afterEach((to) => {
  const title = to.meta.title as string | undefined
  document.title = title ? `${title} · RPA 数据治理平台` : 'RPA 数据治理平台'
})

export default router
