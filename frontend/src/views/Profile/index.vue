<script setup lang="ts">
/**
 * 个人中心（25-frontend-page-map.md §3.1）：展示当前用户、租户、角色、权限点与数据范围。
 *
 * 权限清单直接来自登录/`/me` 响应（19 §五），便于排障时确认"为什么看不到某菜单"。
 */
import { computed } from 'vue'

import { useAuthStore } from '@/stores/auth'

const authStore = useAuthStore()

/** 权限点排序展示。 */
const permissions = computed(() => [...(authStore.permissionCodes ?? [])].sort())
/** 数据范围展示：空数组表示无范围（19 §4.2）。 */
const scopeText = computed(() =>
  authStore.orgUnitScopes.length > 0 ? authStore.orgUnitScopes.join(', ') : '全租户 / 未限制',
)
</script>

<template>
  <el-card shadow="never">
    <template #header>个人中心</template>

    <el-descriptions :column="2" border>
      <el-descriptions-item label="用户名">{{ authStore.user?.username }}</el-descriptions-item>
      <el-descriptions-item label="姓名">{{
        authStore.user?.full_name || '—'
      }}</el-descriptions-item>
      <el-descriptions-item label="邮箱">{{ authStore.user?.email || '—' }}</el-descriptions-item>
      <el-descriptions-item label="平台管理员">
        {{ authStore.isPlatformAdmin ? '是' : '否' }}
      </el-descriptions-item>
      <el-descriptions-item label="租户">
        {{ authStore.tenant?.display_name || authStore.tenant?.name || '—' }}
      </el-descriptions-item>
      <el-descriptions-item label="数据范围">{{ scopeText }}</el-descriptions-item>
    </el-descriptions>

    <h3 class="profile__section">角色</h3>
    <el-tag v-for="role in authStore.roles" :key="role.code" class="profile__tag" effect="plain">
      {{ role.name }}（{{ role.code }}）
    </el-tag>
    <el-empty v-if="authStore.roles.length === 0" description="无角色" :image-size="60" />

    <h3 class="profile__section">权限点（{{ permissions.length }}）</h3>
    <el-tag v-for="code in permissions" :key="code" class="profile__tag" type="info" effect="plain">
      {{ code }}
    </el-tag>
  </el-card>
</template>

<style scoped>
.profile__section {
  margin: 20px 0 8px;
  font-size: 14px;
}

.profile__tag {
  margin: 0 6px 6px 0;
}
</style>
