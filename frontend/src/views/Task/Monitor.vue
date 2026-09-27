<script setup lang="ts">
/**
 * 任务监控（25 §3.2 `/task/monitor`、frontend-design/05）。
 *
 * 三个区块：
 *   1. Agent 状态（需 `agent:view`）：CPU/内存/心跳年龄/浏览器进程/实时告警，订阅 SSE `agent_status` 自动刷新；
 *   2. 任务运行列表（`task:view`）：状态过滤、完成/失败计数、耗时、取消（`task:cancel`）；
 *   3. 任务日志抽屉：复用 LogTimeline + 运行日志接口，并订阅 SSE `task_logs` 增量（11/23 游标续传）。
 */
import { Refresh, Tickets, VideoPause, VideoPlay } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'

import { listTaskLogs, type TaskLogEntry } from '@/api/taskLog'
import {
  cancelRun,
  listAgentOverview,
  listRuns,
  RUN_STATUSES,
  type AgentOverview,
  type TaskRun,
} from '@/api/monitor'
import LogTimeline from '@/components/LogTimeline.vue'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, RUN_STATUS_LABELS } from '@/utils/enums'
import { useSseChannel } from '@/composables/useSseChannel'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatAgeSeconds, formatDateTime, formatDuration, percentOf } from '@/utils/format'

const authStore = useAuthStore()
const canViewAgents = computed(() => authStore.hasPermission('agent:view'))
const canCancel = computed(() => authStore.hasPermission('task:cancel'))

const agents = ref<AgentOverview[]>([])
const runs = ref<TaskRun[]>([])
const runTotal = ref(0)
const loading = ref(false)
const filter = reactive({ status: '', page: 1, pageSize: 20 })

/** Agent 状态实时订阅（心跳驱动的广播频道）。 */
const agentLive = useSseChannel({
  onData: () => {
    void loadAgents()
  },
})

/** 运行列表加载。 */
async function loadRuns(): Promise<void> {
  const result = await listRuns(filter.status, filter.page, filter.pageSize)
  runs.value = result.items ?? []
  runTotal.value = result.total ?? 0
}

/** Agent 监控视图加载（无 agent:view 权限时跳过，不报错）。 */
async function loadAgents(): Promise<void> {
  if (!canViewAgents.value) {
    return
  }
  const result = await listAgentOverview()
  agents.value = result.items ?? []
}

