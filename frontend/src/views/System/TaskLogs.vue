<script setup lang="ts">
/**
 * 运行日志检索页（25 §3.6 `/system/task-logs`；11 §5.6、23、frontend-design/03 §八）。
 *
 * 能力：
 *   1. 按任务维度检索（task_type+task_id / task_name / run_id 三者之一，后端强制）；
 *   2. **实时增量**：SSE `task_logs` 频道（ticket 鉴权 + 游标续传），断线自动重连并提示"正在续传"；
 *   3. 导出制表符文本附件（需 task_log:export，带认证头下载，不把令牌拼进 URL）；
 *   4. 明确标注数据来源（hot = 仅热层；hot+cold = 含归档回退），避免把"未归档"误读为"无日志"。
 */
import { Download, Refresh, VideoPlay, VideoPause } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onBeforeUnmount, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'

import { listTaskLogs, TASK_LOG_EXPORT_PATH, type TaskLogEntry } from '@/api/taskLog'
import LogTimeline from '@/components/LogTimeline.vue'
import { useSseChannel } from '@/composables/useSseChannel'
import { useAuthStore } from '@/stores/auth'
import { enumLabel, LOG_LEVEL_LABELS, LOG_TASK_TYPE_LABELS } from '@/utils/enums'
import type { ApiError } from '@/types/api'
import { downloadFile } from '@/utils/download'
import { usePagination } from '@/composables/usePagination'
import ListPagination from '@/components/ListPagination.vue'

const router = useRouter()
const authStore = useAuthStore()

/** 检索条件（与后端入参一致）。 */
const query = reactive({
  taskType: '',
  taskId: undefined as number | undefined,
  taskName: '',
  runId: undefined as number | undefined,
  level: '',
  keyword: '',
  timeRange: [] as string[],
})

const entries = ref<TaskLogEntry[]>([])
const total = ref(0)
const source = ref('')
// 分页状态统一由 usePagination 管理（默认 20；本页维持 50 的初始记忆值由用户切换决定）。
const pager = usePagination('task-logs')
const loading = ref(false)
const searched = ref(false)

/** 任务类型枚举（11 §5.1）。 */
const TASK_TYPES = ['capture_task', 'qc_run', 'import_run', 'export_job', 'fill_item']
/** 日志级别。 */
const LEVELS = ['debug', 'info', 'warn', 'error', 'fatal']

/** 是否已指定任务维度（后端强制要求其一）。 */
const hasTaskDimension = computed(
  () => Boolean(query.taskName) || Boolean(query.taskId) || Boolean(query.runId),
)

/** 实时订阅：仅在有任务维度时可用（服务端按任务分频道）。 */
const live = useSseChannel({
  params: () => ({
    task_type: query.taskType || undefined,
    task_id: query.taskId,
    run_id: query.runId,
  }),
  onData: (payload) => {
    const entry = payload as unknown as TaskLogEntry
    if (!entry?.ts) {
      return
    }
    entries.value = [entry, ...entries.value]
  },
  onAuthError: (error: ApiError) => {
    ElMessage.error(`实时订阅鉴权失败：${error.message}`)
    void router.push({ path: '/login', query: { redirect: '/system/task-logs' } })
  },
})

/** 实时状态文案（覆盖 05 §四"已断线，正在续传"要求）。 */
const liveText = computed(() => {
  switch (live.status.value) {
    case 'connecting':
      return '连接中…'
    case 'connected':
      return `实时接收中（${live.received.value} 条）`
    case 'reconnecting':
      return `已断线，正在续传${live.cursor() ? `（游标 ${live.cursor()}）` : ''}…`
    case 'closed':
      return '实时已停止'
    default:
      return '实时未开启'
  }
})

