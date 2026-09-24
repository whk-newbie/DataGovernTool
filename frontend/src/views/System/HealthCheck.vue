<script setup lang="ts">
/**
 * 系统健康页（24 §七）：展示 /healthz 与 /readyz 明细，供运维排查。
 */
import { onMounted, ref } from 'vue'

import { fetchLiveness, fetchReadiness } from '@/api/system'
import type { HealthReport } from '@/types/api'

/** 存活探针结果。 */
const liveness = ref<Record<string, string>>({})
/** 就绪探针结果。 */
const readiness = ref<HealthReport | null>(null)
/** 加载态。 */
const loading = ref(false)

/** 拉取两项探针数据。 */
async function refresh(): Promise<void> {
  loading.value = true
  try {
    liveness.value = await fetchLiveness()
  } catch {
    liveness.value = { status: 'unreachable' }
  }
  try {
    readiness.value = await fetchReadiness()
  } catch {
    readiness.value = null
  }
  loading.value = false
}

onMounted(refresh)
</script>

<template>
  <div>
    <el-card shadow="never">
      <template #header>
        <div class="health__card-header">
          <span>探针明细</span>
          <el-button type="primary" size="small" :loading="loading" @click="refresh"
            >刷新</el-button
          >
        </div>
      </template>

      <el-descriptions title="存活探针 /healthz" :column="2" border>
        <el-descriptions-item v-for="(value, key) in liveness" :key="key" :label="String(key)">
          {{ value }}
        </el-descriptions-item>
      </el-descriptions>

      <el-descriptions class="health__section" title="就绪探针 /readyz" :column="2" border>
        <el-descriptions-item label="整体状态">{{
          readiness?.status ?? '未知'
        }}</el-descriptions-item>
        <el-descriptions-item
          v-for="(value, key) in readiness?.details ?? {}"
          :key="key"
          :label="String(key)"
        >
          {{ value }}
        </el-descriptions-item>
      </el-descriptions>
    </el-card>
  </div>
</template>

<style scoped>
.health__card-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.health__section {
  margin-top: 24px;
}
</style>
