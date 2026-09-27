<script setup lang="ts">
/**
 * 规则列表（25 §3.4 `/qc/rules`；frontend-design/02 §二）。
 *
 * 只读视图：按状态/严重度/类别/类型/关键字检索，展示状态统计与版本信息，点击进入规则详情
 * （详情页含版本历史与变更历史）。草稿编辑/试跑/发布属 21 号写路径，尚未实现，页面以标签提示。
 */
import { Refresh, Search } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'

import {
  listRules,
  RULE_SEVERITIES,
  RULE_STATUSES,
  RULE_TYPES,
  type RuleVersion,
} from '@/api/qcConfig'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, RULE_STATUS_LABELS, RULE_TYPE_LABELS, SEVERITY_LABELS } from '@/utils/enums'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'

const router = useRouter()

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
          <el-button size="small" :icon="Refresh" :loading="loading" @click="load()"
            >刷新</el-button
          >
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
        <el-button type="primary" :icon="Search" :loading="loading" @click="load(true)"
          >查询</el-button
        >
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
</template>

<style scoped>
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
