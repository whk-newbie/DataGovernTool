<script setup lang="ts">
/**
 * Agent 监控与管理（25 §3.6 `/agent/list`；09 §5、16 §3）。
 *
 * 区块：
 *   1. Agent 列表（`agent:view`）：状态、资源、心跳年龄、实时告警；订阅 SSE `agent_status` 自动刷新；
 *   2. 资源曲线抽屉：CPU / 内存 / worker 数（`GET /agents/{id}/metrics`，内联 SVG 折线，无图表库依赖）；
 *   3. 管理动作：注册码签发（`agent:register`，令牌仅展示一次并提示立即保存）、吊销（`agent:revoke`）。
 */
import { Key, Refresh, TrendCharts, Warning } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'

import { createEnrollment, revokeAgent, type EnrollmentResult } from '@/api/agent'
import {
  listAgentMetrics,
  listAgentOverview,
  type AgentMetricPoint,
  type AgentOverview,
} from '@/api/monitor'
import SparkLine from '@/components/SparkLine.vue'
import StatusTag from '@/components/StatusTag.vue'
import { useSseChannel } from '@/composables/useSseChannel'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatAgeSeconds, formatDateTime, percentOf } from '@/utils/format'

const authStore = useAuthStore()
const router = useRouter()
const canRegister = computed(() => authStore.hasPermission('agent:register'))
const canRevoke = computed(() => authStore.hasPermission('agent:revoke'))

const agents = ref<AgentOverview[]>([])
const loading = ref(false)

/** 实时订阅 Agent 心跳驱动的状态频道。 */
const live = useSseChannel({
  onData: () => {
    void load()
  },
})

/** 加载 Agent 监控视图。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await listAgentOverview()
    agents.value = result.items ?? []
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

// ---- 资源曲线抽屉 ----
const metricsDrawer = reactive({ visible: false, agent: null as AgentOverview | null, hours: 6 })
const points = ref<AgentMetricPoint[]>([])
const metricsLoading = ref(false)

/** 曲线数据（按时间升序由后端保证）。 */
const cpuSeries = computed(() => points.value.map((point) => point.CPUUsagePercent))
const memorySeries = computed(() => points.value.map((point) => point.MemoryUsageMB))
const workerSeries = computed(() => points.value.map((point) => point.WorkerCount))

/** 进入 Agent 详情页（25 §三 `/agent/:id`：状态 + 资源曲线 + 吊销动作）。 */
function openDetail(agent: AgentOverview): void {
  void router.push({ name: 'AgentDetail', params: { id: String(agent.agent_id) } })
}

/** 打开资源曲线。 */
async function openMetrics(agent: AgentOverview): Promise<void> {
  metricsDrawer.agent = agent
  metricsDrawer.visible = true
  await loadMetrics()
}

/** 加载指标历史。 */
async function loadMetrics(): Promise<void> {
  if (!metricsDrawer.agent) {
    return
  }
  metricsLoading.value = true
  try {
    const result = await listAgentMetrics(metricsDrawer.agent.agent_id, metricsDrawer.hours)
    points.value = result.points ?? []
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    metricsLoading.value = false
  }
}

// ---- 注册码签发 ----
const enrollDialog = reactive({
  visible: false,
  tenantId: undefined as number | undefined,
  agentName: '',
  ttlMinutes: 60,
})
const enrollResult = ref<EnrollmentResult | null>(null)
const enrolling = ref(false)

/** 打开签发对话框（默认当前租户）。 */
function openEnroll(): void {
  enrollDialog.agentName = ''
  enrollDialog.ttlMinutes = 60
  enrollDialog.tenantId = authStore.tenant?.tenant_id
  enrollResult.value = null
  enrollDialog.visible = true
}

/** 提交签发。 */
async function submitEnroll(): Promise<void> {
  if (!enrollDialog.tenantId || !enrollDialog.agentName.trim()) {
    ElMessage.warning('租户与 Agent 名称必填')
    return
  }
  enrolling.value = true
  try {
    enrollResult.value = await createEnrollment({
      tenant_id: enrollDialog.tenantId,
      agent_name: enrollDialog.agentName.trim(),
      ttl_minutes: enrollDialog.ttlMinutes,
    })
    ElMessage.success('注册码已签发，请在 Agent 侧立即使用（仅展示一次）')
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    enrolling.value = false
  }
}

// ---- 吊销 ----
/** 吊销 Agent（需填写原因，16 §3.3）。 */
async function handleRevoke(agent: AgentOverview): Promise<void> {
  try {
    const { value } = await ElMessageBox.prompt(
      `吊销 Agent「${agent.agent_name}」后其凭证立即失效，需重新注册。请填写原因：`,
      '吊销 Agent',
      { type: 'warning', inputPlaceholder: '吊销原因（可选）' },
    )
    await revokeAgent(agent.agent_id, {
      tenant_id: agent.agent_id > 0 ? (authStore.tenant?.tenant_id ?? 0) : 0,
      reason: value,
    })
    ElMessage.success('已吊销')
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
  live.open('agent_status')
})

onBeforeUnmount(() => live.close())
</script>

