<script setup lang="ts">
/**
 * QC 运行列表（25 §3.5 `/qc/runs`；02/05）。
 *
 * 能力：运行分页列表、状态色板、跳转结果页；「实时」订阅 qc_run_progress 频道，
 * 收到进度事件即提示（异步运行的阶段/进度由服务端推送，24 §6.1）。
 */
import { Refresh, Search, VideoPlay } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'

import { listRuns, QC_RUN_STATUSES, runQc, type QcRunBrief } from '@/api/qc'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, EXECUTION_MODE_LABELS, RUN_STATUS_LABELS } from '@/utils/enums'
import { useSseChannel } from '@/composables/useSseChannel'
import { formatDateTime, formatDuration } from '@/utils/format'
import type { ApiError } from '@/types/api'
import { usePagination } from '@/composables/usePagination'
import ListPagination from '@/components/ListPagination.vue'
import { loadTemplateOptions, type Option } from '@/views/Qc/parentOptions'
import { listBatches } from '@/api/batch'
import { useAuthStore } from '@/stores/auth'

const router = useRouter()
const authStore = useAuthStore()

const runs = ref<QcRunBrief[]>([])
const total = ref(0)
// 分页状态统一由 usePagination 管理（默认 20、记忆、越界钳制）。
const pager = usePagination('qc-runs')
// 筛选：状态（精确）+ 关键字（运行号/执行人，服务端筛选）。
const filters = reactive({ status: '', keyword: '' })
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
    const result = await listRuns({
      status: filters.status || undefined,
      keyword: filters.keyword.trim() || undefined,
      page: pager.page.value,
      page_size: pager.pageSize.value,
    })
    runs.value = result.items ?? []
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

/**
 * 是否处于筛选状态（决定空态文案与重置按钮可用性）。
 */
const hasFilter = computed(() => Boolean(filters.status || filters.keyword.trim()))

/** 运行状态中文标签（界面不展示英文枚举）。 */
function runStatusLabel(status: string): string {
  return enumLabel(RUN_STATUS_LABELS, status)
}

/** 重置：清空筛选并回到第 1 页。 */
function resetFilters(): void {
  filters.status = ''
  filters.keyword = ''
  pager.resetToFirstPage()
  void load()
}

/**
 * 「发起运行」对话框（qc_run:execute）。
 *
 * 为什么需要它：`POST /qc/runs` 此前只有后端接口、前端没有入口，
 * 「质控运行」页只能看历史运行，业务方反馈"没看到发起运行的按钮"。
 * 运行对象＝已封存的采集批次 + 已发布的质控模板。
 */
const runDialog = reactive({
  visible: false,
  saving: false,
  batchId: undefined as number | undefined,
  templateVersionId: undefined as number | undefined,
  mode: 'async' as 'async' | 'sandbox',
  maxIssues: 1000,
  timeoutSeconds: 300,
})
const batchOptions = ref<Array<{ label: string; value: number }>>([])
const runTemplateOptions = ref<Option[]>([])
const canRun = computed(() => authStore.hasPermission('qc_run:execute'))

