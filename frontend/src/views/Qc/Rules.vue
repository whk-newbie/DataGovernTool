<script setup lang="ts">
/**
 * 规则列表（25 §3.4 `/qc/rules`；frontend-design/02 §二）。
 *
 * 可新增/可编辑（21 §二；参考实现 RPA_web_manage_template/qc_rules 经验）：
 *   - 「新建规则」：编号可留空（服务端生成 R0001），规则类型用业务叫法（required/regex/range/…），
 *     服务端归一化为规范类型；
 *   - 草稿可编辑/删除；已发布版本不可改（需发布新版本）；
 *   - 其余为检索与状态统计，点击进入规则详情（版本历史 + 变更历史）。
 */
import { Delete, Edit, Plus, Refresh, RefreshLeft, Search, Stamp, Upload } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  createRule,
  setRuleEnabled,
  deleteRule,
  listRules,
  RULE_SEVERITIES,
  RULE_STATUSES,
  RULE_TYPES,
  RULE_TYPE_OPTIONS,
  updateRule,
  type RuleVersion,
  type SaveRuleInput,
  ruleParamKind,
  CANONICAL_TO_BUSINESS,
  type RuleParamKind,
} from '@/api/qcConfig'
import {
  latestRuleChangeRequests,
  withdrawRuleChangeRequest,
  type RuleChangeRequest,
} from '@/api/qcRuleApproval'
import { getPolicies, type Policies } from '@/api/settings'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, RULE_STATUS_LABELS, RULE_TYPE_LABELS, SEVERITY_LABELS } from '@/utils/enums'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  loadAssetOptions,
  loadFieldOptions,
  loadGroupOptions,
  loadTemplateOptions,
  type Option,
} from '@/views/Qc/parentOptions'
import ListPagination from '@/components/ListPagination.vue'
import { usePagination } from '@/composables/usePagination'
import { useAuthStore } from '@/stores/auth'
import {
  canSubmitRuleChange,
  canWithdrawRuleChange,
  isPendingStatus,
  latestByVersion,
  ruleChangeStatusLabel,
  ruleChangeStatusType,
} from '@/views/Qc/ruleApproval'
import RuleApprovalSubmitDialog from '@/views/Qc/RuleApprovalSubmitDialog.vue'

const router = useRouter()
const route = useRoute()

/**
 * 嵌入式用法（业务方 2026-10-02：模板页「+ 规则」应就地弹窗，不跳页）。
 *
 * 设计取舍：不把规则表单再抄一份到模板页，而是让模板页把这个页面当**组件**放进对话框，
 * 传入锁定的模板（并可指定规则组）。这样规则表单/参数/校验**始终只有一份实现**。
 * embedded 为 true 时本页不渲染列表与工具栏，只负责弹出新建对话框。
 */
const embeddedProps = defineProps<{
  /** 嵌入式：锁定的归属模板。 */
  embeddedTemplateId?: number
  /** 嵌入式：锁定的归属规则组（可选）。 */
  embeddedRuleGroupId?: number
}>()
const embedded = computed(
  () =>
    Number(embeddedProps.embeddedTemplateId ?? 0) > 0 ||
    Number(embeddedProps.embeddedRuleGroupId ?? 0) > 0,
)

/**
 * 模板/规则组上下文（`/qc/rules?template_version_id=X&rule_group_version_id=Y`）：
 * 从模板页点"新增规则"进来时，父级链自动填好并锁定——严格父子模型下，
 * 让用户重新选一遍父级既啰嗦又容易选错。
 */
const contextTemplateId = computed(() =>
  embedded
    ? Number(embeddedProps.embeddedTemplateId ?? 0)
    : Number(route.query.template_version_id ?? 0),
)
const contextGroupId = computed(() =>
  embedded
    ? Number(embeddedProps.embeddedRuleGroupId ?? 0)
    : Number(route.query.rule_group_version_id ?? 0),
)
const authStore = useAuthStore()
const username = computed(() => authStore.user?.username ?? '')
/** 写权限（19 §二）：无权限时按钮置灰，避免点了才报错。 */
const canCreate = computed(() => authStore.hasPermission('qc_rule:create'))
const canEdit = computed(() => authStore.hasPermission('qc_rule:edit'))
const canPublish = computed(() => authStore.hasPermission('qc_rule:publish'))

// ---- 规则变更审批（000026；approval.qc_rule_change.required） ----
/** 平台策略快照（读取失败按关闭处理，由后端最终兜底拦截直接发布）。 */
const policies = ref<Policies | null>(null)
const approvalRequired = computed(
  () => policies.value?.approval_qc_rule_change_required === true,
)
/** 当前页规则版本的最新申请状态索引（规则版本 id → 最新申请）。 */
const approvalByVersion = ref<Record<number, RuleChangeRequest>>({})
const approvalDialog = reactive({ visible: false, rule: null as RuleVersion | null })

