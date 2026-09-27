<script setup lang="ts">
/**
 * 质控模板（25 §3.4 `/qc/templates`；21 §二/§四）。
 *
 * 只读：模板版本列表（绑定规则数、资产、发布/废弃信息）+ 状态与关键字检索。
 * 模板编辑与闭包发布预览属后续实现（发布接口 `POST /qc/templates/{id}/publish` 已在 M4 落地，
 * 页面暂未接线，详见 README「未实现」清单）。
 */
import { Refresh, Search } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { onMounted, reactive, ref } from 'vue'

import { listTemplates, RULE_STATUSES, type TemplateVersion } from '@/api/qcConfig'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, RULE_STATUS_LABELS } from '@/utils/enums'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'

const templates = ref<TemplateVersion[]>([])
const total = ref(0)
const loading = ref(false)
const filters = reactive({ status: '', keyword: '', page: 1, pageSize: 20 })

/** 加载模板列表。 */
async function load(resetPage = false): Promise<void> {
  if (resetPage) {
    filters.page = 1
  }
  loading.value = true
  try {
    const result = await listTemplates({
      status: filters.status || undefined,
      keyword: filters.keyword || undefined,
      page: filters.page,
      page_size: filters.pageSize,
    })
    templates.value = result.items ?? []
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

onMounted(() => load())
</script>

<template>
  <el-card shadow="never">
    <template #header>
      <div class="templates__header">
        <span>质控模板（{{ total }}）</span>
        <el-button size="small" :icon="Refresh" :loading="loading" @click="load()">刷新</el-button>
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
        <el-button type="primary" :icon="Search" :loading="loading" @click="load(true)"
          >查询</el-button
        >
      </el-form-item>
    </el-form>

    <el-table v-loading="loading" :data="templates" stripe>
      <el-table-column prop="template_code" label="模板编码" min-width="180" />
      <el-table-column prop="template_name" label="模板名" min-width="160" />
      <el-table-column prop="version" label="版本" width="90" />
      <el-table-column prop="category" label="类别" width="110" />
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
      <el-table-column label="发布时间" width="180">
        <template #default="{ row }">{{ formatDateTime(row.published_at) }}</template>
      </el-table-column>
      <el-table-column prop="updated_by" label="更新人" width="120" />
    </el-table>

    <el-pagination
      v-model:current-page="filters.page"
      :page-size="filters.pageSize"
      :total="total"
      layout="total, prev, pager, next"
      class="templates__pager"
      @current-change="load()"
    />
  </el-card>
</template>

<style scoped>
.templates__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.templates__tag {
  margin-right: 4px;
}

.templates__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
