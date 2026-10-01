<script setup lang="ts">
/**
 * 审计检索（25 §三 `/system/audit`，11 §4.x、20 §4.2、19 §二 audit:view）。
 *
 * 两个视图：
 *   ① 操作审计（`/audit/logs`）：谁在什么时候做了什么（登录、下发、执行、导入导出、告警留痕），
 *      支持动作/用户/资源类型/结果/追踪号/时间范围过滤，并提供快捷筛选；
 *   ② 对象变更（`/audit/objects`）：规则/模板/契约的字段级 diff 时间线（`DiffViewer`），
 *      可反查"来自哪次规则包导入"（12 §11.1）。
 *
 * 敏感数据读取（20 §4.2）：快捷筛选「敏感数据读取」发送 `action=data.read*`（后端按前缀匹配），
 * 回答"谁查过敏感数据"；`artifact.download` 单独列出下载审计。
 */
import { Refresh, Search } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute } from 'vue-router'

import { listAuditLogs, listObjectChanges, type AuditLog, type ObjectChange } from '@/api/audit'
import DiffViewer from '@/components/DiffViewer.vue'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import { OBJECT_TYPE_LABELS } from '@/utils/enums'
import {
  actionResultLabel,
  actionResultType,
  AUDIT_PRESETS,
  auditActionLabel,
  auditSummary,
  objectChangeSummary,
  objectTypeLabel,
} from '@/views/System/audit'
import { usePagination } from '@/composables/usePagination'
import ListPagination from '@/components/ListPagination.vue'

const route = useRoute()
/** 当前标签页（支持 `?tab=objects` 深链，便于从规则页跳过来）。 */
const activeTab = ref(String(route.query.tab ?? 'logs'))

const logsLoading = ref(false)
const logs = ref<AuditLog[]>([])
const logsTotal = ref(0)
// 两个列表各自独立的分页状态（操作审计 / 对象变更），均记忆每页条数。
const logPager = usePagination('audit-logs')
const changePager = usePagination('audit-object-changes')
const logQuery = reactive({
  action: '',
  username: '',
  resourceType: '',
  actionResult: '',
  traceId: '',
  range: [] as string[],
})

const changesLoading = ref(false)
const changes = ref<ObjectChange[]>([])
const changesTotal = ref(0)
const changeQuery = reactive({
  objType: '',
  objCode: '',
  action: '',
  username: '',
  range: [] as string[],
})

/** 对象类型下拉（与审计/权限口径一致）。 */
const objectTypeOptions = computed(() => Object.keys(OBJECT_TYPE_LABELS))

/** 时间范围 → RFC3339（空数组表示不限）。 */
function rangeParams(range: string[]): { time_from?: string; time_to?: string } {
  if (!range || range.length !== 2) {
    return {}
  }
  const [from, to] = range
  return {
    time_from: from ? new Date(from).toISOString() : undefined,
    time_to: to ? new Date(to).toISOString() : undefined,
  }
}

/** 加载操作审计。 */
async function loadLogs(): Promise<void> {
  logsLoading.value = true
  try {
    const result = await listAuditLogs({
      action: logQuery.action || undefined,
      username: logQuery.username || undefined,
      resource_type: logQuery.resourceType || undefined,
      action_result: logQuery.actionResult || undefined,
      trace_id: logQuery.traceId || undefined,
      ...rangeParams(logQuery.range),

      page: logPager.page.value,
      page_size: logPager.pageSize.value,
    })
    logs.value = result.items ?? []
    logsTotal.value = result.total ?? 0
    logPager.setTotal(logsTotal.value)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    logsLoading.value = false
  }
}

/** 加载对象变更。 */
async function loadChanges(): Promise<void> {
  changesLoading.value = true
  try {
    const result = await listObjectChanges({
      obj_type: changeQuery.objType || undefined,
      obj_code: changeQuery.objCode || undefined,
      action: changeQuery.action || undefined,
      username: changeQuery.username || undefined,
      ...rangeParams(changeQuery.range),

      page: changePager.page.value,
      page_size: changePager.pageSize.value,
    })
    changes.value = result.items ?? []
    changesTotal.value = result.total ?? 0
    changePager.setTotal(changesTotal.value)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    changesLoading.value = false
  }
}

/** 应用快捷筛选（清空时间与追踪号，避免"以为没数据"）。 */
function applyPreset(action: string): void {
  logQuery.action = action
  logPager.resetToFirstPage()
  void loadLogs()
}

