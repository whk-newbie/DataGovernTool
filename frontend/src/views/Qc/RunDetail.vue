<script setup lang="ts">
/**
 * QC 结果页（25 §3.5 `/qc/runs/:id/result`；02 §5、frontend-design/03 §四）。
 *
 * 区块：运行概要 → 规则汇总（逐规则通过率/扣分/耗时）→ 该运行的问题列表（可分页、按状态/严重度过滤）。
 * 敏感值（field_value）默认掩码（20 §三）；数据来源不做后端拼接，只展示后端已聚合的汇总。
 */
import { Refresh } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  getRun,
  listIssues,
  QC_ISSUE_STATUSES,
  QC_SEVERITIES,
  type QcIssueBrief,
  type QcRunDetail,
} from '@/api/qc'
import FieldMask from '@/components/FieldMask.vue'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, ISSUE_STATUS_LABELS, SEVERITY_LABELS } from '@/utils/enums'
import { formatDateTime, formatDuration } from '@/utils/format'
import type { ApiError } from '@/types/api'
import { useAuthStore } from '@/stores/auth'

const route = useRoute()
const authStore = useAuthStore()

/** 是否可生成补救批次（qc_issue:resolve）。 */
const canResolveIssues = computed(() => authStore.hasPermission('qc_issue:resolve'))
const router = useRouter()

const runId = Number(route.params.id)
const detail = ref<QcRunDetail | null>(null)
const loading = ref(false)

const issues = ref<QcIssueBrief[]>([])
const issueTotal = ref(0)
const issueQuery = reactive({ status: '', severity: '', page: 1, pageSize: 20 })

/** 运行耗时。 */
const durationMs = computed(() => {
  const run = detail.value?.run
  if (!run?.started_at || !run?.completed_at) {
    return null
  }
  return new Date(run.completed_at).getTime() - new Date(run.started_at).getTime()
})

/** 汇总合计（便于一眼看总量）。 */
const totals = computed(() => {
  const summaries = detail.value?.summaries ?? []
  return summaries.reduce(
    (acc, item) => ({
      checked: acc.checked + (item.total_checked ?? 0),
      issues: acc.issues + (item.issue_count ?? 0),
      deduction: acc.deduction + (item.total_score_deduction ?? 0),
    }),
    { checked: 0, issues: 0, deduction: 0 },
  )
})

/** 加载运行详情与首屏问题。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    detail.value = await getRun(runId)
    await loadIssues()
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 加载问题列表。 */
async function loadIssues(): Promise<void> {
  const result = await listIssues({
    run_id: runId,
    status: issueQuery.status || undefined,
    severity: issueQuery.severity || undefined,
    page: issueQuery.page,
    page_size: issueQuery.pageSize,
  })
  issues.value = result.items ?? []
  issueTotal.value = result.total ?? 0
}

onMounted(load)
</script>

