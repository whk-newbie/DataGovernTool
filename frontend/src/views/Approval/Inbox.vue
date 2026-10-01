<script setup lang="ts">
/**
 * 导出审批中心（公共组件 `ApprovalInbox`，25 §五；路由 `/system/export-approvals` 与 `/qc/exports/approvals` 共用）。
 *
 * 设计依据 20 §4.2：含明文列 / 超机构范围的导出必须经 approver 审批；
 * 本页提供三个视角：
 *   ① **我的申请**（所有人）：提交导出申请、查看自己的申请状态、撤回待审申请；
 *   ② **待审中心**（`export:approve`）：全部申请列表 + 批准/驳回（必须填写意见/原因）；
 *   ③ 时限提示：72 小时未审自动过期（后端惰性判定），列表直接标注剩余小时。
 *
 * 产物说明（诚实呈现）：批准后应按 20 §4.3 生成"服务端掩码强制"的产物与 5 分钟签名 URL；
 * 当前**对象存储未接入**，故 `download_ready=false`，页面显式提示"待接入对象存储后可下载"。
 */
import { Check, Close, Refresh, RefreshLeft, Upload } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'

import {
  approveExportApproval,
  cancelExportApproval,
  listExportApprovals,
  rejectExportApproval,
  submitExportApproval,
  type ExportApproval,
} from '@/api/approval'
import { getPolicies, type Policies } from '@/api/settings'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  approvalActions,
  approvalStatusLabel,
  approvalStatusType,
  buildApprovalRequest,
  expiryText,
  exportResourceLabel,
  maskPolicyLabel,
  requiresApproval,
  RESOURCE_PRESETS,
  sensitiveLevelsText,
} from '@/views/Approval/inbox'
import { usePagination } from '@/composables/usePagination'
import ListPagination from '@/components/ListPagination.vue'

const authStore = useAuthStore()
const canApprove = computed(() => authStore.hasPermission('export:approve'))
const username = computed(() => authStore.user?.username ?? '')

/** 视角：mine=我的申请；all=待审中心（需 export:approve）。 */
/** 平台策略（19 §二）：免审批 / 脱敏开关决定页面交互。 */
const policies = ref<Policies | null>(null)
/** 脱敏是否可用（总开关关闭时不再提供脱敏选项）。 */
const maskingAvailable = computed(() => policies.value?.masking_export_enabled !== false)
/** 是否免审批（关闭后提交即通过，页面必须提前告知，否则用户会等一个不会来的审批）。 */
const autoApproved = computed(() => policies.value?.approval_export_required === false)

const view = ref<'mine' | 'all'>('mine')
const status = ref('')
const resourceType = ref('')
const loading = ref(false)
const rows = ref<ExportApproval[]>([])
const total = ref(0)
// 分页状态统一由 usePagination 管理（默认 20、记忆、越界钳制）。
const pager = usePagination('export-approvals')

/** 提交申请对话框。 */
const dialog = reactive({ visible: false, saving: false })
const form = reactive({
  resourceType: 'qc_run',
  resourceId: 0,
  resourceName: '',
  scopeText: '{\n  "qc_run_id": 1,\n  "fields": ["person_name"]\n}',
  levels: [] as string[],
  maskPolicy: 'mask_confidential',
  reason: '',
})

/** 加载列表（`scope=all` 需 export:approve，后端二次校验）。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await listExportApprovals({
      status: status.value || undefined,
      scope: view.value,
      page: pager.page.value,
      page_size: pager.pageSize.value,
    })
    if (!policies.value) {
      try {
        policies.value = await getPolicies()
      } catch {
        // 策略读取失败不阻塞列表：按"需要审批 + 脱敏可用"的保守假设渲染。
        policies.value = null
      }
    }
    rows.value = result.items ?? []
    total.value = result.total ?? 0
    pager.setTotal(total.value)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loading.value = false
  }
}

/** 切换视角（回第一页）。 */
function switchView(next: 'mine' | 'all'): void {
  view.value = next
  pager.page.value = 1
  void load()
}

