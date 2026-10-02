<script setup lang="ts">
/**
 * 质控模板（25 §3.4 `/qc/templates`；21 §二/§四）。
 *
 * 只读：模板版本列表（绑定规则数、资产、发布/废弃信息）+ 状态与关键字检索。
 * 模板编辑与闭包发布预览属后续实现（发布接口 `POST /qc/templates/{id}/publish` 已在 M4 落地，
 * 页面暂未接线，详见 README「未实现」清单）。
 */
import { Refresh, Search, Plus, Edit, Delete, CopyDocument, Lock } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'

import {
  setTemplateEnabled,
  createTemplate,
  deleteTemplate,
  duplicateTemplate,
  listTemplateCategories,
  listTemplates,
  lockTemplate,
  RULE_STATUSES,
  updateTemplate,
  type QcTemplateCategory,
  type TemplateVersion,
} from '@/api/qcConfig'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, RULE_STATUS_LABELS } from '@/utils/enums'
import ListPagination from '@/components/ListPagination.vue'
import { usePagination } from '@/composables/usePagination'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import RuleGroupFormDialog from '@/views/Qc/RuleGroupFormDialog.vue'
import { loadAssetOptions, loadGroupOptions, type Option } from '@/views/Qc/parentOptions'
import Rules from '@/views/Qc/Rules.vue'

const authStore = useAuthStore()
const canEditTemplate = computed(() => authStore.hasPermission('qc_template:edit'))

const templates = ref<TemplateVersion[]>([])
const total = ref(0)
/** 是否处于筛选状态（决定空态文案）。 */
const hasFilter = computed(() =>
  Boolean(
    filters.status ||
    filters.keyword ||
    filters.enabled !== '' ||
    filters.locked !== '' ||
    filters.assetCode ||
    filters.category,
  ),
)

/** 重置：清空筛选并回到第 1 页。 */
function resetFilters(): void {
  filters.status = ''
  filters.keyword = ''
  filters.enabled = ''
  filters.locked = ''
  filters.assetCode = ''
  filters.category = ''
  pager.resetToFirstPage()
  void load()
}
const loading = ref(false)
// 分页状态统一由 usePagination 管理（默认 20、记忆、越界钳制）。
const pager = usePagination('qc-templates')
const filters = reactive({
  status: '',
  keyword: '',
  /** 启用状态：''=不限 / 'true' / 'false'（000019）。 */
  enabled: '',
  /** 锁定状态：''=不限 / 'true' / 'false'（000016）。 */
  locked: '',
  /** 绑定资产（空=不限）。 */
  assetCode: '',
  /** 类别（空=不限）。 */
  category: '',
})

/**
 * 类别下拉（迁移 000022：类别改为可管理字典，模板不再手写类别文本）。
 * 表单只列**启用**类别；筛选列全部（便于按已停用类别回溯历史模板）。
 */
const categoryOptions = ref<QcTemplateCategory[]>([])
const enabledCategoryOptions = ref<QcTemplateCategory[]>([])

/** 载入类别下拉（表单用启用项，筛选用全部）。 */
async function loadCategoryOptions(): Promise<void> {
  if (categoryOptions.value.length > 0) {
    return
  }
  try {
    const [all, enabled] = await Promise.all([
      listTemplateCategories(false),
      listTemplateCategories(true),
    ])
    categoryOptions.value = all.items ?? []
    enabledCategoryOptions.value = enabled.items ?? []
  } catch {
    categoryOptions.value = []
    enabledCategoryOptions.value = []
  }
}

/** 筛选用的资产下拉。 */
const filterAssetOptions = ref<Option[]>([])

/** 载入筛选下拉（资产）。 */
async function loadFilterOptions(): Promise<void> {
  if (filterAssetOptions.value.length > 0) {
    return
  }
  try {
    filterAssetOptions.value = await loadAssetOptions()
  } catch {
    filterAssetOptions.value = []
  }
}