<template>
  <div v-loading="loading" class="qc-run-detail">
    <el-page-header content="质控结果" @back="router.push('/qc/runs')" />

    <el-card v-if="detail" shadow="never" class="qc-run-detail__card">
      <template #header>
        <div class="qc-run-detail__header">
          <span>运行概要</span>
          <div class="qc-run-detail__actions">
            <el-button
              v-if="canResolveIssues"
              size="small"
              type="primary"
              @click="router.push({ name: 'FillList', query: { qc_run_id: String(runId) } })"
            >
              生成回填批次
            </el-button>
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
          </div>
        </div>
      </template>
      <el-descriptions :column="3" border>
        <el-descriptions-item label="运行号">{{ detail.run.run_no }}</el-descriptions-item>
        <el-descriptions-item label="状态"
          ><StatusTag :status="detail.run.status"
        /></el-descriptions-item>
        <el-descriptions-item label="模式">{{ detail.run.execution_mode }}</el-descriptions-item>
        <el-descriptions-item label="开始时间">{{
          formatDateTime(detail.run.started_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="结束时间">{{
          formatDateTime(detail.run.completed_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="耗时">{{ formatDuration(durationMs) }}</el-descriptions-item>
        <el-descriptions-item label="发起人">{{
          detail.run.created_by || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="检查记录数">{{ totals.checked }}</el-descriptions-item>
        <el-descriptions-item label="问题数 / 扣分"
          >{{ totals.issues }} / {{ totals.deduction.toFixed(2) }}</el-descriptions-item
        >
      </el-descriptions>
    </el-card>

    <el-card v-if="detail" shadow="never" class="qc-run-detail__card">
      <template #header>
        <div class="qc-run-detail__header">
          <span>规则汇总（{{ detail.summaries.length }}）</span>
          <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
        </div>
      </template>
      <el-table :data="detail.summaries" stripe>
        <el-table-column prop="rule_code" label="规则" min-width="160" />
        <el-table-column prop="rule_name" label="规则名" min-width="160" />
        <el-table-column label="严重度" width="100">
          <template #default="{ row }">{{ enumLabel(SEVERITY_LABELS, row.severity) }}</template>
        </el-table-column>
        <el-table-column prop="total_checked" label="检查数" width="100" />
        <el-table-column prop="issue_count" label="问题数" width="100" />
        <el-table-column label="通过率" width="110">
          <template #default="{ row }">{{ (row.pass_rate * 100).toFixed(1) }}%</template>
        </el-table-column>
        <el-table-column prop="total_score_deduction" label="扣分" width="90" />
        <el-table-column prop="execution_time_ms" label="耗时(ms)" width="110" />
      </el-table>
    </el-card>

    <el-card shadow="never" class="qc-run-detail__card">
      <template #header>
        <div class="qc-run-detail__header">
          <span>问题列表（{{ issueTotal }}）</span>
          <div class="qc-run-detail__filters">
            <el-select
              v-model="issueQuery.status"
              clearable
              placeholder="状态"
              size="small"
              style="width: 130px"
              @change="loadIssues"
            >
              <el-option
                v-for="status in QC_ISSUE_STATUSES"
                :key="status"
                :label="enumLabel(ISSUE_STATUS_LABELS, status)"
                :value="status"
              />
            </el-select>
            <el-select
              v-model="issueQuery.severity"
              clearable
              placeholder="严重度"
              size="small"
              style="width: 130px"
              @change="loadIssues"
            >
              <el-option
                v-for="severity in QC_SEVERITIES"
                :key="severity"
                :label="enumLabel(SEVERITY_LABELS, severity)"
                :value="severity"
              />
            </el-select>
          </div>
        </div>
      </template>

      <el-table :data="issues" stripe>
        <el-table-column prop="issue_no" label="问题号" min-width="200" />
        <el-table-column prop="asset_code" label="资产" min-width="150" />
        <el-table-column prop="field_code" label="字段" width="140" />
        <el-table-column label="字段值" min-width="180">
          <template #default="{ row }"
            ><FieldMask :value="row.field_value" sensitivity="confidential"
          /></template>
        </el-table-column>
        <el-table-column prop="error_message" label="错误信息" min-width="200" />
        <el-table-column label="严重度" width="100">
          <template #default="{ row }">{{ enumLabel(SEVERITY_LABELS, row.severity) }}</template>
        </el-table-column>
        <el-table-column label="状态" width="110">
          <template #default="{ row }"><StatusTag :status="row.status" /></template>
        </el-table-column>
        <el-table-column prop="score_deduction" label="扣分" width="80" />
      </el-table>

      <el-pagination
        v-model:current-page="issueQuery.page"
        :page-size="issueQuery.pageSize"
        :total="issueTotal"
        layout="total, prev, pager, next"
        class="qc-run-detail__pager"
        @current-change="loadIssues"
      />
    </el-card>
  </div>
</template>

<style scoped>
.qc-run-detail__card {
  margin-top: 16px;
}

.qc-run-detail__actions {
  display: flex;
  gap: 8px;
}

.qc-run-detail__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.qc-run-detail__filters {
  display: flex;
  gap: 8px;
}

.qc-run-detail__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
