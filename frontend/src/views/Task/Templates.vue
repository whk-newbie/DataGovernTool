<script setup lang="ts">
/**
 * 下发模板管理（25 §三 `/task/templates`，08 §六）。
 *
 * 能力：模板列表 / 新建 / 编辑 / 删除。
 * 模板字段与下发表单一致（工作流 + 统一执行配置 + 运行时配置 + 数据源类型），
 * 下发页可一键套用；**批次名与 Agent 不入模板**（每次下发都要变）。
 *
 * 权限：全部操作需 `task:dispatch`（模板即下发配置，后端同权限）。
 */
import { Delete, Edit, Plus, Refresh } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'

import {
  createDispatchTemplate,
  deleteDispatchTemplate,
  listDispatchTemplates,
  listWorkflows,
  updateDispatchTemplate,
  type DispatchTemplate,
  type WorkflowVersion,
} from '@/api/dispatch'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  buildTemplateRequest,
  defaultDispatchForm,
  EXECUTION_LIMITS,
  type DispatchForm,
} from '@/views/Task/dispatch'
import { usePagination } from '@/composables/usePagination'
import ListPagination from '@/components/ListPagination.vue'

const authStore = useAuthStore()
const canDispatch = computed(() => authStore.hasPermission('task:dispatch'))

const loading = ref(false)
const rows = ref<DispatchTemplate[]>([])
const total = ref(0)
const workflows = ref<WorkflowVersion[]>([])
// 分页状态统一由 usePagination 管理（默认 20、记忆、越界钳制）。
const pager = usePagination('dispatch-templates')

/** 编辑对话框（新建与编辑共用；editingID=0 表示新建）。 */
const dialog = reactive({ visible: false, saving: false, editingID: 0, name: '' })
const form = reactive<DispatchForm>(defaultDispatchForm())

