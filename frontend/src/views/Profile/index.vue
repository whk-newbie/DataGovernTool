<script setup lang="ts">
/**
 * 个人中心（25-frontend-page-map.md §3.1）：展示当前用户、租户、角色、权限点与数据范围。
 *
 * 权限清单直接来自登录/`/me` 响应（19 §五），便于排障时确认"为什么看不到某菜单"。
 */
import { computed, onMounted, ref } from 'vue'

import { listPermissions, type SystemPermission } from '@/api/systemManage'
import { useAuthStore } from '@/stores/auth'
import { groupPermissionCodes } from '@/views/System/manage'

const authStore = useAuthStore()

/** 权限点排序展示。 */
const permissions = computed(() => [...(authStore.permissionCodes ?? [])].sort())

/**
 * 权限点目录（code → 中文名）。
 *
 * 说明：目录接口需要 `system:role.manage`（19 §六），普通用户读不到——读不到就按 resource 分组
 * 显示"资源中文名 · 动作"，而不是让用户面对一排 `qc_rule:publish`。
 */
const catalog = ref<Map<string, SystemPermission>>(new Map())
const catalogReadable = ref(false)
onMounted(async () => {
  try {
    const result = await listPermissions()
    const map = new Map<string, SystemPermission>()
    for (const item of result.items ?? []) {
      map.set(item.code, item)
    }
    catalog.value = map
    catalogReadable.value = map.size > 0
  } catch {
    /* 无 system:role.manage：保持按 resource 的中文分组与 code 兜底 */
  }
})

/** 按资源分组展示权限（组标题中文，条目优先用库内中文名）。 */
const permissionGroups = computed(() => groupPermissionCodes(permissions.value, catalog.value))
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
    <div v-for="group in permissionGroups" :key="group.resource" class="profile__perm-group">
      <span class="profile__perm-group-name">{{ group.label }}</span>
      <el-tooltip v-for="item in group.items" :key="item.code" :content="item.code" placement="top">
        <el-tag class="profile__tag" type="info" effect="plain">{{ item.label }}</el-tag>
      </el-tooltip>
    </div>
    <el-alert
      v-if="permissions.length > 0 && !catalogReadable"
      class="profile__perm-tip"
      type="info"
      :closable="false"
      show-icon
      title="已按资源分组显示中文名；条目详情（精确 code）可鼠标悬停查看"
    />
  </el-card>
</template>

<style scoped>
.profile__perm-group {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-bottom: 6px;
}

.profile__perm-group-name {
  min-width: 84px;
  color: var(--el-text-color-secondary);
  font-size: 12px;
}

.profile__perm-tip {
  margin-top: 10px;
}

.profile__section {
  margin: 20px 0 8px;
  font-size: 14px;
}

.profile__tag {
  margin: 0 6px 6px 0;
}
</style>