<template>
  <div class="agents">
    <el-card shadow="never">
      <template #header>
        <div class="agents__header">
          <span>Agent 列表（{{ agents.length }}）</span>
          <div class="agents__actions">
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
            <el-button v-if="canRegister" size="small" :icon="Key" @click="openEnroll"
              >签发注册码</el-button
            >
            <el-button size="small" :icon="Refresh" :loading="loading" @click="load"
              >刷新</el-button
            >
          </div>
        </div>
      </template>

      <el-table v-loading="loading" :data="agents" stripe>
        <el-table-column prop="agent_name" label="Agent" min-width="170" />
        <el-table-column label="状态" width="100">
          <template #default="{ row }"><StatusTag :status="row.status" /></template>
        </el-table-column>
        <el-table-column prop="image_version" label="镜像" width="120" />
        <el-table-column label="CPU" width="120">
          <template #default="{ row }">
            <el-progress :percentage="Math.min(row.cpu_usage_percent, 100)" :stroke-width="8" />
          </template>
        </el-table-column>
        <el-table-column label="内存 (MB)" width="130">
          <template #default="{ row }"
            >{{ row.memory_usage_mb }} / {{ row.memory_total_mb || '-' }}</template
          >
        </el-table-column>
        <el-table-column label="磁盘" width="90">
          <template #default="{ row }">{{ percentOf(row.disk_usage_percent, 100) }}%</template>
        </el-table-column>
        <el-table-column label="心跳" width="120">
          <template #default="{ row }">{{ formatAgeSeconds(row.heartbeat_age_seconds) }}</template>
        </el-table-column>
        <el-table-column label="最近心跳" width="180">
          <template #default="{ row }">{{ formatDateTime(row.last_heartbeat_at) }}</template>
        </el-table-column>
        <el-table-column label="告警" min-width="160">
          <template #default="{ row }">
            <el-tag
              v-for="alert in row.alerts ?? []"
              :key="alert.type"
              type="danger"
              size="small"
              effect="plain"
              class="agents__tag"
            >
              {{ alert.message || alert.type }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="230" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" size="small" @click="openDetail(row)">详情</el-button>
            <el-button
              link
              type="primary"
              size="small"
              :icon="TrendCharts"
              @click="openMetrics(row)"
              >曲线</el-button
            >
            <el-button
              v-if="canRevoke"
              link
              type="danger"
              size="small"
              :icon="Warning"
              @click="handleRevoke(row)"
            >
              吊销
            </el-button>
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <el-drawer
      v-model="metricsDrawer.visible"
      :title="`资源曲线 · ${metricsDrawer.agent?.agent_name ?? ''}`"
      size="45%"
    >
      <div class="agents__metrics-filter">
        <el-radio-group v-model="metricsDrawer.hours" size="small" @change="loadMetrics">
          <el-radio-button :value="1">1 小时</el-radio-button>
          <el-radio-button :value="6">6 小时</el-radio-button>
          <el-radio-button :value="24">24 小时</el-radio-button>
        </el-radio-group>
        <el-button size="small" :icon="Refresh" :loading="metricsLoading" @click="loadMetrics"
          >刷新</el-button
        >
      </div>

      <el-empty
        v-if="points.length === 0"
        description="该时间窗内无指标数据（Agent 上报心跳后产生）"
        :image-size="60"
      />
      <el-descriptions v-else :column="1" border>
        <el-descriptions-item label="CPU 使用率">
          <SparkLine :values="cpuSeries" unit="%" />
        </el-descriptions-item>
        <el-descriptions-item label="内存占用">
          <SparkLine
            :values="memorySeries"
            unit=" MB"
            :max="metricsDrawer.agent?.memory_total_mb || undefined"
          />
        </el-descriptions-item>
        <el-descriptions-item label="Worker 数">
          <SparkLine :values="workerSeries" />
        </el-descriptions-item>
        <el-descriptions-item label="采样点数">{{ points.length }}</el-descriptions-item>
      </el-descriptions>
    </el-drawer>

    <el-dialog v-model="enrollDialog.visible" title="签发 Agent 注册码" width="520px">
      <el-alert
        type="warning"
        :closable="false"
        show-icon
        title="注册码仅展示一次且有限期，签发后请立即在 Agent 侧使用（16 §3.1）"
        class="agents__alert"
      />
      <el-form label-width="110px">
        <el-form-item label="租户 ID">
          <el-input-number v-model="enrollDialog.tenantId" :min="1" controls-position="right" />
        </el-form-item>
        <el-form-item label="Agent 名称">
          <el-input v-model="enrollDialog.agentName" placeholder="如 browser-pool-01" />
        </el-form-item>
        <el-form-item label="有效期（分钟）">
          <el-input-number
            v-model="enrollDialog.ttlMinutes"
            :min="1"
            :max="1440"
            controls-position="right"
          />
        </el-form-item>
      </el-form>

      <el-descriptions v-if="enrollResult" :column="1" border>
        <el-descriptions-item label="注册码">
          <span class="agents__token">{{ enrollResult.enrollment_token }}</span>
        </el-descriptions-item>
        <el-descriptions-item label="认证方式">{{ enrollResult.auth_type }}</el-descriptions-item>
        <el-descriptions-item label="过期时间">{{
          formatDateTime(enrollResult.expires_at)
        }}</el-descriptions-item>
      </el-descriptions>

      <template #footer>
        <el-button @click="enrollDialog.visible = false">关闭</el-button>
        <el-button type="primary" :loading="enrolling" @click="submitEnroll">签发</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.agents__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.agents__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.agents__tag {
  margin-right: 4px;
}

.agents__metrics-filter {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 12px;
}

.agents__alert {
  margin-bottom: 12px;
}

.agents__token {
  font-family: var(--el-font-family-mono, monospace);
  word-break: break-all;
}
</style>