/** 执行检索。 */
async function search(resetPage = true): Promise<void> {
  if (!hasTaskDimension.value) {
    ElMessage.warning('请至少指定任务 ID、任务名或运行 ID 之一（日志按任务/运行区分）')
    return
  }
  if (resetPage) {
    pager.resetToFirstPage()
  }
  loading.value = true
  try {
    const result = await listTaskLogs({
      task_type: query.taskType || undefined,
      task_id: query.taskId,
      task_name: query.taskName || undefined,
      run_id: query.runId,
      level: query.level || undefined,
      keyword: query.keyword || undefined,
      from: query.timeRange?.[0],
      to: query.timeRange?.[1],
      page: pager.page.value,
      page_size: pager.pageSize.value,
    })
    entries.value = result.items ?? []
    total.value = result.total ?? 0
    pager.setTotal(total.value)
    source.value = result.source ?? ''
    searched.value = true
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 切换实时订阅（幂等）。 */
function toggleLive(): void {
  if (live.status.value === 'idle' || live.status.value === 'closed') {
    if (!hasTaskDimension.value) {
      ElMessage.warning('实时订阅需先指定任务 ID/任务名/运行 ID')
      return
    }
    live.open('task_logs')
    return
  }
  live.close()
}

/** 导出当前检索结果（需 task_log:export）。 */
async function exportLogs(): Promise<void> {
  try {
    const fileName = await downloadFile(
      `${TASK_LOG_EXPORT_PATH}?${new URLSearchParams({
        ...(query.taskType ? { task_type: query.taskType } : {}),
        ...(query.taskId ? { task_id: String(query.taskId) } : {}),
        ...(query.taskName ? { task_name: query.taskName } : {}),
        ...(query.runId ? { run_id: String(query.runId) } : {}),
      }).toString()}`,
      { fallbackName: 'task-logs.txt' },
    )
    ElMessage.success(`已导出 ${fileName}`)
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(`导出失败：${apiError.message}`)
  }
}

onBeforeUnmount(() => live.close())
</script>

<template>
  <div class="task-logs">
    <el-card shadow="never">
      <template #header>
        <div class="task-logs__header">
          <span>运行日志检索</span>
          <div class="task-logs__header-actions">
            <el-tag v-if="source" type="info" effect="plain" size="small">
              数据来源：{{ source === 'hot+cold' ? '热层 + 归档' : '热层' }}
            </el-tag>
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
              {{ liveText }}
            </el-tag>
          </div>
        </div>
      </template>

      <el-form :inline="true" :model="query" label-width="80px" @submit.prevent="search()">
        <el-form-item label="任务类型">
          <el-select v-model="query.taskType" clearable placeholder="全部" style="width: 150px">
            <el-option
              v-for="type in TASK_TYPES"
              :key="type"
              :label="enumLabel(LOG_TASK_TYPE_LABELS, type)"
              :value="type"
            />
          </el-select>
        </el-form-item>
        <el-form-item label="任务 ID">
          <el-input-number
            v-model="query.taskId"
            :min="1"
            controls-position="right"
            style="width: 140px"
          />
        </el-form-item>
        <el-form-item label="任务名">
          <el-input v-model="query.taskName" clearable placeholder="任务名" style="width: 180px" />
        </el-form-item>
        <el-form-item label="运行 ID">
          <el-input-number
            v-model="query.runId"
            :min="1"
            controls-position="right"
            style="width: 140px"
          />
        </el-form-item>
        <el-form-item label="级别">
          <el-select v-model="query.level" clearable placeholder="全部" style="width: 120px">
            <el-option
              v-for="level in LEVELS"
              :key="level"
              :label="enumLabel(LOG_LEVEL_LABELS, level)"
              :value="level"
            />
          </el-select>
        </el-form-item>
        <el-form-item label="关键字">
          <el-input
            v-model="query.keyword"
            clearable
            placeholder="消息关键字"
            style="width: 160px"
          />
        </el-form-item>
        <el-form-item label="时间范围">
          <el-date-picker
            v-model="query.timeRange"
            type="datetimerange"
            value-format="YYYY-MM-DDTHH:mm:ssZ"
            start-placeholder="开始"
            end-placeholder="结束"
          />
        </el-form-item>
        <el-form-item>
          <el-button type="primary" :icon="Refresh" :loading="loading" @click="search()"
            >检索</el-button
          >
          <el-button
            :type="live.status.value === 'connected' ? 'warning' : 'success'"
            :icon="live.status.value === 'connected' ? VideoPause : VideoPlay"
            @click="toggleLive"
          >
            {{ live.status.value === 'connected' ? '停止实时' : '实时订阅' }}
          </el-button>
          <el-button
            v-if="authStore.hasPermission('task_log:export')"
            :icon="Download"
            :disabled="!hasTaskDimension"
            @click="exportLogs"
          >
            导出
          </el-button>
        </el-form-item>
      </el-form>

      <el-alert
        v-if="!hasTaskDimension"
        type="info"
        :closable="false"
        show-icon
        title="请指定任务 ID / 任务名 / 运行 ID 之一：运行日志按任务（或运行）分区存储，避免全库扫描。"
      />

      <LogTimeline v-else :entries="entries" live />

      <ListPagination
        :total="total"
        :page="pager.page.value"
        :page-size="pager.pageSize.value"
        :disabled="loading"
        @update:page="pager.onPageChange"
        @update:page-size="pager.onSizeChange"
        @change="search(false)"
      />
    </el-card>
  </div>
</template>

<style scoped>
.task-logs__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.task-logs__header-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.task-logs__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
