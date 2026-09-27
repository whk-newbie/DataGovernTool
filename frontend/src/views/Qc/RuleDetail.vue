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
import { Refresh } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  getRule,
  listObjectChanges,
  listRuleVersionsByCode,
  type ObjectChange,
  type RuleVersion,
} from '@/api/qcConfig'
import DiffViewer from '@/components/DiffViewer.vue'
import StatusTag from '@/components/StatusTag.vue'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import { hasMeaningfulChange, normalizeDiff } from '@/utils/diff'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

const ruleCode = String(route.params.code ?? '')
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

onMounted(() => {
  void loadVersions()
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
      title="当前为只读视图：草稿编辑 / 试跑 / 发布 / 废弃属 21 号写路径，尚未接入（读接口与变更历史已就绪）"
    />

    <el-card v-if="selected" shadow="never" class="rule-detail__card">
      <template #header>
        <div class="rule-detail__header">
          <span>版本 {{ selected.version }}（{{ selected.status }}）</span>
          <el-button size="small" :icon="Refresh" @click="loadVersions">刷新</el-button>
        </div>
      </template>

      <el-descriptions :column="3" border size="small">
        <el-descriptions-item label="规则编码">{{ selected.rule_code }}</el-descriptions-item>
        <el-descriptions-item label="规则名">{{ selected.rule_name }}</el-descriptions-item>
        <el-descriptions-item label="状态"
          ><StatusTag :status="selected.status"
        /></el-descriptions-item>
        <el-descriptions-item label="类型">{{ selected.rule_type }}</el-descriptions-item>
        <el-descriptions-item label="目标字段">{{
          selected.target_field_code || '-'
        }}</el-descriptions-item>
        <el-descriptions-item label="严重度">{{ selected.severity }}</el-descriptions-item>
        <el-descriptions-item label="类别">{{ selected.category || '-' }}</el-descriptions-item>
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
            <el-table-column prop="severity" label="严重度" width="100" />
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
                  <el-tag size="small" effect="plain">{{ change.action }}</el-tag>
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
          <el-empty
            description="需要 audit:view 权限才能查看对象变更历史（11 §4.5）"
            :image-size="60"
          />
        </el-tab-pane>
      </el-tabs>
    </el-card>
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

.rule-detail__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
