<script setup lang="ts">
/**
 * 组织机构（25 §3.6 `/system/orgs`；19 §4.2 机构数据范围）。
 *
 * 只读：以树形表格展示层级（`buildOrgTree` 按 parent_id 还原，父节点缺失时保留为根），
 * 展示机构类型/状态/成员数。机构与范围的编辑属后续实现。
 */
import { Refresh } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, ref } from 'vue'

import { listOrgUnits, type SystemOrgUnit } from '@/api/systemManage'
import type { ApiError } from '@/types/api'
import { ENTITY_STATUS_LABELS, enumLabel, ORG_TYPE_LABELS } from '@/utils/enums'
import { buildOrgTree } from '@/views/System/manage'

const units = ref<SystemOrgUnit[]>([])
const loading = ref(false)

/** 层级树（el-table tree-props）。 */
const tree = computed(() => buildOrgTree(units.value))

/** 加载组织单元。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await listOrgUnits()
    units.value = result.items ?? []
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <el-card shadow="never">
    <template #header>
      <div class="orgs__header">
        <span>组织机构（{{ units.length }}）</span>
        <el-button size="small" :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
      </div>
    </template>

    <el-alert
      type="info"
      :closable="false"
      show-icon
      class="orgs__notice"
      title="只读视图：机构与数据范围的编辑属后续实现（后端接口待补）；用户会话的机构范围决定其可见数据（19 §4.2）"
    />

    <el-table
      v-loading="loading"
      :data="tree"
      row-key="org_unit_id"
      default-expand-all
      :tree-props="{ children: 'children' }"
    >
      <el-table-column prop="name" label="机构名称" min-width="200" />
      <el-table-column prop="code" label="编码" width="140" />
      <el-table-column label="类型" width="120">
        <template #default="{ row }">{{ enumLabel(ORG_TYPE_LABELS, row.org_type) }}</template>
      </el-table-column>
      <el-table-column prop="level" label="层级" width="80" />
      <el-table-column prop="path" label="路径" min-width="160" />
      <el-table-column prop="user_count" label="成员数" width="90" />
      <el-table-column label="状态" width="100">
        <template #default="{ row }">
          <el-tag :type="row.status === 'active' ? 'success' : 'info'" size="small" effect="plain">
            {{ enumLabel(ENTITY_STATUS_LABELS, row.status) }}
          </el-tag>
        </template>
      </el-table-column>
    </el-table>
  </el-card>
</template>

<style scoped>
.orgs__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.orgs__notice {
  margin-bottom: 12px;
}
</style>