/** 刷新全部区块。 */
async function refresh(): Promise<void> {
  loading.value = true
  try {
    await Promise.all([loadRuns(), loadAgents()])
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 取消运行（需二次确认）。 */
async function handleCancel(run: TaskRun): Promise<void> {
  try {
    await ElMessageBox.confirm(`确认取消运行 ${run.run_no}？`, '取消运行', { type: 'warning' })
  } catch {
    return
  }
  try {
    await cancelRun(run.run_id)
    ElMessage.success('已提交取消')
    await loadRuns()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

// ---- 任务日志抽屉 ----
const drawer = reactive({ visible: false, run: null as TaskRun | null })
const logEntries = ref<TaskLogEntry[]>([])
const logLoading = ref(false)

/** 抽屉内的实时订阅（按 run_id 过滤）。 */
const logLive = useSseChannel({
  params: () => ({ run_id: drawer.run?.run_id }),
  onData: (payload) => {
    const entry = payload as unknown as TaskLogEntry
    if (entry?.ts) {
      logEntries.value = [entry, ...logEntries.value]
    }
  },
})

/** 打开日志抽屉并加载历史日志。 */
async function openLogs(run: TaskRun): Promise<void> {
  drawer.run = run
  drawer.visible = true
  logEntries.value = []
  logLoading.value = true
  try {
    const result = await listTaskLogs({ run_id: run.run_id, page: 1, page_size: 100 })
    logEntries.value = result.items ?? []
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    logLoading.value = false
  }
}

/** 抽屉关闭时停止实时订阅（避免后台重连）。 */
function onDrawerClosed(): void {
  logLive.close()
  drawer.run = null
}

/** 切换抽屉内实时订阅。 */
function toggleLogLive(): void {
  if (logLive.status.value === 'connected') {
    logLive.close()
    return
  }
  logLive.open('task_logs')
}

/** 运行耗时。 */
function runDuration(run: TaskRun): number | null {
  if (!run.started_at || !run.completed_at) {
    return null
  }
  return new Date(run.completed_at).getTime() - new Date(run.started_at).getTime()
}

onMounted(async () => {
  await refresh()
  if (canViewAgents.value) {
    agentLive.open('agent_status')
  }
})

onBeforeUnmount(() => {
  agentLive.close()
  logLive.close()
})
</script>

<template>
  <div class="monitor">
    <el-card v-if="canViewAgents" shadow="never">
      <template #header>
        <div class="monitor__header">
          <span>Agent 状态（{{ agents.length }}）</span>
          <el-tag
            :type="
              agentLive.status.value === 'connected'
                ? 'success'
                : agentLive.status.value === 'reconnecting'
                  ? 'warning'
                  : 'info'
            "
            effect="plain"
            size="small"
          >
            {{
              agentLive.status.value === 'connected'
                ? `实时接收中（${agentLive.received.value}）`
                : agentLive.status.value === 'reconnecting'
                  ? '已断线，正在续传…'
                  : '实时未开启'
            }}
          </el-tag>
        </div>
      </template>

      <el-table :data="agents" size="small" stripe>
        <el-table-column prop="agent_name" label="Agent" min-width="160" />
        <el-table-column label="状态" width="100">
          <template #default="{ row }"><StatusTag :status="row.status" /></template>
        </el-table-column>
        <el-table-column label="CPU" width="120">
          <template #default="{ row }">
            <el-progress :percentage="Math.min(row.cpu_usage_percent, 100)" :stroke-width="8" />
          </template>
        </el-table-column>
        <el-table-column label="内存" width="140">
          <template #default="{ row }">
            {{ row.memory_usage_mb }} / {{ row.memory_total_mb || '-' }} MB
          </template>
        </el-table-column>
        <el-table-column label="磁盘" width="100">
          <template #default="{ row }">{{ percentOf(row.disk_usage_percent, 100) }}%</template>
        </el-table-column>
        <el-table-column prop="browser_process_count" label="浏览器进程" width="110" />
        <el-table-column label="心跳" width="120">
          <template #default="{ row }">{{ formatAgeSeconds(row.heartbeat_age_seconds) }}</template>
        </el-table-column>
        <el-table-column label="告警" min-width="180">
          <template #default="{ row }">
            <el-tag
              v-for="alert in row.alerts ?? []"
              :key="alert.type"
              type="danger"
              size="small"
              effect="plain"
              class="monitor__alert"
            >
              {{ alert.message || alert.type }}
            </el-tag>
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <el-card shadow="never" class="monitor__card">
      <template #header>
        <div class="monitor__header">
          <span>任务运行（{{ runTotal }}）</span>
          <div class="monitor__actions">
            <el-select
              v-model="filter.status"
              clearable
              placeholder="全部状态"
              size="small"
              style="width: 140px"
              @change="refresh"
            >
              <el-option
                v-for="status in RUN_STATUSES"
                :key="status"
                :label="enumLabel(RUN_STATUS_LABELS, status)"
                :value="status"
              />
            </el-select>
            <el-button size="small" :icon="Refresh" :loading="loading" @click="refresh"
              >刷新</el-button
            >
          </div>
        </div>
      </template>

      <el-table v-loading="loading" :data="runs" stripe>
        <el-table-column prop="run_no" label="运行号" min-width="220" />
        <el-table-column prop="agent_id" label="Agent" width="90" />
        <el-table-column label="状态" width="110">
          <template #default="{ row }"><StatusTag :status="row.status" /></template>
        </el-table-column>
        <el-table-column prop="source_system" label="来源系统" width="120" />
        <el-table-column label="完成 / 失败" width="120">
          <template #default="{ row }">{{ row.completed_count }} / {{ row.failed_count }}</template>
        </el-table-column>
        <el-table-column label="开始时间" width="180">
          <template #default="{ row }">{{
            formatDateTime(row.started_at ?? row.created_at)
          }}</template>
        </el-table-column>
        <el-table-column label="耗时" width="110">
          <template #default="{ row }">{{ formatDuration(runDuration(row)) }}</template>
        </el-table-column>
        <el-table-column label="操作" width="150" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" size="small" :icon="Tickets" @click="openLogs(row)"
              >日志</el-button
            >
            <el-button
              v-if="canCancel && ['pending', 'running'].includes(row.status)"
              link
              type="danger"
              size="small"
              @click="handleCancel(row)"
            >
              取消
            </el-button>
          </template>
        </el-table-column>
      </el-table>

      <el-pagination
        v-model:current-page="filter.page"
        :page-size="filter.pageSize"
        :total="runTotal"
        layout="total, prev, pager, next"
        class="monitor__pager"
        @current-change="loadRuns"
      />
    </el-card>

    <el-drawer
      v-model="drawer.visible"
      :title="`运行日志 · ${drawer.run?.run_no ?? ''}`"
      size="60%"
      @closed="onDrawerClosed"
    >
      <div class="monitor__drawer-actions">
        <el-button
          size="small"
          :icon="logLive.status.value === 'connected' ? VideoPause : VideoPlay"
          @click="toggleLogLive"
        >
          {{ logLive.status.value === 'connected' ? '停止实时' : '实时订阅' }}
        </el-button>
        <el-tag
          v-if="logLive.status.value === 'reconnecting'"
          type="warning"
          size="small"
          effect="plain"
        >
          已断线，正在续传…
        </el-tag>
      </div>
      <LogTimeline v-loading="logLoading" :entries="logEntries" live />
    </el-drawer>
  </div>
</template>

<style scoped>
.monitor__card {
  margin-top: 16px;
}

.monitor__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.monitor__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.monitor__alert {
  margin-right: 4px;
}

.monitor__pager {
  margin-top: 12px;
  justify-content: flex-end;
}

.monitor__drawer-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 8px;
}
</style>
