<script setup lang="ts">
/**
 * 404 页面（25 §三：`/404` 公开路由 + SPA 通配兜底）。
 *
 * 用途：
 *   1. 未知路径（`/:pathMatch(.*)*`）兜底；
 *   2. 显式 `/404`：便于从告警、运维文档或旧收藏夹链接直接跳转；
 *   3. 展示"用户实际访问的路径"，减少"我明明点了却说不存在"的排障成本。
 *
 * 与 403 的分工：403 = 已登录但权限不足（守卫跳转，带缺失权限点）；
 * 404 = 路径不存在（不区分是否登录，避免向未登录用户泄露"该路径存在但无权"）。
 */
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'

const route = useRoute()
const router = useRouter()

/** 用户实际访问的路径（含查询串，便于复制排查）。 */
const attempted = computed(() => {
  if (route.path === '/404') {
    const from = route.query.from
    return typeof from === 'string' && from ? from : ''
  }
  return route.fullPath
})

/** 返回上一页（无历史时回到工作台）。 */
function goBack(): void {
  if (window.history.length > 1) {
    router.back()
    return
  }
  void router.push('/dashboard')
}
</script>

<template>
  <el-result icon="warning" title="404" sub-title="页面不存在或已被移除">
    <template #extra>
      <p v-if="attempted" class="not-found__detail">访问路径：{{ attempted }}</p>
      <p class="not-found__hint">
        如果是旧链接或收藏夹，请从左侧菜单重新进入；接口返回 404 与页面 404 是两回事，
        接口问题请看响应的 trace_id。
      </p>
      <el-button type="primary" @click="router.push('/dashboard')">返回工作台</el-button>
      <el-button @click="goBack">返回上一页</el-button>
    </template>
  </el-result>
</template>

<style scoped>
.not-found__detail {
  margin: 0 0 6px;
  font-family: var(--el-font-family-mono, monospace);
  color: var(--el-text-color-regular);
}

.not-found__hint {
  max-width: 520px;
  margin: 0 auto 12px;
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  line-height: 1.6;
}
</style>