/** 打开对话框：载入可选批次（已封存）与已发布模板。 */
async function openRunDialog(): Promise<void> {
  runDialog.batchId = undefined
  runDialog.templateVersionId = undefined
  runDialog.visible = true
  try {
    const [batches, templates] = await Promise.all([
      listBatches({ status: 'sealed', page: 1, page_size: 100 }),
      loadTemplateOptions(),
    ])
    batchOptions.value = (batches.items ?? []).map((item) => ({
      label: `${item.capture_batch_no}（${item.name || '未命名'}）`,
      value: item.batch_id,
    }))
    runTemplateOptions.value = templates.filter((item) => item.label.includes('v'))
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 提交发起运行。 */
async function submitRun(): Promise<void> {
  if (!runDialog.batchId) {
    ElMessage.warning('请选择采集批次（需已封存）')
    return
  }
  if (!runDialog.templateVersionId) {
    ElMessage.warning('请选择质控模板')
    return
  }
  runDialog.saving = true
  try {
    const result = await runQc({
      template_version_id: runDialog.templateVersionId,
      capture_batch_id: runDialog.batchId,
      mode: runDialog.mode,
      max_issues: runDialog.maxIssues,
      timeout_seconds: runDialog.timeoutSeconds,
    })
    const runNo = String(result.run_no ?? '')
    ElMessage.success(
      runDialog.mode === 'sandbox'
        ? `试跑完成${runNo ? `（${runNo}）` : ''}：仅返回样本统计，未落库`
        : `质控运行已发起${runNo ? `：${runNo}` : ''}`,
    )
    runDialog.visible = false
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    runDialog.saving = false
  }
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
          <el-button
            v-if="canRun"
            size="small"
            type="primary"
            :icon="VideoPlay"
            @click="openRunDialog"
            >发起运行</el-button
          >
          <el-button size="small" :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
        </div>
      </div>

      <!-- 发起质控运行：选择已封存批次 + 已发布模板 -->
      <el-dialog v-model="runDialog.visible" title="发起质控运行" width="560px">
        <el-form label-width="120px" size="small">
          <el-form-item label="采集批次" required>
            <el-select
              v-model="runDialog.batchId"
              filterable
              placeholder="选择已封存的采集批次"
              style="width: 100%"
            >
              <el-option
                v-for="item in batchOptions"
                :key="item.value"
                :label="item.label"
                :value="item.value"
              />
            </el-select>
            <div class="qc-runs__hint">
              只列已封存批次：未封存的数据仍在采集，质控结果会随数据变化而不稳定。
            </div>
          </el-form-item>
          <el-form-item label="质控模板" required>
            <el-select
              v-model="runDialog.templateVersionId"
              filterable
              placeholder="选择模板"
              style="width: 100%"
            >
              <el-option
                v-for="item in runTemplateOptions"
                :key="item.value"
                :label="item.label"
                :value="item.value"
              />
            </el-select>
          </el-form-item>
          <el-form-item label="执行方式">
            <el-radio-group v-model="runDialog.mode">
              <el-radio-button value="async">正式运行（落库）</el-radio-button>
              <el-radio-button value="sandbox">试跑（不落库）</el-radio-button>
            </el-radio-group>
          </el-form-item>
          <el-form-item label="最大问题数">
            <el-input-number v-model="runDialog.maxIssues" :min="1" :step="100" />
          </el-form-item>
          <el-form-item label="超时（秒）">
            <el-input-number v-model="runDialog.timeoutSeconds" :min="10" :step="30" />
          </el-form-item>
        </el-form>
        <template #footer>
          <el-button size="small" @click="runDialog.visible = false">取消</el-button>
          <el-button size="small" type="primary" :loading="runDialog.saving" @click="submitRun"
            >发起运行</el-button
          >
        </template>
      </el-dialog>
    </template>

    <el-form inline class="qc-runs__filter" @submit.prevent>
      <el-form-item label="状态">
        <el-select v-model="filters.status" clearable placeholder="全部" style="width: 130px">
          <el-option
            v-for="item in QC_RUN_STATUSES"
            :key="item"
            :label="runStatusLabel(item)"
            :value="item"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="关键字">
        <el-input
          v-model="filters.keyword"
          placeholder="运行号 / 执行人"
          clearable
          style="width: 200px"
          @keyup.enter="load()"
        />
      </el-form-item>
      <el-form-item>
        <el-button size="small" type="primary" :icon="Search" :loading="loading" @click="load()"
          >查询</el-button
        >
        <el-button size="small" :disabled="!hasFilter" @click="resetFilters">重置</el-button>
      </el-form-item>
    </el-form>

    <el-table
      v-loading="loading"
      :data="runs"
      stripe
      @row-click="openResult"
      :empty-text="hasFilter ? '没有符合筛选条件的运行记录，可点「重置」清空条件' : '暂无质控运行'"
    >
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
