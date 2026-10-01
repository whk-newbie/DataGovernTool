<script setup lang="ts">
/**
 * 问题管理（25 §3.5 `/qc/issues`；02 §5.11、frontend-design/03 §五）。
 *
 * 能力：按运行/资产/状态/严重度过滤、分页、敏感字段掩码展示（20 §三）、
 * 行内跳转到所属运行结果页。处置动作（resolve/waive）涉及后端处置接口与审批口径，
 * 归属 frontend-design/03 §五 后续细化，本页先只读检索 + 跳转。
 */
import { Refresh, Search } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'

import { listIssues, QC_ISSUE_STATUSES, QC_SEVERITIES, type QcIssueBrief } from '@/api/qc'
import FieldMask from '@/components/FieldMask.vue'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, ISSUE_STATUS_LABELS, SEVERITY_LABELS } from '@/utils/enums'
import { formatDateTime } from '@/utils/format'
import type { ApiError } from '@/types/api'
import { usePagination } from '@/composables/usePagination'
import ListPagination from '@/components/ListPagination.vue'

const router = useRouter()

const issues = ref<QcIssueBrief[]>([])
const total = ref(0)
/** 是否处于筛选状态（决定空态文案）。 */
const hasFilter = computed(() =>
  Boolean(filters.runId || filters.assetCode || filters.status || filters.severity),
)

/** 重置：清空筛选并回到第 1 页。 */
function resetFilters(): void {
  filters.runId = undefined
  filters.assetCode = ''
  filters.status = ''
  filters.severity = ''
  pager.resetToFirstPage()
  void load()
}
const loading = ref(false)
// 分页状态统一由 usePagination 管理（默认 20、记忆、越界钳制）。
const pager = usePagination('qc-issues')
const filters = reactive({
  runId: undefined as number | undefined,
  assetCode: '',
  status: '',
  severity: '',
})

/** 检索问题。 */
async function load(resetPage = false): Promise<void> {
  if (resetPage) {
    pager.resetToFirstPage()
  }
  loading.value = true
  try {
    const result = await listIssues({
      run_id: filters.runId,
      asset_code: filters.assetCode || undefined,
      status: filters.status || undefined,
      severity: filters.severity || undefined,
      page: pager.page.value,
      page_size: pager.pageSize.value,
    })
    issues.value = result.items ?? []
    total.value = result.total ?? 0
    pager.setTotal(total.value)
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 打开所属运行结果页。 */
function openRun(issue: QcIssueBrief): void {
  void router.push(`/qc/runs/${issue.qc_run_id}/result`)
}

onMounted(() => load())
</script>

<template>
  <el-card shadow="never">
    <template #header>
      <div class="issues__header">
        <span>质控问题</span>
        <el-button size="small" :icon="Refresh" :loading="loading" @click="load()">刷新</el-button
        ><el-button size="small" :disabled="!hasFilter" @click="resetFilters">重置</el-button>
      </div>
    </template>

    <el-form :inline="true" @submit.prevent="load(true)">
      <el-form-item label="运行 ID">
        <el-input-number
          v-model="filters.runId"
          :min="1"
          controls-position="right"
          style="width: 140px"
        />
      </el-form-item>
      <el-form-item label="资产编码">
        <el-input
          v-model="filters.assetCode"
          clearable
          placeholder="asset_code"
          style="width: 180px"
        />
      </el-form-item>
      <el-form-item label="状态">
        <el-select v-model="filters.status" clearable placeholder="全部" style="width: 140px">
          <el-option
            v-for="status in QC_ISSUE_STATUSES"
            :key="status"
            :label="enumLabel(ISSUE_STATUS_LABELS, status)"
            :value="status"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="严重度">
        <el-select v-model="filters.severity" clearable placeholder="全部" style="width: 140px">
          <el-option
            v-for="severity in QC_SEVERITIES"
            :key="severity"
            :label="enumLabel(SEVERITY_LABELS, severity)"
            :value="severity"
          />
        </el-select>
      </el-form-item>
      <el-form-item>
        <el-button type="primary" :icon="Search" :loading="loading" @click="load(true)"
          >查询</el-button
        >
      </el-form-item>
    </el-form>

    <el-table
      v-loading="loading"
      :data="issues"
      stripe
      @row-click="openRun"
      :empty-text="hasFilter ? '没有符合筛选条件的问题，可点「重置」清空条件' : '暂无质控问题'"
    >
      <el-table-column prop="issue_no" label="问题号" min-width="200" />
      <el-table-column prop="asset_code" label="资产" min-width="150" />
      <el-table-column prop="record_id" label="记录" width="100" />
      <el-table-column prop="field_code" label="字段" width="140" />
      <el-table-column label="字段值" min-width="180">
        <template #default="{ row }"
          ><FieldMask :value="row.field_value" sensitivity="confidential"
        /></template>
      </el-table-column>
      <el-table-column prop="error_message" label="错误信息" min-width="220" />
      <el-table-column label="严重度" width="100">
        <template #default="{ row }">{{ enumLabel(SEVERITY_LABELS, row.severity) }}</template>
      </el-table-column>
      <el-table-column label="状态" width="110">
        <template #default="{ row }"><StatusTag :status="row.status" /></template>
      </el-table-column>
      <el-table-column label="发现时间" width="180">
        <template #default="{ row }">{{ formatDateTime(row.created_at) }}</template>
      </el-table-column>
    </el-table>

    <ListPagination
      :total="total"
      :page="pager.page.value"
      :page-size="pager.pageSize.value"
      :disabled="loading"
      @update:page="pager.onPageChange"
      @update:page-size="pager.onSizeChange"
      @change="load()"
    />
  </el-card>
</template>

<style scoped>
.issues__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.issues__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
