<script setup lang="ts">
/**
 * 任务下发（25 §三 `/task/dispatch`，14 §4.1 下发契约、08 §五/§六 配置与模板）。
 *
 * 流程：选工作流与 Agent → 填批次名与统一执行配置 → 填数据源（查询参数 + 任务项 JSON）
 *      →（可选）套用/保存下发模板 → 下发（携带幂等键）→ 展示结果（运行号/任务数/是否幂等命中）。
 *
 * 关键约定：
 *   - **幂等键**：进入页面生成一次并在同一份表单内保持，避免"点两次建两个批次"（14 §4.1）；
 *     修改表单后仍复用同一个键，只有"重新开始"才换新键；
 *   - **敏感信息不进 payload**（08 §五）：目标系统 URL/凭证由 Agent 本地环境提供，页面只填业务参数；
 *   - Agent 必须处于 `idle`（后端强校验，离线 Agent 会返回明确冲突），故下拉里标注状态。
 */
import { DocumentAdd, Refresh, Upload } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'

import {
  createDispatchTemplate,
  dispatchTask,
  listDispatchTemplates,
  listWorkflows,
  type DispatchResult,
  type DispatchTemplate,
  type WorkflowVersion,
} from '@/api/dispatch'
import { listAgentOverview, type AgentOverview } from '@/api/monitor'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  applyTemplate,
  buildDispatchRequest,
  buildTemplateRequest,
  defaultDispatchForm,
  EXECUTION_LIMITS,
  idempotencyHint,
  newIdempotencyKey,
  type DispatchForm,
} from '@/views/Task/dispatch'

const router = useRouter()
const authStore = useAuthStore()
const canDispatch = computed(() => authStore.hasPermission('task:dispatch'))

/** 表单与幂等键（幂等键随页面会话保持；"重新开始"换新键）。 */
const form = reactive<DispatchForm>(defaultDispatchForm())
const idempotencyKey = ref(newIdempotencyKey())

const workflows = ref<WorkflowVersion[]>([])
const agents = ref<AgentOverview[]>([])
const templates = ref<DispatchTemplate[]>([])
const loadingRefs = ref(false)
const submitting = ref(false)
const result = ref<DispatchResult | null>(null)

/** 保存为模板对话框。 */
const dialog = reactive({ visible: false, saving: false, name: '' })

/** 仅展示已发布工作流（下发目标必须是已发布版本，否则后端拒绝）。 */
const publishedWorkflows = computed(() =>
  workflows.value.filter((item) => item.status === 'published'),
)

/** Agent 下拉：标注状态，离线/排空/异常给出禁用与原因提示。 */
const agentOptions = computed(() =>
  agents.value.map((agent) => ({
    agent,
    disabled: agent.status !== 'idle',
    reason: agent.status === 'idle' ? '' : `当前状态 ${agent.status}，不能接收新任务`,
  })),
)

/** 加载工作流 / Agent / 模板。 */
async function loadReferences(): Promise<void> {
  loadingRefs.value = true
  try {
    const [workflowPage, agentPage, templatePage] = await Promise.all([
      listWorkflows({ status: 'published', page: 1, page_size: 100 }),
      listAgentOverview(),
      listDispatchTemplates({ page: 1, page_size: 100 }),
    ])
    workflows.value = workflowPage.items ?? []
    agents.value = agentPage.items ?? []
    templates.value = templatePage.items ?? []
    if (!form.workflowCode && workflows.value.length > 0) {
      form.workflowCode = workflows.value[0].workflow_code
      form.workflowVersion = workflows.value[0].version
    }
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loadingRefs.value = false
  }
}

/** 选择工作流时带出版本（下拉里同一 code 可能有多版本）。 */
function onWorkflowChange(code: string): void {
  const matched = publishedWorkflows.value.find((item) => item.workflow_code === code)
  if (matched) {
    form.workflowVersion = matched.version
  }
}

