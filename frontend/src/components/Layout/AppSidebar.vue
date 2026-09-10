<script setup lang="ts">
/**
 * 侧边菜单：由 router.menuRoutes 生成，按 meta.permission 过滤（19 §二）。
 */
import { computed } from 'vue'
import { useRoute } from 'vue-router'

import { menuRoutes } from '@/router'
import { useUserStore } from '@/stores/user'

const route = useRoute()
const userStore = useUserStore()

/** 可见菜单：无权限要求的条目对已登录用户始终可见。 */
const visibleMenus = computed(() =>
  menuRoutes.filter((item) => {
    const permission = item.meta?.permission as string | undefined
    return !permission || !userStore.isAuthenticated || userStore.hasPermission(permission)
  }),
)

/** 当前激活菜单。 */
const activeMenu = computed(() => route.path)
</script>

<template>
  <div class="app-sidebar">
    <div class="app-sidebar__brand">RPA 数据治理平台</div>
    <el-menu :default-active="activeMenu" router background-color="#1f2d3d" text-color="#c0c4cc"
      active-text-color="#ffffff">
      <el-menu-item v-for="item in visibleMenus" :key="item.path" :index="item.path">
        <span>{{ item.meta?.title }}</span>
      </el-menu-item>
    </el-menu>
  </div>
</template>

<style scoped>
.app-sidebar__brand {
  height: 56px;
  line-height: 56px;
  padding: 0 16px;
  color: #fff;
  font-size: 15px;
  font-weight: 600;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
}

.app-sidebar :deep(.el-menu) {
  border-right: none;
}
</style>
