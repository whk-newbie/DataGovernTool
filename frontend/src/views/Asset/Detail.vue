<script setup lang="ts">
/**
 * 资产详情与字段（25 §三 `/asset/:code`，02 §4.1/§4.2、20 §4.1 敏感字段掩码）。
 *
 * 能力：
 *   - 资产基本信息（编码/名称/类别/业务域/系统内置/创建者与时间）；
 *   - 当前契约字段表：字段名/类型/可空/自然键/字典/质控开关/**敏感级别（secret 与 confidential 掩码）**；
 *   - 敏感字段统计徽标（`summarizeSensitivity`）：告知"有多少字段不允许展示明文"；
 *   - 契约版本时间线（版本/状态/变更级别/提交与发布时间）+ 跳转契约版本管理页。
 *
 * 数据范围：后端以 PlatformScope 提供资产与契约元数据（不含业务明文），因此本页只展示**元数据**。
 */
import { Refresh } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  getAsset,
  getContract,
  listAssets,
  type ContractField,
  type ContractVersion,
  type DataAsset,
} from '@/api/asset'
import StatusTag from '@/components/StatusTag.vue'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  changeGradeLabel,
  contractStatusLabel,
  fieldTypeLabel,
  sensitivityLabel,
  summarizeSensitivity,
} from '@/views/Asset/contract'

const route = useRoute()
const router = useRouter()

const loading = ref(false)
const asset = ref<DataAsset | null>(null)
const contracts = ref<ContractVersion[]>([])
/** 当前查看的契约（默认取最新一次，含字段）。 */
const selected = ref<ContractVersion | null>(null)

/** 路由里的资产编码（详情接口用 id，故先按编码在列表中定位）。 */
const assetCode = computed(() => String(route.params.code ?? ''))

/** 敏感字段统计徽标。 */
const sensitivity = computed(() => summarizeSensitivity(selected.value?.fields ?? []))

/** 按编码加载资产（列表接口按 keyword 精确匹配编码）。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const page = await listAssets({ keyword: assetCode.value, page: 1, page_size: 20 })
    const matched = (page.items ?? []).find((item) => item.code === assetCode.value)
    if (!matched) {
      ElMessage.error(`未找到资产 ${assetCode.value}`)
      asset.value = null
      contracts.value = []
      selected.value = null
      return
    }
    const detail = await getAsset(matched.asset_id)
    asset.value = detail.asset
    contracts.value = detail.contracts ?? []
    await selectContract(contracts.value[0] ?? null)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loading.value = false
  }
}

/** 选中契约并拉取字段明细。 */
async function selectContract(contract: ContractVersion | null): Promise<void> {
  if (!contract) {
    selected.value = null
    return
  }
  try {
    selected.value = await getContract(contract.contract_version_id)
  } catch {
    selected.value = { ...contract, fields: [] }
  }
}

/** 跳转契约版本管理页。 */
function openContracts(): void {
  void router.push({ name: 'AssetContracts', params: { code: assetCode.value } })
}

/**
 * 敏感级别的标签色。
 *
 * 说明：这里展示的是**元数据**（级别本身），因此不掩码；需要掩码的是业务明文，
 * 而本页只展示契约元数据、不含任何字段值（20 §4.1）。
 */
function sensitivityTagType(field: ContractField): 'success' | 'info' | 'warning' | 'danger' {
  const level = (field.sensitivity_level ?? '').trim().toLowerCase()
  switch (level) {
    case 'secret':
      return 'danger'
    case 'confidential':
      return 'warning'
    case 'internal':
      return 'info'
    case 'public':
      return 'success'
    default:
      return 'info'
  }
}

/** 单行敏感级别文案。 */
function sensitivityText(field: ContractField): string {
  return sensitivityLabel(field.sensitivity_level)
}

onMounted(load)
watch(assetCode, load)
</script>

