<script setup lang="ts">
/**
 * 资产列表（25 §三 `/asset/list`，02 §4.1、19 §二 asset:view）。
 *
 * 能力：
 *   - 关键字检索 + 分页（后端 `GET /assets?keyword=&page=&page_size=`）；
 *   - 列展示编码/名称/类别/业务域/当前契约版本与状态（`pickCurrentContract` 取 published 优先）；
 *   - 新建资产（`asset:create`，02 §4.1：编码创建后不可改）；
 *   - 行点击进入详情与契约版本页。
 *
 * 权限：查看 `asset:view`；新建 `asset:create`（无权限时按钮不渲染，后端仍二次校验）。
 */
import { Plus, Refresh, Search } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'

import {
  createAsset,
  getAsset,
  listAssets,
  type AssetCreateRequest,
  type ContractVersion,
  type DataAsset,
} from '@/api/asset'
import StatusTag from '@/components/StatusTag.vue'
import ListPagination from '@/components/ListPagination.vue'
import { usePagination } from '@/composables/usePagination'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import { changeGradeLabel, pickCurrentContract } from '@/views/Asset/contract'

const router = useRouter()
const authStore = useAuthStore()
const canCreate = computed(() => authStore.hasPermission('asset:create'))

const loading = ref(false)
const rows = ref<DataAsset[]>([])
const total = ref(0)
// 分页状态统一由 usePagination 管理（默认 20、记忆、越界钳制）。
const pager = usePagination('assets')
const filters = reactive({ keyword: '', category: '', businessDomain: '' })

/** 类别/业务域下拉选项：从已加载的资产里聚合去重（没有独立字典接口，避免写死枚举）。 */
const categoryOptions = ref<string[]>([])
const domainOptions = ref<string[]>([])

/** 是否处于筛选状态（决定空态文案）。 */
const hasFilter = computed(() =>
  Boolean(filters.keyword || filters.category || filters.businessDomain),
)

/** 重置：清空筛选并回到第 1 页。 */
function resetFilters(): void {
  filters.keyword = ''
  filters.category = ''
  filters.businessDomain = ''
  pager.resetToFirstPage()
  void load()
}

/** 当前契约缓存：asset_id → 契约版本（列表接口不含契约，进入页面后按资产逐个补充）。 */
const contracts = ref<Record<number, ContractVersion | null>>({})

/** 新建对话框。 */
const dialog = reactive({ visible: false, saving: false })
const form = reactive<AssetCreateRequest>({
  code: '',
  name: '',
  category: '',
  business_domain: '',
  description: '',
})

/** 关键字与分页查询。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await listAssets({
      keyword: filters.keyword || undefined,
      category: filters.category || undefined,
      business_domain: filters.businessDomain || undefined,
      page: pager.page.value,
      page_size: pager.pageSize.value,
    })
    rows.value = result.items ?? []
    // 下拉选项从结果聚合（并保留历史已选项，避免"筛选后选项消失、无法切回"）
    const categories = new Set(categoryOptions.value)
    const domains = new Set(domainOptions.value)
    for (const item of rows.value) {
      if (item.category) {
        categories.add(item.category)
      }
      if (item.business_domain) {
        domains.add(item.business_domain)
      }
    }
    categoryOptions.value = [...categories].sort()
    domainOptions.value = [...domains].sort()
    total.value = result.total ?? 0
    pager.setTotal(total.value)
    void loadContracts(rows.value)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loading.value = false
  }
}

/**
 * 补充"当前契约"列。
 *
 * 说明：契约列表在 `GET /assets/{id}` 详情里返回，列表接口不带；这里并发补齐（上限 20 条/页），
 * 失败时该行留空而不影响整页（列表可用性优先）。
 */
async function loadContracts(assets: DataAsset[]): Promise<void> {
  await Promise.all(
    assets.map(async (asset) => {
      try {
        const detail = await getAsset(asset.asset_id)
        contracts.value[asset.asset_id] = pickCurrentContract(detail.contracts)
      } catch {
        contracts.value[asset.asset_id] = null
      }
    }),
  )
}

/** 检索（回到第一页）。 */
function search(): void {
  pager.page.value = 1
  void load()
}

/** 打开新建对话框。 */
function openCreate(): void {
  Object.assign(form, { code: '', name: '', category: '', business_domain: '', description: '' })
  dialog.visible = true
}

/** 提交新建（编码创建后不可改，02 §4.1）。 */
async function submitCreate(): Promise<void> {
  if (!form.code.trim() || !form.name.trim()) {
    ElMessage.warning('资产编码与名称必填')
    return
  }
  dialog.saving = true
  try {
    const created = await createAsset({
      code: form.code.trim(),
      name: form.name.trim(),
      category: form.category?.trim(),
      business_domain: form.business_domain?.trim(),
      description: form.description?.trim(),
    })
    ElMessage.success(`资产 ${created.code} 已创建（下一步：上报契约）`)
    dialog.visible = false
    await load()
    void router.push({ name: 'AssetDetail', params: { code: created.code } })
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    dialog.saving = false
  }
}