/** 打开提交对话框。 */
function openSubmit(): void {
  Object.assign(form, {
    resourceType: 'qc_run',
    resourceId: 0,
    resourceName: '',
    scopeText: '{\n  "qc_run_id": 1,\n  "fields": ["person_name"]\n}',
    levels: [],
    // 默认策略来自平台配置（脱敏关闭时不脱敏；开启时取配置的默认值）。
    maskPolicy: maskingAvailable.value
      ? (policies.value?.masking_export_default_policy ?? 'mask_confidential')
      : 'none',
    reason: '',
  })
  dialog.visible = true
}

/** 提交导出申请。 */
async function submit(): Promise<void> {
  const built = buildApprovalRequest({
    resourceType: form.resourceType,
    resourceId: form.resourceId || undefined,
    resourceName: form.resourceName,
    scopeText: form.scopeText,
    levels: form.levels,
    maskPolicy: form.maskPolicy,
    reason: form.reason,
  })
  if ('error' in built) {
    ElMessage.warning(built.error)
    return
  }
  dialog.saving = true
  try {
    const created = await submitExportApproval(built.payload)
    const needs = requiresApproval(built.payload.sensitive_levels)
    if (created.status === 'approved') {
      // 策略免审批：服务端已按"批准"落状态（审批人 policy:auto），前端必须如实告知。
      ElMessage.success(
        `申请已提交并**免审批通过**（#${created.approval_id}）：当前策略为"数据导出无需审批"` +
          (built.payload.mask_policy === 'none' ? '，且不脱敏（明文导出）' : ''),
      )
    } else {
      ElMessage.success(
        needs
          ? `申请已提交（#${created.approval_id}）：含机密/绝密字段，需 export:approve 审批后导出`
          : `申请已提交（#${created.approval_id}）：无机密/绝密字段，走常规导出流程`,
      )
    }
    dialog.visible = false
    switchView('mine')
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    dialog.saving = false
  }
}

