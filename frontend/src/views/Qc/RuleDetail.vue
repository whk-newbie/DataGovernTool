<script setup lang="ts">
/**
 * 规则详情与变更历史（25 §3.4 `/qc/rules/:code`；frontend-design/02 §三、11 §4.3/§4.5）。
 *
 * 三个区块：
 *   1. 当前版本元数据（编码/名称/类型/目标字段/严重度/扣分/状态/发布与废弃信息）；
 *   2. **版本历史**：同一 rule_code 的全部版本（新→旧），点击切换查看该版本的 SQL 模板与配置；
 *   3. **变更历史**：`GET /audit/objects?obj_type=qc_rule&obj_code=`（`audit:view`）→ DiffViewer 渲染
 *      字段级 before/after；包含导入批次号（可反查来源包）。
 *
 * 只读说明：草稿编辑/试跑/发布/废弃属 21 号写路径，页面顶部以提示条说明当前为只读视图。
 */
import { CircleClose, Edit, Promotion, Refresh, RefreshLeft, Stamp, Upload } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  deprecateRule,
  gateReportFromError,
  getRule,
  listObjectChanges,
  listRuleVersionsByCode,
  publishRule,
  saveRuleDraft,
  type ObjectChange,
  RULE_SEVERITIES,
  RULE_TYPES,
  type PublishRuleReport,
  type RuleVersion,
} from '@/api/qcConfig'
import {
  latestRuleChangeRequests,
  withdrawRuleChangeRequest,
  type RuleChangeRequest,
} from '@/api/qcRuleApproval'
import { getPolicies, type Policies } from '@/api/settings'
import DiffViewer from '@/components/DiffViewer.vue'
import StatusTag from '@/components/StatusTag.vue'
import {
  enumLabel,
  RULE_CATEGORY_LABELS,
  RULE_STATUS_LABELS,
  RULE_TYPE_LABELS,
  SEVERITY_LABELS,
} from '@/utils/enums'
import { auditActionLabel } from '@/views/System/audit'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import { hasMeaningfulChange, normalizeDiff } from '@/utils/diff'
import { availableActions, describeGateItem, summarizeGate } from '@/views/Qc/gate'
import {
  canReviewRuleChange,
  canSubmitRuleChange,
  canWithdrawRuleChange,
  ruleChangeStatusLabel,
  ruleChangeStatusType,
} from '@/views/Qc/ruleApproval'
import RuleApprovalSubmitDialog from '@/views/Qc/RuleApprovalSubmitDialog.vue'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

const ruleCode = String(route.params.code ?? '')
const username = computed(() => authStore.user?.username ?? '')
const versions = ref<RuleVersion[]>([])
const selected = ref<RuleVersion | null>(null)
const loading = ref(false)
const activeTab = ref('versions')

/** 变更历史（需 audit:view；无权限时不请求，避免必然 403 的噪音）。 */
const canViewChanges = computed(() => authStore.hasPermission('audit:view'))
const changes = ref<ObjectChange[]>([])
const changeTotal = ref(0)
const changePage = reactive({ page: 1, pageSize: 10 })
const changeLoading = ref(false)

// ---- 写操作（21 §二 状态机 / §三 发布闸口） ----
const canEdit = computed(() => authStore.hasPermission('qc_rule:edit'))
const canPublish = computed(() => authStore.hasPermission('qc_rule:publish'))
const canDeprecate = computed(() => authStore.hasPermission('qc_rule:deprecate'))
const canViewApprovals = computed(() => authStore.hasPermission('qc_rule:view'))

// ---- 规则变更审批（000026；approval.qc_rule_change.required） ----
/** 平台策略快照（读取失败按关闭处理：与后端默认一致，由后端最终兜底拦截）。 */
const policies = ref<Policies | null>(null)
/** 是否开启规则变更审批：开启后隐藏直接发布，改为「提交审批 → 审批通过自动发布」。 */
const approvalRequired = computed(
  () => policies.value?.approval_qc_rule_change_required === true,
)
/** 当前选中版本最新的一条变更申请（没有则为 null）。 */
const latestApproval = ref<RuleChangeRequest | null>(null)
const approvalDialog = reactive({ visible: false })
/** 是否存在待审的变更申请（待审期间禁止编辑草稿，保证审批内容与发布内容一致）。 */
const isPendingApproval = computed(() => latestApproval.value?.status === 'pending')

