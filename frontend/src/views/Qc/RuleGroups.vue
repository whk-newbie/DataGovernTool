<script setup lang="ts">
/**
 * 规则组（25 §3.4 `/qc/groups`；21 §二 规则组版本）。
 *
 * 只读：规则组版本列表（逻辑运算、组扣分、成员数/启用数）+ 成员抽屉（按组内顺序展示成员规则）。
 * 规则组编辑与发布属后续实现（草稿写路径当前仅覆盖规则，见 README「未实现」清单）。
 */
import { Refresh, Search, View, Plus, Edit, Delete } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  setRuleGroupEnabled,
  createRuleGroup,
  deleteRuleGroup,
  listRuleGroupMembers,
  listRuleGroups,
  RULE_STATUSES,
  updateRuleGroup,
  type RuleGroupVersion,
  type RuleVersion,
} from '@/api/qcConfig'
import StatusTag from '@/components/StatusTag.vue'
import {
  enumLabel,
  LOGIC_OPERATOR_LABELS,
  RULE_STATUS_LABELS,
  SEVERITY_LABELS,
} from '@/utils/enums'
import {
  loadAssetOptions,
  loadFieldOptions,
  loadTemplateOptions,
  type Option,
} from '@/views/Qc/parentOptions'
import ListPagination from '@/components/ListPagination.vue'
import { usePagination } from '@/composables/usePagination'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import Rules from '@/views/Qc/Rules.vue'

const authStore = useAuthStore()
const route = useRoute()
const router = useRouter()

/**
 * 模板上下文（`/qc/rule-groups?template_version_id=X`）：从模板页点"新增规则组"进来时，
 * 模板归属自动填好并**锁定**（避免在多模板间选错父级）；直接进本页则为空、由用户选。
 */
const contextTemplateId = computed(() => Number(route.query.template_version_id ?? 0))

const groups = ref<RuleGroupVersion[]>([])
const total = ref(0)
/** 是否处于筛选状态（决定空态文案）。 */
const hasFilter = computed(() =>
  Boolean(
    filters.status ||
    filters.keyword ||
    filters.enabled !== '' ||
    filters.templateVersionId ||
    filters.targetAssetCode ||
    filters.logicOperator,
  ),
)

/** 重置：清空筛选并回到第 1 页。 */
function resetFilters(): void {
  filters.status = ''
  filters.keyword = ''
  filters.enabled = ''
  filters.templateVersionId = 0
  filters.targetAssetCode = ''
  filters.logicOperator = ''
  pager.resetToFirstPage()
  void load()
}
const loading = ref(false)
// 分页状态统一由 usePagination 管理（默认 20、记忆、越界钳制）。
const pager = usePagination('qc-rule-groups')
const filters = reactive({
  status: '',
  keyword: '',
  /** 启用状态：''=不限 / 'true' / 'false'（000019）。 */
  enabled: '',
  /** 所属模板（0=不限）。 */
  templateVersionId: 0,
  /** 目标资产（空=不限）。 */
  targetAssetCode: '',
  /** 组内逻辑：''=不限 / 'AND' / 'OR'。 */
  logicOperator: '',
})

/** 筛选用的模板与资产下拉。 */
const filterTemplateOptions = ref<Option[]>([])
const filterAssetOptions = ref<Option[]>([])

/** 载入筛选下拉（模板/资产）。 */
async function loadFilterOptions(): Promise<void> {
  if (filterTemplateOptions.value.length > 0) {
    return
  }
  try {
    const [templates, assets] = await Promise.all([loadTemplateOptions(), loadAssetOptions()])
    filterTemplateOptions.value = templates
    filterAssetOptions.value = assets
  } catch {
    filterTemplateOptions.value = []
    filterAssetOptions.value = []
  }
}

const drawer = reactive({ visible: false, group: null as RuleGroupVersion | null })
const members = ref<RuleVersion[]>([])
const membersLoading = ref(false)