/** 套用模板（保留批次名与 Agent）。 */
function useTemplate(template: DispatchTemplate): void {
  Object.assign(form, applyTemplate(form, template))
  ElMessage.success(`已套用模板「${template.template_name}」`)
}

/** 重新开始：清空表单并换新幂等键（旧键对应的下发结果不再被复用）。 */
function restart(): void {
  Object.assign(form, defaultDispatchForm())
  idempotencyKey.value = newIdempotencyKey()
  result.value = null
}

/** 下发。 */
async function submit(): Promise<void> {
  const built = buildDispatchRequest(form, idempotencyKey.value)
  if ('error' in built) {
    ElMessage.warning(built.error)
    return
  }
  submitting.value = true
  try {
    const dispatched = await dispatchTask(built.request)
    result.value = dispatched
    ElMessage.success(idempotencyHint(dispatched.reused, dispatched.run_no))
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    submitting.value = false
  }
}

/** 保存当前配置为模板。 */
async function saveTemplate(): Promise<void> {
  const built = buildTemplateRequest(form, dialog.name)
  if ('error' in built) {
    ElMessage.warning(built.error)
    return
  }
  dialog.saving = true
  try {
    const created = await createDispatchTemplate(built.payload)
    ElMessage.success(`模板「${created.template_name}」已保存`)
    dialog.visible = false
    dialog.name = ''
    templates.value = (await listDispatchTemplates({ page: 1, page_size: 100 })).items ?? []
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    dialog.saving = false
  }
}

/** 查看运行详情（跳任务监控页）。 */
function openRun(): void {
  void router.push({
    name: 'TaskMonitor',
    query: { run_id: String(result.value?.task_run_id ?? '') },
  })
}

onMounted(loadReferences)
</script>

