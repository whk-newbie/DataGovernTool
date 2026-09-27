<script setup lang="ts">
/**
 * Agent 详情（25 §三 `/agent/:id`，09 §5.2 资源曲线、14 §4.8 状态枚举、16 凭证管理）。
 *
 * 能力：
 *   - 基本信息：Agent 名、状态、镜像版本、当前 run/工作流、心跳年龄（超时高亮）；
 *   - 资源卡片：CPU/内存/磁盘/浏览器进程 + 告警列表（09 §6 阈值）；
 *   - 资源曲线：CPU / 内存 / worker 数（内联 SVG 折线，无图表库依赖），可切 6/24/72/168 小时；
 *   - 运维动作：吊销凭证（`agent:revoke`，16 §4.3；吊销后该 Agent 不能再领取任务）。
 *
 * 数据来源：`GET /agents/monitor`（列表里取本 Agent）+ `GET /agents/{id}/metrics`；
 * 没有单 Agent 详情接口，故复用监控视图（避免为详情页新增后端接口）。
 */
import { ArrowLeft, Delete, Refresh } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import { revokeAgent } from '@/api/agent'
import { listAgentMetrics, listAgentOverview, type AgentOverview } from '@/api/monitor'
import StatusTag from '@/components/StatusTag.vue'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { buildSparkPath } from '@/utils/chart'
import { formatDateTime } from '@/utils/format'
import {
  heartbeatText,
  memoryPercent,
  normalizeMetrics,
  summarizeMetrics,
  usageTagType,
} from '@/views/Agent/metrics'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const canRevoke = computed(() => authStore.hasPermission('agent:revoke'))

const agentID = computed(() => Number(route.params.id ?? 0))
const loading = ref(false)
const metricsLoading = ref(false)
const agent = ref<AgentOverview | null>(null)
const hours = ref(6)

/** 资源曲线样本与摘要（09 §5.2）。 */
const samples = ref<ReturnType<typeof normalizeMetrics>>([])
const summary = computed(() => summarizeMetrics(samples.value))

/** SVG 折线尺寸（与 Agent 列表页抽屉一致的内联绘图口径）。 */
const CHART_WIDTH = 520
const CHART_HEIGHT = 90

/** CPU 曲线（0–100 固定上界，便于横向比较）。 */
const cpuPath = computed(() =>
  buildSparkPath(
    samples.value.map((item) => item.cpu),
    CHART_WIDTH,
    CHART_HEIGHT,
    100,
  ),
)
/** 内存曲线（按本次窗口峰值归一化）。 */
const memoryPath = computed(() =>
  buildSparkPath(
    samples.value.map((item) => item.memoryMB),
    CHART_WIDTH,
    CHART_HEIGHT,
  ),
)
/** worker 数曲线（至少 1 作为上界，避免全 0 时被拉平）。 */
const workerPath = computed(() =>
  buildSparkPath(
    samples.value.map((item) => item.workers),
    CHART_WIDTH,
    CHART_HEIGHT,
    Math.max(1, summary.value.workersPeak),
  ),
)

/** 加载 Agent 基本状态（监控视图里按 id 取）。 */
async function loadAgent(): Promise<void> {
  loading.value = true
  try {
    const result = await listAgentOverview()
    const found = (result.items ?? []).find((item) => item.agent_id === agentID.value)
    if (!found) {
      ElMessage.error(`未找到 Agent #${agentID.value}（可能已下线或不在当前租户）`)
      agent.value = null
      return
    }
    agent.value = found
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loading.value = false
  }
}

/** 加载资源曲线。 */
async function loadMetrics(): Promise<void> {
  if (!agentID.value) {
    return
  }
  metricsLoading.value = true
  try {
    const result = await listAgentMetrics(agentID.value, hours.value)
    samples.value = normalizeMetrics(result.points)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    metricsLoading.value = false
  }
}

/** 刷新（状态 + 曲线）。 */
async function refresh(): Promise<void> {
  await Promise.all([loadAgent(), loadMetrics()])
}

