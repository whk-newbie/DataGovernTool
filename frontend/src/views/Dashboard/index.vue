<script setup lang="ts">
/**
 * 总览页（M0 骨架）：验证前端 → Nginx → 后端 链路可用。
 *
 * 后端 /api/v1/ping 返回纯文本 pong，/readyz 返回依赖状态，
 * 二者打通即说明容器编排与反向代理配置正确。
 */
import { onMounted, ref } from 'vue'

import { fetchReadiness, ping } from '@/api/system'
import type { ApiError, HealthReport } from '@/types/api'
import {
  DEPENDENCY_NAME_LABELS,
  DEPENDENCY_STATUS_LABELS,
  enumLabel,
  HEALTH_STATUS_LABELS,
} from '@/utils/enums'

/** 接口联通结果。 */
const pingText = ref('检测中…')
/** 依赖就绪报告。 */
const readiness = ref<HealthReport | null>(null)
/** 最近一次错误（含 trace_id）。 */
const lastError = ref<string>('')
/** 加载态。 */
const loading = ref(false)

/** 依次调用探针接口并记录结果。 */
async function refresh(): Promise<void> {
  loading.value = true
  lastError.value = ''
  try {
    pingText.value = await ping()
  } catch (error) {
    const apiError = error as ApiError
    pingText.value = '不可达'
    lastError.value = `${apiError.code}: ${apiError.message}${apiError.traceId ? ` (trace_id=${apiError.traceId})` : ''}`
  }
  try {
    readiness.value = await fetchReadiness()
  } catch (error) {
    const apiError = error as ApiError
    readiness.value = null
    lastError.value = `${apiError.code}: ${apiError.message}`
  }
  loading.value = false
}

onMounted(refresh)
</script>

<template>
  <div class="dashboard">
    <el-card shadow="never">
      <template #header>
        <div class="dashboard__card-header">
          <span>链路自检</span>
          <el-button type="primary" size="small" :loading="loading" @click="refresh"
            >重新检测</el-button
          >
        </div>
      </template>

      <el-descriptions :column="2" border>
        <el-descriptions-item label="接口探活 (/api/v1/ping)">{{ pingText }}</el-descriptions-item>
        <el-descriptions-item label="就绪状态 (/readyz)">
          <el-tag
            :type="readiness?.status === 'ready' ? 'success' : 'danger'"
            effect="plain"
            size="small"
          >
            {{ enumLabel(HEALTH_STATUS_LABELS, readiness?.status) }}
          </el-tag>
        </el-descriptions-item>
      </el-descriptions>

      <el-table
        v-if="readiness?.details"
        :data="Object.entries(readiness.details).map(([name, state]) => ({ name, state }))"
        class="dashboard__table"
        size="small"
        border
      >
        <el-table-column label="依赖组件" width="200">
          <template #default="{ row }">{{ enumLabel(DEPENDENCY_NAME_LABELS, row.name) }}</template>
        </el-table-column>
        <el-table-column label="状态">
          <template #default="{ row }">
            {{ enumLabel(DEPENDENCY_STATUS_LABELS, row.state) }}
          </template>
        </el-table-column>
      </el-table>

      <el-alert
        v-if="lastError"
        class="dashboard__alert"
        type="error"
        :closable="false"
        :title="lastError"
      />
    </el-card>
  </div>
</template>

<style scoped>
.dashboard__card-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.dashboard__table {
  margin-top: 16px;
}

.dashboard__alert {
  margin-top: 16px;
}
</style>
