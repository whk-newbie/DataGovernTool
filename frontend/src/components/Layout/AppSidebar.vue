<script setup lang="ts">
/**
 * 侧边菜单：由 router.layoutChildren + router/menu.ts 构建，按权限点过滤（19 §五）。
 *
 * 图标通过 Element Plus 图标组件名动态渲染（meta.icon），未声明图标时只显示文字。
 */
import * as ElementPlusIcons from '@element-plus/icons-vue'
import { computed, type Component } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import { onMounted, ref } from 'vue'

import { fetchSceneMenus, type SceneMenuItem } from '@/api/system'
import { layoutChildren } from '@/router'
import { buildMenuSections } from '@/router/menu'
import { useAuthStore } from '@/stores/auth'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

/** 可见菜单分组（权限过滤在构建器内完成，与路由守卫同口径）。 */
const sections = computed(() =>
  buildMenuSections(layoutChildren, (code) => authStore.hasPermission(code)),
)

/** 当前激活菜单。 */
const activeMenu = computed(() => route.path)

/**
 * 业务场景菜单（由 workflow 侧上报，25 §三）。
 *
 * 与静态菜单的关系：静态菜单来自 router（平台自身页面），场景菜单来自 `scene_menus` 表
 * （workflow 声明的业务场景，如"儿童采集/儿童质控结果"）。两者**合并渲染**，
 * 按 `group_title` 分组；权限与租户过滤都在后端完成。
 */
const sceneMenus = ref<SceneMenuItem[]>([])

/** 按分组归并场景菜单（保留上报顺序）。 */
const sceneSections = computed(() => {
  const groups = new Map<string, SceneMenuItem[]>()
  for (const item of sceneMenus.value) {
    const group = item.group_title?.trim() || '业务场景'
    const list = groups.get(group) ?? []
    list.push(item)
    groups.set(group, list)
  }
  return [...groups.entries()].map(([group, items]) => ({ group, items }))
})

/** 载入场景菜单（失败不阻塞菜单渲染：静态菜单照常可用）。 */
async function loadSceneMenus(): Promise<void> {
  try {
    const result = await fetchSceneMenus()
    sceneMenus.value = result.items ?? []
  } catch {
    sceneMenus.value = []
  }
}

/** 打开场景菜单：平台内路由走 router，外部链接新窗口打开。 */
function openScene(item: SceneMenuItem): void {
  if (item.target_kind === 'external_url') {
    window.open(item.target, '_blank', 'noopener,noreferrer')
    return
  }
  void router.push(item.target)
}

const icons = ElementPlusIcons as unknown as Record<string, Component>

/** 解析图标组件；未登记或拼写错误时返回 undefined，不阻塞菜单渲染。 */
function iconOf(name?: string): Component | undefined {
  return name ? icons[name] : undefined
}
onMounted(() => {
  void loadSceneMenus()
})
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

      <!-- 业务场景（workflow 上报）：与静态菜单同样式，外链明确标注 -->
      <el-sub-menu
        v-for="section in sceneSections"
        :key="`scene-${section.group}`"
        :index="`scene-${section.group}`"
      >
        <template #title>
          <span class="app-sidebar__group">{{ section.group }}</span>
        </template>
        <el-menu-item
          v-for="item in section.items"
          :key="item.scene_code"
          :index="`scene-${item.scene_code}`"
          @click="openScene(item)"
        >
          <el-icon v-if="iconOf(item.icon)">
            <component :is="iconOf(item.icon)" />
          </el-icon>
          <span>{{ item.title }}</span>
          <!-- 外部链接明确标注：避免用户以为是平台页面（钓鱼面防护的界面侧一环） -->
          <el-tag
            v-if="item.target_kind === 'external_url'"
            size="small"
            type="warning"
            effect="plain"
            >外部</el-tag
          >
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
