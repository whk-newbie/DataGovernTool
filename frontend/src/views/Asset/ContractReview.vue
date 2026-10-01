<script setup lang="ts">
/**
 * 契约变更审批（25 §三 `/asset/contracts/review`，06 §十一/§3.2 职责分离、19 §二）。
 *
 * 数据来源：`GET /contracts?status=review`（后端以 `review` 为待审状态，06 §十一）。
 * 能力：
 *   - 待审清单：资产编码/名称、目标版本、变更级别、提交人与提交时间、变更说明；
 *   - 展开查看字段明细与"这次改了什么"（值级对比由后端 `SchemaChanges` 提供，本页展示字段集差异）；
 *   - 批准并发布（**必须填评审意见**；后端执行 DDL，发布后版本不可变 C-1）；
 *   - 驳回（**必须填原因**，退回草稿）。
 *
 * 职责分离（19 §3.2）：后端拒绝"评审人 = 提交人"，本页对这类行禁用批准按钮并说明原因，
 * 避免用户点下去才报错。
 */
import { Refresh, Search } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'

import {
  getContract,
  listContracts,
  transitionContract,
  type ContractField,
  type ContractVersion,
} from '@/api/asset'
import StatusTag from '@/components/StatusTag.vue'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import { changeGradeLabel, fieldTypeLabel, sensitivityLabel } from '@/views/Asset/contract'
import { usePagination } from '@/composables/usePagination'
import ListPagination from '@/components/ListPagination.vue'

const authStore = useAuthStore()
const canReview = computed(() => authStore.hasPermission('asset:contract.review'))

const loading = ref(false)
const rows = ref<ContractVersion[]>([])
const total = ref(0)
// 分页状态统一由 usePagination 管理（默认 20、记忆、越界钳制）。
const pager = usePagination('contract-review')
const filters = reactive({ keyword: '' })

/** 是否处于筛选状态（决定空态文案）。 */
const hasFilter = computed(() => Boolean(filters.keyword.trim()))

/** 重置：清空筛选并回到第 1 页。 */
function resetFilters(): void {
  filters.keyword = ''
  pager.resetToFirstPage()
  void load()
}
/** 展开行的字段明细缓存：contract_version_id → 字段。 */
const fields = ref<Record<number, ContractField[]>>({})

/** 当前登录人（用于职责分离提示：不能审自己提交的契约）。 */
const currentUser = computed(() => authStore.user?.username ?? '')

/** 加载待审清单（status=review）。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await listContracts({
      status: 'review',
      keyword: filters.keyword.trim() || undefined,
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

/** 展开行时按需拉取字段（避免一次性拉全部版本字段）。 */
async function onExpand(row: ContractVersion, expanded: ContractVersion[]): Promise<void> {
  if (expanded.length === 0 || fields.value[row.contract_version_id]) {
    return
  }
  try {
    const detail = await getContract(row.contract_version_id)
    fields.value[row.contract_version_id] = detail.fields ?? []
  } catch {
    fields.value[row.contract_version_id] = []
  }
}

/** 该行是否可批准（职责分离：不能批准自己提交的契约）。 */
function approvable(row: ContractVersion): boolean {
  return canReview.value && row.submitted_by !== currentUser.value
}

