<script setup lang="ts">
/**
 * 侧边菜单：由 router.layoutChildren + router/menu.ts 构建，按权限点过滤（19 §五）。
 *
 * 图标通过 Element Plus 图标组件名动态渲染（meta.icon），未声明图标时只显示文字。
 */
import * as ElementPlusIcons from '@element-plus/icons-vue'
import { computed, type Component } from 'vue'
import { useRoute } from 'vue-router'

import { layoutChildren } from '@/router'
import { buildMenuSections } from '@/router/menu'
import { useAuthStore } from '@/stores/auth'

const route = useRoute()
const authStore = useAuthStore()

/** 可见菜单分组（权限过滤在构建器内完成，与路由守卫同口径）。 */
const sections = computed(() =>
  buildMenuSections(layoutChildren, (code) => authStore.hasPermission(code)),
)

/** 当前激活菜单。 */
const activeMenu = computed(() => route.path)

const icons = ElementPlusIcons as unknown as Record<string, Component>

/** 解析图标组件；未登记或拼写错误时返回 undefined，不阻塞菜单渲染。 */
function iconOf(name?: string): Component | undefined {
  return name ? icons[name] : undefined
}
</script>

<template>
  <div class="app-sidebar">
    <div class="app-sidebar__brand">RPA 数据治理平台</div>
    <el-menu
      :default-active="activeMenu"
      router
      background-color="#1f2d3d"
      text-color="#c0c4cc"
      active-text-color="#ffffff"
    >
      <el-sub-menu v-for="section in sections" :key="section.group" :index="section.group">
        <template #title>
          <span class="app-sidebar__group">{{ section.group }}</span>
        </template>
        <el-menu-item v-for="item in section.items" :key="item.path" :index="item.path">
          <el-icon v-if="iconOf(item.icon)">
            <component :is="iconOf(item.icon)" />
          </el-icon>
          <span>{{ item.title }}</span>
        </el-menu-item>
      </el-sub-menu>
    </el-menu>
  </div>
</template>

<style scoped>
.app-sidebar {
  height: 100%;
  overflow-y: auto;
}

.app-sidebar__brand {
  height: 56px;
  line-height: 56px;
  padding: 0 16px;
  color: #fff;
  font-size: 15px;
  font-weight: 600;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
}

.app-sidebar__group {
  font-size: 13px;
  letter-spacing: 0.5px;
}

.app-sidebar :deep(.el-menu) {
  border-right: none;
}
</style>