/** 加载模板列表。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await listDispatchTemplates({
      page: pager.page.value,
      page_size: pager.pageSize.value,
    })
    rows.value = result.items ?? []
    total.value = result.total ?? 0
    pager.setTotal(total.value)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loading.value = false
  }
}

/** 加载工作流参照数据（仅已发布可下发）。 */
async function loadWorkflows(): Promise<void> {
  try {
    const page = await listWorkflows({ status: 'published', page: 1, page_size: 100 })
    workflows.value = page.items ?? []
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 打开新建对话框。 */
function openCreate(): void {
  Object.assign(form, defaultDispatchForm())
  dialog.editingID = 0
  dialog.name = ''
  dialog.visible = true
}

/** 打开编辑对话框（把模板内容映射回表单）。 */
function openEdit(row: DispatchTemplate): void {
  const config = row.agent_execution_config ?? {}
  Object.assign(form, defaultDispatchForm(), {
    workflowCode: row.workflow_code,
    dataSourceType: row.data_source_type || 'query',
    processCount: Number(config.process_count ?? 4),
    taskTimeoutSeconds: Number(config.task_timeout_seconds ?? 300),
    maxRetries: Number(config.max_retries ?? 0),
    runtimeConfigText: JSON.stringify(row.workflow_runtime_config ?? {}, null, 2),
  })
  dialog.editingID = row.template_id
  dialog.name = row.template_name
  dialog.visible = true
}

/** 保存（新建或更新）。 */
async function save(): Promise<void> {
  const built = buildTemplateRequest(form, dialog.name)
  if ('error' in built) {
    ElMessage.warning(built.error)
    return
  }
  dialog.saving = true
  try {
    if (dialog.editingID > 0) {
      await updateDispatchTemplate(dialog.editingID, built.payload)
      ElMessage.success(`模板「${built.payload.template_name}」已更新`)
    } else {
      await createDispatchTemplate(built.payload)
      ElMessage.success(`模板「${built.payload.template_name}」已创建`)
    }
    dialog.visible = false
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    dialog.saving = false
  }
}

/** 删除（二次确认；模板被删除不影响已下发的批次）。 */
async function remove(row: DispatchTemplate): Promise<void> {
  try {
    await ElMessageBox.confirm(
      `删除模板「${row.template_name}」？\n已下发的批次与运行不受影响（模板只是配置复用件）。`,
      '删除下发模板',
      { type: 'warning', confirmButtonText: '删除' },
    )
  } catch {
    return
  }
  try {
    await deleteDispatchTemplate(row.template_id)
    ElMessage.success('已删除')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

onMounted(async () => {
  await Promise.all([load(), loadWorkflows()])
})
</script>

<template>
  <div class="templates">
    <el-card shadow="never">
      <template #header>
        <div class="templates__header">
          <span>下发模板管理</span>
          <div class="templates__actions">
            <el-button
              v-if="canDispatch"
              type="primary"
              size="small"
              :icon="Plus"
              @click="openCreate"
            >
              新建模板
            </el-button>
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
          </div>
        </div>
      </template>

      <el-table v-loading="loading" :data="rows" size="small" border>
        <el-table-column prop="template_name" label="模板名" min-width="180" />
        <el-table-column prop="workflow_code" label="工作流" min-width="160" />
        <el-table-column label="执行配置" min-width="200">
          <template #default="{ row }">
            并发 {{ row.agent_execution_config?.process_count ?? '-' }} / 超时
            {{ row.agent_execution_config?.task_timeout_seconds ?? '-' }}s / 重试
            {{ row.agent_execution_config?.max_retries ?? 0 }}
          </template>
        </el-table-column>
        <el-table-column prop="data_source_type" label="数据源" width="110" />
        <el-table-column prop="created_by" label="创建人" width="120" />
        <el-table-column label="更新时间" width="180">
          <template #default="{ row }">{{ formatDateTime(row.updated_at) }}</template>
        </el-table-column>
        <el-table-column label="操作" width="150" fixed="right">
          <template #default="{ row }">
            <el-button
              link
              type="primary"
              size="small"
              :icon="Edit"
              :disabled="!canDispatch"
              @click="openEdit(row)"
            >
              编辑
            </el-button>
            <el-button
              link
              type="danger"
              size="small"
              :icon="Delete"
              :disabled="!canDispatch"
              @click="remove(row)"
            >
              删除
            </el-button>
          </template>
        </el-table-column>
      </el-table>

      <el-empty
        v-if="rows.length === 0 && !loading"
        description="还没有下发模板"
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

    <el-dialog
      v-model="dialog.visible"
      :title="dialog.editingID > 0 ? '编辑下发模板' : '新建下发模板'"
      width="620px"
    >
      <el-form label-width="120px" size="small">
        <el-form-item label="模板名称" required>
          <el-input v-model="dialog.name" placeholder="如 居民档案采集-标准配置" />
        </el-form-item>
        <el-form-item label="工作流" required>
          <el-select
            v-model="form.workflowCode"
            filterable
            placeholder="选择已发布工作流"
            style="width: 100%"
          >
            <el-option
              v-for="item in workflows"
              :key="`${item.workflow_code}-${item.version}`"
              :label="`${item.workflow_name || item.workflow_code}（v${item.version}）`"
              :value="item.workflow_code"
            />
          </el-select>
        </el-form-item>
        <el-form-item label="并发进程数">
          <el-input-number
            v-model="form.processCount"
            :min="EXECUTION_LIMITS.processCountMin"
            :max="EXECUTION_LIMITS.processCountMax"
          />
        </el-form-item>
        <el-form-item label="单任务超时(秒)">
          <el-input-number
            v-model="form.taskTimeoutSeconds"
            :min="EXECUTION_LIMITS.timeoutMinSeconds"
            :step="30"
          />
        </el-form-item>
        <el-form-item label="失败重试次数">
          <el-input-number
            v-model="form.maxRetries"
            :min="0"
            :max="EXECUTION_LIMITS.maxRetriesMax"
          />
        </el-form-item>
        <el-form-item label="数据源类型">
          <el-select v-model="form.dataSourceType" style="width: 100%">
            <el-option label="查询" value="query" />
            <el-option label="手工任务项" value="manual" />
          </el-select>
        </el-form-item>
        <el-form-item label="运行时配置">
          <el-input v-model="form.runtimeConfigText" type="textarea" :rows="5" />
        </el-form-item>
      </el-form>
      <el-alert
        type="info"
        :closable="false"
        show-icon
        title="模板只保存配置（工作流/执行配置/运行时配置/数据源类型）；批次名与 Agent 每次下发时填写。同名模板会被拒绝。"
      />
      <template #footer>
        <el-button @click="dialog.visible = false">取消</el-button>
        <el-button type="primary" :loading="dialog.saving" @click="save">保存</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.templates__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.templates__actions {
  display: flex;
  gap: 8px;
}

.templates__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
