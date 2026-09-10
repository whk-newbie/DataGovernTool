<script setup lang="ts">
/**
 * 404 页面：SPA 兜底路由。
 */
</script>

<template>
  <el-result icon="warning" title="404" sub-title="页面不存在或已被移除">
    <template #extra>
      <el-button type="primary" @click="$router.push('/dashboard')">返回总览</el-button>
    </template>
  </el-result>
</template>
