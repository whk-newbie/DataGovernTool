<script setup lang="ts">
/**
 * 工作台（25 §三 总览页）。
 *
 * 定位：一屏回答三个问题——
 *   1. 我现在要做什么？ → 待办卡片（**可点击直达**对应列表，并带上筛选条件）
 *   2. 数据质量怎么样？ → 质控概览（近 N 天运行/问题/合格率/严重度分布）
 *   3. 系统好不好？     → 依赖就绪（保留原探针能力，缩为一块）
 *
 * 数据来源：一次请求 `GET /dashboard/summary`（后端已按权限裁剪，
 * 无权限的块不会返回，避免出现一片空白卡片）。
 */
import { Refresh } from '@element-plus/icons-vue'
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'

import { fetchDashboardSummary, fetchReadiness, ping, type DashboardSummary } from '@/api/system'
import { enumLabel, HEALTH_STATUS_LABELS } from '@/utils/enums'
import type { ApiError, HealthReport } from '@/types/api'

const router = useRouter()

const loading = ref(false)
const summary = ref<DashboardSummary | null>(null)
const pingText = ref('检测中…')
const readiness = ref<HealthReport | null>(null)
const lastError = ref('')
/** 时间范围（天）：影响质控概览口径。 */
const rangeDays = ref(7)

/** 拉取工作台聚合与探针结果。 */
async function refresh(): Promise<void> {
  loading.value = true
  lastError.value = ''
  try {
    summary.value = await fetchDashboardSummary(rangeDays.value)
  } catch (error) {
    const apiError = error as ApiError
    lastError.value = `${apiError.code}: ${apiError.message}`
  }
  try {
    pingText.value = await ping()
  } catch {
    pingText.value = '不可达'
  }
  try {
    readiness.value = await fetchReadiness()
  } catch {
    readiness.value = null
  }
  loading.value = false
}

/** 切换时间范围后重新统计质控概览。 */
async function changeRange(days: number): Promise<void> {
  rangeDays.value = days
  await refresh()
}

/** 点击待办卡片直达对应列表（路由已带筛选条件）。 */
function goTodo(route: string): void {
  void router.push(route)
}

onMounted(refresh)
</script>