<template>
  <div class="dispatch">
    <el-card shadow="never">
      <template #header>
        <div class="dispatch__header">
          <span>任务下发</span>
          <div class="dispatch__actions">
            <el-button size="small" @click="restart">重新开始（换幂等键）</el-button>
            <el-button size="small" :icon="Refresh" @click="loadReferences">刷新参照数据</el-button>
          </div>
        </div>
      </template>

      <el-alert
        class="dispatch__notice"
        type="info"
        :closable="false"
        show-icon
        :title="`幂等键 ${idempotencyKey}：同一份表单重复提交不会重复建批次（14 §4.1）；目标系统 URL/凭证由 Agent 本地环境提供，不要写进 payload（08 §五）。`"
      />

      <el-row :gutter="12">
        <el-col :span="12">
          <el-form label-width="120px" size="small">
            <el-form-item label="工作流" required>
              <el-select
                v-model="form.workflowCode"
                filterable
                placeholder="选择已发布工作流"
                style="width: 100%"
                @change="onWorkflowChange"
              >
                <el-option
                  v-for="item in publishedWorkflows"
                  :key="`${item.workflow_code}-${item.version}`"
                  :label="`${item.workflow_name || item.workflow_code}（v${item.version}）`"
                  :value="item.workflow_code"
                />
              </el-select>
            </el-form-item>
            <el-form-item label="工作流版本" required>
              <el-input v-model="form.workflowVersion" style="width: 160px" />
            </el-form-item>
            <el-form-item label="执行 Agent" required>
              <el-select
                v-model="form.agentID"
                filterable
                placeholder="选择空闲 Agent"
                style="width: 100%"
              >
                <el-option
                  v-for="item in agentOptions"
                  :key="item.agent.agent_id"
                  :label="`${item.agent.agent_name}（${item.agent.status}）`"
                  :value="item.agent.agent_id"
                  :disabled="item.disabled"
                >
                  <span>{{ item.agent.agent_name }}</span>
                  <span class="dispatch__option-hint">
                    {{ item.reason || `在线空闲 · v${item.agent.image_version || '-'}` }}
                  </span>
                </el-option>
              </el-select>
            </el-form-item>
            <el-form-item label="业务批次名称" required>
              <el-input v-model="form.businessBatchName" placeholder="如 2026Q3 居民档案核查" />
            </el-form-item>
            <el-form-item label="采集批次名称" required>
              <el-input v-model="form.captureBatchName" placeholder="如 居民档案采集-0901" />
            </el-form-item>
            <el-divider content-position="left">统一执行配置（14 §4.1 R-4）</el-divider>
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
          </el-form>
        </el-col>

        <el-col :span="12">
          <el-form label-width="120px" size="small">
            <el-form-item label="数据源类型">
              <el-select v-model="form.dataSourceType" style="width: 100%">
                <el-option label="查询（按查询参数在 Agent 侧取数）" value="query" />
                <el-option label="手工任务项（仅用下方 items）" value="manual" />
              </el-select>
            </el-form-item>
            <el-form-item v-if="form.dataSourceType === 'query'" label="查询参数">
              <el-input v-model="form.queryParamsText" type="textarea" :rows="4" />
            </el-form-item>
            <el-form-item label="运行时配置">
              <el-input v-model="form.runtimeConfigText" type="textarea" :rows="4" />
            </el-form-item>
            <el-form-item label="任务项 items" required>
              <el-input v-model="form.itemsText" type="textarea" :rows="10" />
              <div class="dispatch__hint">
                形如 <code>[{ "task_name": "t1", "payload": { "record_id": "1" } }]</code>； payload
                只放业务参数（08 §五）。
              </div>
            </el-form-item>
            <el-form-item>
              <el-button
                type="primary"
                :icon="Upload"
                :disabled="!canDispatch"
                :loading="submitting"
                @click="submit"
              >
                下发任务
              </el-button>
              <el-button :icon="DocumentAdd" @click="dialog.visible = true">保存为模板</el-button>
            </el-form-item>
          </el-form>
        </el-col>
      </el-row>

      <el-alert
        v-if="result"
        class="dispatch__notice"
        type="success"
        :closable="false"
        show-icon
        :title="`${idempotencyHint(result.reused, result.run_no)}：任务数 ${result.total_tasks}、采集批次 #${result.capture_batch_id ?? '-'}${result.estimated_time ? `、预计 ${result.estimated_time}` : ''}`"
      >
        <el-button link type="primary" @click="openRun">查看运行</el-button>
      </el-alert>
    </el-card>

    <el-card shadow="never" class="dispatch__section">
      <template #header>下发模板（{{ templates.length }}）—— 一键套用常用配置</template>
      <el-table :data="templates" size="small" border>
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
        <el-table-column label="更新时间" width="180">
          <template #default="{ row }">{{ formatDateTime(row.updated_at) }}</template>
        </el-table-column>
        <el-table-column label="操作" width="150" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" size="small" @click="useTemplate(row)">套用</el-button>
            <el-button link size="small" @click="router.push('/task/templates')">管理</el-button>
          </template>
        </el-table-column>
      </el-table>
      <el-empty
        v-if="templates.length === 0"
        description="还没有模板：填好配置后点「保存为模板」"
        :image-size="60"
      />
    </el-card>

    <el-dialog v-model="dialog.visible" title="保存为下发模板" width="460px">
      <el-form label-width="90px">
        <el-form-item label="模板名称" required>
          <el-input v-model="dialog.name" placeholder="如 居民档案采集-标准配置" />
        </el-form-item>
      </el-form>
      <el-alert
        type="info"
        :closable="false"
        show-icon
        title="模板保存工作流、统一执行配置、运行时配置与数据源类型；批次名与 Agent 每次下发时再填（同名模板会被拒绝）。"
      />
      <template #footer>
        <el-button @click="dialog.visible = false">取消</el-button>
        <el-button type="primary" :loading="dialog.saving" @click="saveTemplate">保存</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.dispatch__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.dispatch__actions {
  display: flex;
  gap: 8px;
}

.dispatch__notice {
  margin-bottom: 8px;
}

.dispatch__section {
  margin-top: 12px;
}

.dispatch__hint {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}

.dispatch__option-hint {
  float: right;
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}
</style>
