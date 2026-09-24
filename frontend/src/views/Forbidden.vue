<script setup lang="ts">
/**
 * 403 页面（19 §五）：权限不足时由路由守卫跳转，展示缺失的权限点与来源路径。
 */
import { useRoute, useRouter } from 'vue-router'

import { useAuthStore } from '@/stores/auth'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

/** 缺失的权限点（守卫透传）。 */
const permission = route.query.permission as string | undefined
/** 触发拦截的来源路径。 */
const from = route.query.from as string | undefined

/** 重新登录：清理会话后回登录页（用于切换账号）。 */
async function reLogin(): Promise<void> {
  await authStore.logout()
  await router.push({ path: '/login' })
}
</script>

<template>
  <el-result icon="warning" title="403" sub-title="当前账号无权访问该页面">
    <template #extra>
      <p v-if="from" class="forbidden__detail">目标页面：{{ from }}</p>
      <p v-if="permission" class="forbidden__detail">所需权限点：{{ permission }}</p>
      <el-button type="primary" @click="router.push('/dashboard')">返回工作台</el-button>
      <el-button @click="reLogin">切换账号</el-button>
    </template>
  </el-result>
</template>

<style scoped>
.forbidden__detail {
  margin: 4px 0;
  color: var(--el-text-color-secondary);
  font-size: 13px;
}
</style>