/** 加载规则组列表。 */
async function load(resetPage = false): Promise<void> {
  if (resetPage) {
    pager.resetToFirstPage()
  }
  loading.value = true
  try {
    const result = await listRuleGroups({
      status: filters.status || undefined,
      keyword: filters.keyword || undefined,
      enabled: filters.enabled === '' ? undefined : filters.enabled === 'true',
      template_version_id: filters.templateVersionId || undefined,
      target_asset_code: filters.targetAssetCode || undefined,
      logic_operator: filters.logicOperator || undefined,
      page: pager.page.value,
      page_size: pager.pageSize.value,
    })
    groups.value = result.items ?? []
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

/** 打开成员抽屉。 */
async function openMembers(group: RuleGroupVersion): Promise<void> {
  drawer.group = group
  drawer.visible = true
  membersLoading.value = true
  try {
    const result = await listRuleGroupMembers(group.rule_group_version_id)
    members.value = result.items ?? []
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    membersLoading.value = false
  }
}

/** 新建/编辑规则组（字段级规则组：建议填目标字段）。 */
const groupDialog = reactive({ visible: false, saving: false, editingID: 0 })
const groupForm = reactive({
  groupCode: '',
  groupName: '',
  templateVersionId: 0,
  logicOperator: 'AND',
  targetAssetCode: '',
  targetFieldCode: '',
  groupScoreDeduction: 0,
})
/** 父级下拉数据（模板 / 资产 / 字段）。 */
const templateOptions = ref<Option[]>([])
const assetOptions = ref<Option[]>([])
const fieldOptions = ref<Option[]>([])

/** 载入模板与资产下拉（首次或强制刷新时请求）。 */
async function loadParentOptions(force = false): Promise<void> {
  if (!force && templateOptions.value.length > 0) {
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

/** 切换资产 → 重新加载该资产已发布契约的字段清单。 */
async function onAssetChange(assetCode: string): Promise<void> {
  groupForm.targetFieldCode = ''
  try {
    fieldOptions.value = assetCode ? await loadFieldOptions(assetCode) : []
  } catch {
    fieldOptions.value = []
  }
}
const canEditGroup = computed(() => authStore.hasPermission('qc_rule_group:edit'))

function openCreateGroup(): void {
  void loadParentOptions()
  Object.assign(groupForm, {
    groupCode: '',
    groupName: '',
    logicOperator: 'AND',
    targetFieldCode: '',
    groupScoreDeduction: 0,
  })
  groupDialog.editingID = 0
  groupDialog.visible = true
}

function openEditGroup(row: {
  rule_group_version_id: number
  group_code: string
  group_name: string
  logic_operator?: string
  target_field_code?: string
  group_score_deduction: number
}): void {
  void loadParentOptions()
  Object.assign(groupForm, {
    groupCode: row.group_code,
    groupName: row.group_name,
    logicOperator: row.logic_operator || 'AND',
    targetFieldCode: row.target_field_code ?? '',
    groupScoreDeduction: Number(row.group_score_deduction ?? 0),
  })
  groupDialog.editingID = row.rule_group_version_id
  groupDialog.visible = true
}

async function saveGroup(): Promise<void> {
  if (!groupForm.groupName.trim()) {
    ElMessage.warning('规则组名称必填')
    return
  }
  if (!groupForm.templateVersionId) {
    ElMessage.warning('请选择所属模板（规则组必须归属一个模板）')
    return
  }
  if (!groupForm.targetAssetCode) {
    ElMessage.warning('请选择目标资产（表）')
    return
  }
  if (!groupForm.targetFieldCode) {
    ElMessage.warning('请选择目标字段')
    return
  }
  const payload = {
    group_name: groupForm.groupName.trim(),
    template_version_id: groupForm.templateVersionId,
    logic_operator: groupForm.logicOperator,
    target_asset_code: groupForm.targetAssetCode,
    target_field_code: groupForm.targetFieldCode,
    group_score_deduction: groupForm.groupScoreDeduction,
    ...(groupForm.groupCode.trim() ? { group_code: groupForm.groupCode.trim() } : {}),
  }
  groupDialog.saving = true
  try {
    if (groupDialog.editingID > 0) {
      await updateRuleGroup(groupDialog.editingID, payload)
      ElMessage.success('规则组草稿已更新')
    } else {
      const created = await createRuleGroup(payload)
      ElMessage.success(`规则组已新建：${created.group_code}（草稿）`)
    }
    groupDialog.visible = false
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    groupDialog.saving = false
  }
}

async function removeGroup(row: {
  rule_group_version_id: number
  group_name: string
  status: string
}): Promise<void> {
  if (row.status !== 'draft') {
    ElMessage.warning('仅草稿可删除')
    return
  }
  try {
    await ElMessageBox.confirm(`删除规则组草稿「${row.group_name}」？`, '删除规则组', {
      type: 'warning',
    })
  } catch {
    return
  }
  try {
    await deleteRuleGroup(row.rule_group_version_id)
    ElMessage.success('已删除')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/**
 * 「+ 规则」就地弹窗（业务方反馈：不应跳转到规则页）。
 *
 * 规则表单不复制：嵌入规则页组件并传入锁定的模板与规则组，
 * 使规则表单/参数/校验始终只有一份实现。
 */
const ruleDialogVisible = ref(false)
const ruleDialogTemplateId = ref(0)
const ruleDialogGroupId = ref(0)

/** 打开"新建规则"对话框（模板与规则组由本行上下文锁定）。 */
function openCreateRule(row: RuleGroupVersion): void {
  ruleDialogTemplateId.value = row.parent_template_version_id ?? 0
  ruleDialogGroupId.value = row.rule_group_version_id
  ruleDialogVisible.value = true
}

/**
 * 切换启用开关（000019）：以后端返回值为准回写；失败回滚行状态并提示，
 * 避免"界面显示已停用、实际仍在执行"的错觉。
 */
async function toggleEnabled(row: RuleGroupVersion, next: boolean): Promise<void> {
  try {
    const updated = await setRuleGroupEnabled(row.rule_group_version_id, next)
    row.is_enabled = updated.is_enabled ?? next
    ElMessage.success(
      updated.is_enabled ? '规则组已启用' : '规则组已停用（不参与执行，版本状态不变）',
    )
  } catch (error) {
    row.is_enabled = !next
    ElMessage.error((error as ApiError).message)
  }
}

onMounted(async () => {
  await loadFilterOptions()
  await load()
  // 兼容旧的「带 create=1 跳转进入」入口（现改为就地弹窗）：
  // 弹出一次后立即抹掉该参数，避免刷新/再次进入时反复弹窗。
  if (String(route.query.create ?? '') === '1') {
    const query = { ...route.query }
    delete query.create
    void router.replace({ query })
    await openCreateGroup()
  }
})
</script>

<template>
  <div class="groups">
    <el-card shadow="never">
      <template #header>
        <div class="groups__header">
          <span>规则组（{{ total }}）</span>
        </div>
      </template>

      <el-alert
        type="info"
        :closable="false"
        show-icon
        class="groups__notice"
        title="只读视图：规则组随规则包导入落库；组的新建/编辑/发布属后续实现"
      />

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
        <el-form-item label="启用状态">
          <el-select v-model="filters.enabled" clearable placeholder="全部" style="width: 120px">
            <el-option label="已启用" value="true" />
            <el-option label="已停用" value="false" />
          </el-select>
        </el-form-item>
        <el-form-item label="所属模板">
          <el-select
            v-model="filters.templateVersionId"
            clearable
            filterable
            placeholder="全部"
            style="width: 220px"
          >
            <el-option
              v-for="item in filterTemplateOptions"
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
        <el-form-item label="组内逻辑">
          <el-select
            v-model="filters.logicOperator"
            clearable
            placeholder="全部"
            style="width: 120px"
          >
            <el-option label="且（AND）" value="AND" />
            <el-option label="或（OR）" value="OR" />
          </el-select>
        </el-form-item>
        <el-form-item label="关键字">
          <el-input
            v-model="filters.keyword"
            clearable
            placeholder="组编码 / 名称"
            style="width: 220px"
          />
        </el-form-item>
        <el-form-item>
          <el-button
            type="primary"
            size="small"
            plain
            :icon="Plus"
            :disabled="!canEditGroup"
            @click="openCreateGroup"
            >新建规则组</el-button
          >
          <el-button
            size="small"
            type="primary"
            :icon="Search"
            :loading="loading"
            @click="load(true)"
            >查询</el-button
          >
          <el-button size="small" :icon="Refresh" :loading="loading" @click="load()">刷新</el-button
          ><el-button size="small" :disabled="!hasFilter" @click="resetFilters">重置</el-button>
        </el-form-item>
      </el-form>

      <el-empty
        v-if="!loading && groups.length === 0"
        description="当前租户暂无规则组（规则组随规则包导入产生）"
      />
      <el-table
        v-else
        v-loading="loading"
        :data="groups"
        stripe
        :empty-text="hasFilter ? '没有符合筛选条件的结果，可点「重置」清空条件' : '暂无数据'"
      >
        <el-table-column prop="group_code" label="组编码" min-width="180" />
        <el-table-column prop="group_name" label="组名" min-width="160" />
        <el-table-column prop="version" label="版本" width="90" />
        <el-table-column label="逻辑" width="110">
          <template #default="{ row }">{{
            enumLabel(LOGIC_OPERATOR_LABELS, row.logic_operator)
          }}</template>
        </el-table-column>
        <el-table-column prop="group_score_deduction" label="组扣分" width="90" />
        <el-table-column label="启用" width="90">
          <template #default="{ row }">
            <el-switch
              :model-value="row.is_enabled !== false"
              @change="(value: boolean) => toggleEnabled(row, value)"
            />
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
        <el-table-column label="成员（启用/总）" width="140">
          <template #default="{ row }"
            >{{ row.enabled_rule_count }} / {{ row.rule_count }}</template
          >
        </el-table-column>
        <el-table-column label="发布时间" width="180">
          <template #default="{ row }">{{ formatDateTime(row.published_at) }}</template>
        </el-table-column>
        <el-table-column prop="updated_by" label="更新人" width="120" />
        <el-table-column label="操作" width="260" fixed="right">
          <template #default="{ row }">
            <el-button
              link
              type="primary"
              size="small"
              :disabled="!canEditGroup"
              @click.stop="openCreateRule(row)"
              >+ 规则</el-button
            >
            <el-button link type="primary" size="small" :icon="View" @click="openMembers(row)"
              >成员</el-button
            >
            <el-button
              v-if="row.status === 'draft'"
              link
              type="primary"
              size="small"
              :icon="Edit"
              :disabled="!canEditGroup"
              @click="openEditGroup(row)"
              >编辑</el-button
            >
            <el-button
              v-if="row.status === 'draft'"
              link
              type="danger"
              size="small"
              :icon="Delete"
              :disabled="!canEditGroup"
              @click="removeGroup(row)"
              >删除</el-button
            >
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

    <el-drawer
      v-model="drawer.visible"
      :title="`组成员 · ${drawer.group?.group_name ?? ''}`"
      size="50%"
    >
      <el-table v-loading="membersLoading" :data="members" size="small" stripe>
        <el-table-column prop="rule_code" label="规则编码" min-width="180" />
        <el-table-column prop="rule_name" label="规则名" min-width="150" />
        <el-table-column prop="version" label="版本" width="90" />
        <el-table-column label="状态" width="110">
          <template #default="{ row }"><StatusTag :status="row.status" /></template>
        </el-table-column>
        <el-table-column label="严重度" width="100">
          <template #default="{ row }">{{ enumLabel(SEVERITY_LABELS, row.severity) }}</template>
        </el-table-column>
      </el-table>
    </el-drawer>
  </div>

  <el-dialog
    v-model="groupDialog.visible"
    :title="groupDialog.editingID > 0 ? '编辑规则组草稿' : '新建规则组'"
    width="600px"
  >
    <el-form label-width="140px" size="small">
      <el-form-item label="所属模板" required>
        <el-select
          v-model="groupForm.templateVersionId"
          filterable
          placeholder="选择模板（必选）"
          style="width: 100%"
          :disabled="contextTemplateId > 0"
        >
          <el-option
            v-for="item in templateOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="规则组名称" required>
        <el-input v-model="groupForm.groupName" placeholder="如 身份证字段校验组" />
      </el-form-item>
      <el-form-item label="规则组编号">
        <el-input v-model="groupForm.groupCode" placeholder="留空由系统生成（G0001）" />
      </el-form-item>
      <el-form-item label="目标资产（表）" required>
        <el-select
          v-model="groupForm.targetAssetCode"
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
          v-model="groupForm.targetFieldCode"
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
        <div class="groups__muted">
          字段来自该资产已发布契约的字段清单（只有已纳管字段才能跑质控）。
        </div>
      </el-form-item>
      <el-form-item label="组内逻辑">
        <el-select v-model="groupForm.logicOperator" style="width: 100%">
          <el-option label="且（全部通过才合格）" value="AND" />
          <el-option label="或（任一通过即合格）" value="OR" />
        </el-select>
      </el-form-item>
      <el-form-item label="组扣分">
        <el-input-number v-model="groupForm.groupScoreDeduction" :min="0" :step="1" />
      </el-form-item>
      <el-alert
        v-if="contextTemplateId > 0"
        type="info"
        :closable="false"
        show-icon
        title="模板归属已按模板页上下文自动填写并锁定（严格父子：规则组必属一个模板）；如需换模板请回到模板列表操作。"
      />
    </el-form>
    <el-alert
      type="info"
      :closable="false"
      show-icon
      title="新建为草稿；成员（规则）可在「成员」对话框内增删，发布后不可再改（需新版本）。"
    />
    <template #footer>
      <el-button size="small" @click="groupDialog.visible = false">取消</el-button>
      <el-button size="small" type="primary" :loading="groupDialog.saving" @click="saveGroup"
        >保存草稿</el-button
      >
    </template>
  </el-dialog>

  <!-- 「+ 规则」就地弹窗：嵌入规则页表单，父级（模板/规则组）锁定 -->
  <el-dialog v-model="ruleDialogVisible" title="新建规则" width="760px" destroy-on-close>
    <Rules
      :embedded-template-id="ruleDialogTemplateId"
      :embedded-rule-group-id="ruleDialogGroupId"
    />
  </el-dialog>
</template>

<style scoped>
.qc-muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}

.groups__muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  margin-left: 8px;
}

.groups__notice {
  margin-bottom: 12px;
}

.groups__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
