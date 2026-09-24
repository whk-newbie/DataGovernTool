<script setup lang="ts">
/**
 * 顶部栏：面包屑 + 依赖就绪指示灯 + 用户菜单（个人中心 / 登出）。
 *
 * 就绪指示灯复用后端 /readyz（24 §七）：依赖异常时红标提示，但不打断页面使用。
 */
import { ArrowDown } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import { fetchReadiness } from '@/api/system'
import { useAuthStore } from '@/stores/auth'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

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

/** 登出：清会话后回登录页（后端吊销失败不阻塞）。 */
async function handleLogout(): Promise<void> {
  await authStore.logout()
  ElMessage.success('已退出登录')
  await router.push({ path: '/login' })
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
      <el-tag v-if="readyState === 'ok'" type="success" effect="plain" size="small"
        >依赖就绪</el-tag
      >
      <el-tag v-else-if="readyState === 'degraded'" type="danger" effect="plain" size="small">
        依赖异常
      </el-tag>
      <el-tag v-else type="info" effect="plain" size="small">检测中</el-tag>

      <el-tag v-if="authStore.tenant" type="info" effect="plain" size="small">
        {{ authStore.tenant.display_name || authStore.tenant.name }}
      </el-tag>

      <el-dropdown>
        <span class="app-header__user">
          {{ authStore.displayName || '未登录' }}
          <el-icon><ArrowDown /></el-icon>
        </span>
        <template #dropdown>
          <el-dropdown-menu>
            <el-dropdown-item @click="router.push('/profile')">个人中心</el-dropdown-item>
            <el-dropdown-item divided @click="handleLogout">退出登录</el-dropdown-item>
          </el-dropdown-menu>
        </template>
      </el-dropdown>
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
  display: inline-flex;
  align-items: center;
  gap: 4px;
  color: var(--el-text-color-regular);
  font-size: 14px;
  cursor: pointer;
  outline: none;
}
</style>
