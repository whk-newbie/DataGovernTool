<script setup lang="ts">
/**
 * QC 运行列表（25 §3.5 `/qc/runs`；02/05）。
 *
 * 能力：运行分页列表、状态色板、跳转结果页；「实时」订阅 qc_run_progress 频道，
 * 收到进度事件即提示（异步运行的阶段/进度由服务端推送，24 §6.1）。
 */
import { Refresh } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'

import { listRuns, type QcRunBrief } from '@/api/qc'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, EXECUTION_MODE_LABELS } from '@/utils/enums'
import { useSseChannel } from '@/composables/useSseChannel'
import { formatDateTime, formatDuration } from '@/utils/format'
import type { ApiError } from '@/types/api'

const router = useRouter()

const runs = ref<QcRunBrief[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref(20)
const loading = ref(false)

/** 实时进度（qc_run_progress 为租户级广播频道）。 */
const live = useSseChannel({
  onData: (payload) => {
    const runId = payload.qc_run_id ?? payload.run_id
    ElMessage.info(
      `质控运行进度：run=${String(runId ?? '-')} ${String(payload.stage ?? payload.status ?? '')}`,
    )
    void load()
  },
})

/** 加载运行列表。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await listRuns(page.value, pageSize.value)
    runs.value = result.items ?? []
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

/** 打开结果页。 */
function openResult(run: QcRunBrief): void {
  void router.push(`/qc/runs/${run.qc_run_id}/result`)
}

/** 切换实时订阅。 */
function toggleLive(): void {
  if (live.status.value === 'idle' || live.status.value === 'closed') {
    live.open('qc_run_progress')
    return
  }
  live.close()
}

onMounted(load)
</script>

<template>
  <el-card shadow="never">
    <template #header>
      <div class="qc-runs__header">
        <span>质控运行</span>
        <div class="qc-runs__actions">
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
          <el-button size="small" @click="toggleLive">
            {{ live.status.value === 'connected' ? '停止实时' : '实时订阅' }}
          </el-button>
          <el-button size="small" :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
        </div>
      </div>
    </template>

    <el-table v-loading="loading" :data="runs" stripe @row-click="openResult">
      <el-table-column prop="run_no" label="运行号" min-width="220" />
      <el-table-column label="状态" width="110">
        <template #default="{ row }"><StatusTag :status="row.status" /></template>
      </el-table-column>
      <el-table-column label="模式" width="110">
        <template #default="{ row }">{{
          enumLabel(EXECUTION_MODE_LABELS, row.execution_mode)
        }}</template>
      </el-table-column>
      <el-table-column label="开始时间" width="180">
        <template #default="{ row }">{{
          formatDateTime(row.started_at ?? row.created_at)
        }}</template>
      </el-table-column>
      <el-table-column label="耗时" width="120">
        <template #default="{ row }">
          {{
            formatDuration(
              row.started_at && row.completed_at
                ? new Date(row.completed_at).getTime() - new Date(row.started_at).getTime()
                : null,
            )
          }}
        </template>
      </el-table-column>
      <el-table-column prop="created_by" label="发起人" width="120" />
      <el-table-column label="操作" width="100">
        <template #default="{ row }">
          <el-button link type="primary" size="small" @click.stop="openResult(row)">结果</el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-pagination
      v-model:current-page="page"
      :page-size="pageSize"
      :total="total"
      layout="total, prev, pager, next"
      class="qc-runs__pager"
      @current-change="load"
    />
  </el-card>
</template>

<style scoped>
.qc-runs__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.qc-runs__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.qc-runs__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