/** 批准（必须填意见）→ review → published，后端执行 DDL。 */
async function approve(row: ContractVersion): Promise<void> {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt(
      `批准后立即发布并执行 DDL（表结构变更不可回退，06 §十一 C-1）。\n资产：${row.asset_code ?? row.asset_id} 版本：${row.version}`,
      '批准并发布',
      {
        inputPlaceholder: '评审意见（必填，写入审计）',
        inputValidator: (value: string) => (value?.trim() ? true : '评审意见必填'),
      },
    )
    comment = result.value
  } catch {
    return
  }
  try {
    const result = await transitionContract(row.contract_version_id, 'approve', { comment })
    const plan = 'ddl_plan' in result ? result.ddl_plan : null
    ElMessage.success(
      plan?.statements?.length
        ? `已批准并发布：执行 ${plan.statements.length} 条 DDL（表 ${plan.table_name}）`
        : '已批准并发布',
    )
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 驳回（必须填原因）→ review → draft。 */
async function reject(row: ContractVersion): Promise<void> {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt(
      `驳回后退回草稿，提交人可修改后重新送审。\n资产：${row.asset_code ?? row.asset_id} 版本：${row.version}`,
      '驳回契约',
      {
        inputPlaceholder: '驳回原因（必填）',
        inputValidator: (value: string) => (value?.trim() ? true : '驳回原因必填'),
      },
    )
    comment = result.value
  } catch {
    return
  }
  try {
    await transitionContract(row.contract_version_id, 'reject', { comment, reason: comment })
    ElMessage.success('已驳回并退回草稿')
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

onMounted(load)
</script>

<template>
  <div class="contract-review">
    <el-card shadow="never">
      <template #header>
        <div class="contract-review__header">
          <span>契约变更审批（待审 {{ total }}）</span>
          <el-input
            v-model="filters.keyword"
            placeholder="资产编码 / 名称"
            clearable
            size="small"
            style="width: 200px"
            @keyup.enter="load()"
          />
          <el-button size="small" type="primary" :icon="Search" :loading="loading" @click="load()"
            >查询</el-button
          >
          <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
          <el-button size="small" :disabled="!hasFilter" @click="resetFilters">重置</el-button>
        </div>
      </template>

      <el-alert
        v-if="!canReview"
        class="contract-review__notice"
        type="warning"
        :closable="false"
        show-icon
        title="当前账号无 asset:contract.review 权限：只能查看待审清单，不能批准或驳回。"
      />
      <el-alert
        v-else
        class="contract-review__notice"
        type="info"
        :closable="false"
        show-icon
        title="职责分离（19 §3.2）：不能批准自己提交的契约；批准即发布并执行 DDL，请先核对字段类型与敏感级别。"
      />

      <el-table
        v-loading="loading"
        :data="rows"
        size="small"
        border
        row-key="contract_version_id"
        @expand-change="onExpand"
        :empty-text="
          hasFilter ? '没有符合筛选条件的待审契约，可点「重置」清空条件' : '暂无待审契约'
        "
      >
        <el-table-column type="expand">
          <template #default="{ row }">
            <div class="contract-review__detail">
              <el-descriptions :column="3" size="small" border>
                <el-descriptions-item label="目标版本">{{ row.version }}</el-descriptions-item>
                <el-descriptions-item label="变更级别">
                  {{ changeGradeLabel(row.change_grade) }}
                </el-descriptions-item>
                <el-descriptions-item label="提交时间">
                  {{ formatDateTime(row.submitted_at) }}
                </el-descriptions-item>
                <el-descriptions-item label="变更说明" :span="3">
                  {{ row.change_summary || '—' }}
                </el-descriptions-item>
              </el-descriptions>

              <el-table :data="fields[row.contract_version_id] ?? []" size="small" border>
                <el-table-column prop="field_order" label="#" width="55" />
                <el-table-column prop="field_code" label="字段编码" min-width="150" />
                <el-table-column prop="field_name" label="字段名" min-width="120" />
                <el-table-column label="类型" width="100">
                  <template #default="scope">{{ fieldTypeLabel(scope.row.field_type) }}</template>
                </el-table-column>
                <el-table-column label="可空" width="70">
                  <template #default="scope">{{ scope.row.is_nullable ? '是' : '否' }}</template>
                </el-table-column>
                <el-table-column label="敏感级别" width="100">
                  <template #default="scope">{{
                    sensitivityLabel(scope.row.sensitivity_level)
                  }}</template>
                </el-table-column>
                <el-table-column prop="description" label="说明" min-width="140" />
              </el-table>
            </div>
          </template>
        </el-table-column>
        <el-table-column prop="asset_code" label="资产编码" min-width="160" />
        <el-table-column prop="asset_name" label="资产名称" min-width="150" />
        <el-table-column prop="version" label="目标版本" width="100" />
        <el-table-column label="状态" width="100">
          <template #default="{ row }"><StatusTag :status="row.status" /></template>
        </el-table-column>
        <el-table-column label="变更级别" width="140">
          <template #default="{ row }">{{ changeGradeLabel(row.change_grade) }}</template>
        </el-table-column>
        <el-table-column prop="submitted_by" label="提交人" width="110" />
        <el-table-column label="提交时间" width="170">
          <template #default="{ row }">{{ formatDateTime(row.submitted_at) }}</template>
        </el-table-column>
        <el-table-column label="操作" width="170" fixed="right">
          <template #default="{ row }">
            <el-tooltip
              v-if="row.submitted_by === currentUser"
              content="职责分离：不能批准/驳回自己提交的契约（19 §3.2）"
              placement="top"
            >
              <span>
                <el-button size="small" disabled>批准</el-button>
                <el-button size="small" disabled>驳回</el-button>
              </span>
            </el-tooltip>
            <template v-else>
              <el-button
                size="small"
                type="primary"
                :disabled="!approvable(row)"
                @click="approve(row)"
              >
                批准
              </el-button>
              <el-button size="small" :disabled="!canReview" @click="reject(row)">驳回</el-button>
            </template>
          </template>
        </el-table-column>
      </el-table>

      <el-empty v-if="rows.length === 0 && !loading" description="没有待审契约" :image-size="70" />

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
  </div>
</template>

<style scoped>
.contract-review__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.contract-review__notice {
  margin-bottom: 8px;
}

.contract-review__detail {
  padding: 8px 12px;
  background: var(--el-fill-color-lighter);
}

.contract-review__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
