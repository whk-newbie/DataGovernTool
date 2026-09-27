<script setup lang="ts">
/**
 * 系统健康页（24 §七）：展示 /healthz 与 /readyz 明细，供运维排查。
 */
import { onMounted, ref } from 'vue'

import { fetchLiveness, fetchReadiness } from '@/api/system'
import type { HealthReport } from '@/types/api'
import {
  DEPENDENCY_NAME_LABELS,
  DEPENDENCY_STATUS_LABELS,
  enumLabel,
  HEALTH_STATUS_LABELS,
} from '@/utils/enums'

/** 存活探针结果。 */
const liveness = ref<Record<string, string>>({})
/** 就绪探针结果。 */
const readiness = ref<HealthReport | null>(null)
/**
 * 探针字段名中文化（`postgres` → `PostgreSQL`）；未登记键回退原文。
 *
 * 为什么不用后端返回的中文：/healthz、/readyz 的键是**机器可读契约**（供编排与告警消费），
 * 中文只在展示层做。
 */
function probeKeyLabel(key: string | number): string {
  return enumLabel(DEPENDENCY_NAME_LABELS, String(key))
}

/** 探针取值中文化：依赖状态用 up/down 表，其余（如版本号）原样显示。 */
function probeValueLabel(key: string | number, value: unknown): string {
  const text = String(value ?? '')
  if (String(key) === 'status') {
    return enumLabel(HEALTH_STATUS_LABELS, text)
  }
  return enumLabel(DEPENDENCY_STATUS_LABELS, text)
}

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
        <el-descriptions-item
          v-for="(value, key) in liveness"
          :key="key"
          :label="probeKeyLabel(key)"
        >
          {{ probeValueLabel(key, value) }}
        </el-descriptions-item>
      </el-descriptions>

      <el-descriptions class="health__section" title="就绪探针 /readyz" :column="2" border>
        <el-descriptions-item label="整体状态">{{
          enumLabel(HEALTH_STATUS_LABELS, readiness?.status)
        }}</el-descriptions-item>
        <el-descriptions-item
          v-for="(value, key) in readiness?.details ?? {}"
          :key="key"
          :label="probeKeyLabel(key)"
        >
          {{ probeValueLabel(key, value) }}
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