const rules = ref<RuleVersion[]>([])
const total = ref(0)
/** 是否处于筛选状态（决定空态文案：无数据 vs 筛选无结果）。 */
const hasFilter = computed(() =>
  Boolean(filters.status || filters.severity || filters.ruleType || filters.keyword),
)

/** 重置：清空筛选并回到第 1 页。 */
function resetFilters(): void {
  filters.status = ''
  filters.severity = ''
  filters.ruleType = ''
  filters.category = ''
  filters.keyword = ''
  filters.enabled = ''
  filters.ruleGroupVersionId = 0
  filters.targetAssetCode = ''
  pager.resetToFirstPage()
  void load()
}
const stats = ref<Record<string, number>>({})
const loading = ref(false)
// 分页状态统一由 usePagination 管理（默认 20、记忆、越界钳制）；筛选变化时回第 1 页。
const pager = usePagination('qc-rules')
const filters = reactive({
  status: '',
  severity: '',
  ruleType: '',
  category: '',
  keyword: '',
  /** 启用状态：''=不限 / 'true'=仅启用 / 'false'=仅停用（000019）。 */
  enabled: '',
  /** 所属规则组（0=不限）。 */
  ruleGroupVersionId: 0,
  /** 目标资产（空=不限）。 */
  targetAssetCode: '',
})

/** 筛选用的规则组下拉（进入页面时加载；严格父子下规则只属于一个组）。 */
const filterGroupOptions = ref<Option[]>([])
/** 筛选用的资产下拉。 */
const filterAssetOptions = ref<Option[]>([])