/** 吊销凭证（16 §4.3；高风险动作，需二次确认并填原因）。 */
async function revoke(): Promise<void> {
  const current = agent.value
  if (!current) {
    return
  }
  let reason = ''
  try {
    const result = await ElMessageBox.prompt(
      `吊销后 Agent「${current.agent_name}」的凭证立即失效、无法再领取任务（16 §4.3）。\n如需恢复须重新签发注册码并注册。`,
      '吊销 Agent 凭证',
      {
        inputPlaceholder: '吊销原因（必填，写入审计）',
        inputValidator: (value: string) => (value?.trim() ? true : '原因必填'),
        type: 'warning',
      },
    )
    reason = result.value
  } catch {
    return
  }
  const tenantID = authStore.tenant?.tenant_id ?? 0
  if (!tenantID) {
    ElMessage.error('缺少租户上下文，无法吊销（请重新登录）')
    return
  }
  try {
    await revokeAgent(current.agent_id, { tenant_id: tenantID, reason })
    ElMessage.success('已吊销凭证')
    await refresh()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 内存使用率（后端给已用/总量 MB）。 */
const memoryUsage = computed(() =>
  agent.value ? memoryPercent(agent.value.memory_usage_mb, agent.value.memory_total_mb) : null,
)

onMounted(refresh)
</script>

<template>
  <div v-loading="loading" class="agent-detail">
    <el-card shadow="never">
      <template #header>
        <div class="agent-detail__header">
          <div class="agent-detail__title">
            <el-button link :icon="ArrowLeft" @click="router.back()">返回</el-button>
            <span>Agent 详情 · {{ agent?.agent_name ?? `#${agentID}` }}</span>
            <StatusTag v-if="agent" :status="agent.status" />
          </div>
          <div class="agent-detail__actions">
            <el-button
              v-if="canRevoke && agent"
              type="danger"
              size="small"
              :icon="Delete"
              @click="revoke"
            >
              吊销凭证
            </el-button>
            <el-button size="small" :icon="Refresh" @click="refresh">刷新</el-button>
          </div>
        </div>
      </template>

      <el-empty v-if="!agent && !loading" description="Agent 不存在或无权限" :image-size="80" />

      <template v-else-if="agent">
        <el-descriptions :column="3" border size="small">
          <el-descriptions-item label="Agent ID">{{ agent.agent_id }}</el-descriptions-item>
          <el-descriptions-item label="状态">
            <StatusTag :status="agent.status" />
          </el-descriptions-item>
          <el-descriptions-item label="镜像版本">{{
            agent.image_version || '—'
          }}</el-descriptions-item>
          <el-descriptions-item label="当前 run">
            {{ agent.current_run_id ?? '—' }}
          </el-descriptions-item>
          <el-descriptions-item label="当前工作流">
            {{ agent.current_workflow_code || '—' }}
          </el-descriptions-item>
          <el-descriptions-item label="最近心跳">
            {{ formatDateTime(agent.last_heartbeat_at) }}（{{
              heartbeatText(agent.heartbeat_age_seconds)
            }}）
          </el-descriptions-item>
          <el-descriptions-item label="CPU">
            <el-tag :type="usageTagType(agent.cpu_usage_percent)" size="small" effect="plain">
              {{ agent.cpu_usage_percent.toFixed(1) }}%
            </el-tag>
          </el-descriptions-item>
          <el-descriptions-item label="内存">
            {{ agent.memory_usage_mb }} MB / {{ agent.memory_total_mb }} MB
            <template v-if="memoryUsage !== null">（{{ memoryUsage }}%）</template>
          </el-descriptions-item>
          <el-descriptions-item label="磁盘">
            <el-tag :type="usageTagType(agent.disk_usage_percent)" size="small" effect="plain">
              {{ agent.disk_usage_percent.toFixed(1) }}%
            </el-tag>
          </el-descriptions-item>
          <el-descriptions-item label="浏览器进程">
            {{ agent.browser_process_count }}
          </el-descriptions-item>
        </el-descriptions>

        <div v-if="(agent.alerts ?? []).length" class="agent-detail__alerts">
          <el-alert
            v-for="item in agent.alerts"
            :key="`${item.type}-${item.message}`"
            :type="item.level === 'critical' ? 'error' : 'warning'"
            :closable="false"
            show-icon
            :title="`${item.type}：${item.message}`"
          />
        </div>
      </template>
    </el-card>

    <el-card shadow="never" class="agent-detail__section">
      <template #header>
        <div class="agent-detail__header">
          <span>资源曲线（09 §5.2）</span>
          <div class="agent-detail__actions">
            <el-radio-group v-model="hours" size="small" @change="loadMetrics">
              <el-radio-button :value="6">6 小时</el-radio-button>
              <el-radio-button :value="24">24 小时</el-radio-button>
              <el-radio-button :value="72">3 天</el-radio-button>
              <el-radio-button :value="168">7 天</el-radio-button>
            </el-radio-group>
          </div>
        </div>
      </template>

      <div v-loading="metricsLoading">
        <el-empty v-if="summary.empty" description="该时间窗内暂无指标采样" :image-size="70" />
        <template v-else>
          <el-row :gutter="12" class="agent-detail__cards">
            <el-col :span="8">
              <el-statistic title="CPU（当前 / 峰值 / 均值 %）" :value="summary.cpuCurrent">
                <template #suffix>
                  <span class="agent-detail__stat-sub">
                    / {{ summary.cpuPeak }} / {{ summary.cpuAvg }}
                  </span>
                </template>
              </el-statistic>
            </el-col>
            <el-col :span="8">
              <el-statistic title="内存（当前 / 峰值 MB）" :value="summary.memoryCurrentMB">
                <template #suffix>
                  <span class="agent-detail__stat-sub">/ {{ summary.memoryPeakMB }}</span>
                </template>
              </el-statistic>
            </el-col>
            <el-col :span="8">
              <el-statistic title="Worker（当前 / 峰值）" :value="summary.workersCurrent">
                <template #suffix>
                  <span class="agent-detail__stat-sub">/ {{ summary.workersPeak }}</span>
                </template>
              </el-statistic>
            </el-col>
          </el-row>

          <div class="agent-detail__chart">
            <div class="agent-detail__chart-label">CPU %</div>
            <svg :width="CHART_WIDTH" :height="CHART_HEIGHT" class="agent-detail__spark">
              <polyline :points="cpuPath.points" fill="none" stroke="#409eff" stroke-width="2" />
              <circle :cx="cpuPath.lastX" :cy="cpuPath.lastY" r="3" fill="#409eff" />
            </svg>
          </div>
          <div class="agent-detail__chart">
            <div class="agent-detail__chart-label">
              内存 MB（窗口峰值 {{ summary.memoryPeakMB }}）
            </div>
            <svg :width="CHART_WIDTH" :height="CHART_HEIGHT" class="agent-detail__spark">
              <polyline :points="memoryPath.points" fill="none" stroke="#67c23a" stroke-width="2" />
              <circle :cx="memoryPath.lastX" :cy="memoryPath.lastY" r="3" fill="#67c23a" />
            </svg>
          </div>
          <div class="agent-detail__chart">
            <div class="agent-detail__chart-label">Worker 数</div>
            <svg :width="CHART_WIDTH" :height="CHART_HEIGHT" class="agent-detail__spark">
              <polyline :points="workerPath.points" fill="none" stroke="#e6a23c" stroke-width="2" />
              <circle :cx="workerPath.lastX" :cy="workerPath.lastY" r="3" fill="#e6a23c" />
            </svg>
          </div>

          <div class="agent-detail__muted">
            共 {{ summary.samples }} 个采样点（{{ hours }} 小时窗口）
          </div>
        </template>
      </div>
    </el-card>
  </div>
</template>

<style scoped>
.agent-detail__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.agent-detail__title {
  display: flex;
  align-items: center;
  gap: 10px;
}

.agent-detail__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.agent-detail__alerts {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-top: 10px;
}

.agent-detail__section {
  margin-top: 12px;
}

.agent-detail__cards {
  margin-bottom: 8px;
}

.agent-detail__stat-sub {
  color: var(--el-text-color-secondary);
  font-size: 12px;
}

.agent-detail__chart {
  margin-bottom: 6px;
}

.agent-detail__chart-label {
  color: var(--el-text-color-secondary);
  font-size: 12px;
}

.agent-detail__spark {
  background: var(--el-fill-color-lighter);
  border-radius: 4px;
}

.agent-detail__muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}
</style>
