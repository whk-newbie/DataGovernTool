<script setup lang="ts">
/**
 * 规则包导入向导（25 §3.4 `/qc/packages/import`；12 §5.5、frontend-design/02 §六）。
 *
 * 步骤映射：设计按 22 号给出六步端点，M5 实现合并为
 *   ① 上传（`POST /qc/packages/import`，上传即预览）
 *   ② 校验与冲突（同一次预览响应：静态校验 + 字段核验 + 冲突分析）
 *   ③ 确认执行（预览已下发 30 分钟有效的 preview_token）
 *   ④ 执行进度（可选异步：入队后台作业 + SSE `pkg_import_progress` / 作业轮询）
 *   ⑤ 结果（同步统计或作业终态）
 */
import { ArrowDown, Check, Refresh, UploadFilled } from '@element-plus/icons-vue'
import { ElMessage, type UploadFile, type UploadRawFile } from 'element-plus'
import { computed, onBeforeUnmount, reactive, ref } from 'vue'

import {
  applyImport,
  exportPackage,
  getImportBatch,
  getJob,
  isAsyncApply,
  listImportBatches,
  previewImport,
  resolvePackageFormat,
  toExportArtifact,
  toPreviewView,
  type ImportBatch,
  type ImportPreview,
  type PackageConflict,
} from '@/api/qcPackage'
import StatusTag from '@/components/StatusTag.vue'
import {
  CONFLICT_LABELS,
  enumLabel,
  FIELD_CHECK_LABELS,
  IMPORT_STATUS_LABELS,
  OBJECT_TYPE_LABELS,
} from '@/utils/enums'
import { useSseChannel } from '@/composables/useSseChannel'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  canApply,
  deriveWizardStep,
  missingFieldsOf,
  summarizeConflicts,
  tokenRemainingSeconds,
  WIZARD_STEPS,
} from '@/views/Qc/wizard'

const authStore = useAuthStore()
const canExport = computed(() => authStore.hasPermission('qc_package:export'))

const file = ref<File | null>(null)
const preview = ref<ImportPreview | null>(null)
const previewToken = ref('')
const previewExpiresAt = ref('')
const loading = ref(false)
const applying = ref(false)
const applied = ref(false)
const jobStatus = ref<string | null>(null)
const applyStats = reactive<Record<string, number>>({})
/** 批次执行状态（预览响应不含，需从批次详情/执行响应获取）。 */
const applyStatus = ref('pending')
/** 关联后台作业 id（异步执行时回写）。 */
const backgroundJobId = ref<number | null>(null)
const conflicts = ref<PackageConflict[]>([])
const batches = ref<ImportBatch[]>([])

/** 策略：允许部分导入 / 严格字段核验。 */
const strategy = reactive({ allowPartial: false, strictFieldCheck: true, useAsync: true })

/** 预览令牌剩余秒数（每秒刷新）。 */
const now = ref(Date.now())
const remaining = computed(() => tokenRemainingSeconds(previewExpiresAt.value, now.value))
const timer = setInterval(() => {
  now.value = Date.now()
}, 1000)
onBeforeUnmount(() => clearInterval(timer))

const currentStep = computed(() =>
  deriveWizardStep({
    fileSelected: Boolean(file.value),
    preview: preview.value,
    applying: applying.value,
    jobStatus: jobStatus.value,
    applied: applied.value,
    tokenExpired: remaining.value === 0,
  }),
)

const conflictSummary = computed(() => summarizeConflicts(conflicts.value))
const missingFields = computed(() => missingFieldsOf(preview.value?.field_check_report))

/** 异步执行进度订阅。 */
const progress = useSseChannel({
  onData: (payload) => {
    const stage = String(payload.stage ?? '')
    if (stage) {
      jobStatus.value = stage
    }
    if (stage === 'applied' || stage === 'failed') {
      void refreshBatch()
    }
  },
})

