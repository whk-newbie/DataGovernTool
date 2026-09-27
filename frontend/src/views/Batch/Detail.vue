<script setup lang="ts">
/**
 * 批次详情（25 §3.2 `/batch/:id`；18 §3.2）。
 *
 * 区块：批次概要（状态/范围/来源系统/时间线）、**资产执行情况**（预期/成功/失败任务、采集记录数）、
 * 封存与解封动作（含前端就绪预判与后端闸口错误提示）、`batch_progress` 实时进度订阅。
 */
import { Lock, Refresh, Unlock } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import { getBatch, sealBatch, unsealBatch, type BatchDetail } from '@/api/batch'
import StatusTag from '@/components/StatusTag.vue'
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

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

const batchId = Number(route.params.id)
const detail = ref<BatchDetail | null>(null)
const loading = ref(false)

const canSeal = computed(() => authStore.hasPermission('batch:seal'))
const canUnsealPermission = computed(() => authStore.hasPermission('batch:unseal'))
const readiness = computed(() => sealReadiness(detail.value?.batch))
const tasks = computed(() => summarizeTasks(detail.value?.batch.task_stats))

/** 实时进度：仅关注当前批次。 */
const live = useSseChannel({
  onData: (payload) => {
    if (Number(payload.batch_id) !== batchId) {
      return
    }
    ElMessage.info(`批次进度：${describeProgressStage(String(payload.stage ?? ''))}`)
    void load()
  },
})

/** 加载详情。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    detail.value = await getBatch(batchId)
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 封存。 */
async function handleSeal(): Promise<void> {
  if (!detail.value) {
    return
  }
  if (!readiness.value.ready) {
    ElMessage.warning(readiness.value.reason)
    return
  }
  try {
    await ElMessageBox.confirm('封存后批次数据冻结，可据此发起质控。确认封存？', '封存批次', {
      type: 'warning',
    })
  } catch {
    return
  }
  try {
    await sealBatch(batchId)
    ElMessage.success('已封存')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 解封（原因必填）。 */
async function handleUnseal(): Promise<void> {
  try {
    const { value } = await ElMessageBox.prompt(
      '解封用于补采/修正，请填写原因（写入审计）：',
      '解封批次',
      {
        type: 'warning',
        inputPlaceholder: '解封原因（必填）',
        inputValidator: (text) => Boolean(text?.trim()) || '原因必填',
      },
    )
    await unsealBatch(batchId, value.trim())
    ElMessage.success('已解封')
    await load()
  } catch (error) {
    if (error instanceof Error && error.message === 'cancel') {
      return
    }
    ElMessage.error((error as ApiError).message ?? String(error))
  }
}

onMounted(async () => {
  await load()
  live.open('batch_progress')
})

onBeforeUnmount(() => live.close())
</script>

<template>
  <div v-loading="loading" class="batch-detail">
    <el-page-header
      :content="`批次 ${detail?.batch.capture_batch_no ?? batchId}`"
      @back="router.push('/batch/list')"
    />

    <el-card v-if="detail" shadow="never" class="batch-detail__card">
      <template #header>
        <div class="batch-detail__header">
          <span>批次概要</span>
          <div class="batch-detail__actions">
            <el-button
              v-if="canSeal"
              type="success"
              size="small"
              :icon="Lock"
              :disabled="!readiness.ready"
              :title="readiness.reason"
              @click="handleSeal"
            >
              封存
            </el-button>
            <el-button
              v-if="canUnsealPermission && canUnseal(detail.batch)"
              type="warning"
              size="small"
              :icon="Unlock"
              @click="handleUnseal"
            >
              解封
            </el-button>
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
          </div>
        </div>
      </template>

      <el-alert
        v-if="!readiness.ready && detail.batch.status !== 'sealed'"
        type="info"
        :closable="false"
        show-icon
        class="batch-detail__notice"
        :title="`当前不可封存：${readiness.reason}`"
      />

      <el-descriptions :column="3" border size="small">
        <el-descriptions-item label="批次号">{{
          detail.batch.capture_batch_no
        }}</el-descriptions-item>
        <el-descriptions-item label="名称">{{ detail.batch.name }}</el-descriptions-item>
        <el-descriptions-item label="状态"
          ><StatusTag :status="detail.batch.status"
        /></el-descriptions-item>
        <el-descriptions-item label="来源系统">{{
          (detail.batch.source_systems ?? []).join('、') || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="资产数">{{ detail.batch.asset_count }}</el-descriptions-item>
        <el-descriptions-item label="质控运行">{{
          detail.batch.qc_run_count
        }}</el-descriptions-item>
        <el-descriptions-item label="任务进度">
          <el-progress :percentage="taskCompletion(detail.batch)" :stroke-width="10" />
          <span class="batch-detail__tasks">
            成功 {{ tasks.succeeded }} / 失败 {{ tasks.failed }} / 在途
            {{ detail.batch.outstanding_tasks }}
          </span>
        </el-descriptions-item>
        <el-descriptions-item label="开始采集">{{
          formatDateTime(detail.batch.started_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="采集完成">{{
          formatDateTime(detail.batch.capture_completed_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="封存时间">{{
          formatDateTime(detail.batch.sealed_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="创建人">{{
          detail.batch.created_by || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="创建时间">{{
          formatDateTime(detail.batch.created_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="更新时间">{{
          formatDateTime(detail.batch.updated_at)
        }}</el-descriptions-item>
      </el-descriptions>
    </el-card>

    <el-card v-if="detail" shadow="never" class="batch-detail__card">
      <template #header>资产执行情况（{{ (detail.assets ?? []).length }}）</template>
      <el-table :data="detail.assets ?? []" size="small" stripe>
        <el-table-column prop="asset_code" label="资产" min-width="180" />
        <el-table-column label="质控必需" width="100">
          <template #default="{ row }">
            <el-tag :type="row.required_for_qc ? 'success' : 'info'" size="small" effect="plain">
              {{ row.required_for_qc ? '必需' : '可选' }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="expected_task_count" label="预期任务" width="100" />
        <el-table-column prop="succeeded_task_count" label="成功" width="90" />
        <el-table-column prop="failed_task_count" label="失败" width="90" />
        <el-table-column prop="captured_record_count" label="采集记录" width="110" />
        <el-table-column label="状态" width="120">
          <template #default="{ row }"><StatusTag :status="row.status" /></template>
        </el-table-column>
      </el-table>
    </el-card>
  </div>
</template>

<style scoped>
.batch-detail__card {
  margin-top: 16px;
}

.batch-detail__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.batch-detail__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.batch-detail__notice {
  margin-bottom: 12px;
}

.batch-detail__tasks {
  color: var(--el-text-color-secondary);
  font-size: 12px;
}
</style>
