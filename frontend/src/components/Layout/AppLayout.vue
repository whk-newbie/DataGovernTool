<script setup lang="ts">
/**
 * 主布局：左侧菜单 + 顶部栏 + 内容区（技术栈与架构拓扑 §3.2）。
 */
import AppHeader from '@/components/Layout/AppHeader.vue'
import AppSidebar from '@/components/Layout/AppSidebar.vue'
</script>

<template>
  <el-container class="app-layout">
    <el-aside width="220px" class="app-layout__aside">
      <AppSidebar />
    </el-aside>
    <el-container>
      <el-header height="56px" class="app-layout__header">
        <AppHeader />
      </el-header>
      <el-main class="app-layout__main">
        <router-view />
      </el-main>
    </el-container>
  </el-container>
</template>

<style scoped>
.app-layout {
  height: 100vh;
}

.app-layout__aside {
  background-color: #1f2d3d;
  overflow-y: auto;
}

.app-layout__header {
  padding: 0;
  border-bottom: 1px solid var(--el-border-color-light);
  background-color: #fff;
}

.app-layout__main {
  background-color: #f5f7fa;
}
</style>
