<script setup lang="ts">
/**
 * 契约版本管理（25 §三 `/asset/:code/contracts`，06 §十一~§十九、19 §二）。
 *
 * 能力：
 *   - 版本列表（版本/状态/变更级别/提交·评审·发布信息）+ 选中版本字段明细；
 *   - 状态流转：送审（`asset:contract.review`）、批准并发布（同权限，触发 DDL）、驳回、
 *     直接发布（`asset:contract.publish`，仅兼容变更）、停用（`asset:contract.deprecate`）；
 *   - 上报新契约（`asset:create`）：粘贴字段 JSON 或手填一行一字段，提交后由后端判定
 *     兼容/不兼容（06 §十二）并返回 DDL 计划；
 *   - 动作可用性由 `contractActions()` 依据状态机推导（后端仍二次校验，界面只做显隐）。
 *
 * 注意：published 版本不可变（C-1），因此"编辑字段"只对未发布版本开放——本页以新版本上报实现。
 */
import { Refresh, Upload } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'

import {
  getAsset,
  getContract,
  listAssets,
  submitContract,
  transitionContract,
  transitionedContract,
  type ContractField,
  type ContractVersion,
  type DDLPlan,
  type SchemaChanges,
} from '@/api/asset'
import StatusTag from '@/components/StatusTag.vue'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  changeGradeLabel,
  contractActions,
  contractStatusLabel,
  fieldChangeLabel,
  fieldTypeLabel,
  summarizeChanges,
} from '@/views/Asset/contract'

const route = useRoute()
const authStore = useAuthStore()

const canReview = computed(() => authStore.hasPermission('asset:contract.review'))
const canPublish = computed(() => authStore.hasPermission('asset:contract.publish'))
const canDeprecate = computed(() => authStore.hasPermission('asset:contract.deprecate'))
const canSubmit = computed(() => authStore.hasPermission('asset:create'))

const assetCode = computed(() => String(route.params.code ?? ''))
const loading = ref(false)
const assetId = ref(0)
const contracts = ref<ContractVersion[]>([])
const selected = ref<ContractVersion | null>(null)
/** 动作可用性（按状态机推导）。 */
const actions = computed(() => contractActions(selected.value))
/** 最近一次提交返回的变更对比（用于"这次改了什么"）。 */
const lastChanges = ref<SchemaChanges | null>(null)

/**
 * 未发布版本（submitted/draft/review）。
 *
 * 06 §十一 C-1：published 不可变、新变更一律新版本，而版本号只从**已发布**版本推进——
 * 因此只要存在未发布版本，后端会拒绝新上报（否则版本号撞车）。界面据此提前给出指引，
 * 而不是让用户点了按钮才看到报错。
 */
const pendingVersion = computed(
  () =>
    contracts.value.find((item) =>
      ['submitted', 'draft', 'review'].includes((item.status ?? '').trim()),
    ) ?? null,
)

/** 上报契约对话框。 */
const dialog = reactive({ visible: false, saving: false, summary: '', fieldsText: '' })

/** 按编码定位资产并加载契约版本。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const page = await listAssets({ keyword: assetCode.value, page: 1, page_size: 20 })
    const matched = (page.items ?? []).find((item) => item.code === assetCode.value)
    if (!matched) {
      ElMessage.error(`未找到资产 ${assetCode.value}`)
      return
    }
    assetId.value = matched.asset_id
    const detail = await getAsset(matched.asset_id)
    contracts.value = detail.contracts ?? []
    const keep = contracts.value.find(
      (item) => item.contract_version_id === selected.value?.contract_version_id,
    )
    await selectContract(keep ?? contracts.value[0] ?? null)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loading.value = false
  }
}

/** 选中版本并拉取字段。 */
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

