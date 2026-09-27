<script setup lang="ts">
/**
 * 回填批次详情（25 §三 `/fill/*`、03 §6.3~§6.5、frontend-design/03 §五）。
 *
 * 三步闭环，每步都能单独重试（失败不留脏数据）：
 *   ① **填写并提交回填值**（`qc_issue:resolve`）：按原始值快照逐字段编辑 → 后端契约校验
 *      （契约外字段/只读/必填/类型/长度）→ 通过置 `validated`，失败留在 `pending` 并回显错误；
 *   ② **执行回填**（`qc_issue:resolve`）：仅处理 `validated` 项，先做 stale 检测（源行是否被新批次更新）
 *      再写入采集表，返回成功/失败/过期计数；
 *   ③ **复检**（`qc_run:execute`）：重跑原模板质控并结算已解决/剩余问题数（03 §6.4）。
 */
import { ArrowLeft, Refresh, Upload } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  executeFill,
  getFillBatch,
  recheckFill,
  submitFillValues,
  type ExecuteFillResult,
  type FillRecheckResult,
  type RemediationBatch,
  type RemediationItem,
} from '@/api/fill'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  buildDraft,
  buildSubmitPayload,
  canExecute,
  canRecheck,
  fillableFields,
  fillStatusLabel,
  fillStatusType,
  summarizeIssues,
  summarizeItems,
  type FillDraft,
} from '@/views/Fill/fill'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

const canResolve = computed(() => authStore.hasPermission('qc_issue:resolve'))
const canRecheckPermission = computed(() => authStore.hasPermission('qc_run:execute'))

const batchID = computed(() => Number(route.params.id ?? 0))
const loading = ref(false)
const submitting = ref(false)
const executing = ref(false)
const rechecking = ref(false)

const batch = ref<RemediationBatch | null>(null)
const items = ref<RemediationItem[]>([])
/** 回填值草稿：item_id → 字段值（字符串）。 */
const draft = ref<FillDraft>({})
/** 最近一次执行/复检结果（就地展示，避免只看 toast）。 */
const executeResult = ref<ExecuteFillResult | null>(null)
const recheckResult = ref<FillRecheckResult | null>(null)

/** 项状态统计（顶部概览 + 动作可用性）。 */
const stats = computed(() => summarizeItems(items.value))

/** 加载批次与补救项（并用现状初始化草稿）。 */
async function load(): Promise<void> {
  if (!batchID.value) {
    return
  }
  loading.value = true
  try {
    const detail = await getFillBatch(batchID.value)
    batch.value = detail.batch
    items.value = detail.items ?? []
    draft.value = buildDraft(items.value)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loading.value = false
  }
}

/** 某字段可编辑（succeeded/filling/queued 的项不再允许改）。 */
function editable(item: RemediationItem): boolean {
  return !['succeeded', 'filling', 'queued'].includes((item.status ?? '').trim())
}

/** 提交回填值：只提交有变化且未完成的项（空值视为不修改）。 */
async function submit(): Promise<void> {
  const payload = buildSubmitPayload(items.value, draft.value)
  if (payload.length === 0) {
    ElMessage.warning('没有需要提交的变更（已回填项不再重复提交；空值视为不修改）')
    return
  }
  submitting.value = true
  try {
    const result = await submitFillValues(batchID.value, payload)
    const results = result.results ?? []
    const failed = results.filter((item) => (item.validation_errors?.length ?? 0) > 0)
    if (failed.length > 0) {
      const detail = failed
        .map((item) => `#${item.remediation_item_id} ${summarizeIssues(item.validation_errors)}`)
        .join('；')
      ElMessage.warning(
        `提交完成：${results.length - failed.length} 项校验通过、${failed.length} 项未通过（${detail}）`,
      )
    } else {
      ElMessage.success(`提交完成：${results.length} 项校验通过（可执行回填）`)
    }
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    submitting.value = false
  }
}

