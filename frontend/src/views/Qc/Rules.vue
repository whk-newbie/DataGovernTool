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
import { Delete, Edit, Plus, Refresh, Search } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'

import {
  createRule,
  deleteRule,
  listRules,
  RULE_SEVERITIES,
  RULE_STATUSES,
  RULE_TYPES,
  RULE_TYPE_OPTIONS,
  updateRule,
  type RuleVersion,
  type SaveRuleInput,
} from '@/api/qcConfig'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, RULE_STATUS_LABELS, RULE_TYPE_LABELS, SEVERITY_LABELS } from '@/utils/enums'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import { useAuthStore } from '@/stores/auth'

const router = useRouter()
const authStore = useAuthStore()
/** 写权限（19 §二）：无权限时按钮置灰，避免点了才报错。 */
const canCreate = computed(() => authStore.hasPermission('qc_rule:create'))
const canEdit = computed(() => authStore.hasPermission('qc_rule:edit'))

const rules = ref<RuleVersion[]>([])
const total = ref(0)
const stats = ref<Record<string, number>>({})
const loading = ref(false)
const filters = reactive({
  status: '',
  severity: '',
  ruleType: '',
  keyword: '',
  page: 1,
  pageSize: 20,
})

/** 加载规则列表。 */
async function load(resetPage = false): Promise<void> {
  if (resetPage) {
    filters.page = 1
  }
  loading.value = true
  try {
    const result = await listRules({
      status: filters.status || undefined,
      severity: filters.severity || undefined,
      rule_type: filters.ruleType || undefined,
      keyword: filters.keyword || undefined,
      page: filters.page,
      page_size: filters.pageSize,
    })
    rules.value = result.items ?? []
    total.value = result.total ?? 0
    stats.value = result.status_stats ?? {}
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 新建/编辑对话框（editingID>0 表示编辑草稿）。 */
const dialog = reactive({ visible: false, saving: false, editingID: 0 })
const form = reactive({
  ruleCode: '',
  ruleName: '',
  ruleType: 'required',
  targetFieldCode: '',
  errorMessageTemplate: '',
  severity: 'error',
  category: '',
  scoreDeduction: 0,
  configText: '{}',
})

/** 打开新建对话框（默认值贴近常用场景）。 */
function openCreate(): void {
  Object.assign(form, {
    ruleCode: '',
    ruleName: '',
    ruleType: 'required',
    targetFieldCode: '',
    errorMessageTemplate: '',
    severity: 'error',
    category: '',
    scoreDeduction: 0,
    configText: '{\n  "field": "person_name"\n}',
  })
  dialog.editingID = 0
  dialog.visible = true
}

/** 打开编辑对话框（仅草稿可编辑）。 */
function openEdit(row: RuleVersion): void {
  Object.assign(form, {
    ruleCode: row.rule_code,
    ruleName: row.rule_name,
    ruleType: row.rule_type,
    targetFieldCode: row.target_field_code ?? '',
    errorMessageTemplate: row.error_message_template ?? '',
    severity: row.severity,
    category: row.category ?? '',
    scoreDeduction: Number(row.score_deduction ?? 0),
    configText: JSON.stringify(row.rule_config ?? {}, null, 2),
  })
  dialog.editingID = row.rule_version_id
  dialog.visible = true
}

/** 保存（新建或更新草稿）。 */
async function save(): Promise<void> {
  if (!form.ruleName.trim()) {
    ElMessage.warning('规则名称必填')
    return
  }
  let config: Record<string, unknown>
  try {
    const parsed: unknown = JSON.parse(form.configText || '{}')
    if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
      throw new Error('规则参数应为 JSON 对象')
    }
    config = parsed as Record<string, unknown>
  } catch (error) {
    ElMessage.warning(`规则参数 JSON 解析失败：${(error as Error).message}`)
    return
  }
  const payload: SaveRuleInput = {
    rule_name: form.ruleName.trim(),
    rule_type: form.ruleType,
    target_field_code: form.targetFieldCode.trim() || undefined,
    rule_config: config,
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

onMounted(() => load())
</script>

<template>
  <el-card shadow="never">
    <template #header>
      <div class="rules__header">
        <span>质控规则（{{ total }}）</span>
        <div class="rules__stats">
          <el-tag v-for="(count, status) in stats" :key="status" effect="plain" size="small">
            {{ status }}: {{ count }}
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
      </el-form-item>
    </el-form>

    <el-table v-loading="loading" :data="rules" stripe @row-click="openRule">
      <el-table-column prop="rule_code" label="规则编码" min-width="180" />
      <el-table-column prop="rule_name" label="规则名" min-width="160" />
      <el-table-column prop="version" label="版本" width="90" />
      <el-table-column label="类型" width="130">
        <template #default="{ row }">{{ enumLabel(RULE_TYPE_LABELS, row.rule_type) }}</template>
      </el-table-column>
      <el-table-column prop="target_field_code" label="目标字段" width="130" />
      <el-table-column label="严重度" width="100">
        <template #default="{ row }">{{ enumLabel(SEVERITY_LABELS, row.severity) }}</template>
      </el-table-column>
      <el-table-column label="状态" width="110">
        <template #default="{ row }"><StatusTag :status="row.status" /></template>
      </el-table-column>
      <el-table-column prop="score_deduction" label="扣分" width="80" />
      <el-table-column label="更新时间" width="180">
        <template #default="{ row }">{{ formatDateTime(row.updated_at) }}</template>
      </el-table-column>
      <el-table-column prop="updated_by" label="更新人" width="120" />
      <el-table-column label="操作" width="90" fixed="right">
        <template #default="{ row }">
          <el-button link type="primary" size="small" @click.stop="openRule(row)">详情</el-button>
          <el-button
            v-if="row.status === 'draft'"
            link
            type="primary"
            size="small"
            :icon="Edit"
            :disabled="!canEdit"
            @click.stop="openEdit(row)"
            >编辑</el-button
          >
          <el-button
            v-if="row.status === 'draft'"
            link
            type="danger"
            size="small"
            :icon="Delete"
            :disabled="!canEdit"
            @click.stop="remove(row)"
            >删除</el-button
          >
        </template>
      </el-table-column>
    </el-table>

    <el-pagination
      v-model:current-page="filters.page"
      :page-size="filters.pageSize"
      :total="total"
      layout="total, prev, pager, next"
      class="rules__pager"
      @current-change="load()"
    />
  </el-card>

  <el-dialog
    v-model="dialog.visible"
    :title="dialog.editingID > 0 ? '编辑规则草稿' : '新建规则'"
    width="680px"
  >
    <el-form label-width="130px" size="small">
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
      <el-form-item label="目标字段">
        <el-input v-model="form.targetFieldCode" placeholder="如 id_card_no（字段级校验）" />
      </el-form-item>
      <el-form-item label="规则参数" required>
        <el-input v-model="form.configText" type="textarea" :rows="6" />
        <div class="rules__muted">
          JSON 对象；不同规则类型参数不同：regex 需 <code>pattern</code>，range 需
          <code>min</code>/<code>max</code>，enum 需 <code>allowed</code>。
        </div>
      </el-form-item>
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
</template>

<style scoped>
.rules__muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  margin-left: 8px;
}

.rules__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.rules__stats {
  display: flex;
  align-items: center;
  gap: 8px;
}

.rules__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
