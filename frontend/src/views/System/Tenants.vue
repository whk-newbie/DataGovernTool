<script setup lang="ts">
/**
 * 租户管理（25 §3.6 `/system/tenants`；19 §六）。
 *
 * 仅平台管理员可见（后端 `system:tenant.manage` + 平台管理员校验，非平台管理员返回 403）。
 * 只读：租户编码/名称/状态/有效成员数/绑定资产数。租户创建与编辑属后续实现。
 */
import { Refresh } from '@element-plus/icons-vue'
import { onMounted, ref } from 'vue'

import { listTenants, type SystemTenant } from '@/api/systemManage'
import type { ApiError } from '@/types/api'
import { ENTITY_STATUS_LABELS, enumLabel } from '@/utils/enums'
import { formatDateTime } from '@/utils/format'

const tenants = ref<SystemTenant[]>([])
const loading = ref(false)
const errorMessage = ref('')

/** 加载租户列表。 */
async function load(): Promise<void> {
  loading.value = true
  errorMessage.value = ''
  try {
    const result = await listTenants()
    tenants.value = result.items ?? []
  } catch (error) {
    const apiError = error as ApiError
    errorMessage.value = `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <el-card shadow="never">
    <template #header>
      <div class="tenants__header">
        <span>租户管理（{{ tenants.length }}）</span>
        <el-button size="small" :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
      </div>
    </template>

    <el-alert
      v-if="errorMessage"
      type="error"
      :closable="false"
      show-icon
      :title="errorMessage"
      class="tenants__notice"
    />

    <el-table v-loading="loading" :data="tenants" stripe>
      <el-table-column prop="code" label="租户编码" min-width="140" />
      <el-table-column prop="name" label="名称" min-width="160" />
      <el-table-column prop="display_name" label="显示名" min-width="160" />
      <el-table-column label="状态" width="110">
        <template #default="{ row }">
          <el-tag :type="row.status === 'active' ? 'success' : 'info'" size="small" effect="plain">
            {{ enumLabel(ENTITY_STATUS_LABELS, row.status) }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column prop="user_count" label="有效成员" width="110" />
      <el-table-column prop="asset_count" label="绑定资产" width="110" />
      <el-table-column label="创建时间" width="180">
        <template #default="{ row }">{{ formatDateTime(row.created_at) }}</template>
      </el-table-column>
    </el-table>
  </el-card>
</template>

<style scoped>
.tenants__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.tenants__notice {
  margin-bottom: 12px;
}
</style>