<template>
  <div class="dash">
    <el-alert v-if="lastError" type="warning" :closable="false" show-icon :title="lastError" />

    <!-- 待办：我现在要做什么 -->
    <el-card shadow="never" class="dash__card">
      <template #header>
        <div class="dash__header">
          <span>待办（按我的权限显示）</span>
          <el-button size="small" :icon="Refresh" :loading="loading" @click="refresh"
            >刷新</el-button
          >
        </div>
      </template>
      <el-empty
        v-if="!summary || summary.todos.length === 0"
        description="当前没有需要你处理的事项"
        :image-size="70"
      />
      <div v-else class="dash__todos">
        <div
          v-for="item in summary.todos"
          :key="item.key"
          class="dash__todo"
          :class="{ 'dash__todo--active': item.count > 0 }"
          @click="goTodo(item.route)"
        >
          <div class="dash__todo-count">{{ item.count }}</div>
          <div class="dash__todo-label">{{ item.label }}</div>
          <div class="dash__todo-more">去处理 →</div>
        </div>
      </div>
    </el-card>

    <!-- 运行中：进行中的质控与采集任务（可点进监控页） -->
    <el-card v-if="summary?.running" shadow="never" class="dash__card">
      <template #header><span>运行中</span></template>
      <div class="dash__stats">
        <div class="dash__stat" @click="goTodo('/qc/runs?status=running')">
          <div class="dash__stat-value">{{ summary.running.qc_runs_running }}</div>
          <div class="dash__stat-label">质控运行中</div>
        </div>
        <div class="dash__stat" @click="goTodo('/task/monitor')">
          <div class="dash__stat-value">{{ summary.running.tasks_running }}</div>
          <div class="dash__stat-label">任务执行中（已领取）</div>
        </div>
        <div class="dash__stat" @click="goTodo('/task/monitor')">
          <div class="dash__stat-value">{{ summary.running.tasks_pending }}</div>
          <div class="dash__stat-label">任务排队中</div>
        </div>
      </div>
      <div class="dash__muted">"执行中"以任务队列的领取状态为准（worker 已领取＝正在跑）。</div>
    </el-card>

    <!-- 异常提示：只在真的有问题时出现，每条都点得进去处理 -->
    <el-card v-if="summary?.hints?.length" shadow="never" class="dash__card">
      <template #header><span>需要注意</span></template>
      <div class="dash__hints">
        <el-tag
          v-for="hint in summary.hints"
          :key="hint.key"
          :type="hint.severity === 'warning' ? 'warning' : 'info'"
          effect="plain"
          class="dash__hint"
          @click="goTodo(hint.route)"
        >
          {{ hint.label }}：{{ hint.count }}
        </el-tag>
      </div>
    </el-card>

    <!-- 质控概览：数据质量怎么样 -->
    <el-card v-if="summary?.qc" shadow="never" class="dash__card">
      <template #header>
        <div class="dash__header">
          <span>质控概览</span>
          <el-radio-group
            :model-value="rangeDays"
            size="small"
            @change="(value: string | number | boolean) => changeRange(Number(value))"
          >
            <el-radio-button :value="1">今日</el-radio-button>
            <el-radio-button :value="7">近 7 天</el-radio-button>
            <el-radio-button :value="30">近 30 天</el-radio-button>
          </el-radio-group>
        </div>
      </template>
      <div class="dash__stats">
        <div class="dash__stat">
          <div class="dash__stat-value">{{ summary.qc.runs_in_range }}</div>
          <div class="dash__stat-label">质控运行次数</div>
        </div>
        <div class="dash__stat">
          <div class="dash__stat-value">{{ summary.qc.avg_pass_rate.toFixed(1) }}%</div>
          <div class="dash__stat-label">平均合格率</div>
        </div>
        <div class="dash__stat">
          <div class="dash__stat-value">{{ summary.qc.issues_in_range }}</div>
          <div class="dash__stat-label">检出问题数</div>
        </div>
        <div class="dash__stat">
          <div
            class="dash__stat-value"
            :class="{ 'dash__stat-value--warn': summary.qc.failed_runs > 0 }"
          >
            {{ summary.qc.failed_runs }}
          </div>
          <div class="dash__stat-label">失败运行数</div>
        </div>
      </div>
      <div class="dash__severity">
        <span class="dash__severity-title">待处置问题按严重度：</span>
        <el-tag type="danger" effect="plain" size="small"
          >错误 {{ summary.qc.issues_error }}</el-tag
        >
        <el-tag type="warning" effect="plain" size="small"
          >警告 {{ summary.qc.issues_warning }}</el-tag
        >
        <el-tag type="info" effect="plain" size="small">提示 {{ summary.qc.issues_info }}</el-tag>
        <el-button link type="primary" size="small" @click="goTodo('/qc/issues?status=open')"
          >查看全部 →</el-button
        >
      </div>
    </el-card>

    <div class="dash__grid">
      <!-- 数据概览 -->
      <el-card v-if="summary?.data" shadow="never" class="dash__card">
        <template #header><span>数据资产与契约</span></template>
        <el-descriptions :column="1" size="small" border>
          <el-descriptions-item label="数据资产">
            <el-button link type="primary" @click="goTodo('/asset/list')">{{
              summary.data.assets_total
            }}</el-button>
          </el-descriptions-item>
          <el-descriptions-item label="已发布契约">
            <el-button link type="primary" @click="goTodo('/asset/contracts/review')">
              {{ summary.data.contracts_published }}
            </el-button>
          </el-descriptions-item>
          <el-descriptions-item label="待审契约">
            <el-button link type="primary" @click="goTodo('/asset/contracts/review')">
              {{ summary.data.contracts_in_review }}
            </el-button>
          </el-descriptions-item>
        </el-descriptions>
      </el-card>

      <!-- 配置概览 -->
      <el-card v-if="summary?.config" shadow="never" class="dash__card">
        <template #header><span>质控配置</span></template>
        <el-descriptions :column="1" size="small" border>
          <el-descriptions-item label="启用规则">
            <el-button link type="primary" @click="goTodo('/qc/rules?enabled=true')">
              {{ summary.config.rules_enabled }}
            </el-button>
          </el-descriptions-item>
          <el-descriptions-item label="停用规则">
            <el-button link type="primary" @click="goTodo('/qc/rules?enabled=false')">
              {{ summary.config.rules_disabled }}
            </el-button>
          </el-descriptions-item>
          <el-descriptions-item label="规则草稿">
            <el-button link type="primary" @click="goTodo('/qc/rules?status=draft')">
              {{ summary.config.draft_rules }}
            </el-button>
          </el-descriptions-item>
          <el-descriptions-item label="规则模板">
            <el-button link type="primary" @click="goTodo('/qc/templates')">
              {{ summary.config.templates_total }}
            </el-button>
          </el-descriptions-item>
          <el-descriptions-item label="模板类别">
            <el-button link type="primary" @click="goTodo('/qc/template-categories')">
              {{ summary.config.categories_total }}
            </el-button>
          </el-descriptions-item>
        </el-descriptions>
      </el-card>

      <!-- 系统状态 -->
      <el-card shadow="never" class="dash__card">
        <template #header><span>系统状态</span></template>
        <el-descriptions :column="1" size="small" border>
          <el-descriptions-item label="接口探活">{{ pingText }}</el-descriptions-item>
          <el-descriptions-item label="依赖就绪">
            <el-tag
              :type="readiness?.status === 'ready' ? 'success' : 'danger'"
              effect="plain"
              size="small"
            >
              {{ enumLabel(HEALTH_STATUS_LABELS, readiness?.status) }}
            </el-tag>
          </el-descriptions-item>
          <el-descriptions-item
            v-for="(state, name) in readiness?.details ?? {}"
            :key="name"
            :label="String(name)"
          >
            {{ state }}
          </el-descriptions-item>
        </el-descriptions>
      </el-card>
    </div>
  </div>
