<script setup lang="ts">
/**
 * 顶部栏：面包屑 + 就绪状态指示灯 + 用户区占位（M1 接入登录后完善）。
 */
import { onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'

import { fetchReadiness } from '@/api/system'
import { useUserStore } from '@/stores/user'

const route = useRoute()
const userStore = useUserStore()

/** 后端就绪状态：ok 表示全部依赖可用。 */
const readyState = ref<'unknown' | 'ok' | 'degraded'>('unknown')

/** 探测后端就绪状态；失败不打断页面，仅置为降级态。 */
async function refreshReadiness(): Promise<void> {
  try {
    const report = await fetchReadiness()
    readyState.value = report.status === 'ready' ? 'ok' : 'degraded'
  } catch {
    readyState.value = 'degraded'
  }
}

onMounted(refreshReadiness)
</script>

<template>
  <div class="app-header">
    <el-breadcrumb separator="/">
      <el-breadcrumb-item>首页</el-breadcrumb-item>
      <el-breadcrumb-item>{{ route.meta.title ?? '未命名页面' }}</el-breadcrumb-item>
    </el-breadcrumb>

    <div class="app-header__right">
      <el-tag v-if="readyState === 'ok'" type="success" effect="plain" size="small">依赖就绪</el-tag>
      <el-tag v-else-if="readyState === 'degraded'" type="danger" effect="plain" size="small">依赖异常</el-tag>
      <el-tag v-else type="info" effect="plain" size="small">检测中</el-tag>
      <span class="app-header__user">{{ userStore.profile?.display_name ?? '未登录' }}</span>
    </div>
  </div>
</template>

<style scoped>
.app-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  height: 56px;
  padding: 0 20px;
}

.app-header__right {
  display: flex;
  align-items: center;
  gap: 12px;
}

.app-header__user {
  color: var(--el-text-color-regular);
  font-size: 14px;
}
</style>