/** 批准（必须填意见，20 §4.2 合规留痕）。 */
async function approve(row: ExportApproval): Promise<void> {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt(
      `批准申请 #${row.approval_id}（${exportResourceLabel(row.resource_type)} / ${row.requester}）？\n` +
        '批准即认可按声明的掩码策略生成产物（20 §4.3：机密默认掩码、绝密剔除）。',
      '批准导出申请',
      {
        inputPlaceholder: '审批意见（必填，写入审计）',
        inputValidator: (value: string) => (value?.trim() ? true : '审批意见必填'),
      },
    )
    comment = result.value
  } catch {
    return
  }
  try {
    await approveExportApproval(row.approval_id, comment)
    ElMessage.success('已批准（产物生成需对象存储接入后可用）')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 驳回（必须填原因）。 */
async function reject(row: ExportApproval): Promise<void> {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt(
      `驳回申请 #${row.approval_id}（${exportResourceLabel(row.resource_type)} / ${row.requester}）？`,
      '驳回导出申请',
      {
        inputPlaceholder: '驳回原因（必填）',
        inputValidator: (value: string) => (value?.trim() ? true : '驳回原因必填'),
        type: 'warning',
      },
    )
    comment = result.value
  } catch {
    return
  }
  try {
    await rejectExportApproval(row.approval_id, comment)
    ElMessage.success('已驳回')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 撤回自己的待审申请。 */
async function cancel(row: ExportApproval): Promise<void> {
  try {
    await ElMessageBox.confirm(`撤回申请 #${row.approval_id}？撤回后可重新提交。`, '撤回导出申请', {
      type: 'warning',
    })
  } catch {
    return
  }
  try {
    await cancelExportApproval(row.approval_id)
    ElMessage.success('已撤回')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 当前行的动作可用性。 */
function actionsOf(row: ExportApproval) {
  return approvalActions(row, username.value, canApprove.value)
}

onMounted(load)
</script>

<template>
  <div class="inbox">
    <el-card shadow="never">
      <template #header>
        <div class="inbox__header">
          <span>导出审批中心</span>
          <div class="inbox__actions">
            <el-button type="primary" size="small" :icon="Upload" @click="openSubmit">
              提交导出申请
            </el-button>
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
          </div>
        </div>
      </template>

      <el-alert
        class="inbox__notice"
        :type="autoApproved || !maskingAvailable ? 'warning' : 'info'"
        :closable="false"
        show-icon
        :title="
          autoApproved
            ? '当前策略：数据导出**无需审批**（系统管理员配置）——提交后直接通过，审批人记为 policy:auto，记录仍留痕。'
            : '20 §4.2：含明文列或超机构范围的导出必须先经审批；批准即按声明掩码策略生成产物。审批不授予导出权限。'
        "
      />
      <el-alert
        v-if="!maskingAvailable"
        class="inbox__notice"
        type="warning"
        :closable="false"
        show-icon
        title="当前策略：导出**不脱敏**（脱敏功能已由系统管理员关闭）——机密/绝密字段将以明文导出。"
      />

      <el-radio-group
        :model-value="view"
        size="small"
        @change="switchView($event as 'mine' | 'all')"
      >
        <el-radio-button value="mine">我的申请</el-radio-button>
        <el-radio-button value="all">待审中心（全部）</el-radio-button>
      </el-radio-group>
      <span v-if="!canApprove" class="inbox__hint">
        当前账号无 export:approve 权限：只能提交与查看自己的申请。
      </span>

      <el-form inline class="inbox__filters">
        <el-form-item label="状态">
          <el-select
            v-model="status"
            clearable
            placeholder="全部"
            style="width: 130px"
            @change="load"
          >
            <el-option label="待审批" value="pending" />
            <el-option label="已批准" value="approved" />
            <el-option label="已驳回" value="rejected" />
            <el-option label="已过期" value="expired" />
            <el-option label="已撤回" value="cancelled" />
          </el-select>
        </el-form-item>
        <el-form-item label="对象类型">
          <el-select v-model="resourceType" clearable placeholder="全部" style="width: 140px">
            <el-option
              v-for="item in RESOURCE_PRESETS"
              :key="item.value"
              :label="item.label"
              :value="item.value"
            />
          </el-select>
        </el-form-item>
      </el-form>

      <el-table v-loading="loading" :data="rows" size="small" border>
        <el-table-column prop="approval_id" label="#" width="70" />
        <el-table-column label="对象" min-width="200">
          <template #default="{ row }">
            <div>{{ exportResourceLabel(row.resource_type) }}：{{ row.resource_name || '—' }}</div>
            <div class="inbox__muted">申请人 {{ row.requester }}</div>
          </template>
        </el-table-column>
        <el-table-column label="敏感级别" width="140">
          <template #default="{ row }">
            <el-tag
              :type="requiresApproval(row.sensitive_levels) ? 'warning' : 'info'"
              size="small"
              effect="plain"
            >
              {{ sensitiveLevelsText(row.sensitive_levels) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column label="掩码策略" width="120">
          <template #default="{ row }">{{ maskPolicyLabel(row.mask_policy) }}</template>
        </el-table-column>
        <el-table-column label="状态" width="110">
          <template #default="{ row }">
            <el-tag :type="approvalStatusType(row.status)" size="small" effect="plain">
              {{ approvalStatusLabel(row.status) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column label="时限 / 决策" min-width="200">
          <template #default="{ row }">
            <div class="inbox__muted">{{ expiryText(row) }}</div>
            <div v-if="row.approver" class="inbox__muted">
              审批人 {{ row.approver }}：{{ row.decision_comment || '—' }}
            </div>
          </template>
        </el-table-column>
        <el-table-column label="申请时间" width="170">
          <template #default="{ row }">{{ formatDateTime(row.created_at) }}</template>
        </el-table-column>
        <el-table-column label="操作" width="210" fixed="right">
          <template #default="{ row }">
            <template v-if="actionsOf(row).canApprove">
              <el-button link type="primary" size="small" :icon="Check" @click="approve(row)">
                批准
              </el-button>
              <el-button link type="danger" size="small" :icon="Close" @click="reject(row)">
                驳回
              </el-button>
            </template>
            <el-button
              v-if="actionsOf(row).canCancel"
              link
              size="small"
              :icon="RefreshLeft"
              @click="cancel(row)"
            >
              撤回
            </el-button>
            <el-tooltip
              v-if="row.status === 'approved' && !row.download_ready"
              content="对象存储未接入：产物尚未生成，接入 S3/MinIO 后此处会出现 5 分钟签名下载链接（20 §4.3）"
              placement="top"
            >
              <span class="inbox__muted">产物待生成</span>
            </el-tooltip>
            <el-button v-else-if="actionsOf(row).canDownload" link type="primary" size="small">
              下载
            </el-button>
          </template>
        </el-table-column>
      </el-table>

      <el-empty
        v-if="rows.length === 0 && !loading"
        description="没有符合条件的申请"
        :image-size="70"
      />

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

    <el-dialog v-model="dialog.visible" title="提交导出申请" width="640px">
      <el-form label-width="120px" size="small">
        <el-form-item label="对象类型" required>
          <el-select v-model="form.resourceType" style="width: 100%">
            <el-option
              v-for="item in RESOURCE_PRESETS.filter((preset) => preset.value !== '')"
              :key="item.value"
              :label="item.label"
              :value="item.value"
            />
          </el-select>
        </el-form-item>
        <el-form-item label="对象 ID">
          <el-input-number v-model="form.resourceId" :min="0" />
        </el-form-item>
        <el-form-item label="对象名称">
          <el-input v-model="form.resourceName" placeholder="如 2026Q3 质控结果" />
        </el-form-item>
        <el-form-item label="敏感级别" required>
          <el-select
            v-model="form.levels"
            multiple
            placeholder="声明本次导出涉及的级别"
            style="width: 100%"
          >
            <el-option label="公开" value="public" />
            <el-option label="内部" value="internal" />
            <el-option label="机密（需审批）" value="confidential" />
            <el-option label="绝密（需审批，导出剔除）" value="secret" />
          </el-select>
        </el-form-item>
        <el-form-item label="掩码策略">
          <el-select v-model="form.maskPolicy" style="width: 100%" :disabled="!maskingAvailable">
            <el-option v-if="maskingAvailable" label="不脱敏（明文导出）" value="none" />
            <el-option label="掩码机密" value="mask_confidential" />
            <el-option label="全部掩码" value="mask_all" />
            <el-option label="剔除绝密" value="strip_secret" />
          </el-select>
          <div v-if="!maskingAvailable" class="inbox__muted">
            脱敏功能已关闭：提交时服务端会把掩码策略强制为「不脱敏」。
          </div>
        </el-form-item>
        <el-form-item label="导出范围">
          <el-input v-model="form.scopeText" type="textarea" :rows="5" />
        </el-form-item>
        <el-form-item label="申请原因">
          <el-input v-model="form.reason" placeholder="如 监管报送需要（写入审计）" />
        </el-form-item>
      </el-form>
      <el-alert
        type="info"
        :closable="false"
        show-icon
        title="提交申请不等于获得导出权限：批准后仍需通过对应导出接口并按权限执行（20 §4.2）。"
      />
      <template #footer>
        <el-button size="small" @click="dialog.visible = false">取消</el-button>
        <el-button size="small" type="primary" :loading="dialog.saving" @click="submit"
          >提交申请</el-button
        >
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.inbox__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.inbox__actions {
  display: flex;
  gap: 8px;
}

.inbox__notice {
  margin-bottom: 8px;
}

.inbox__hint {
  margin-left: 10px;
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}

.inbox__filters {
  margin: 8px 0;
}

.inbox__muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}

.inbox__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