/** 加载规则列表。 */
async function load(resetPage = false): Promise<void> {
  if (resetPage) {
    pager.resetToFirstPage()
  }
  loading.value = true
  try {
    const result = await listRules({
      status: filters.status || undefined,
      severity: filters.severity || undefined,
      rule_type: filters.ruleType || undefined,
      keyword: filters.keyword || undefined,
      page: pager.page.value,
      page_size: pager.pageSize.value,
    })
    rules.value = result.items ?? []
    total.value = result.total ?? 0
    pager.setTotal(total.value)
    stats.value = result.status_stats ?? {}
    await loadApprovals()
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 读取平台策略（规则变更审批是否开启；失败按关闭处理，由后端兜底拦截）。 */
async function loadPolicies(): Promise<void> {
  try {
    policies.value = await getPolicies()
  } catch {
    policies.value = null
  }
}

/** 读取当前页各规则版本的最新申请状态（开启审批策略时才请求）。 */
async function loadApprovals(): Promise<void> {
  if (!approvalRequired.value) {
    approvalByVersion.value = {}
    return
  }
  const ids = rules.value.map((item) => item.rule_version_id)
  if (ids.length === 0) {
    approvalByVersion.value = {}
    return
  }
  try {
    const result = await latestRuleChangeRequests(ids)
    approvalByVersion.value = latestByVersion(result.items ?? [])
  } catch {
    approvalByVersion.value = {}
  }
}

/** 某条规则版本的最新申请（没有则 null）。 */
function approvalOf(row: RuleVersion): RuleChangeRequest | null {
  return approvalByVersion.value[row.rule_version_id] ?? null
}

/** 是否可提交审批（策略开启 + 草稿 + qc_rule:edit + 无待审申请）。 */
function canSubmitFor(row: RuleVersion): boolean {
  return canSubmitRuleChange({
    approvalRequired: approvalRequired.value,
    ruleStatus: row.status,
    hasEditPermission: canEdit.value,
    latest: approvalOf(row),
  })
}

/** 是否可撤回（本人提交的待审申请 + qc_rule:edit）。 */
function canWithdrawFor(row: RuleVersion): boolean {
  return canWithdrawRuleChange(approvalOf(row), username.value, canEdit.value)
}

/** 是否有待审的变更申请（待审期间禁止编辑/删除草稿，保证审批内容与发布内容一致）。 */
function isPendingApproval(row: RuleVersion): boolean {
  return isPendingStatus(approvalOf(row)?.status)
}

/** 打开「提交审批」对话框。 */
function openSubmitApproval(row: RuleVersion): void {
  approvalDialog.rule = row
  approvalDialog.visible = true
}

/** 提交成功后回写最新申请状态并刷新列表。 */
async function onApprovalSubmitted(request: RuleChangeRequest): Promise<void> {
  approvalByVersion.value = { ...approvalByVersion.value, [request.rule_version_id]: request }
  await load()
}

/** 撤回自己的待审申请。 */
async function withdrawApproval(row: RuleVersion): Promise<void> {
  const request = approvalOf(row)
  if (!request) {
    return
  }
  try {
    await ElMessageBox.confirm(
      `撤回申请 #${request.request_id}（${row.rule_code}）？撤回后规则保持草稿，可修改后重新提交审批。`,
      '撤回规则变更申请',
      { type: 'warning' },
    )
  } catch {
    return
  }
  try {
    await withdrawRuleChangeRequest(request.request_id)
    ElMessage.success('已撤回')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 跳转规则变更审批页（按规则编码预筛；审批人可在审批页通过/驳回）。 */
function openApprovals(keyword = ''): void {
  void router.push({ path: '/qc/rule-approvals', query: keyword ? { keyword } : {} })
}

/** 新建/编辑对话框（editingID>0 表示编辑草稿）。 */
const dialog = reactive({ visible: false, saving: false, editingID: 0 })
const form = reactive({
  ruleCode: '',
  ruleName: '',
  ruleType: 'required',
  ruleGroupVersionId: 0,
  targetAssetCode: '',
  targetFieldCode: '',
  errorMessageTemplate: '',
  severity: 'error',
  category: '',
  scoreDeduction: 0,
  // ---- 结构化参数（按类型渲染，替换原先的 JSON 文本框，对齐参考实现的按类型表单）----
  paramValue: '',
  paramMin: '',
  paramMax: '',
  paramAllowEmpty: false,
  paramNegate: false,
  paramPattern: '',
  paramListText: '',
  paramSql: '',
  // ---- 前提条件（guard，可选）：满足条件才校验目标字段（不满足的行不参与判定）----
  guardEnabled: false,
  guardField: '',
  guardOperator: 'is_not_empty',
  guardValuesText: '',
})

/** 当前类型需要哪些参数控件。 */
const paramKind = computed<RuleParamKind>(() => ruleParamKind(form.ruleType))

/** 父级下拉（模板 → 规则组 → 资产 → 字段）。 */
const templateOptions = ref<Option[]>([])
const assetOptions = ref<Option[]>([])
const fieldOptions = ref<Option[]>([])
const groupOptions = ref<Option[]>([])
const selectedTemplateId = ref(0)

/** 载入模板与资产下拉。 */
/** 载入筛选行用的下拉（规则组 / 资产）。 */
async function loadFilterOptions(): Promise<void> {
  if (filterGroupOptions.value.length > 0) {
    return
  }
  try {
    const [groups, assets] = await Promise.all([loadGroupOptions(), loadAssetOptions()])
    filterGroupOptions.value = groups
    filterAssetOptions.value = assets
  } catch {
    filterGroupOptions.value = []
    filterAssetOptions.value = []
  }
}

async function loadParentOptions(): Promise<void> {
  if (templateOptions.value.length > 0) {
    return
  }
  try {
    const [templates, assets] = await Promise.all([loadTemplateOptions(), loadAssetOptions()])
    templateOptions.value = templates
    assetOptions.value = assets
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 选择模板 → 加载其下规则组（严格父子：规则必须挂在本模板的某组下）。 */
async function onTemplateChange(templateId: number): Promise<void> {
  form.ruleGroupVersionId = 0
  try {
    groupOptions.value = templateId ? await loadGroupOptions(templateId) : []
  } catch {
    groupOptions.value = []
  }
}

/** 选择资产 → 加载该资产已发布契约的字段。 */
async function onAssetChange(assetCode: string): Promise<void> {
  form.targetFieldCode = ''
  try {
    fieldOptions.value = assetCode ? await loadFieldOptions(assetCode) : []
  } catch {
    fieldOptions.value = []
  }
}

/** 按类型组装结构化参数（后端负责翻译成规范 rule_config）。 */
function buildParams(): Record<string, unknown> {
  const params = buildBaseParams()
  if (form.guardEnabled && form.guardField) {
    params.guard = {
      field: form.guardField,
      operator: form.guardOperator,
      values: form.guardValuesText
        .split('\n')
        .map((item) => item.trim())
        .filter((item) => item !== ''),
    }
  }
  return params
}

/** 按规则类型组装基础参数（不含 guard）。 */
function buildBaseParams(): Record<string, unknown> {
  const lines = form.paramListText
    .split('\n')
    .map((item) => item.trim())
    .filter((item) => item !== '')
  switch (paramKind.value) {
    case 'value':
      return { value: form.paramValue.trim() }
    case 'range':
      return {
        min: form.paramMin.trim(),
        max: form.paramMax.trim(),
        allow_empty: form.paramAllowEmpty,
      }
    case 'pattern':
      return {
        pattern: form.paramPattern.trim(),
        allow_empty: form.paramAllowEmpty,
        negate: form.paramNegate,
      }
    case 'list':
      return form.ruleType === 'not_in' ? { forbidden_values: lines } : { allowed_values: lines }
    case 'sql':
      return { sql: form.paramSql }
    default:
      return {}
  }
}

/** 打开新建对话框（默认值贴近常用场景）。 */
async function openCreate(): Promise<void> {
  await loadParentOptions()
  fieldOptions.value = []
  groupOptions.value = []
  selectedTemplateId.value = contextTemplateId.value
  if (contextTemplateId.value) {
    groupOptions.value = await loadGroupOptions(contextTemplateId.value).catch(() => [])
  }
  Object.assign(form, {
    ruleCode: '',
    ruleName: '',
    ruleType: 'required',
    ruleGroupVersionId: contextGroupId.value,
    targetAssetCode: '',
    targetFieldCode: '',
    errorMessageTemplate: '',
    severity: 'error',
    category: '',
    scoreDeduction: 0,
    paramValue: '',
    paramMin: '',
    paramMax: '',
    paramAllowEmpty: false,
    paramNegate: false,
    paramListText: '',
    paramSql: '',
  })
  dialog.editingID = 0
  dialog.visible = true
}

/** 打开编辑对话框（仅草稿可编辑）：规范类型回填为业务类型，参数拆回各控件。 */
async function openEdit(row: RuleVersion): Promise<void> {
  if (isPendingApproval(row)) {
    ElMessage.warning('该规则存在待审的变更申请：待审期间不可编辑，请先撤回申请后再修改')
    return
  }
  await loadParentOptions()
  const business = CANONICAL_TO_BUSINESS[row.rule_type] ?? row.rule_type
  const config = (row.rule_config ?? {}) as Record<string, unknown>
  const listOf = (key: string): string => {
    const value = config[key]
    return Array.isArray(value) ? value.join('\n') : ''
  }
  Object.assign(form, {
    ruleCode: row.rule_code,
    ruleName: row.rule_name,
    ruleType: business,
    ruleGroupVersionId: 0,
    targetAssetCode: '',
    targetFieldCode: row.target_field_code ?? '',
    errorMessageTemplate: row.error_message_template ?? '',
    severity: row.severity,
    category: row.category ?? '',
    scoreDeduction: Number(row.score_deduction ?? 0),
    paramValue: typeof config.value === 'string' ? config.value : '',
    paramMin: config.min === undefined ? '' : String(config.min),
    paramMax: config.max === undefined ? '' : String(config.max),
    paramAllowEmpty: config.allow_empty === true,
    paramNegate: config.negate === true,
    paramListText: listOf('allowed_values') || listOf('forbidden_values'),
    paramSql: typeof config.sql === 'string' ? config.sql : '',
  })
  form.paramPattern = typeof config.pattern === 'string' ? config.pattern : ''
  const guard = (config.guard ?? null) as Record<string, unknown> | null
  form.guardEnabled = Boolean(guard)
  form.guardField = guard && typeof guard.field === 'string' ? guard.field : ''
  form.guardOperator = guard && typeof guard.operator === 'string' ? guard.operator : 'is_not_empty'
  form.guardValuesText =
    guard && Array.isArray(guard.values) ? (guard.values as string[]).join('\n') : ''
  dialog.editingID = row.rule_version_id
  dialog.visible = true
}

/** 保存（新建或更新草稿）：结构化参数交给后端翻译层。 */
async function save(): Promise<void> {
  if (!form.ruleName.trim()) {
    ElMessage.warning('规则名称必填')
    return
  }
  if (!form.ruleGroupVersionId) {
    ElMessage.warning('请选择所属规则组（规则必须归属一个规则组）')
    return
  }
  if (!form.targetFieldCode) {
    ElMessage.warning('请选择目标字段')
    return
  }
  const params = buildParams()
  if (paramKind.value === 'pattern' && !form.paramPattern.trim()) {
    ElMessage.warning('格式检查必须填写正则表达式')
    return
  }
  if (paramKind.value === 'range' && !form.paramMin.trim() && !form.paramMax.trim()) {
    ElMessage.warning('范围检查至少填写最小值或最大值')
    return
  }
  if (paramKind.value === 'value' && !form.paramValue.trim()) {
    ElMessage.warning('请填写固定值')
    return
  }
  if (
    paramKind.value === 'list' &&
    Object.values(params)[0] instanceof Array &&
    (Object.values(params)[0] as string[]).length === 0
  ) {
    ElMessage.warning('请至少填写一个值（每行一个）')
    return
  }
  if (form.guardEnabled) {
    if (!form.guardField) {
      ElMessage.warning('已启用前提条件，请选择触发字段')
      return
    }
    const needsValue = !['is_not_empty', 'is_empty'].includes(form.guardOperator)
    if (needsValue && !form.guardValuesText.trim()) {
      ElMessage.warning('该触发运算符需要填写触发值（每行一个）')
      return
    }
  }
  const payload: SaveRuleInput = {
    rule_name: form.ruleName.trim(),
    rule_type: form.ruleType,
    rule_group_version_id: form.ruleGroupVersionId,
    target_asset_code: form.targetAssetCode || undefined,
    target_field_code: form.targetFieldCode,
    rule_config: params,
    error_message_template: form.errorMessageTemplate.trim() || undefined,
    severity: form.severity,
    category: form.category.trim() || undefined,
    score_deduction: form.scoreDeduction,
  }
  if (form.ruleCode.trim()) {
    payload.rule_code = form.ruleCode.trim()
  }
  dialog.saving = true
  try {
    if (dialog.editingID > 0) {
      const updated = await updateRule(dialog.editingID, payload)
      ElMessage.success(`规则「${updated.rule_name}」草稿已更新`)
    } else {
      const created = await createRule(payload)
      ElMessage.success(`规则已新建：${created.rule_code}（草稿，待发布）`)
    }
    dialog.visible = false
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    dialog.saving = false
  }
}

/** 删除草稿（已发布版本不可删，只能停用）。 */
async function remove(row: RuleVersion): Promise<void> {
  if (isPendingApproval(row)) {
    ElMessage.warning('该规则存在待审的变更申请：待审期间不可删除，请先撤回申请')
    return
  }
  try {
    await ElMessageBox.confirm(
      `删除规则草稿「${row.rule_name}」？已发布版本不可删除。`,
      '删除规则',
      {
        type: 'warning',
      },
    )
  } catch {
    return
  }
  try {
    await deleteRule(row.rule_version_id)
    ElMessage.success('已删除')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 打开规则详情（按编码聚合版本历史）。 */
function openRule(rule: RuleVersion): void {
  void router.push(`/qc/rules/${encodeURIComponent(rule.rule_code)}`)
}

/**
 * 切换启用开关（000019）。
 *
 * 以**后端返回值**为准回写行状态：失败时行状态保持原样（等价于回滚），
 * 否则会出现"界面显示已停用、实际仍在跑"的错觉。
 */
async function toggleEnabled(row: RuleVersion, next: boolean): Promise<void> {
  try {
    const updated = await setRuleEnabled(row.rule_version_id, next)
    row.is_enabled = updated.is_enabled ?? next
    ElMessage.success(updated.is_enabled ? '规则已启用' : '规则已停用（不参与执行，版本状态不变）')
  } catch (error) {
    row.is_enabled = !next
    ElMessage.error((error as ApiError).message)
  }
}

onMounted(async () => {
  if (embedded) {
    // 嵌入式：不需要列表数据，直接弹出新建对话框（父级由 props 锁定）。
    await openCreate()
    return
  }
  await loadPolicies()
  await loadFilterOptions()
  await load()
  // 兼容旧的「带 create=1 跳转进入」入口（现在改为就地弹窗，但仍可能从旧链接进来）：
  // 弹出一次后**立即把 create 参数从 URL 抹掉**——否则刷新或再次进入本页会反复弹窗
  // （业务方反馈"一进规则页就弹新增"正是该参数遗留在地址栏造成的）。
  if (String(route.query.create ?? '') === '1') {
    const query = { ...route.query }
    delete query.create
    void router.replace({ query })
    await openCreate()
  }
})
</script>

<template>
  <el-card v-if="!embedded" shadow="never">
    <template #header>
      <div class="rules__header">
        <span>质控规则（{{ total }}）</span>
        <div class="rules__stats">
          <!-- 状态用中文标签：此前直接打印英文枚举（deprecated/draft/published），
               界面上出现中英混排且与筛选下拉的中文口径不一致。 -->
          <el-tag v-for="(count, status) in stats" :key="status" effect="plain" size="small">
            {{ enumLabel(RULE_STATUS_LABELS, status) }}: {{ count }}
          </el-tag>
        </div>
      </div>
    </template>

    <el-form :inline="true" @submit.prevent="load(true)">
      <el-form-item label="状态">
        <el-select v-model="filters.status" clearable placeholder="全部" style="width: 140px">
          <el-option
            v-for="status in RULE_STATUSES"
            :key="status"
            :label="enumLabel(RULE_STATUS_LABELS, status)"
            :value="status"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="严重度">
        <el-select v-model="filters.severity" clearable placeholder="全部" style="width: 130px">
          <el-option
            v-for="severity in RULE_SEVERITIES"
            :key="severity"
            :label="enumLabel(SEVERITY_LABELS, severity)"
            :value="severity"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="规则类型">
        <el-select v-model="filters.ruleType" clearable placeholder="全部" style="width: 160px">
          <el-option
            v-for="type in RULE_TYPES"
            :key="type"
            :label="enumLabel(RULE_TYPE_LABELS, type)"
            :value="type"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="启用状态">
        <el-select v-model="filters.enabled" clearable placeholder="全部" style="width: 120px">
          <el-option label="已启用" value="true" />
          <el-option label="已停用" value="false" />
        </el-select>
      </el-form-item>
      <el-form-item label="所属规则组">
        <el-select
          v-model="filters.ruleGroupVersionId"
          clearable
          filterable
          placeholder="全部"
          style="width: 220px"
        >
          <el-option
            v-for="item in filterGroupOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="目标资产">
        <el-select
          v-model="filters.targetAssetCode"
          clearable
          filterable
          placeholder="全部"
          style="width: 200px"
        >
          <el-option
            v-for="item in filterAssetOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="分类">
        <el-input
          v-model="filters.category"
          placeholder="如 格式规范校验"
          clearable
          style="width: 160px"
        />
      </el-form-item>
      <el-form-item label="关键字">
        <el-input
          v-model="filters.keyword"
          clearable
          placeholder="规则编码 / 名称"
          style="width: 200px"
        />
      </el-form-item>
      <el-form-item>
        <el-button
          type="primary"
          size="small"
          plain
          :icon="Plus"
          :disabled="!canCreate"
          @click="openCreate"
          >新建规则</el-button
        >
        <el-button size="small" type="primary" :icon="Search" :loading="loading" @click="load(true)"
          >查询</el-button
        >
        <el-button size="small" :icon="Refresh" :loading="loading" @click="load()">刷新</el-button>
        <el-button size="small" :disabled="!hasFilter" @click="resetFilters">重置</el-button>
        <el-button
          v-if="approvalRequired"
          size="small"
          type="primary"
          plain
          :icon="Stamp"
          @click="openApprovals()"
          >规则变更审批</el-button
        >
      </el-form-item>
    </el-form>

    <el-table v-loading="loading" :data="rules" stripe @row-click="openRule">
      <el-table
        :empty-text="hasFilter ? '没有符合筛选条件的结果，可点「重置」清空条件' : '暂无数据'"
        -column
        prop="rule_code"
        label="规则编码"
        min-width="180"
      />
      <el-table-column prop="rule_name" label="规则名" min-width="160" />
      <el-table-column prop="version" label="版本" width="90" />
      <el-table-column label="类型" width="130">
        <template #default="{ row }">{{ enumLabel(RULE_TYPE_LABELS, row.rule_type) }}</template>
      </el-table-column>
      <el-table-column prop="target_field_code" label="目标字段" width="130" />
      <el-table-column label="严重度" width="100">
        <template #default="{ row }">{{ enumLabel(SEVERITY_LABELS, row.severity) }}</template>
      </el-table-column>
      <el-table-column label="启用" width="90">
        <template #default="{ row }">
          <span @click.stop>
            <el-switch
              :model-value="row.is_enabled !== false"
              :disabled="!canEdit"
              @change="(value: boolean) => toggleEnabled(row, value)"
            />
          </span>
        </template>
      </el-table-column>
      <el-table-column label="最后修改" width="180">
        <template #default="{ row }">
          <span v-if="row.updated_by">{{ row.updated_by }}</span>
          <span v-else class="qc-muted">—</span>
          <div class="qc-muted">{{ formatDateTime(row.updated_at) }}</div>
        </template>
      </el-table-column>
      <el-table-column label="状态" width="110">
        <template #default="{ row }"><StatusTag :status="row.status" /></template>
      </el-table-column>
      <el-table-column prop="score_deduction" label="扣分" width="80" />
      <el-table-column label="更新时间" width="180">
        <template #default="{ row }">{{ formatDateTime(row.updated_at) }}</template>
      </el-table-column>
      <el-table-column prop="updated_by" label="更新人" width="120" />
      <el-table-column label="归属（模板 › 规则组）" min-width="220">
        <template #default="{ row }">
          <span v-if="row.parent_template_name || row.parent_group_name">
            {{ row.parent_template_name || '—' }} › {{ row.parent_group_name || '—' }}
          </span>
          <span v-else class="rules__muted">未归属（历史数据）</span>
        </template>
      </el-table-column>
      <el-table-column v-if="approvalRequired" label="审批" width="190" fixed="right">
        <template #default="{ row }">
          <template v-if="approvalOf(row)">
            <el-tag
              :type="ruleChangeStatusType(approvalOf(row)!.status)"
              size="small"
              effect="plain"
            >
              {{ ruleChangeStatusLabel(approvalOf(row)!.status) }}
            </el-tag>
            <div>
              <el-button
                v-if="canWithdrawFor(row)"
                link
                size="small"
                :icon="RefreshLeft"
                @click.stop="withdrawApproval(row)"
                >撤回</el-button
              >
              <el-button
                v-else-if="isPendingStatus(approvalOf(row)!.status)"
                link
                type="primary"
                size="small"
                :icon="Stamp"
                @click.stop="openApprovals(row.rule_code)"
                >{{ canPublish ? '去审批' : '查看审批' }}</el-button
              >
              <el-button
                v-else-if="canSubmitFor(row)"
                link
                type="primary"
                size="small"
                :icon="Upload"
                @click.stop="openSubmitApproval(row)"
                >重新提交</el-button
              >
            </div>
            <div v-if="isPendingApproval(row)" class="rules__pending-hint">
              待审中：撤回后可编辑/删除
            </div>
          </template>
          <template v-else>
            <el-button
              v-if="canSubmitFor(row)"
              link
              type="primary"
              size="small"
              :icon="Upload"
              @click.stop="openSubmitApproval(row)"
              >提交审批</el-button
            >
            <el-button
              v-else-if="row.status === 'draft'"
              link
              size="small"
              :icon="Upload"
              disabled
              >提交审批</el-button
            >
            <span v-else class="rules__muted">—</span>
          </template>
        </template>
      </el-table-column>
      <el-table-column label="操作" width="150" fixed="right">
        <template #default="{ row }">
          <div class="rules__row-actions">
            <el-button link type="primary" size="small" @click.stop="openRule(row)">详情</el-button>
            <el-button
              v-if="row.status === 'draft'"
              link
              type="primary"
              size="small"
              :icon="Edit"
              :disabled="!canEdit || isPendingApproval(row)"
              @click.stop="openEdit(row)"
              >编辑</el-button
            >
            <el-button
              v-if="row.status === 'draft'"
              link
              type="danger"
              size="small"
              :icon="Delete"
              :disabled="!canEdit || isPendingApproval(row)"
              @click.stop="remove(row)"
              >删除</el-button
            >
          </div>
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

  <el-dialog
    v-model="dialog.visible"
    :title="dialog.editingID > 0 ? '编辑规则草稿' : '新建规则'"
    width="680px"
  >
    <el-form label-width="140px" size="small">
      <el-form-item label="所属模板" required>
        <el-select
          v-model="selectedTemplateId"
          filterable
          placeholder="先选模板（规则组按模板过滤）"
          style="width: 100%"
          @change="onTemplateChange"
        >
          <el-option
            v-for="item in templateOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="所属规则组" required>
        <el-select
          v-model="form.ruleGroupVersionId"
          filterable
          placeholder="选择规则组（必选：模板 ← 规则组 ← 规则）"
          style="width: 100%"
        >
          <el-option
            v-for="item in groupOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="规则名称" required>
        <el-input v-model="form.ruleName" placeholder="如 身份证号格式校验" />
      </el-form-item>
      <el-form-item label="规则编号">
        <el-input v-model="form.ruleCode" placeholder="留空由系统生成（R0001）" />
      </el-form-item>
      <el-form-item label="规则类型" required>
        <el-select v-model="form.ruleType" style="width: 100%">
          <el-option
            v-for="option in RULE_TYPE_OPTIONS"
            :key="option.value"
            :label="option.label"
            :value="option.value"
          >
            <span>{{ option.label }}</span>
            <span class="rules__muted">{{ option.hint }}</span>
          </el-option>
        </el-select>
      </el-form-item>
      <el-form-item label="目标资产（表）" required>
        <el-select
          v-model="form.targetAssetCode"
          filterable
          placeholder="选择数据资产"
          style="width: 100%"
          @change="onAssetChange"
        >
          <el-option
            v-for="item in assetOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="目标字段" required>
        <el-select
          v-model="form.targetFieldCode"
          filterable
          placeholder="先选资产，再从已发布契约字段中选择"
          style="width: 100%"
        >
          <el-option
            v-for="item in fieldOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
      </el-form-item>

      <!-- 参数按类型渲染（对齐参考实现：不同规则类型给不同控件，不让用户写 JSON） -->
      <el-form-item v-if="paramKind === 'value'" label="固定值" required>
        <el-input v-model="form.paramValue" placeholder="必须等于 / 不得等于该值" />
      </el-form-item>
      <el-form-item v-else-if="paramKind === 'range'" label="范围" required>
        <div class="rules__inline">
          <el-input v-model="form.paramMin" placeholder="最小值（可留空）" style="width: 150px" />
          <span class="rules__muted">~</span>
          <el-input v-model="form.paramMax" placeholder="最大值（可留空）" style="width: 150px" />
          <el-checkbox v-model="form.paramAllowEmpty">允许为空</el-checkbox>
        </div>
      </el-form-item>
      <el-form-item v-else-if="paramKind === 'pattern'" label="正则表达式" required>
        <el-input v-model="form.paramPattern" placeholder="如 ^\d{18}$" />
        <div class="rules__inline">
          <el-checkbox v-model="form.paramAllowEmpty">允许为空</el-checkbox>
          <el-checkbox v-model="form.paramNegate">命中正则则判错（反向匹配）</el-checkbox>
        </div>
      </el-form-item>
      <el-form-item
        v-else-if="paramKind === 'list'"
        :label="form.ruleType === 'not_in' ? '禁止的值' : '允许的值'"
        required
      >
        <el-input
          v-model="form.paramListText"
          type="textarea"
          :rows="4"
          :placeholder="form.ruleType === 'not_in' ? '每行一个禁止值' : '每行一个允许值'"
        />
      </el-form-item>
      <el-form-item v-else-if="paramKind === 'sql'" label="自定义 SQL" required>
        <el-input
          v-model="form.paramSql"
          type="textarea"
          :rows="6"
          placeholder="单条 SELECT / WITH 查询"
        />
      </el-form-item>
      <el-form-item v-else label="参数">
        <span class="rules__muted">该类型无需额外参数。</span>
      </el-form-item>

      <!-- 前提条件（guard）：满足条件才校验目标字段；不满足的行不参与判定（05 号编译器口径） -->
      <el-form-item label="前提条件">
        <el-switch v-model="form.guardEnabled" active-text="启用（满足条件才校验）" />
      </el-form-item>
      <template v-if="form.guardEnabled">
        <el-form-item label="触发字段" required>
          <el-select
            v-model="form.guardField"
            filterable
            placeholder="选择触发字段"
            style="width: 100%"
          >
            <el-option
              v-for="item in fieldOptions"
              :key="item.value"
              :label="item.label"
              :value="item.value"
            />
          </el-select>
          <div class="rules__muted">触发字段与目标字段同表（当前所选资产）。</div>
        </el-form-item>
        <el-form-item label="触发运算符" required>
          <el-select v-model="form.guardOperator" style="width: 100%">
            <el-option label="不为空" value="is_not_empty" />
            <el-option label="为空" value="is_empty" />
            <el-option label="包含" value="contains" />
            <el-option label="不包含" value="not_contains" />
            <el-option label="等于" value="eq" />
            <el-option label="不等于" value="ne" />
          </el-select>
        </el-form-item>
        <el-form-item
          v-if="!['is_not_empty', 'is_empty'].includes(form.guardOperator)"
          label="触发值"
          required
        >
          <el-input
            v-model="form.guardValuesText"
            type="textarea"
            :rows="3"
            placeholder="每行一个值（包含/不包含支持多值）"
          />
        </el-form-item>
      </template>

      <el-form-item label="失败提示">
        <el-input v-model="form.errorMessageTemplate" placeholder="如 身份证号格式不正确" />
      </el-form-item>
      <el-form-item label="严重级别">
        <el-select v-model="form.severity" style="width: 160px">
          <el-option label="错误" value="error" />
          <el-option label="警告" value="warning" />
          <el-option label="提示" value="info" />
        </el-select>
      </el-form-item>
      <el-form-item label="分类">
        <el-input v-model="form.category" placeholder="如 格式规范校验" />
      </el-form-item>
      <el-form-item label="扣分">
        <el-input-number v-model="form.scoreDeduction" :min="0" :step="1" />
      </el-form-item>
    </el-form>
    <el-alert
      type="info"
      :closable="false"
      show-icon
      title="新建的是草稿：需在详情页走发布闸口（闭包检查）后才会生效；已发布版本不可修改。"
    />
    <template #footer>
      <el-button size="small" @click="dialog.visible = false">取消</el-button>
      <el-button size="small" type="primary" :loading="dialog.saving" @click="save"
        >保存草稿</el-button
      >
    </template>
  </el-dialog>

  <RuleApprovalSubmitDialog
    v-model="approvalDialog.visible"
    :rule="approvalDialog.rule"
    @submitted="onApprovalSubmitted"
  />
</template>

<style scoped>
.qc-muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}

/* 行内操作按钮：统一等宽 + 间距一致，避免"有无图标"导致参差不齐。 */
.rules__row-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  white-space: nowrap;
}

.rules__row-actions :deep(.el-button) {
  min-width: 44px;
  margin-left: 0;
}

.rules__inline {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.rules__muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  margin-left: 8px;
}

.rules__pending-hint {
  margin-top: 2px;
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}

.rules__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