<template>
  <div v-loading="loading" class="asset-detail">
    <el-card shadow="never">
      <template #header>
        <div class="asset-detail__header">
          <span>资产详情 · {{ assetCode }}</span>
          <div class="asset-detail__actions">
            <el-button size="small" @click="openContracts">契约版本管理</el-button>
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
          </div>
        </div>
      </template>

      <el-descriptions v-if="asset" :column="3" border size="small">
        <el-descriptions-item label="资产编码">{{ asset.code }}</el-descriptions-item>
        <el-descriptions-item label="资产名称">{{ asset.name }}</el-descriptions-item>
        <el-descriptions-item label="类别">{{ asset.category || '—' }}</el-descriptions-item>
        <el-descriptions-item label="业务域">{{
          asset.business_domain || '—'
        }}</el-descriptions-item>
        <el-descriptions-item label="系统内置">{{
          asset.is_system ? '是' : '否'
        }}</el-descriptions-item>
        <el-descriptions-item label="创建人">{{ asset.created_by || '—' }}</el-descriptions-item>
        <el-descriptions-item label="创建时间">{{
          formatDateTime(asset.created_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="更新时间">{{
          formatDateTime(asset.updated_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="说明">{{ asset.description || '—' }}</el-descriptions-item>
      </el-descriptions>

      <el-empty v-else-if="!loading" description="资产不存在或无权访问" :image-size="80" />
    </el-card>

    <el-card v-if="asset" shadow="never" class="asset-detail__section">
      <template #header>
        <div class="asset-detail__header">
          <span>
            契约字段
            <template v-if="selected">
              （v{{ selected.version }} · {{ contractStatusLabel(selected.status) }}）
            </template>
          </span>
          <div class="asset-detail__tags">
            <el-tag v-if="sensitivity.total" size="small" effect="plain" type="info">
              共 {{ sensitivity.total }} 字段
            </el-tag>
            <el-tag v-if="sensitivity.masked" size="small" effect="plain" type="warning">
              掩码 {{ sensitivity.masked }}（机密 {{ sensitivity.confidential }} / 绝密
              {{ sensitivity.secret }}）
            </el-tag>
          </div>
        </div>
      </template>

      <el-alert
        v-if="sensitivity.secret > 0"
        class="asset-detail__notice"
        type="warning"
        :closable="false"
        show-icon
        title="含绝密级字段：平台不展示明文，且禁止导出（20 §4.1）"
      />

      <el-table :data="selected?.fields ?? []" size="small" border>
        <el-table-column prop="field_code" label="字段编码" min-width="160" />
        <el-table-column prop="field_name" label="字段名" min-width="140" />
        <el-table-column label="类型" width="110">
          <template #default="{ row }">{{ fieldTypeLabel(row.field_type) }}</template>
        </el-table-column>
        <el-table-column label="可空" width="70">
          <template #default="{ row }">{{ row.is_nullable ? '是' : '否' }}</template>
        </el-table-column>
        <el-table-column label="自然键" width="80">
          <template #default="{ row }">{{ row.is_natural_key ? '是' : '否' }}</template>
        </el-table-column>
        <el-table-column prop="dictionary_code" label="字典" width="120" />
        <el-table-column label="质控" width="70">
          <template #default="{ row }">{{ row.is_qc_enabled ? '启用' : '关闭' }}</template>
        </el-table-column>
        <el-table-column label="可导出" width="80">
          <template #default="{ row }">{{ row.is_exportable ? '是' : '否' }}</template>
        </el-table-column>
        <el-table-column label="敏感级别" width="150">
          <template #default="{ row }">
            <el-tag :type="sensitivityTagType(row)" size="small" effect="plain">
              {{ sensitivityText(row) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="description" label="说明" min-width="160" />
      </el-table>

      <el-empty
        v-if="(selected?.fields ?? []).length === 0"
        description="该资产还没有契约字段（请在契约版本管理页上报契约）"
        :image-size="70"
      />
    </el-card>

    <el-card v-if="asset" shadow="never" class="asset-detail__section">
      <template #header>契约版本（{{ contracts.length }}）</template>
      <el-table :data="contracts" size="small" border @row-click="selectContract">
        <el-table-column prop="version" label="版本" width="100" />
        <el-table-column label="状态" width="110">
          <template #default="{ row }"><StatusTag :status="row.status" /></template>
        </el-table-column>
        <el-table-column label="变更级别" width="140">
          <template #default="{ row }">{{ changeGradeLabel(row.change_grade) }}</template>
        </el-table-column>
        <el-table-column prop="change_summary" label="变更说明" min-width="180" />
        <el-table-column prop="submitted_by" label="提交人" width="120" />
        <el-table-column label="提交时间" width="180">
          <template #default="{ row }">{{ formatDateTime(row.submitted_at) }}</template>
        </el-table-column>
        <el-table-column label="发布时间" width="180">
          <template #default="{ row }">{{ formatDateTime(row.published_at) }}</template>
        </el-table-column>
      </el-table>
    </el-card>
  </div>
</template>

<style scoped>
.asset-detail__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.asset-detail__actions,
.asset-detail__tags {
  display: flex;
  gap: 8px;
}

.asset-detail__section {
  margin-top: 12px;
}

.asset-detail__notice {
  margin-bottom: 8px;
}
</style>