</template>

<style scoped>
.dash {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.dash__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.dash__todos {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(180px, 1fr));
  gap: 12px;
}

/* 待办卡片：可点击直达，故给出明确的可交互反馈 */
.dash__todo {
  border: 1px solid var(--el-border-color-light);
  border-radius: 6px;
  padding: 12px 14px;
  cursor: pointer;
  transition:
    border-color 0.2s,
    box-shadow 0.2s;
}

.dash__todo:hover {
  border-color: var(--el-color-primary);
  box-shadow: 0 2px 8px rgb(0 0 0 / 8%);
}

.dash__todo--active .dash__todo-count {
  color: var(--el-color-danger);
}

.dash__todo-count {
  font-size: 26px;
  font-weight: 600;
  line-height: 1.2;
}

.dash__todo-label {
  color: var(--el-text-color-regular);
  font-size: 13px;
}

.dash__todo-more {
  color: var(--el-color-primary);
  font-size: 12px;
  margin-top: 4px;
}

.dash__stat {
  cursor: pointer;
}

.dash__muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  margin-top: 8px;
}

.dash__stats {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
  gap: 12px;
}

.dash__stat-value {
  font-size: 22px;
  font-weight: 600;
}

.dash__stat-value--warn {
  color: var(--el-color-danger);
}

.dash__stat-label {
  color: var(--el-text-color-secondary);
  font-size: 12px;
}

.dash__severity {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 12px;
  flex-wrap: wrap;
}

.dash__severity-title {
  color: var(--el-text-color-secondary);
  font-size: 13px;
}

/* 异常提示：整块可点击，鼠标指针给出可交互反馈 */
.dash__hints {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}

.dash__hint {
  cursor: pointer;
}

/* 合格率趋势：迷你条形图（高度百分比即合格率，100% 对应容器高度） */
.dash__trend {
  margin-top: 14px;
}

.dash__trend-title {
  color: var(--el-text-color-secondary);
  font-size: 12px;
  margin-bottom: 6px;
}

.dash__trend-bars {
  display: flex;
  align-items: flex-end;
  gap: 6px;
  height: 72px;
}

.dash__trend-bar-wrap {
  flex: 1;
  height: 100%;
  display: flex;
  align-items: flex-end;
  min-width: 8px;
}

.dash__trend-bar {
  width: 100%;
  background-color: var(--el-color-primary-light-3);
  border-radius: 2px 2px 0 0;
}

/* 低于 60% 用警示色：一眼看出哪几次运行质量差 */
.dash__trend-bar--low {
  background-color: var(--el-color-danger-light-3);
}

.dash__grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(280px, 1fr));
  gap: 12px;
}
</style>
