<script setup lang="ts">
/**
 * 规则组（25 §3.4 `/qc/groups`；21 §二 规则组版本）。
 *
 * 只读：规则组版本列表（逻辑运算、组扣分、成员数/启用数）+ 成员抽屉（按组内顺序展示成员规则）。
 * 规则组编辑与发布属后续实现（草稿写路径当前仅覆盖规则，见 README「未实现」清单）。
 */
import { Refresh, Search, View } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { onMounted, reactive, ref } from 'vue'

import {
  listRuleGroupMembers,
  listRuleGroups,
  RULE_STATUSES,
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
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'

const groups = ref<RuleGroupVersion[]>([])
const total = ref(0)
const loading = ref(false)
const filters = reactive({ status: '', keyword: '', page: 1, pageSize: 20 })

const drawer = reactive({ visible: false, group: null as RuleGroupVersion | null })
const members = ref<RuleVersion[]>([])
const membersLoading = ref(false)

/** 加载规则组列表。 */
async function load(resetPage = false): Promise<void> {
  if (resetPage) {
    filters.page = 1
  }
  loading.value = true
  try {
    const result = await listRuleGroups({
      status: filters.status || undefined,
      keyword: filters.keyword || undefined,
      page: filters.page,
      page_size: filters.pageSize,
    })
    groups.value = result.items ?? []
    total.value = result.total ?? 0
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

onMounted(() => load())
</script>

<template>
  <div class="groups">
    <el-card shadow="never">
      <template #header>
        <div class="groups__header">
          <span>规则组（{{ total }}）</span>
          <el-button size="small" :icon="Refresh" :loading="loading" @click="load()"
            >刷新</el-button
          >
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
        <el-form-item label="关键字">
          <el-input
            v-model="filters.keyword"
            clearable
            placeholder="组编码 / 名称"
            style="width: 220px"
          />
        </el-form-item>
        <el-form-item>
          <el-button type="primary" :icon="Search" :loading="loading" @click="load(true)"
            >查询</el-button
          >
        </el-form-item>
      </el-form>

      <el-empty
        v-if="!loading && groups.length === 0"
        description="当前租户暂无规则组（规则组随规则包导入产生）"
      />
      <el-table v-else v-loading="loading" :data="groups" stripe>
        <el-table-column prop="group_code" label="组编码" min-width="180" />
        <el-table-column prop="group_name" label="组名" min-width="160" />
        <el-table-column prop="version" label="版本" width="90" />
        <el-table-column label="逻辑" width="110">
          <template #default="{ row }">{{
            enumLabel(LOGIC_OPERATOR_LABELS, row.logic_operator)
          }}</template>
        </el-table-column>
        <el-table-column prop="group_score_deduction" label="组扣分" width="90" />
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
        <el-table-column label="操作" width="100" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" size="small" :icon="View" @click="openMembers(row)"
              >成员</el-button
            >
          </template>
        </el-table-column>
      </el-table>

      <el-pagination
        v-model:current-page="filters.page"
        :page-size="filters.pageSize"
        :total="total"
        layout="total, prev, pager, next"
        class="groups__pager"
        @current-change="load()"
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
</template>

<style scoped>
.groups__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.groups__notice {
  margin-bottom: 12px;
}

.groups__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