/** 执行状态流转（review/approve/reject/publish/deprecate）。 */
async function runAction(
  action: 'review' | 'approve' | 'reject' | 'publish' | 'deprecate',
): Promise<void> {
  const contract = selected.value
  if (!contract) {
    return
  }
  const needComment = action === 'approve' || action === 'reject'
  let comment = ''
  if (needComment) {
    try {
      const result = await ElMessageBox.prompt(
        action === 'approve'
          ? '批准将立即发布并执行 DDL（06 §十一）。请填写评审意见：'
          : '驳回将退回草稿。请填写驳回原因：',
        action === 'approve' ? '批准契约' : '驳回契约',
        {
          inputPlaceholder: action === 'approve' ? '字段类型与命名已核对' : '字段类型不规范',
          inputValidator: (value: string) => (value?.trim() ? true : '必填'),
        },
      )
      comment = result.value
    } catch {
      return // 用户取消
    }
  }
  try {
    const result = await transitionContract(contract.contract_version_id, action, {
      comment,
      reason: comment,
    })
    const updated = transitionedContract(result)
    const plan = 'ddl_plan' in result ? (result.ddl_plan as DDLPlan | null) : null
    if (plan?.statements?.length) {
      ElMessage.success(`已发布，执行 ${plan.statements.length} 条 DDL（表 ${plan.table_name}）`)
    } else {
      ElMessage.success(`已${actionLabel(action)}（当前状态 ${updated.status}）`)
    }
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 动作中文名（提示文案用）。 */
function actionLabel(action: string): string {
  switch (action) {
    case 'review':
      return '送审'
    case 'approve':
      return '批准发布'
    case 'reject':
      return '驳回'
    case 'publish':
      return '发布'
    case 'deprecate':
      return '停用'
    default:
      return '执行'
  }
}

/** 打开上报对话框（默认带一行的字段模板）。 */
function openSubmit(): void {
  dialog.summary = ''
  dialog.fieldsText = JSON.stringify(
    [
      {
        field_code: 'person_name',
        field_name: '姓名',
        field_type: 'string',
        is_nullable: true,
        is_qc_enabled: true,
        is_exportable: true,
        field_order: 1,
        description: '示例字段，请按实际契约修改',
      },
    ],
    null,
    2,
  )
  dialog.visible = true
}

/**
 * 提交契约。
 *
 * 字段以 JSON 数组提交（与 `dto.ContractField` 同构）；解析失败或字段非法时明确报错，
 * 不做静默容错——契约字段直接决定采集表结构（06 §十）。
 */
async function submit(): Promise<void> {
  let fields: ContractField[]
  try {
    fields = JSON.parse(dialog.fieldsText)
    if (!Array.isArray(fields) || fields.length === 0) {
      throw new Error('字段列表不能为空')
    }
  } catch (error) {
    ElMessage.error(`字段 JSON 解析失败：${(error as Error).message}`)
    return
  }
  dialog.saving = true
  try {
    const result = await submitContract(assetId.value, {
      change_summary: dialog.summary || undefined,
      fields,
    })
    lastChanges.value = result.changes
    const summary = summarizeChanges(result.changes)
    if (result.auto_published) {
      ElMessage.success(
        `兼容变更已自动发布（${changeGradeLabel(result.change_grade)}）：${summary.text}`,
      )
    } else if (result.requires_review) {
      ElMessage.warning(
        `不兼容变更已进入评审（${changeGradeLabel(result.change_grade)}）：${summary.text}`,
      )
    } else {
      ElMessage.success(`契约已上报：${summary.text}`)
    }
    dialog.visible = false
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    dialog.saving = false
  }
}

onMounted(load)
watch(assetCode, load)
</script>

<template>
  <div v-loading="loading" class="asset-contracts">
    <el-card shadow="never">
      <template #header>
        <div class="asset-contracts__header">
          <span>契约版本管理 · {{ assetCode }}</span>
          <div class="asset-contracts__actions">
            <el-tooltip
              v-if="canSubmit && pendingVersion"
              :content="`存在未发布版本 v${pendingVersion.version}（${contractStatusLabel(pendingVersion.status)}）：请先完成评审并发布后再上报新版本（06 §十一 C-1）`"
              placement="bottom"
            >
              <span>
                <el-button type="primary" size="small" :icon="Upload" disabled
                  >上报新契约</el-button
                >
              </span>
            </el-tooltip>
            <el-button
              v-else-if="canSubmit"
              type="primary"
              size="small"
              :icon="Upload"
              @click="openSubmit"
            >
              上报新契约
            </el-button>
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
          </div>
        </div>
      </template>

      <el-alert
        v-if="pendingVersion"
        class="asset-contracts__notice"
        type="info"
        :closable="false"
        show-icon
        :title="`当前有未发布版本 v${pendingVersion.version}（${contractStatusLabel(pendingVersion.status)}）：完成评审并发布后才能上报下一版（06 §十一 C-1：published 不可变，新变更一律新版本）`"
      />

      <el-table
        :data="contracts"
        size="small"
        border
        highlight-current-row
        @current-change="selectContract"
      >
        <el-table-column prop="version" label="版本" width="100" />
        <el-table-column label="状态" width="110">
          <template #default="{ row }"><StatusTag :status="row.status" /></template>
        </el-table-column>
        <el-table-column label="变更级别" width="150">
          <template #default="{ row }">{{ changeGradeLabel(row.change_grade) }}</template>
        </el-table-column>
        <el-table-column prop="change_summary" label="变更说明" min-width="180" />
        <el-table-column prop="submitted_by" label="提交人" width="110" />
        <el-table-column label="提交时间" width="170">
          <template #default="{ row }">{{ formatDateTime(row.submitted_at) }}</template>
        </el-table-column>
        <el-table-column prop="reviewed_by" label="评审人" width="110" />
        <el-table-column prop="review_comment" label="评审意见" min-width="160" />
        <el-table-column label="发布时间" width="170">
          <template #default="{ row }">{{ formatDateTime(row.published_at) }}</template>
        </el-table-column>
      </el-table>

      <el-empty v-if="contracts.length === 0" description="该资产还没有契约版本" :image-size="70" />
    </el-card>

    <el-card v-if="selected" shadow="never" class="asset-contracts__section">
      <template #header>
        <div class="asset-contracts__header">
          <span>v{{ selected.version }} 字段（{{ selected.fields?.length ?? 0 }}）</span>
          <div class="asset-contracts__actions">
            <el-button
              v-if="canReview && actions.canReview"
              size="small"
              @click="runAction('review')"
            >
              送审
            </el-button>
            <el-button
              v-if="canReview && actions.canApprove"
              type="primary"
              size="small"
              @click="runAction('approve')"
            >
              批准并发布
            </el-button>
            <el-button
              v-if="canReview && actions.canReject"
              size="small"
              @click="runAction('reject')"
            >
              驳回
            </el-button>
            <el-button
              v-if="canPublish && actions.canPublish"
              type="primary"
              size="small"
              @click="runAction('publish')"
            >
              直接发布
            </el-button>
            <el-button
              v-if="canDeprecate && actions.canDeprecate"
              type="danger"
              size="small"
              @click="runAction('deprecate')"
            >
              停用
            </el-button>
          </div>
        </div>
      </template>

      <el-table :data="selected.fields ?? []" size="small" border>
        <el-table-column prop="field_order" label="#" width="60" />
        <el-table-column prop="field_code" label="字段编码" min-width="160" />
        <el-table-column prop="field_name" label="字段名" min-width="130" />
        <el-table-column label="类型" width="110">
          <template #default="{ row }">{{ fieldTypeLabel(row.field_type) }}</template>
        </el-table-column>
        <el-table-column prop="physical_column_name" label="物理列" width="150" />
        <el-table-column label="可空" width="70">
          <template #default="{ row }">{{ row.is_nullable ? '是' : '否' }}</template>
        </el-table-column>
        <el-table-column prop="sensitivity_level" label="敏感级别" width="110" />
        <el-table-column prop="description" label="说明" min-width="150" />
      </el-table>
    </el-card>

    <el-card v-if="lastChanges" shadow="never" class="asset-contracts__section">
      <template #header>最近一次上报的字段变化</template>
      <el-alert
        :type="lastChanges.is_initial ? 'info' : 'warning'"
        :closable="false"
        show-icon
        :title="summarizeChanges(lastChanges).text"
      />
      <el-descriptions class="asset-contracts__changes" :column="1" border size="small">
        <el-descriptions-item v-if="(lastChanges.added ?? []).length" label="新增字段">
          {{ (lastChanges.added ?? []).map((item) => item.field_code).join('、') }}
        </el-descriptions-item>
        <el-descriptions-item v-if="(lastChanges.removed ?? []).length" label="删除字段">
          {{ (lastChanges.removed ?? []).map((item) => item.field_code).join('、') }}
        </el-descriptions-item>
        <el-descriptions-item v-if="(lastChanges.modified ?? []).length" label="修改字段">
          <div v-for="item in lastChanges.modified ?? []" :key="item.field_code">
            {{ item.field_code }}：{{ fieldChangeLabel(item.kind) }}（{{ item.before }} →
            {{ item.after }}）
          </div>
        </el-descriptions-item>
        <el-descriptions-item v-if="(lastChanges.renamed ?? []).length" label="重命名字段">
          <div v-for="item in lastChanges.renamed ?? []" :key="item.from_code">
            {{ item.from_code }} → {{ item.to_code }}（列 {{ item.column }}）
          </div>
        </el-descriptions-item>
      </el-descriptions>
    </el-card>

    <el-dialog v-model="dialog.visible" title="上报新契约" width="720px">
      <el-form label-width="90px">
        <el-form-item label="变更说明">
          <el-input v-model="dialog.summary" placeholder="如：新增体检机构字段" />
        </el-form-item>
        <el-form-item label="字段 JSON">
          <el-input
            v-model="dialog.fieldsText"
            type="textarea"
            :rows="16"
            placeholder='[{"field_code":"person_name","field_type":"string","field_order":1}]'
          />
        </el-form-item>
      </el-form>
      <el-alert
        type="info"
        :closable="false"
        show-icon
        title="兼容变更（patch/minor）按配置自动发布并执行 DDL；不兼容变更（major）进入评审，需 asset:contract.review 批准（06 §十二/§十五）。"
      />
      <template #footer>
        <el-button @click="dialog.visible = false">取消</el-button>
        <el-button type="primary" :loading="dialog.saving" @click="submit">提交</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.asset-contracts__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.asset-contracts__actions {
  display: flex;
  gap: 8px;
}

.asset-contracts__notice {
  margin-bottom: 8px;
}

.asset-contracts__section {
  margin-top: 12px;
}

.asset-contracts__changes {
  margin-top: 8px;
}
</style>