/** 加载模板列表。 */
async function load(resetPage = false): Promise<void> {
  if (resetPage) {
    pager.resetToFirstPage()
  }
  loading.value = true
  try {
    const result = await listTemplates({
      status: filters.status || undefined,
      keyword: filters.keyword || undefined,
      enabled: filters.enabled === '' ? undefined : filters.enabled === 'true',
      locked: filters.locked === '' ? undefined : filters.locked === 'true',
      asset_code: filters.assetCode || undefined,
      category: filters.category || undefined,
      page: pager.page.value,
      page_size: pager.pageSize.value,
    })
    templates.value = result.items ?? []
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

/** 新建/编辑模板。 */
const tplDialog = reactive({ visible: false, saving: false, editingID: 0 })
const tplForm = reactive({ templateCode: '', templateName: '', category: '', description: '' })

function openCreateTemplate(): void {
  Object.assign(tplForm, { templateCode: '', templateName: '', category: '', description: '' })
  tplDialog.editingID = 0
  tplDialog.visible = true
}

function openEditTemplate(row: TemplateVersion): void {
  Object.assign(tplForm, {
    templateCode: row.template_code,
    templateName: row.template_name,
    category: row.category ?? '',
    description: '',
  })
  tplDialog.editingID = row.template_version_id
  tplDialog.visible = true
}

async function saveTemplate(): Promise<void> {
  if (!tplForm.templateName.trim()) {
    ElMessage.warning('模板名称必填')
    return
  }
  const payload = {
    template_name: tplForm.templateName.trim(),
    category: tplForm.category.trim() || undefined,
    description: tplForm.description.trim() || undefined,
    ...(tplForm.templateCode.trim() ? { template_code: tplForm.templateCode.trim() } : {}),
  }
  tplDialog.saving = true
  try {
    if (tplDialog.editingID > 0) {
      await updateTemplate(tplDialog.editingID, payload)
      ElMessage.success('模板草稿已更新')
    } else {
      const created = await createTemplate(payload)
      ElMessage.success(`模板已新建：${created.template_code}（草稿）`)
    }
    tplDialog.visible = false
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    tplDialog.saving = false
  }
}

/** 复制模板（含成员关系）为新草稿——新域上线最常用操作。 */
async function copyTemplate(row: TemplateVersion): Promise<void> {
  try {
    await ElMessageBox.confirm(
      `复制模板「${row.template_name}」为新草稿？\n将连同其成员（规则/规则组）一起复制，可改名后调整。`,
      '复制模板',
      { type: 'info' },
    )
  } catch {
    return
  }
  try {
    const copied = await duplicateTemplate(row.template_version_id)
    ElMessage.success(`已复制为「${copied.template_name}」（${copied.template_code}）`)
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 锁定/解锁模板（锁定后在用模板不会被误改）。 */
async function toggleLock(row: TemplateVersion & { is_locked?: boolean }): Promise<void> {
  const next = !row.is_locked
  try {
    await lockTemplate(row.template_version_id, next)
    ElMessage.success(next ? '模板已锁定（不可编辑/增删成员）' : '模板已解锁')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

async function removeTemplate(row: TemplateVersion): Promise<void> {
  if (row.status !== 'draft') {
    ElMessage.warning('仅草稿可删除；已发布模板请用停用')
    return
  }
  try {
    await ElMessageBox.confirm(`删除模板草稿「${row.template_name}」？`, '删除模板', {
      type: 'warning',
    })
  } catch {
    return
  }
  try {
    await deleteTemplate(row.template_version_id)
    ElMessage.success('已删除')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/**
 * 切换启用开关（000019）：以后端返回值为准回写；失败回滚行状态并提示，
 * 避免"界面显示已停用、实际仍在执行"的错觉。
 */
async function toggleEnabled(row: TemplateVersion, next: boolean): Promise<void> {
  try {
    const updated = await setTemplateEnabled(row.template_version_id, next)
    row.is_enabled = updated.is_enabled ?? next
    ElMessage.success(updated.is_enabled ? '模板已启用' : '模板已停用（不参与执行，版本状态不变）')
  } catch (error) {
    row.is_enabled = !next
    ElMessage.error((error as ApiError).message)
  }
}

/**
 * 「+ 规则组」就地弹窗（业务方反馈：此前是跳转到规则组页再弹窗，用户会离开当前页）。
 * 归属模板由本页行上下文写死，不可更改。
 */
const groupDialogVisible = ref(false)
const groupDialogTemplateId = ref(0)

/**
 * 「+ 规则」就地弹窗：规则必须归属某个规则组，故先在本模板的规则组里选一个，
 * 再复用规则页的新建对话框（嵌入式，模板与规则组都锁定）。
 */
const ruleDialogVisible = ref(false)
const ruleDialogTemplateId = ref(0)
const ruleDialogGroupId = ref(0)
const ruleGroupOptions = ref<Option[]>([])
const ruleGroupPickVisible = ref(false)
const ruleGroupPicked = ref(0)

/** 打开"选择规则组"对话框（仅列本模板下的组）。 */
async function openCreateRule(row: TemplateVersion): Promise<void> {
  ruleDialogTemplateId.value = row.template_version_id
  try {
    ruleGroupOptions.value = await loadGroupOptions(row.template_version_id)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
    return
  }
  if (ruleGroupOptions.value.length === 0) {
    ElMessage.warning('该模板下还没有规则组：请先「+ 规则组」再新增规则（规则必须归属一个规则组）')
    return
  }
  ruleGroupPicked.value = Number(ruleGroupOptions.value[0].value)
  ruleGroupPickVisible.value = true
}

/** 确认规则组 → 打开规则表单。 */
function confirmRuleGroup(): void {
  ruleDialogGroupId.value = ruleGroupPicked.value
  ruleGroupPickVisible.value = false
  ruleDialogVisible.value = true
}

/** 打开"新建规则组"对话框（模板归属锁定为当前模板）。 */
function openCreateGroup(row: TemplateVersion): void {
  groupDialogTemplateId.value = row.template_version_id
  groupDialogVisible.value = true
}

onMounted(async () => {
  await loadCategoryOptions()
  await loadFilterOptions()
  await load()
})
</script>

<template>
  <el-card shadow="never">
    <template #header>
      <div class="templates__header">
        <span>质控模板（{{ total }}）</span>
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
      <el-form-item label="关键字">
        <el-input
          v-model="filters.keyword"
          clearable
          placeholder="模板编码 / 名称"
          style="width: 220px"
        />
      </el-form-item>
      <el-form-item>
        <el-button
          type="primary"
          size="small"
          plain
          :icon="Plus"
          :disabled="!canEditTemplate"
          @click="openCreateTemplate"
          >新建模板</el-button
        >
        <el-button size="small" type="primary" :icon="Search" :loading="loading" @click="load(true)"
          >查询</el-button
        >
        <el-button size="small" :icon="Refresh" :loading="loading" @click="load()">刷新</el-button
        ><el-button size="small" :disabled="!hasFilter" @click="resetFilters">重置</el-button>
      </el-form-item>
    </el-form>

    <el-table
      v-loading="loading"
      :data="templates"
      stripe
      :empty-text="hasFilter ? '没有符合筛选条件的结果，可点「重置」清空条件' : '暂无数据'"
    >
      <el-table-column prop="template_code" label="模板编码" min-width="180" />
      <el-table-column prop="template_name" label="模板名" min-width="160" />
      <el-table-column prop="version" label="版本" width="90" />
      <el-table-column prop="category" label="类别" width="110" />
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
      <el-table-column prop="rule_count" label="规则数" width="90" />
      <el-table-column label="绑定资产" min-width="200">
        <template #default="{ row }">
          <el-tag
            v-for="code in row.asset_codes ?? []"
            :key="code"
            size="small"
            effect="plain"
            class="templates__tag"
          >
            {{ code }}
          </el-tag>
          <span v-if="!(row.asset_codes ?? []).length">-</span>
        </template>
      </el-table-column>
      <el-table-column label="需复核" width="100">
        <template #default="{ row }">
          <el-tag :type="row.needs_verify ? 'warning' : 'success'" size="small" effect="plain">
            {{ row.needs_verify ? '待复核' : '无' }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column label="操作" width="340" fixed="right">
        <template #default="{ row }">
          <el-button
            v-if="row.status === 'draft'"
            link
            type="primary"
            size="small"
            :icon="Edit"
            :disabled="!canEditTemplate"
            @click.stop="openEditTemplate(row)"
            >编辑</el-button
          >
          <el-button
            link
            type="primary"
            size="small"
            :icon="Plus"
            :disabled="!canEditTemplate"
            @click.stop="openCreateGroup(row)"
            >加规则组</el-button
          >
          <el-button
            link
            type="primary"
            size="small"
            :icon="Plus"
            :disabled="!canEditTemplate"
            @click.stop="openCreateRule(row)"
            >加规则</el-button
          >
          <el-button
            link
            type="primary"
            size="small"
            :icon="CopyDocument"
            :disabled="!canEditTemplate"
            @click.stop="copyTemplate(row)"
            >复制</el-button
          >
          <el-button
            link
            size="small"
            :icon="Lock"
            :disabled="!canEditTemplate"
            @click.stop="toggleLock(row)"
            >{{ row.is_locked ? '解锁' : '锁定' }}</el-button
          >
          <el-button
            v-if="row.status === 'draft'"
            link
            type="danger"
            size="small"
            :icon="Delete"
            :disabled="!canEditTemplate"
            @click.stop="removeTemplate(row)"
            >删除</el-button
          >
        </template>
      </el-table-column>
      <el-table-column label="发布时间" width="180">
        <template #default="{ row }">{{ formatDateTime(row.published_at) }}</template>
      </el-table-column>
      <el-table-column prop="updated_by" label="更新人" width="120" />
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
    v-model="tplDialog.visible"
    :title="tplDialog.editingID > 0 ? '编辑模板草稿' : '新建模板'"
    width="620px"
  >
    <el-form label-width="120px" size="small">
      <el-form-item label="模板名称" required>
        <el-input v-model="tplForm.templateName" placeholder="如 居民健康档案质控模板" />
      </el-form-item>
      <el-form-item label="模板编号">
        <el-input v-model="tplForm.templateCode" placeholder="留空由系统生成（T0001）" />
      </el-form-item>
      <el-form-item label="分类">
        <el-select
          v-model="tplForm.category"
          clearable
          filterable
          placeholder="选择类别（可留空）"
          style="width: 100%"
        >
          <el-option
            v-for="item in enabledCategoryOptions"
            :key="item.category_id"
            :label="`${item.name}（${item.code}）`"
            :value="item.name"
          />
        </el-select>
        <div class="templates__hint">
          类别来自「模板类别」字典；如需新增请到该页面维护（此处只列已启用类别）。
        </div>
      </el-form-item>
      <el-form-item label="描述">
        <el-input v-model="tplForm.description" type="textarea" :rows="3" />
      </el-form-item>
    </el-form>
    <el-alert
      type="info"
      :closable="false"
      show-icon
      title="新建为草稿：可先用「复制」从既有模板派生（含成员），再增删成员并发布；发布后不可改，可用「锁定」防误改。"
    />
    <template #footer>
      <el-button size="small" @click="tplDialog.visible = false">取消</el-button>
      <el-button size="small" type="primary" :loading="tplDialog.saving" @click="saveTemplate"
        >保存草稿</el-button
      >
    </template>
  </el-dialog>

  <!-- 「+ 规则组」就地弹窗（归属模板锁定） -->
  <RuleGroupFormDialog
    v-model="groupDialogVisible"
    :template-version-id="groupDialogTemplateId"
    @saved="load()"
  />

  <!-- 「+ 规则」：先选规则组（限本模板），再复用规则页的表单 -->
  <el-dialog v-model="ruleGroupPickVisible" title="选择规则组" width="460px">
    <el-form label-width="90px" size="small">
      <el-form-item label="规则组" required>
        <el-select v-model="ruleGroupPicked" filterable style="width: 100%">
          <el-option
            v-for="item in ruleGroupOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
      </el-form-item>
    </el-form>
    <div class="templates__hint">
      规则必须归属于一个规则组（模板 ← 规则组 ← 规则）；此处只列出本模板下的组。
    </div>
    <template #footer>
      <el-button size="small" @click="ruleGroupPickVisible = false">取消</el-button>
      <el-button size="small" type="primary" @click="confirmRuleGroup">下一步</el-button>
    </template>
  </el-dialog>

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

.templates__tag {
  margin-right: 4px;
}

.templates__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