/** 重置操作审计筛选。 */
function resetLogs(): void {
  Object.assign(logQuery, {
    action: '',
    username: '',
    resourceType: '',
    actionResult: '',
    traceId: '',
    range: [],
    page: 1,
  })
  void loadLogs()
}

/** 重置对象变更筛选。 */
function resetChanges(): void {
  Object.assign(changeQuery, {
    objType: '',
    objCode: '',
    action: '',
    username: '',
    range: [],
    page: 1,
  })
  void loadChanges()
}

onMounted(() => {
  void loadLogs()
  void loadChanges()
})
</script>

<template>
  <div class="audit">
    <el-card shadow="never">
      <template #header>
        <div class="audit__header">
          <span>审计检索</span>
          <el-button
            size="small"
            :icon="Refresh"
            @click="activeTab === 'logs' ? loadLogs() : loadChanges()"
          >
            刷新
          </el-button>
        </div>
      </template>

      <el-tabs v-model="activeTab">
        <el-tab-pane label="操作审计" name="logs">
          <el-alert
            class="audit__notice"
            type="info"
            :closable="false"
            show-icon
            title="快捷筛选（20 §4.2「谁查过敏感数据」）：敏感数据读取按 data.read* 前缀过滤；下载审计为 artifact.download。"
          />

          <div class="audit__presets">
            <el-button
              v-for="preset in AUDIT_PRESETS"
              :key="preset.action"
              size="small"
              :type="logQuery.action === preset.action ? 'primary' : 'default'"
              :title="preset.hint"
              @click="applyPreset(preset.action)"
            >
              {{ preset.label }}
            </el-button>
          </div>

          <el-form inline class="audit__filters">
            <el-form-item label="动作">
              <el-input
                v-model="logQuery.action"
                placeholder="精确动作或前缀（data.read*）"
                clearable
                style="width: 220px"
                @keyup.enter="loadLogs"
              />
            </el-form-item>
            <el-form-item label="操作人">
              <el-input
                v-model="logQuery.username"
                placeholder="用户名"
                clearable
                style="width: 140px"
              />
            </el-form-item>
            <el-form-item label="资源类型">
              <el-input
                v-model="logQuery.resourceType"
                placeholder="如 qc_rule"
                clearable
                style="width: 140px"
              />
            </el-form-item>
            <el-form-item label="结果">
              <el-select
                v-model="logQuery.actionResult"
                clearable
                placeholder="全部"
                style="width: 110px"
              >
                <el-option label="成功" value="success" />
                <el-option label="失败" value="failure" />
              </el-select>
            </el-form-item>
            <el-form-item label="追踪号">
              <el-input
                v-model="logQuery.traceId"
                placeholder="trace_id"
                clearable
                style="width: 200px"
              />
            </el-form-item>
            <el-form-item label="时间范围">
              <el-date-picker
                v-model="logQuery.range"
                type="datetimerange"
                value-format="YYYY-MM-DDTHH:mm:ss"
                start-placeholder="开始"
                end-placeholder="结束"
                style="width: 340px"
              />
            </el-form-item>
            <el-form-item>
              <el-button type="primary" :icon="Search" @click="loadLogs">查询</el-button>
              <el-button @click="resetLogs">重置</el-button>
            </el-form-item>
          </el-form>

          <el-table v-loading="logsLoading" :data="logs" size="small" border>
            <el-table-column label="时间" width="170">
              <template #default="{ row }">{{ formatDateTime(row.created_at) }}</template>
            </el-table-column>
            <el-table-column prop="username" label="操作人" width="120" />
            <el-table-column label="动作" min-width="200">
              <template #default="{ row }">
                <div>{{ auditActionLabel(row.action) }}</div>
                <div class="audit__muted">{{ row.action }}</div>
              </template>
            </el-table-column>
            <el-table-column label="对象" min-width="200">
              <template #default="{ row }">{{ auditSummary(row) || '—' }}</template>
            </el-table-column>
            <el-table-column label="结果" width="90">
              <template #default="{ row }">
                <el-tag :type="actionResultType(row.action_result)" size="small" effect="plain">
                  {{ actionResultLabel(row.action_result) }}
                </el-tag>
              </template>
            </el-table-column>
            <el-table-column prop="request_ip" label="来源 IP" width="130" />
            <el-table-column label="追踪号" width="220">
              <template #default="{ row }">
                <span class="audit__muted">{{ row.trace_id || '—' }}</span>
              </template>
            </el-table-column>
            <el-table-column prop="error_message" label="错误信息" min-width="160" />
          </el-table>

          <ListPagination
            :total="logsTotal"
            :page="logPager.page.value"
            :page-size="logPager.pageSize.value"
            :disabled="logsLoading"
            @update:page="logPager.onPageChange"
            @update:page-size="logPager.onSizeChange"
            @change="loadLogs()"
          />
        </el-tab-pane>

        <el-tab-pane label="对象变更" name="objects">
          <el-form inline class="audit__filters">
            <el-form-item label="对象类型">
              <el-select
                v-model="changeQuery.objType"
                clearable
                placeholder="全部"
                style="width: 150px"
              >
                <el-option
                  v-for="type in objectTypeOptions"
                  :key="type"
                  :label="objectTypeLabel(type)"
                  :value="type"
                />
              </el-select>
            </el-form-item>
            <el-form-item label="对象编码">
              <el-input
                v-model="changeQuery.objCode"
                placeholder="如 R_001 / TPL_X"
                clearable
                style="width: 180px"
              />
            </el-form-item>
            <el-form-item label="动作">
              <el-input
                v-model="changeQuery.action"
                placeholder="如 qc_rule.publish"
                clearable
                style="width: 190px"
              />
            </el-form-item>
            <el-form-item label="操作人">
              <el-input
                v-model="changeQuery.username"
                placeholder="用户名"
                clearable
                style="width: 130px"
              />
            </el-form-item>
            <el-form-item label="时间范围">
              <el-date-picker
                v-model="changeQuery.range"
                type="datetimerange"
                value-format="YYYY-MM-DDTHH:mm:ss"
                start-placeholder="开始"
                end-placeholder="结束"
                style="width: 340px"
              />
            </el-form-item>
            <el-form-item>
              <el-button type="primary" :icon="Search" @click="loadChanges">查询</el-button>
              <el-button @click="resetChanges">重置</el-button>
            </el-form-item>
          </el-form>

          <el-table v-loading="changesLoading" :data="changes" size="small" border row-key="id">
            <el-table-column type="expand">
              <template #default="{ row }">
                <div class="audit__diff">
                  <DiffViewer :diff="row.diff" />
                  <div class="audit__diff-meta">
                    <span class="audit__muted">{{ objectChangeSummary(row) }}</span>
                    <span v-if="row.trace_id" class="audit__muted">追踪号 {{ row.trace_id }}</span>
                  </div>
                </div>
              </template>
            </el-table-column>
            <el-table-column label="时间" width="170">
              <template #default="{ row }">{{ formatDateTime(row.created_at) }}</template>
            </el-table-column>
            <el-table-column prop="username" label="操作人" width="110" />
            <el-table-column label="对象" min-width="200">
              <template #default="{ row }">
                <div>{{ objectTypeLabel(row.obj_type) }}：{{ row.obj_name || row.obj_code }}</div>
                <div class="audit__muted">
                  {{ row.obj_code
                  }}<template v-if="row.obj_version"> · v{{ row.obj_version }}</template>
                </div>
              </template>
            </el-table-column>
            <el-table-column label="动作" width="170">
              <template #default="{ row }">
                <div>{{ auditActionLabel(row.action) }}</div>
                <div class="audit__muted">{{ row.action }}</div>
              </template>
            </el-table-column>
            <el-table-column label="变更摘要" min-width="240">
              <template #default="{ row }">{{ objectChangeSummary(row) }}</template>
            </el-table-column>
          </el-table>

          <ListPagination
            :total="changesTotal"
            :page="changePager.page.value"
            :page-size="changePager.pageSize.value"
            :disabled="changesLoading"
            @update:page="changePager.onPageChange"
            @update:page-size="changePager.onSizeChange"
            @change="loadChanges()"
          />
        </el-tab-pane>
      </el-tabs>
    </el-card>
  </div>
</template>

<style scoped>
.audit__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.audit__notice {
  margin-bottom: 8px;
}

.audit__presets {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-bottom: 10px;
}

.audit__filters {
  margin-bottom: 8px;
}

.audit__muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  font-family: var(--el-font-family-mono, monospace);
}

.audit__diff {
  padding: 8px 12px;
  background: var(--el-fill-color-lighter);
}

.audit__diff-meta {
  display: flex;
  gap: 16px;
  margin-top: 6px;
}

.audit__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
