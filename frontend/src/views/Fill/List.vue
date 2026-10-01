<script setup lang="ts">
/**
 * 回填管理（批次列表）（25 §三 `/fill/*`、frontend-design/03 §五、03 §6.2）。
 *
 * 能力：
 *   - 批次列表（编号/名称/来源 QC 运行/状态/创建人/时间）+ 分页；
 *   - **由 QC 运行生成补救批次**（`qc_issue:resolve`）：输入 QC 运行 ID（或从质控结果页跳转带入）
 *     → 后端把该运行的未处理问题快照成补救项（03 §6.2）；
 *   - 点击行进入批次详情（填写 → 执行 → 复检）。
 *
 * 权限：查看 `qc_issue:view`；生成批次 `qc_issue:resolve`（无权限时按钮不渲染，后端仍二次校验）。
 */
import { Plus, Refresh, Search } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import { createFillBatch, listFillBatches, type RemediationBatch } from '@/api/fill'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import { fillStatusLabel, fillStatusType } from '@/views/Fill/fill'
import { usePagination } from '@/composables/usePagination'
import ListPagination from '@/components/ListPagination.vue'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const canResolve = computed(() => authStore.hasPermission('qc_issue:resolve'))

const loading = ref(false)
const rows = ref<RemediationBatch[]>([])
const total = ref(0)
// 分页状态统一由 usePagination 管理（默认 20、记忆、越界钳制）。
const pager = usePagination('fill-batches')
const filters = reactive({ runKeyword: '' })

/** 生成批次对话框（支持从质控结果页 `?qc_run_id=` 带入）。 */
const dialog = reactive({ visible: false, saving: false })
const form = reactive({ qcRunID: 0, name: '', maxItems: 500 })

/** 加载批次列表。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await listFillBatches({
      keyword: filters.runKeyword.trim() || undefined,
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

/** 打开生成对话框。 */
function openCreate(): void {
  form.qcRunID = Number(route.query.qc_run_id ?? 0) || 0
  form.name = ''
  form.maxItems = 500
  dialog.visible = true
}

/** 生成补救批次（03 §6.2：每个未处理问题生成一个补救项并快照原始值）。 */
async function submitCreate(): Promise<void> {
  if (!form.qcRunID) {
    ElMessage.warning('请填写 QC 运行 ID（可从"质控运行"页进入）')
    return
  }
  dialog.saving = true
  try {
    const result = await createFillBatch({
      qc_run_id: form.qcRunID,
      name: form.name || undefined,
      max_items: form.maxItems || undefined,
    })
    ElMessage.success(`已生成补救批次 ${result.batch_no}（补救项 ${result.item_count} 条）`)
    dialog.visible = false
    await load()
    void router.push({ name: 'FillDetail', params: { id: String(result.remediation_batch_id) } })
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    dialog.saving = false
  }
}

/** 进入批次详情。 */
function openDetail(row: RemediationBatch): void {
  void router.push({ name: 'FillDetail', params: { id: String(row.remediation_batch_id) } })
}

/**
 * 列表数据直接使用接口返回（筛选已在**服务端**完成）。
 *
 * 改造前这里是"过滤当前页"的前端筛选：看起来能用，跨页检索却会漏结果——
 * 已按方案 A 补后端 keyword 参数（批次名/批次号/QC 运行 ID），故此处不再做二次过滤。
 */
const visibleRows = computed(() => rows.value)

/** 是否处于筛选状态（决定空态文案）。 */
const hasFilter = computed(() => Boolean(filters.runKeyword.trim()))

/** 重置：清空筛选并回到第 1 页。 */
function resetFilters(): void {
  filters.runKeyword = ''
  pager.resetToFirstPage()
  void load()
}

onMounted(load)
</script>

<template>
  <div class="fill-list">
    <el-card shadow="never">
      <template #header>
        <div class="fill-list__header">
          <span>回填管理</span>
          <div class="fill-list__actions">
            <el-button
              v-if="canResolve"
              type="primary"
              size="small"
              :icon="Plus"
              @click="openCreate"
            >
              由质控运行生成批次
            </el-button>
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button
            ><el-button size="small" :disabled="!hasFilter" @click="resetFilters">重置</el-button>
          </div>
        </div>
      </template>

      <el-alert
        class="fill-list__notice"
        type="info"
        :closable="false"
        show-icon
        title="回填闭环（03 §6）：质控问题 → 补救批次 → 填写回填值（契约校验）→ 执行回填（stale 检测 + 写采集表）→ 复检结算。"
      />

      <el-form inline class="fill-list__filters">
        <el-form-item label="QC 运行 ID">
          <el-input
            v-model="filters.runKeyword"
            placeholder="当前页内过滤"
            clearable
            style="width: 160px"
          />
        </el-form-item>
        <el-form-item>
          <el-button type="primary" :icon="Search" @click="load">刷新数据</el-button>
        </el-form-item>
      </el-form>

      <el-table
        v-loading="loading"
        :data="visibleRows"
        size="small"
        border
        @row-click="openDetail"
        :empty-text="hasFilter ? '没有符合筛选条件的批次，可点「重置」清空条件' : '暂无回填批次'"
      >
        <el-table-column prop="batch_no" label="批次编号" min-width="200" />
        <el-table-column prop="name" label="名称" min-width="150" />
        <el-table-column prop="qc_run_id" label="来源 QC 运行" width="130" />
        <el-table-column label="状态" width="130">
          <template #default="{ row }">
            <el-tag :type="fillStatusType(row.status)" size="small" effect="plain">
              {{ fillStatusLabel(row.status) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="created_by" label="创建人" width="120" />
        <el-table-column label="创建时间" width="180">
          <template #default="{ row }">{{ formatDateTime(row.created_at) }}</template>
        </el-table-column>
        <el-table-column label="操作" width="110" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" size="small" @click.stop="openDetail(row)"
              >详情</el-button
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

    <el-dialog v-model="dialog.visible" title="由质控运行生成补救批次" width="520px">
      <el-form label-width="120px">
        <el-form-item label="QC 运行 ID" required>
          <el-input-number v-model="form.qcRunID" :min="1" style="width: 200px" />
        </el-form-item>
        <el-form-item label="批次名称">
          <el-input v-model="form.name" placeholder="如：居民档案缺失回填" />
        </el-form-item>
        <el-form-item label="最大补救项">
          <el-input-number v-model="form.maxItems" :min="1" :max="10000" style="width: 200px" />
        </el-form-item>
      </el-form>
      <el-alert
        type="info"
        :closable="false"
        show-icon
        title="后端会为该运行的每个未处理问题生成补救项，并快照当前采集行的原始值（03 §6.3 供 stale 检测）。"
      />
      <template #footer>
        <el-button @click="dialog.visible = false">取消</el-button>
        <el-button type="primary" :loading="dialog.saving" @click="submitCreate">生成</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.fill-list__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.fill-list__notice {
  margin-bottom: 8px;
}

.fill-list__filters {
  margin-bottom: 8px;
}

.fill-list :deep(.el-table__row) {
  cursor: pointer;
}

.fill-list__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