/** 执行回填（高风险：写入采集表，需确认）。 */
async function execute(): Promise<void> {
  try {
    await ElMessageBox.confirm(
      `将把 ${stats.value.executable} 条"校验通过"的补救项写入采集表（03 §6.3）。\n执行前会做 stale 检测：源行已被新批次更新时该条标记为"源数据已变化"而不写入。`,
      '执行回填',
      { type: 'warning', confirmButtonText: '确认执行' },
    )
  } catch {
    return
  }
  executing.value = true
  try {
    const result = await executeFill(batchID.value)
    executeResult.value = result
    ElMessage.success(
      `执行完成：成功 ${result.succeeded}、失败 ${result.failed}、源数据已变化 ${result.stale}`,
    )
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    executing.value = false
  }
}

/** 复检：重跑质控并结算（03 §6.4）。 */
async function recheck(): Promise<void> {
  rechecking.value = true
  try {
    const result = await recheckFill(batchID.value)
    recheckResult.value = result
    ElMessage.success(
      `复检完成（运行 ${result.run_no}）：已解决 ${result.resolved_issue_count}、仍存在 ${result.remaining_issue_count}`,
    )
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    rechecking.value = false
  }
}

onMounted(load)
</script>

<template>
  <div v-loading="loading" class="fill-detail">
    <el-card shadow="never">
      <template #header>
        <div class="fill-detail__header">
          <div class="fill-detail__title">
            <el-button link :icon="ArrowLeft" @click="router.back()">返回</el-button>
            <span>回填批次 · {{ batch?.batch_no ?? `#${batchID}` }}</span>
            <el-tag v-if="batch" :type="fillStatusType(batch.status)" size="small" effect="plain">
              {{ fillStatusLabel(batch.status) }}
            </el-tag>
          </div>
          <div class="fill-detail__actions">
            <el-button
              v-if="canResolve"
              type="primary"
              size="small"
              :icon="Upload"
              :loading="submitting"
              @click="submit"
            >
              提交回填值
            </el-button>
            <el-button
              v-if="canResolve"
              type="warning"
              size="small"
              :disabled="!canExecute(stats)"
              :loading="executing"
              @click="execute"
            >
              执行回填（{{ stats.executable }}）
            </el-button>
            <el-button
              v-if="canRecheckPermission"
              size="small"
              :disabled="!canRecheck(stats)"
              :loading="rechecking"
              @click="recheck"
            >
              复检
            </el-button>
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
          </div>
        </div>
      </template>

      <el-descriptions v-if="batch" :column="3" border size="small">
        <el-descriptions-item label="批次编号">{{ batch.batch_no }}</el-descriptions-item>
        <el-descriptions-item label="名称">{{ batch.name || '—' }}</el-descriptions-item>
        <el-descriptions-item label="来源 QC 运行">
          <el-button link type="primary" @click="router.push(`/qc/runs/${batch.qc_run_id}/result`)">
            #{{ batch.qc_run_id }}
          </el-button>
        </el-descriptions-item>
        <el-descriptions-item label="创建人">{{ batch.created_by || '—' }}</el-descriptions-item>
        <el-descriptions-item label="创建时间">{{
          formatDateTime(batch.created_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="更新时间">{{
          formatDateTime(batch.updated_at)
        }}</el-descriptions-item>
      </el-descriptions>

      <div class="fill-detail__stats">
        <el-tag size="small" effect="plain">补救项 {{ stats.total }}</el-tag>
        <el-tag size="small" effect="plain" type="info">待填写 {{ stats.pending }}</el-tag>
        <el-tag size="small" effect="plain" type="primary">校验通过 {{ stats.validated }}</el-tag>
        <el-tag size="small" effect="plain" type="success">已回填 {{ stats.succeeded }}</el-tag>
        <el-tag size="small" effect="plain" type="danger">失败 {{ stats.failed }}</el-tag>
        <el-tag size="small" effect="plain" type="warning">源数据已变化 {{ stats.stale }}</el-tag>
        <el-tag v-if="stats.withErrors" size="small" effect="plain" type="danger">
          校验未通过 {{ stats.withErrors }}
        </el-tag>
      </div>

      <el-alert
        v-if="executeResult"
        class="fill-detail__notice"
        type="success"
        :closable="false"
        show-icon
        :title="`最近一次执行：成功 ${executeResult.succeeded}、失败 ${executeResult.failed}、源数据已变化 ${executeResult.stale}（批次状态 ${fillStatusLabel(executeResult.status)}）`"
      />
      <el-alert
        v-if="recheckResult"
        class="fill-detail__notice"
        type="info"
        :closable="false"
        show-icon
        :title="`复检 ${recheckResult.run_no}：已解决 ${recheckResult.resolved_issue_count}、仍存在 ${recheckResult.remaining_issue_count}（复检运行 #${recheckResult.recheck_qc_run_id}）`"
      />
    </el-card>

    <el-card shadow="never" class="fill-detail__section">
      <template #header>补救项与回填值（{{ items.length }}）</template>

      <el-empty v-if="items.length === 0" description="该批次没有补救项" :image-size="70" />

      <el-collapse v-else>
        <el-collapse-item v-for="item in items" :key="item.remediation_item_id">
          <template #title>
            <div class="fill-detail__item-title">
              <el-tag :type="fillStatusType(item.status)" size="small" effect="plain">
                {{ fillStatusLabel(item.status) }}
              </el-tag>
              <span class="fill-detail__item-code">{{ item.asset_code }}</span>
              <span class="fill-detail__muted">记录 {{ item.source_record_id }}</span>
              <span v-if="item.natural_key_value" class="fill-detail__muted">
                业务键 {{ item.natural_key_value }}
              </span>
              <span v-if="(item.validation_errors?.length ?? 0) > 0" class="fill-detail__error">
                {{ summarizeIssues(item.validation_errors) }}
              </span>
            </div>
          </template>

          <div class="fill-detail__grid">
            <div v-for="field in fillableFields(item)" :key="field" class="fill-detail__field">
              <div class="fill-detail__field-label">
                {{ field }}
                <span class="fill-detail__muted">
                  原值 {{ item.original_values?.[field] ?? '—' }}
                </span>
              </div>
              <el-input
                v-model="draft[item.remediation_item_id][field]"
                size="small"
                :disabled="!canResolve || !editable(item)"
                placeholder="留空表示不修改"
              />
            </div>
          </div>

          <div class="fill-detail__item-meta">
            <span class="fill-detail__muted">问题 #{{ item.qc_issue_id }}</span>
            <span v-if="item.source_version" class="fill-detail__muted">
              采集版本 {{ item.source_version }}
            </span>
            <span v-if="item.filled_at" class="fill-detail__muted">
              回填于 {{ formatDateTime(item.filled_at) }}
            </span>
          </div>
        </el-collapse-item>
      </el-collapse>
    </el-card>
  </div>
</template>

<style scoped>
.fill-detail__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.fill-detail__title {
  display: flex;
  align-items: center;
  gap: 10px;
}

.fill-detail__actions {
  display: flex;
  gap: 8px;
}

.fill-detail__stats {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 10px;
}

.fill-detail__notice {
  margin-top: 8px;
}

.fill-detail__section {
  margin-top: 12px;
}

.fill-detail__item-title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
}

.fill-detail__item-code {
  font-family: var(--el-font-family-mono, monospace);
}

.fill-detail__error {
  color: var(--el-color-danger);
  font-size: 12px;
}

.fill-detail__grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(240px, 1fr));
  gap: 8px 12px;
  padding: 4px 0 8px;
}

.fill-detail__field-label {
  display: flex;
  align-items: baseline;
  gap: 6px;
  margin-bottom: 2px;
  font-size: 12px;
}

.fill-detail__muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}

.fill-detail__item-meta {
  display: flex;
  gap: 16px;
}
</style>