/** 是否显示「提交审批」：已开启策略 + 草稿 + qc_rule:edit + 当前没有待审申请。 */
const canSubmitApproval = computed(() =>
  canSubmitRuleChange({
    approvalRequired: approvalRequired.value,
    ruleStatus: selected.value?.status,
    hasEditPermission: canEdit.value,
    latest: latestApproval.value,
  }),
)
/** 提交人可撤回自己的待审申请。 */
const canWithdrawApproval = computed(() =>
  canWithdrawRuleChange(latestApproval.value, username.value, canEdit.value),
)
/** 具备 qc_rule:publish 且非提交人可审批（职责分离在页面与后端双重约束）。 */
const canReviewApproval = computed(() =>
  canReviewRuleChange(latestApproval.value, username.value, canPublish.value),
)

/** 读取平台策略（规则变更审批是否开启）。 */
async function loadPolicies(): Promise<void> {
  try {
    policies.value = await getPolicies()
  } catch {
    policies.value = null
  }
}

/** 读取当前选中版本的最新申请状态。 */
async function loadLatestApproval(): Promise<void> {
  const version = selected.value
  if (!approvalRequired.value || !version) {
    latestApproval.value = null
    return
  }
  try {
    const result = await latestRuleChangeRequests([version.rule_version_id])
    latestApproval.value = (result.items ?? [])[0] ?? null
  } catch {
    latestApproval.value = null
  }
}

/** 打开发起审批对话框。 */
function openSubmitApproval(): void {
  approvalDialog.visible = true
}

/** 提交成功后刷新最新申请状态与变更历史。 */
async function onApprovalSubmitted(request: RuleChangeRequest): Promise<void> {
  latestApproval.value = request
  await loadChanges()
}

