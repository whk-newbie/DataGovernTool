<script setup lang="ts">
/**
 * 批次列表（25 §3.2 `/batch/list`；18 §3.2）。
 *
 * 能力：状态/关键词检索、任务与资产概览、封存就绪预判（前端禁用 + 原因提示，最终由后端闸口裁决）、
 * 行内封存/解封、订阅 SSE `batch_progress` 实时刷新受影响批次所在列表。
 */
import { Lock, Refresh, Search, Unlock } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'

import { BATCH_STATUSES, listBatches, sealBatch, unsealBatch, type CaptureBatch } from '@/api/batch'
import StatusTag from '@/components/StatusTag.vue'
import { BATCH_STATUS_LABELS, enumLabel } from '@/utils/enums'
import { useSseChannel } from '@/composables/useSseChannel'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  canUnseal,
  describeProgressStage,
  sealReadiness,
  summarizeTasks,
  taskCompletion,
} from '@/views/Batch/status'

const router = useRouter()
const authStore = useAuthStore()

const canSeal = computed(() => authStore.hasPermission('batch:seal'))
const canUnsealPermission = computed(() => authStore.hasPermission('batch:unseal'))

const batches = ref<CaptureBatch[]>([])
const total = ref(0)
const loading = ref(false)
const filters = reactive({ status: '', keyword: '', page: 1, pageSize: 20 })

/** 实时进度（租户级广播频道）。 */
const live = useSseChannel({
  onData: (payload) => {
    const no = String(payload.batch_no ?? '')
    ElMessage.info(`批次进度：${no} ${describeProgressStage(String(payload.stage ?? ''))}`)
    void load()
  },
})

/** 加载批次列表。 */
async function load(resetPage = false): Promise<void> {
  if (resetPage) {
    filters.page = 1
  }
  loading.value = true
  try {
    const result = await listBatches({
      status: filters.status || undefined,
      keyword: filters.keyword || undefined,
      page: filters.page,
      page_size: filters.pageSize,
    })
    batches.value = result.items ?? []
    total.value = result.total ?? 0
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 封存（就绪预判失败时给出原因，不发起请求）。 */
async function handleSeal(batch: CaptureBatch): Promise<void> {
  const readiness = sealReadiness(batch)
  if (!readiness.ready) {
    ElMessage.warning(readiness.reason)
    return
  }
  try {
    await ElMessageBox.confirm(
      `封存后批次数据冻结，可据此发起质控。确认封存「${batch.capture_batch_no}」？`,
      '封存批次',
      { type: 'warning' },
    )
  } catch {
    return
  }
  try {
    await sealBatch(batch.batch_id)
    ElMessage.success('已封存')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 解封（原因必填）。 */
async function handleUnseal(batch: CaptureBatch): Promise<void> {
  try {
    const { value } = await ElMessageBox.prompt(
      `解封「${batch.capture_batch_no}」用于补采/修正，请填写原因（写入审计）：`,
      '解封批次',
      {
        type: 'warning',
        inputPlaceholder: '解封原因（必填）',
        inputValidator: (text) => Boolean(text?.trim()) || '原因必填',
      },
    )
    await unsealBatch(batch.batch_id, value.trim())
    ElMessage.success('已解封')
    await load()
  } catch (error) {
    if (error instanceof Error && error.message === 'cancel') {
      return
    }
    ElMessage.error((error as ApiError).message ?? String(error))
  }
}

/** 打开批次详情。 */
function openDetail(batch: CaptureBatch): void {
  void router.push(`/batch/${batch.batch_id}`)
}

onMounted(async () => {
  await load()
  live.open('batch_progress')
})

onBeforeUnmount(() => live.close())
</script>

<template>
  <el-card shadow="never">
    <template #header>
      <div class="batches__header">
        <span>采集批次（{{ total }}）</span>
        <div class="batches__actions">
          <el-tag
            :type="
              live.status.value === 'connected'
                ? 'success'
                : live.status.value === 'reconnecting'
                  ? 'warning'
                  : 'info'
            "
            effect="plain"
            size="small"
          >
            {{
              live.status.value === 'connected'
                ? `实时接收中（${live.received.value}）`
                : live.status.value === 'reconnecting'
                  ? '已断线，正在续传…'
                  : '实时未开启'
            }}
          </el-tag>
          <el-button size="small" :icon="Refresh" :loading="loading" @click="load()"
            >刷新</el-button
          >
        </div>
      </div>
    </template>

    <el-form :inline="true" @submit.prevent="load(true)">
      <el-form-item label="状态">
        <el-select v-model="filters.status" clearable placeholder="全部" style="width: 180px">
          <el-option
            v-for="status in BATCH_STATUSES"
            :key="status"
            :label="enumLabel(BATCH_STATUS_LABELS, status)"
            :value="status"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="关键字">
        <el-input
          v-model="filters.keyword"
          clearable
          placeholder="批次号 / 名称"
          style="width: 200px"
        />
      </el-form-item>
      <el-form-item>
        <el-button type="primary" :icon="Search" :loading="loading" @click="load(true)"
          >查询</el-button
        >
      </el-form-item>
    </el-form>

    <el-table v-loading="loading" :data="batches" stripe @row-click="openDetail">
      <el-table-column prop="capture_batch_no" label="批次号" min-width="190" />
      <el-table-column prop="name" label="名称" min-width="160" />
      <el-table-column label="状态" width="150">
        <template #default="{ row }"><StatusTag :status="row.status" /></template>
      </el-table-column>
      <el-table-column prop="asset_count" label="资产" width="70" />
      <el-table-column label="任务进度" width="180">
        <template #default="{ row }">
          <el-progress :percentage="taskCompletion(row)" :stroke-width="8" />
          <span class="batches__tasks">
            成功 {{ summarizeTasks(row.task_stats).succeeded }} / 失败
            {{ summarizeTasks(row.task_stats).failed }} / 在途 {{ row.outstanding_tasks }}
          </span>
        </template>
      </el-table-column>
      <el-table-column prop="qc_run_count" label="质控运行" width="90" />
      <el-table-column label="采集完成" width="180">
        <template #default="{ row }">{{ formatDateTime(row.capture_completed_at) }}</template>
      </el-table-column>
      <el-table-column label="封存时间" width="180">
        <template #default="{ row }">{{ formatDateTime(row.sealed_at) }}</template>
      </el-table-column>
      <el-table-column label="操作" width="190" fixed="right">
        <template #default="{ row }">
          <el-button link type="primary" size="small" @click.stop="openDetail(row)">详情</el-button>
          <el-button
            v-if="canSeal"
            link
            type="success"
            size="small"
            :icon="Lock"
            :disabled="!sealReadiness(row).ready"
            :title="sealReadiness(row).reason"
            @click.stop="handleSeal(row)"
          >
            封存
          </el-button>
          <el-button
            v-if="canUnsealPermission && canUnseal(row)"
            link
            type="warning"
            size="small"
            :icon="Unlock"
            @click.stop="handleUnseal(row)"
          >
            解封
          </el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-pagination
      v-model:current-page="filters.page"
      :page-size="filters.pageSize"
      :total="total"
      layout="total, prev, pager, next"
      class="batches__pager"
      @current-change="load()"
    />
  </el-card>
</template>

<style scoped>
.batches__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.batches__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.batches__tasks {
  color: var(--el-text-color-secondary);
  font-size: 12px;
}

.batches__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