/** 选择文件（不自动上传，由用户点「预览」触发）。 */
function onFileChange(uploadFile: UploadFile): void {
  const raw = uploadFile.raw as UploadRawFile | undefined
  file.value = raw ? new File([raw], raw.name, { type: raw.type }) : null
  preview.value = null
  applied.value = false
  jobStatus.value = null
}

/** 上传并预览。 */
async function handlePreview(): Promise<void> {
  if (!file.value) {
    ElMessage.warning('请先选择规则包文件（YAML 或 XLSX）')
    return
  }
  loading.value = true
  try {
    const result = await previewImport(file.value, { strictFieldCheck: strategy.strictFieldCheck })
    preview.value = result
    conflicts.value = result.conflict_analysis ?? []
    previewToken.value = result.preview_token ?? ''
    previewExpiresAt.value = result.preview_expires_at ?? ''
    applyStatus.value = 'pending'
    backgroundJobId.value = null
    ElMessage.success('预览完成')
    await loadBatches()
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 确认执行。 */
async function handleApply(): Promise<void> {
  if (!file.value || !preview.value || !previewToken.value) {
    ElMessage.warning('请先完成预览（预览令牌必填）')
    return
  }
  applying.value = true
  try {
    const result = await applyImport(preview.value.import_batch_id, file.value, {
      previewToken: previewToken.value,
      allowPartial: strategy.allowPartial,
      async: strategy.useAsync,
    })
    if (isAsyncApply(result)) {
      backgroundJobId.value = result.job_id
      jobStatus.value = result.status
      progress.open('pkg_import_progress')
      ElMessage.success(`已入队执行（作业 #${result.job_id}），进度实时推送中`)
      void pollJob(result.job_id)
    } else {
      Object.assign(applyStats, result.apply_stats ?? {})
      applied.value = true
      applyStatus.value = result.apply_status || 'applied'
      jobStatus.value = 'succeeded'
      ElMessage.success('导入执行完成')
    }
    await loadBatches()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
    progress.close()
  } finally {
    applying.value = false
  }
}

/** 轮询作业终态（SSE 断线时的兜底，与实时推送互补）。 */
async function pollJob(jobId: number): Promise<void> {
  for (let attempt = 0; attempt < 60; attempt += 1) {
    await new Promise((resolve) => setTimeout(resolve, 2000))
    try {
      const job = await getJob(jobId)
      jobStatus.value = `${job.status}（尝试 ${job.retry_count}/${job.max_retries}）`
      if (job.status === 'succeeded') {
        applied.value = true
        progress.close()
        await refreshBatch()
        return
      }
      if (job.status === 'failed') {
        ElMessage.error(`导入作业失败：${job.error_message ?? '未知原因'}`)
        progress.close()
        return
      }
    } catch {
      // 轮询失败不致命：SSE 仍会推进状态
    }
  }
}

/** 刷新当前批次详情（异步执行完成后回读 apply_status/统计）。 */
async function refreshBatch(): Promise<void> {
  if (!preview.value) {
    return
  }
  try {
    const batch = await getImportBatch(preview.value.import_batch_id)
    // 保留预览令牌信息（详情响应不含该字段），仅更新结论与执行状态。
    preview.value = { ...preview.value, ...toPreviewView(batch) }
    applyStatus.value = batch.apply_status
    backgroundJobId.value = batch.background_job_id ?? backgroundJobId.value
    if (batch.apply_status === 'applied') {
      applied.value = true
      Object.assign(applyStats, batch.apply_stats ?? {})
      progress.close()
    }
    await loadBatches()
  } catch {
    /* 忽略：仅影响结果回读 */
  }
}

/** 加载最近导入批次。 */
async function loadBatches(): Promise<void> {
  try {
    const result = await listImportBatches(1, 10)
    batches.value = result.items ?? []
  } catch {
    /* 无 qc_package:preview 权限时静默跳过 */
  }
}

/**
 * 载入历史批次详情。
 *
 * 注意：批次详情（ImportBatch）与预览响应（ImportPreview）是两个形状，历史批次**不含预览令牌**，
 * 因此只能回看结论；要再次执行必须重新上传（重新预览拿新令牌）。
 */
async function loadBatch(row: ImportBatch): Promise<void> {
  const detail = await getImportBatch(row.import_batch_id)
  preview.value = toPreviewView(detail)
  conflicts.value = detail.conflict_analysis ?? []
  previewToken.value = ''
  previewExpiresAt.value = ''
  applied.value = detail.apply_status === 'applied'
  applyStatus.value = detail.apply_status
  backgroundJobId.value = detail.background_job_id ?? null
  jobStatus.value = detail.apply_status
}

/**
 * 导出当前已发布包。
 *
 * 格式选择（12 §3.1/§3.3）：YAML 用于系统间交换，XLSX 用于业务人员整理核对。
 * XLSX 是二进制，接口用 base64 承载，这里按格式还原为对应 MIME 的文件下载。
 */
async function handleExport(format: 'yaml' | 'xlsx'): Promise<void> {
  try {
    const result = await exportPackage({ include_dicts: false, format })
    const artifact = toExportArtifact(result)
    const url = URL.createObjectURL(artifact.blob)
    const link = document.createElement('a')
    link.href = url
    link.download = artifact.fileName
    link.click()
    URL.revokeObjectURL(url)
    ElMessage.success(
      `已导出 ${result.package_name}（${format.toUpperCase()}）` +
        `（规则 ${result.total_rules} / 模板 ${result.total_templates}）`,
    )
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 已选文件的格式（按扩展名推断，供界面提示与后端解析口径一致）。 */
const detectedFormat = computed(() =>
  file.value ? resolvePackageFormat(file.value).toUpperCase() : '',
)

/** el-dropdown 的 command 是宽类型，这里收窄为受支持的两种导出格式。 */
function handleExportCommand(command: string | number | object): void {
  void handleExport(command === 'xlsx' ? 'xlsx' : 'yaml')
}

/** 冲突状态色板（绿=新建 / 黄=新版本 / 灰=其它）。 */
function conflictType(status: string): 'success' | 'warning' | 'info' {
  if (status === 'will_create') {
    return 'success'
  }
  if (status === 'new_version') {
    return 'warning'
  }
  return 'info'
}

void loadBatches()
onBeforeUnmount(() => progress.close())
</script>

<template>
  <div class="pkg-import">
    <el-card shadow="never">
      <template #header>
        <div class="pkg-import__header">
          <span>规则包导入向导</span>
          <div class="pkg-import__actions">
            <el-tag
              v-if="previewToken && remaining !== null"
              :type="remaining > 60 ? 'info' : 'warning'"
              effect="plain"
              size="small"
            >
              预览令牌剩余 {{ remaining }}s
            </el-tag>
            <el-dropdown v-if="canExport" size="small" @command="handleExportCommand">
              <el-button size="small">
                导出当前包<el-icon><ArrowDown /></el-icon>
              </el-button>
              <template #dropdown>
                <el-dropdown-menu>
                  <el-dropdown-item command="yaml">YAML（系统间交换）</el-dropdown-item>
                  <el-dropdown-item command="xlsx">XLSX（业务人员核对）</el-dropdown-item>
                </el-dropdown-menu>
              </template>
            </el-dropdown>
            <el-button size="small" :icon="Refresh" @click="loadBatches">刷新批次</el-button>
          </div>
        </div>
      </template>

      <el-steps
        :active="currentStep"
        finish-status="success"
        align-center
        class="pkg-import__steps"
      >
        <el-step v-for="step in WIZARD_STEPS" :key="step" :title="step" />
      </el-steps>

      <el-row :gutter="16">
        <el-col :span="10">
          <el-upload
            drag
            :auto-upload="false"
            :limit="1"
            accept=".yaml,.yml,.xlsx"
            :on-change="onFileChange"
            :on-exceed="() => ElMessage.warning('一次只能导入一个包')"
          >
            <el-icon class="el-icon--upload"><UploadFilled /></el-icon>
            <div class="el-upload__text">拖拽规则包到此处，或<em>点击选择</em></div>
            <template #tip>
              <div class="el-upload__tip">
                支持 YAML（v1.0）与 XLSX（多 sheet，12 §3.3）；格式按扩展名自动识别。
                解析与校验在服务端完成，大包不阻塞页面。
              </div>
            </template>
          </el-upload>

          <div v-if="detectedFormat" class="pkg-import__format">
            <el-tag size="small" effect="plain">按扩展名识别格式：{{ detectedFormat }}</el-tag>
          </div>

          <el-form label-width="130px" class="pkg-import__strategy">
            <el-form-item label="严格字段核验">
              <el-switch v-model="strategy.strictFieldCheck" />
              <span class="pkg-import__hint">开启后字段缺失即整包拒绝</span>
            </el-form-item>
            <el-form-item label="允许部分导入">
              <el-switch v-model="strategy.allowPartial" />
              <span class="pkg-import__hint">冲突对象跳过，其余照常导入</span>
            </el-form-item>
            <el-form-item label="异步执行">
              <el-switch v-model="strategy.useAsync" />
              <span class="pkg-import__hint">入队后台作业，进度经 SSE 推送</span>
            </el-form-item>
            <el-form-item>
              <el-button
                type="primary"
                :icon="UploadFilled"
                :loading="loading"
                @click="handlePreview"
                >上传并预览</el-button
              >
              <el-button
                type="success"
                :icon="Check"
                :disabled="
                  !canApply(preview, { tokenExpired: remaining === 0, alreadyApplied: applied })
                "
                :loading="applying"
                @click="handleApply"
              >
                确认执行
              </el-button>
            </el-form-item>
          </el-form>
        </el-col>

        <el-col :span="14">
          <el-alert
            v-if="!preview"
            type="info"
            :closable="false"
            show-icon
            title="上传后在此展示静态校验、字段核验与冲突分析（绿=新建、黄=产生新版本）"
          />

          <template v-else>
            <el-descriptions :column="2" border size="small">
              <el-descriptions-item label="批次">{{
                preview.import_batch_id
              }}</el-descriptions-item>
              <el-descriptions-item label="包名">{{
                preview.package_name || '-'
              }}</el-descriptions-item>
              <el-descriptions-item label="解析">
                <StatusTag
                  :status="preview.static_check_status === 'passed' ? 'succeeded' : 'failed'"
                  :label="preview.static_check_status === 'passed' ? '解析通过' : '解析失败'"
                />
              </el-descriptions-item>
              <el-descriptions-item label="静态校验">
                <StatusTag
                  :status="preview.static_check_status === 'passed' ? 'succeeded' : 'failed'"
                  :label="enumLabel(IMPORT_STATUS_LABELS, preview.static_check_status)"
                />
              </el-descriptions-item>
              <el-descriptions-item label="字段核验">
                <StatusTag
                  :status="preview.field_check_status === 'verified' ? 'succeeded' : 'warning'"
                  :label="enumLabel(FIELD_CHECK_LABELS, preview.field_check_status)"
                />
              </el-descriptions-item>
              <el-descriptions-item label="执行状态">
                <StatusTag :status="applyStatus" />
                <span v-if="backgroundJobId" class="pkg-import__hint"
                  >作业 #{{ backgroundJobId }}</span
                >
              </el-descriptions-item>
              <el-descriptions-item label="对象统计">
                规则 {{ preview.total_rules }} / 模板 {{ preview.total_templates }}
              </el-descriptions-item>
              <el-descriptions-item label="引用资产">
                {{ (preview.referenced_asset_codes ?? []).join(', ') || '-' }}
              </el-descriptions-item>
            </el-descriptions>

            <el-alert
              v-if="Object.keys(missingFields).length > 0"
              type="warning"
              :closable="false"
              show-icon
              class="pkg-import__alert"
              title="字段核验发现缺失字段（先同步资产契约再导入，或开启允许部分导入）"
            >
              <div v-for="(fields, asset) in missingFields" :key="asset">
                {{ asset }}: {{ fields.join(', ') }}
              </div>
            </el-alert>

            <div class="pkg-import__summary">
              <el-tag type="success" effect="plain">新建 {{ conflictSummary.create }}</el-tag>
              <el-tag type="warning" effect="plain">新版本 {{ conflictSummary.newVersion }}</el-tag>
              <el-tag type="info" effect="plain">其它 {{ conflictSummary.other }}</el-tag>
              <el-tag v-if="conflictSummary.needsReview" type="danger" effect="plain"
                >需人工复核</el-tag
              >
            </div>

            <el-table v-if="conflicts.length > 0" :data="conflicts" size="small" max-height="240">
              <el-table-column label="类型" width="130">
                <template #default="{ row }">{{
                  enumLabel(OBJECT_TYPE_LABELS, row.object_type)
                }}</template>
              </el-table-column>
              <el-table-column prop="object_code" label="对象" min-width="160" />
              <el-table-column label="结论" width="110">
                <template #default="{ row }">
                  <el-tag :type="conflictType(row.status)" size="small" effect="plain">{{
                    enumLabel(CONFLICT_LABELS, row.status)
                  }}</el-tag>
                </template>
              </el-table-column>
              <el-table-column prop="message" label="说明" min-width="200" />
            </el-table>

            <el-alert
              v-if="applying || jobStatus"
              :type="applied ? 'success' : 'info'"
              :closable="false"
              show-icon
              class="pkg-import__alert"
              :title="`执行状态：${jobStatus ?? '进行中'}`"
            >
              <div v-if="Object.keys(applyStats).length > 0">
                <span v-for="(count, key) in applyStats" :key="key" class="pkg-import__stat"
                  >{{ key }}={{ count }}</span
                >
              </div>
            </el-alert>
          </template>
        </el-col>
      </el-row>
    </el-card>

    <el-card shadow="never" class="pkg-import__card">
      <template #header>最近导入批次</template>
      <el-table :data="batches" size="small" stripe @row-click="loadBatch">
        <el-table-column prop="import_batch_id" label="批次" width="80" />
        <el-table-column prop="package_name" label="包名" min-width="180" />
        <el-table-column label="解析" width="110">
          <template #default="{ row }"><StatusTag :status="row.parse_status" /></template>
        </el-table-column>
        <el-table-column label="静态校验" width="110">
          <template #default="{ row }">{{ row.static_check_status }}</template>
        </el-table-column>
        <el-table-column label="执行" width="120">
          <template #default="{ row }"><StatusTag :status="row.apply_status" /></template>
        </el-table-column>
        <el-table-column label="创建时间" width="180">
          <template #default="{ row }">{{ formatDateTime(row.created_at) }}</template>
        </el-table-column>
        <el-table-column prop="created_by" label="操作人" width="110" />
      </el-table>
    </el-card>
  </div>
</template>

<style scoped>
.pkg-import__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.pkg-import__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.pkg-import__steps {
  margin-bottom: 20px;
}

.pkg-import__strategy {
  margin-top: 12px;
}

.pkg-import__hint {
  margin-left: 8px;
  color: var(--el-text-color-secondary);
  font-size: 12px;
}

.pkg-import__alert {
  margin-top: 12px;
}

.pkg-import__summary {
  display: flex;
  gap: 8px;
  margin: 12px 0;
}

.pkg-import__card {
  margin-top: 16px;
}

.pkg-import__stat {
  margin-right: 12px;
}
</style>