/** 进入详情（路由参数用编码，便于人工核对）。 */
function openDetail(row: DataAsset): void {
  void router.push({ name: 'AssetDetail', params: { code: row.code } })
}

onMounted(load)
</script>

<template>
  <div class="asset-list">
    <el-card shadow="never">
      <template #header>
        <div class="asset-list__header">
          <span>数据资产</span>
          <div class="asset-list__actions">
            <el-button
              v-if="canCreate"
              type="primary"
              size="small"
              :icon="Plus"
              @click="openCreate"
            >
              新建资产
            </el-button>
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button
            ><el-button size="small" :disabled="!hasFilter" @click="resetFilters">重置</el-button>
          </div>
        </div>
      </template>

      <el-form inline class="asset-list__filters">
        <el-form-item label="所属类别">
          <el-select
            v-model="filters.category"
            clearable
            filterable
            allow-create
            default-first-option
            placeholder="全部"
            style="width: 150px"
          >
            <el-option v-for="item in categoryOptions" :key="item" :label="item" :value="item" />
          </el-select>
        </el-form-item>
        <el-form-item label="业务域">
          <el-select
            v-model="filters.businessDomain"
            clearable
            filterable
            allow-create
            default-first-option
            placeholder="全部"
            style="width: 150px"
          >
            <el-option v-for="item in domainOptions" :key="item" :label="item" :value="item" />
          </el-select>
        </el-form-item>
        <el-form-item label="关键字">
          <el-input
            v-model="filters.keyword"
            placeholder="资产编码或名称"
            clearable
            style="width: 220px"
            @keyup.enter="search"
          />
        </el-form-item>
        <el-form-item>
          <el-button type="primary" :icon="Search" @click="search">查询</el-button>
        </el-form-item>
      </el-form>

      <el-table
        v-loading="loading"
        :data="rows"
        size="small"
        border
        class="asset-list__table"
        @row-click="openDetail"
        :empty-text="hasFilter ? '没有符合筛选条件的结果，可点「重置」清空条件' : '暂无数据'"
      >
        <el-table-column prop="code" label="资产编码" min-width="180" />
        <el-table-column prop="name" label="资产名称" min-width="180" />
        <el-table-column prop="category" label="类别" width="120" />
        <el-table-column prop="business_domain" label="业务域" width="140" />
        <el-table-column label="当前契约" min-width="200">
          <template #default="{ row }">
            <template v-if="contracts[row.asset_id]">
              <span class="asset-list__version">v{{ contracts[row.asset_id]?.version }}</span>
              <StatusTag :status="contracts[row.asset_id]?.status ?? ''" />
            </template>
            <span v-else class="asset-list__muted">未上报契约</span>
          </template>
        </el-table-column>
        <el-table-column label="变更级别" width="140">
          <template #default="{ row }">
            <span v-if="contracts[row.asset_id]?.change_grade">
              {{ changeGradeLabel(contracts[row.asset_id]?.change_grade) }}
            </span>
            <span v-else class="asset-list__muted">—</span>
          </template>
        </el-table-column>
        <el-table-column label="更新时间" width="180">
          <template #default="{ row }">{{ formatDateTime(row.updated_at) }}</template>
        </el-table-column>
        <el-table-column label="操作" width="150" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" size="small" @click.stop="openDetail(row)">
              详情与契约
            </el-button>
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

    <el-dialog v-model="dialog.visible" title="新建资产" width="520px">
      <el-form label-width="100px">
        <el-form-item label="资产编码" required>
          <el-input v-model="form.code" placeholder="小写字母/数字/下划线，如 resident_archive" />
        </el-form-item>
        <el-form-item label="资产名称" required>
          <el-input v-model="form.name" placeholder="如 居民健康档案" />
        </el-form-item>
        <el-form-item label="类别">
          <el-input v-model="form.category" placeholder="如 resident_archive" />
        </el-form-item>
        <el-form-item label="业务域">
          <el-input v-model="form.business_domain" placeholder="如 公共卫生" />
        </el-form-item>
        <el-form-item label="说明">
          <el-input v-model="form.description" type="textarea" :rows="3" />
        </el-form-item>
      </el-form>
      <el-alert
        type="info"
        :closable="false"
        show-icon
        title="资产编码创建后不可修改（02 §4.1）；创建完成后需上报契约才会生成采集表。"
      />
      <template #footer>
        <el-button @click="dialog.visible = false">取消</el-button>
        <el-button type="primary" :loading="dialog.saving" @click="submitCreate">创建</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.asset-list__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.asset-list__filters {
  margin-bottom: 8px;
}

.asset-list__table :deep(.el-table__row) {
  cursor: pointer;
}

.asset-list__version {
  margin-right: 6px;
  font-family: var(--el-font-family-mono, monospace);
}

.asset-list__muted {
  color: var(--el-text-color-placeholder);
}

.asset-list__pager {
  margin-top: 12px;
  justify-content: flex-end;
}
</style>