/** 撤回自己的待审申请。 */
async function withdrawApproval(): Promise<void> {
  const request = latestApproval.value
  if (!request) {
    return
  }
  try {
    await ElMessageBox.confirm(
      `撤回申请 #${request.request_id}？撤回后规则保持草稿，可修改后重新提交审批。`,
      '撤回规则变更申请',
      { type: 'warning' },
    )
  } catch {
    return
  }
  try {
    latestApproval.value = await withdrawRuleChangeRequest(request.request_id)
    ElMessage.success('已撤回')
    await loadChanges()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 跳转规则变更审批页（按当前规则编码预筛；审批人可直接在审批页通过/驳回）。 */
function goRuleApprovals(): void {
  void router.push({ path: '/qc/rule-approvals', query: { keyword: ruleCode } })
}

/** 当前版本允许的动作（与后端状态机一致）。 */
const actions = computed(() => availableActions(selected.value?.status ?? ''))

const editDialog = reactive({
  visible: false,
  submitting: false,
  form: {
    ruleName: '',
    ruleType: 'custom_sql',
    targetFieldCode: '',
    severity: 'error',
    category: '',
    scoreDeduction: 0,
    remediationStrategy: '',
    errorMessageTemplate: '',
    sqlTemplate: '',
  },
})

const publishDialog = reactive({
  visible: false,
  submitting: false,
  reason: '',
  report: null as PublishRuleReport | null,
  errorMessage: '',
})

const deprecateDialog = reactive({ visible: false, submitting: false, reason: '' })

/** 打开编辑对话框（以当前版本内容预填；SQL 从 rule_config.sql_template 取）。 */
function openEdit(): void {
  const version = selected.value
  if (!version) {
    return
  }
  if (isPendingApproval.value) {
    ElMessage.warning('该规则存在待审的变更申请：待审期间不可编辑，请先撤回申请后再修改')
    return
  }
  const config = (version.rule_config ?? {}) as Record<string, unknown>
  editDialog.form = {
    ruleName: version.rule_name,
    ruleType: version.rule_type,
    targetFieldCode: version.target_field_code ?? '',
    severity: version.severity,
    category: version.category ?? '',
    scoreDeduction: version.score_deduction,
    remediationStrategy: version.remediation_strategy ?? '',
    errorMessageTemplate: version.error_message_template ?? '',
    sqlTemplate: String(config.sql_template ?? version.sql_template ?? ''),
  }
  editDialog.visible = true
}

/** 保存草稿：仅 draft 可编辑（后端会再次校验）。 */
async function submitEdit(): Promise<void> {
  const version = selected.value
  if (!version) {
    return
  }
  if (!editDialog.form.ruleName.trim()) {
    ElMessage.warning('规则名必填')
    return
  }
  editDialog.submitting = true
  try {
    const updated = await saveRuleDraft(version.rule_version_id, {
      rule_name: editDialog.form.ruleName.trim(),
      rule_type: editDialog.form.ruleType,
      target_field_code: editDialog.form.targetFieldCode || undefined,
      severity: editDialog.form.severity,
      category: editDialog.form.category || undefined,
      score_deduction: editDialog.form.scoreDeduction,
      remediation_strategy: editDialog.form.remediationStrategy || undefined,
      error_message_template: editDialog.form.errorMessageTemplate || undefined,
      rule_config: { ...(version.rule_config ?? {}), sql_template: editDialog.form.sqlTemplate },
    })
    selected.value = updated
    await loadVersions()
    await loadChanges()
    ElMessage.success('草稿已保存')
    editDialog.visible = false
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    editDialog.submitting = false
  }
}

/** 打开发布对话框（清空上次闸口结果）。 */
function openPublish(): void {
  publishDialog.reason = ''
  publishDialog.report = null
  publishDialog.errorMessage = ''
  publishDialog.visible = true
}

/** 提交发布：闸口未通过时后端返回 409 + details（逐项明细）。 */
async function submitPublish(): Promise<void> {
  const version = selected.value
  if (!version) {
    return
  }
  publishDialog.submitting = true
  publishDialog.errorMessage = ''
  try {
    publishDialog.report = await publishRule(version.rule_version_id, publishDialog.reason)
    ElMessage.success('发布成功')
    await refreshAfterWrite()
  } catch (error) {
    const apiError = error as ApiError
    // 策略已开启（页面策略快照可能过期）：后端明确拒绝直接发布，改为引导提交审批。
    if (apiError.code === 'QC_RULE_APPROVAL_REQUIRED') {
      ElMessage.warning(apiError.message)
      publishDialog.visible = false
      await loadPolicies()
      await loadLatestApproval()
      return
    }
    const report = gateReportFromError(apiError.details)
    publishDialog.report = report
    publishDialog.errorMessage = report ? '' : apiError.message
    if (report) {
      ElMessage.warning('发布闸口未通过，请查看失败项')
    } else {
      ElMessage.error(apiError.message)
    }
  } finally {
    publishDialog.submitting = false
  }
}

/** 打开废弃对话框。 */
function openDeprecate(): void {
  deprecateDialog.reason = ''
  deprecateDialog.visible = true
}

/** 提交废弃（原因必填）。 */
async function submitDeprecate(): Promise<void> {
  const version = selected.value
  if (!version) {
    return
  }
  if (!deprecateDialog.reason.trim()) {
    ElMessage.warning('废弃原因必填')
    return
  }
  deprecateDialog.submitting = true
  try {
    await deprecateRule(version.rule_version_id, deprecateDialog.reason.trim())
    ElMessage.success('已废弃')
    deprecateDialog.visible = false
    await refreshAfterWrite()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    deprecateDialog.submitting = false
  }
}

/** 写操作后刷新版本与变更历史（保证时间线立刻反映刚发生的动作）。 */
async function refreshAfterWrite(): Promise<void> {
  const currentID = selected.value?.rule_version_id
  await loadVersions()
  if (currentID) {
    const same = versions.value.find((item) => item.rule_version_id === currentID)
    selected.value = same ? await getRule(currentID) : selected.value
  }
  await loadLatestApproval()
  changes.value = []
  await loadChanges()
}

/** 闸口汇总（用于对话框内结论条）。 */
const gateSummary = computed(() => summarizeGate(publishDialog.report))
const describeItem = describeGateItem

/** 加载版本历史。 */
async function loadVersions(): Promise<void> {
  loading.value = true
  try {
    const result = await listRuleVersionsByCode(ruleCode)
    versions.value = result.items ?? []
    // 默认选中最新版本（后端按 id 倒序返回）。
    selected.value = versions.value[0] ?? null
    if (selected.value) {
      const detail = await getRule(selected.value.rule_version_id)
      selected.value = detail
    }
    await loadLatestApproval()
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 切换查看某版本。 */
async function selectVersion(version: RuleVersion): Promise<void> {
  try {
    selected.value = await getRule(version.rule_version_id)
    await loadLatestApproval()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 加载变更历史。 */
async function loadChanges(): Promise<void> {
  if (!canViewChanges.value) {
    return
  }
  changeLoading.value = true
  try {
    const result = await listObjectChanges({
      obj_type: 'qc_rule',
      obj_code: ruleCode,
      page: changePage.page,
      page_size: changePage.pageSize,
    })
    changes.value = result.items ?? []
    changeTotal.value = result.total ?? 0
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    changeLoading.value = false
  }
}

/** Tab 切换：首次进入变更历史时按需加载。 */
function onTabChange(name: string): void {
  if (name === 'changes' && changes.value.length === 0) {
    void loadChanges()
  }
}

onMounted(async () => {
  await loadPolicies()
  await loadVersions()
  if (canViewChanges.value) {
    void loadChanges()
  }
})
</script>

<template>
  <div v-loading="loading" class="rule-detail">
    <el-page-header :content="`规则 ${ruleCode}`" @back="router.push('/qc/rules')" />

    <el-alert
      type="info"
      :closable="false"
      show-icon
      class="rule-detail__notice"
      title="写路径已接线：草稿编辑（qc_rule:edit）→ 发布闸口（qc_rule:publish）→ 废弃（qc_rule:deprecate）；
每个动作都会写入变更历史。未实现：克隆新草稿、重新启用、沙盒试跑。"
    />
    <el-alert
      v-if="approvalRequired"
      type="warning"
      :closable="false"
      show-icon
      class="rule-detail__notice"
      title="当前策略：质控规则变更需审批——草稿不能直接发布；请先提交变更申请，由具备 qc_rule:publish 权限的其他用户审批通过后自动发布（提交人不能审批自己的申请）。"
    />

    <el-card v-if="selected" shadow="never" class="rule-detail__card">
      <template #header>
        <div class="rule-detail__header">
          <span
            >版本 {{ selected.version }}（{{
              enumLabel(RULE_STATUS_LABELS, selected.status)
            }}）</span
          >
          <div class="rule-detail__actions">
            <el-button
              v-if="canEdit && actions.canEdit"
              size="small"
              type="primary"
              :icon="Edit"
              :disabled="isPendingApproval"
              @click="openEdit"
          >
             编辑草稿
            </el-button>
            <el-button
              v-if="canSubmitApproval"
              size="small"
              type="primary"
              :icon="Upload"
              @click="openSubmitApproval"
            >
              提交审批
            </el-button>
            <el-button
              v-if="canWithdrawApproval"
              size="small"
              :icon="RefreshLeft"
              @click="withdrawApproval"
            >
              撤回申请
            </el-button>
            <el-button
              v-if="canReviewApproval"
              size="small"
              type="success"
              :icon="Stamp"
              @click="goRuleApprovals"
            >
              去审批
            </el-button>
            <el-button
              v-if="approvalRequired && canViewApprovals && !canReviewApproval"
              size="small"
              :icon="Stamp"
              @click="goRuleApprovals"
            >
              规则变更审批
            </el-button>
            <el-button
              v-if="canPublish && actions.canPublish && !approvalRequired"
              size="small"
              type="success"
              :icon="Promotion"
              @click="openPublish"
            >
              发布
            </el-button>
            <el-button
              v-if="canDeprecate && actions.canDeprecate"
              size="small"
              type="danger"
              :icon="CircleClose"
              @click="openDeprecate"
            >
              废弃
            </el-button>
            <el-button size="small" :icon="Refresh" @click="loadVersions">刷新</el-button>
          </div>
        </div>
      </template>

      <el-descriptions :column="3" border size="small">
        <el-descriptions-item label="规则编码">{{ selected.rule_code }}</el-descriptions-item>
        <el-descriptions-item label="规则名">{{ selected.rule_name }}</el-descriptions-item>
        <el-descriptions-item label="状态"
          ><StatusTag :status="selected.status"
        /></el-descriptions-item>
        <el-descriptions-item v-if="approvalRequired" label="审批状态">
          <template v-if="latestApproval">
            <el-tag
              :type="ruleChangeStatusType(latestApproval.status)"
              size="small"
              effect="plain"
            >
              {{ ruleChangeStatusLabel(latestApproval.status) }}
            </el-tag>
            <span class="rule-detail__change-meta">
              申请人 {{ latestApproval.submitted_by }}
              <template v-if="latestApproval.reviewed_by">
                · 审批人 {{ latestApproval.reviewed_by }}
                <template v-if="latestApproval.review_comment">
                  （{{ latestApproval.review_comment }}）
                </template>
              </template>
            </span>
            <div v-if="isPendingApproval" class="rule-detail__pending-hint">
              待审期间不可编辑/删除该草稿；如需修改请先撤回申请（或由审批人驳回后重新提交审批）。
            </div>
          </template>
          <el-tag v-else type="info" size="small" effect="plain">未提交</el-tag>
        </el-descriptions-item>
        <el-descriptions-item label="类型">{{
          enumLabel(RULE_TYPE_LABELS, selected.rule_type)
        }}</el-descriptions-item>
        <el-descriptions-item label="目标字段">{{
          selected.target_field_code || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="严重度">{{
          enumLabel(SEVERITY_LABELS, selected.severity)
        }}</el-descriptions-item>
        <el-descriptions-item label="类别">{{
          enumLabel(RULE_CATEGORY_LABELS, selected.category)
        }}</el-descriptions-item>
        <el-descriptions-item label="扣分">{{ selected.score_deduction }}</el-descriptions-item>
        <el-descriptions-item label="补救策略">{{
          selected.remediation_strategy || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="错误提示">{{
          selected.error_message_template || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="发布"
          >{{ formatDateTime(selected.published_at) }}
          {{ selected.published_by }}</el-descriptions-item
        >
        <el-descriptions-item label="废弃"
          >{{ formatDateTime(selected.deprecated_at) }}
          {{ selected.deprecated_by }}</el-descriptions-item
        >
        <el-descriptions-item label="需复核">
          <el-tag :type="selected.needs_verify ? 'warning' : 'success'" size="small" effect="plain">
            {{ selected.needs_verify ? '待复核' : '无' }}
          </el-tag>
        </el-descriptions-item>
        <el-descriptions-item label="更新时间">{{
          formatDateTime(selected.updated_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="更新人">{{ selected.updated_by || '-' }}</el-descriptions-item>
      </el-descriptions>

      <div v-if="selected.sql_template" class="rule-detail__sql">
        <div class="rule-detail__sql-title">SQL 模板（宏文本，编译见 05 号）</div>
        <pre class="rule-detail__sql-body">{{ selected.sql_template }}</pre>
      </div>
    </el-card>

    <el-card shadow="never" class="rule-detail__card">
      <el-tabs v-model="activeTab" @tab-change="onTabChange">
        <el-tab-pane label="版本历史" name="versions">
          <el-table
            :data="versions"
            size="small"
            stripe
            highlight-current-row
            @row-click="selectVersion"
          >
            <el-table-column prop="version" label="版本" width="100" />
            <el-table-column label="状态" width="110">
              <template #default="{ row }"><StatusTag :status="row.status" /></template>
            </el-table-column>
            <el-table-column label="严重度" width="100">
              <template #default="{ row }">{{ enumLabel(SEVERITY_LABELS, row.severity) }}</template>
            </el-table-column>
            <el-table-column prop="score_deduction" label="扣分" width="80" />
            <el-table-column label="发布时间" width="180">
              <template #default="{ row }">{{ formatDateTime(row.published_at) }}</template>
            </el-table-column>
            <el-table-column label="创建时间" width="180">
              <template #default="{ row }">{{ formatDateTime(row.created_at) }}</template>
            </el-table-column>
            <el-table-column prop="updated_by" label="更新人" width="130" />
            <el-table-column label="操作" width="90">
              <template #default="{ row }">
                <el-button link type="primary" size="small" @click.stop="selectVersion(row)"
                  >查看</el-button
                >
              </template>
            </el-table-column>
          </el-table>
        </el-tab-pane>

        <el-tab-pane v-if="canViewChanges" label="变更历史" name="changes">
          <div v-loading="changeLoading" class="rule-detail__changes">
            <el-empty
              v-if="changes.length === 0"
              description="暂无变更记录（导入/发布后产生）"
              :image-size="60"
            />
            <el-timeline v-else>
              <el-timeline-item
                v-for="change in changes"
                :key="change.id"
                :timestamp="formatDateTime(change.created_at)"
                placement="top"
                :type="change.action.includes('publish') ? 'success' : 'primary'"
              >
                <div class="rule-detail__change-head">
                  <el-tag size="small" effect="plain">{{ auditActionLabel(change.action) }}</el-tag>
                  <span class="rule-detail__change-meta">
                    {{ change.username || 'system' }} · 版本 {{ change.obj_version || '-' }}
                    <template v-if="change.import_batch_id">
                      · 导入批次 {{ change.import_batch_id }}</template
                    >
                    <template v-if="change.source"> · 来源 {{ change.source }}</template>
                  </span>
                  <el-tag
                    v-if="change.diff && hasMeaningfulChange(normalizeDiff(change.diff))"
                    type="warning"
                    size="small"
                    effect="plain"
                  >
                    字段变更
                  </el-tag>
                </div>
                <p v-if="change.change_reason" class="rule-detail__change-reason">
                  {{ change.change_reason }}
                </p>
                <DiffViewer :diff="change.diff" />
              </el-timeline-item>
            </el-timeline>

            <el-pagination
              v-if="changeTotal > changePage.pageSize"
              v-model:current-page="changePage.page"
              :page-size="changePage.pageSize"
              :total="changeTotal"
              layout="total, prev, pager, next"
              class="rule-detail__pager"
              @current-change="loadChanges"
            />
          </div>
        </el-tab-pane>
        <el-tab-pane v-else label="变更历史（无权限）" name="changes-denied" disabled>
          <el-empty description="需要 audit:view 权限才能查看对象变更历史" :image-size="60" />
        </el-tab-pane>
      </el-tabs>
    </el-card>
    <el-dialog v-model="editDialog.visible" title="编辑草稿" width="720px">
      <el-form label-width="120px">
        <el-form-item label="规则名">
          <el-input v-model="editDialog.form.ruleName" placeholder="规则名" />
        </el-form-item>
        <el-form-item label="规则类型">
          <el-select v-model="editDialog.form.ruleType" style="width: 200px">
            <el-option
              v-for="type in RULE_TYPES"
              :key="type"
              :label="enumLabel(RULE_TYPE_LABELS, type)"
              :value="type"
            />
          </el-select>
        </el-form-item>
        <el-form-item label="目标字段">
          <el-input
            v-model="editDialog.form.targetFieldCode"
            placeholder="如 姓名（person_name）"
          />
        </el-form-item>
        <el-form-item label="严重度">
          <el-select v-model="editDialog.form.severity" style="width: 160px">
            <el-option
              v-for="severity in RULE_SEVERITIES"
              :key="severity"
              :label="enumLabel(SEVERITY_LABELS, severity)"
              :value="severity"
            />
          </el-select>
        </el-form-item>
        <el-form-item label="类别">
          <el-input v-model="editDialog.form.category" placeholder="如 完整性（completeness）" />
        </el-form-item>
        <el-form-item label="扣分">
          <el-input-number
            v-model="editDialog.form.scoreDeduction"
            :min="0"
            :step="0.5"
            controls-position="right"
          />
        </el-form-item>
        <el-form-item label="补救策略">
          <el-input
            v-model="editDialog.form.remediationStrategy"
            placeholder="如 生成候选值（fill_candidate）"
          />
        </el-form-item>
        <el-form-item label="错误提示">
          <el-input v-model="editDialog.form.errorMessageTemplate" placeholder="姓名为空" />
        </el-form-item>
        <el-form-item label="SQL 模板">
          <el-input
            v-model="editDialog.form.sqlTemplate"
            type="textarea"
            :rows="6"
            placeholder="SELECT id AS record_id FROM {{asset:archive}} WHERE ..."
          />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="editDialog.visible = false">取消</el-button>
        <el-button type="primary" :loading="editDialog.submitting" @click="submitEdit"
          >保存草稿</el-button
        >
      </template>
    </el-dialog>

    <RuleApprovalSubmitDialog
      v-model="approvalDialog.visible"
      :rule="selected"
      @submitted="onApprovalSubmitted"
    />

    <el-dialog v-model="publishDialog.visible" title="发布规则版本" width="640px">
      <el-alert
        v-if="publishDialog.errorMessage"
        type="error"
        :closable="false"
        show-icon
        :title="publishDialog.errorMessage"
        class="rule-detail__notice"
      />
      <el-form label-width="90px">
        <el-form-item label="发布说明">
          <el-input
            v-model="publishDialog.reason"
            placeholder="可选：本次发布的原因（写入变更历史）"
          />
        </el-form-item>
      </el-form>

      <template v-if="publishDialog.report">
        <el-alert
          :type="gateSummary.passed ? 'success' : 'warning'"
          :closable="false"
          show-icon
          :title="gateSummary.passed ? '发布闸口通过' : '发布闸口未通过（版本状态保持不变）'"
          class="rule-detail__notice"
        />
        <el-table :data="publishDialog.report.items" size="small" border>
          <el-table-column label="检查项" min-width="230">
            <template #default="{ row }">{{ describeItem(row) }}</template>
          </el-table-column>
          <el-table-column label="结论" width="100">
            <template #default="{ row }">
              <el-tag v-if="row.skipped" type="info" size="small" effect="plain">跳过</el-tag>
              <el-tag v-else :type="row.passed ? 'success' : 'danger'" size="small" effect="plain">
                {{ row.passed ? '通过' : '未通过' }}
              </el-tag>
            </template>
          </el-table-column>
        </el-table>
      </template>

      <template #footer>
        <el-button @click="publishDialog.visible = false">关闭</el-button>
        <el-button type="success" :loading="publishDialog.submitting" @click="submitPublish"
          >执行发布</el-button
        >
      </template>
    </el-dialog>

    <el-dialog v-model="deprecateDialog.visible" title="废弃规则版本" width="560px">
      <el-alert
        type="warning"
        :closable="false"
        show-icon
        title="废弃后该版本不再参与新的 QC 运行，存量运行结果照旧"
        class="rule-detail__notice"
      />
      <el-form label-width="90px">
        <el-form-item label="废弃原因">
          <el-input
            v-model="deprecateDialog.reason"
            type="textarea"
            :rows="3"
            placeholder="必填：写入变更历史"
          />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="deprecateDialog.visible = false">取消</el-button>
        <el-button type="danger" :loading="deprecateDialog.submitting" @click="submitDeprecate"
          >确认废弃</el-button
        >
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.rule-detail__notice {
  margin: 12px 0;
}

.rule-detail__card {
  margin-top: 16px;
}

.rule-detail__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.rule-detail__sql {
  margin-top: 16px;
}

.rule-detail__sql-title {
  margin-bottom: 6px;
  color: var(--el-text-color-secondary);
  font-size: 13px;
}

.rule-detail__sql-body {
  margin: 0;
  padding: 12px;
  background: var(--el-fill-color-light);
  border-radius: 4px;
  max-height: 240px;
  overflow: auto;
  font-size: 12px;
}

.rule-detail__changes {
  min-height: 120px;
}

.rule-detail__change-head {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 6px;
}

.rule-detail__change-meta {
  color: var(--el-text-color-secondary);
  font-size: 12px;
}

.rule-detail__change-reason {
  margin: 0 0 8px;
  font-size: 13px;
}

.rule-detail__pending-hint {
  margin-top: 4px;
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}

.rule-detail__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.rule-detail__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
