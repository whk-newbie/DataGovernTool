<script setup lang="ts">
/**
 * 导入批次复核（25 §3.4 `/qc/packages/import/:id`；12 §5.3.3）。
 *
 * 流程：展示批次核验结论与缺失字段/资产 → 同步目标局点资产契约 → 发起复核（重新核验）
 * → 通过则清 needs_verify（发布闸口放行），未通过则保留标记并给出缺失清单。
 *
 * 权限：查看 `qc_package:preview`、复核 `qc_package:recheck`。
 */
import { Refresh, Stamp } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  getFieldReport,
  getImportBatch,
  recheckImport,
  type ImportBatch,
  type ImportFieldReport,
  type ImportRecheckResult,
} from '@/api/qcPackage'
import StatusTag from '@/components/StatusTag.vue'
import { enumLabel, FIELD_CHECK_LABELS, IMPORT_STATUS_LABELS } from '@/utils/enums'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

const batchId = Number(route.params.id)
const batch = ref<ImportBatch | null>(null)
const report = ref<ImportFieldReport | null>(null)
const recheck = ref<ImportRecheckResult | null>(null)
const loading = ref(false)
const rechecking = ref(false)

const canRecheck = computed(() => authStore.hasPermission('qc_package:recheck'))

/** 缺失字段/资产（优先展示本次复核结果，其次批次存储的报告）。 */
const missingFields = computed(
  () => recheck.value?.missing_fields ?? report.value?.missing_fields ?? {},
)

/** 是否仍有缺失项。 */
const hasMissing = computed(() => Object.keys(missingFields.value).length > 0)

/** 加载批次与字段核验明细。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const [batchResult, reportResult] = await Promise.all([
      getImportBatch(batchId),
      getFieldReport(batchId),
    ])
    batch.value = batchResult
    report.value = reportResult
  } catch (error) {
    const apiError = error as ApiError
    ElMessage.error(
      `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
    )
  } finally {
    loading.value = false
  }
}

/** 发起复核（重新核验）。 */
async function handleRecheck(): Promise<void> {
  rechecking.value = true
  try {
    recheck.value = await recheckImport(batchId)
    if (recheck.value.verified) {
      ElMessage.success(
        `复核通过：清位 规则 ${recheck.value.cleared_rules} / 组 ${recheck.value.cleared_groups} / 模板 ${recheck.value.cleared_templates}`,
      )
    } else {
      ElMessage.warning('复核未通过：仍有缺失字段或资产未同步（未清位）')
    }
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    rechecking.value = false
  }
}

onMounted(load)
</script>

<template>
  <div v-loading="loading" class="recheck">
    <el-page-header
      :content="`导入批次复核 #${batchId}`"
      @back="router.push('/qc/packages/import')"
    />

    <el-alert
      type="info"
      :closable="false"
      show-icon
      class="recheck__notice"
      title="复核 = 按当前已发布契约重新核验：先同步目标局点资产契约，再发起复核；通过后 needs_verify 清位，草稿才允许发布（12 §5.3.3 / 21 §3.1）"
    />

    <el-card v-if="batch" shadow="never" class="recheck__card">
      <template #header>
        <div class="recheck__header">
          <span>批次概览</span>
          <div class="recheck__actions">
            <el-button
              v-if="canRecheck"
              type="primary"
              size="small"
              :icon="Stamp"
              :loading="rechecking"
              @click="handleRecheck"
            >
              发起复核
            </el-button>
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
          </div>
        </div>
      </template>

      <el-descriptions :column="3" border size="small">
        <el-descriptions-item label="批次">{{ batch.import_batch_id }}</el-descriptions-item>
        <el-descriptions-item label="包名">{{ batch.package_name || '-' }}</el-descriptions-item>
        <el-descriptions-item label="导入状态"
          ><StatusTag :status="batch.apply_status"
        /></el-descriptions-item>
        <el-descriptions-item label="静态校验">{{
          enumLabel(IMPORT_STATUS_LABELS, batch.static_check_status)
        }}</el-descriptions-item>
        <el-descriptions-item label="字段核验">
          <el-tag
            :type="batch.field_check_status === 'verified' ? 'success' : 'warning'"
            size="small"
            effect="plain"
          >
            {{ enumLabel(FIELD_CHECK_LABELS, batch.field_check_status) }}
          </el-tag>
        </el-descriptions-item>
        <el-descriptions-item label="引用资产">
          {{ (batch.referenced_asset_codes ?? []).join(', ') || '-' }}
        </el-descriptions-item>
        <el-descriptions-item label="对象统计">
          规则 {{ batch.total_rules }} / 模板 {{ batch.total_templates }}
        </el-descriptions-item>
        <el-descriptions-item label="创建时间">{{
          formatDateTime(batch.created_at)
        }}</el-descriptions-item>
        <el-descriptions-item label="操作人">{{ batch.created_by || '-' }}</el-descriptions-item>
      </el-descriptions>
    </el-card>

    <el-card shadow="never" class="recheck__card">
      <template #header>字段核验明细</template>

      <el-alert
        v-if="recheck"
        :type="recheck.verified ? 'success' : 'warning'"
        :closable="false"
        show-icon
        class="recheck__notice"
        :title="
          recheck.verified
            ? `本次复核通过（清位 规则 ${recheck.cleared_rules} / 组 ${recheck.cleared_groups} / 模板 ${recheck.cleared_templates}，批次对象 ${recheck.imported_objects} 个）`
            : '本次复核未通过：请先同步资产契约或补齐字段（标记保留，无法发布）'
        "
      />

      <el-alert
        v-if="hasMissing"
        type="warning"
        :closable="false"
        show-icon
        class="recheck__notice"
        title="缺失字段 / 未同步资产（键为资产编码）"
      >
        <div v-for="(fields, asset) in missingFields" :key="asset" class="recheck__missing">
          <strong>{{ asset }}</strong
          >：{{ fields.length ? fields.join(', ') : '资产未同步（需先发布该资产契约）' }}
        </div>
      </el-alert>
      <el-empty
        v-else
        description="无缺失字段：字段核验通过，草稿可进入发布流程"
        :image-size="60"
      />

      <el-table
        v-if="report?.field_dependencies"
        :data="
          Object.entries(report.field_dependencies).map(([asset, fields]) => ({ asset, fields }))
        "
        size="small"
      >
        <el-table-column prop="asset" label="资产" min-width="200" />
        <el-table-column label="依赖字段" min-width="300">
          <template #default="{ row }">{{ row.fields.join(', ') }}</template>
        </el-table-column>
      </el-table>
    </el-card>
  </div>
</template>

<style scoped>
.recheck__card {
  margin-top: 16px;
}

.recheck__notice {
  margin-bottom: 12px;
}

.recheck__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.recheck__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.recheck__missing {
  font-size: 13px;
}
</style>
