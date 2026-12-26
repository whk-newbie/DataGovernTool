<script setup lang="ts">
/**
 * 规则变更审批页（000026；25 §三，菜单归入「质控配置」）。
 *
 * 能力：
 *   ① 列表：状态 / 规则关键字筛选 + 「全部申请 / 我的申请」视角 + 分页（严格租户边界由后端保证）；
 *   ② 详情：申请原因、提交人/时间、审批人/意见/时间、发布时间；
 *   ③ 动作：具备 qc_rule:publish 且不是提交人时可「通过 / 驳回」（意见/原因必填）；
 *      提交人可撤回自己的待审申请（qc_rule:edit）；提交人不能审批自己的申请（职责分离）；
 *   ④ 通过时复用后端发布闸口：闸口未通过会返回逐项明细，申请保持待审（页面原样展示失败项）。
 */
import { Check, Close, Refresh, RefreshLeft, Search, View } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  approveRuleChangeRequest,
  getRuleChangeRequest,
  listRuleChangeRequests,
  rejectRuleChangeRequest,
  RULE_CHANGE_STATUSES,
  withdrawRuleChangeRequest,
  type RuleChangeRequest,
} from '@/api/qcRuleApproval'
import { gateReportFromError, type PublishRuleReport } from '@/api/qcConfig'
import ListPagination from '@/components/ListPagination.vue'
import { usePagination } from '@/composables/usePagination'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import { describeGateItem, summarizeGate } from '@/views/Qc/gate'
import {
  canReviewRuleChange,
  canWithdrawRuleChange,
  isRuleChangeStatus,
  ruleChangeStatusLabel,
  ruleChangeStatusType,
  validateDecisionComment,
} from '@/views/Qc/ruleApproval'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

const canPublish = computed(() => authStore.hasPermission('qc_rule:publish'))
const canEdit = computed(() => authStore.hasPermission('qc_rule:edit'))
const username = computed(() => authStore.user?.username ?? '')

/** 视角：all=租户内全部申请（默认）；mine=我的申请。 */
const view = ref<'all' | 'mine'>('all')
const filters = reactive({ status: '', keyword: '' })
const loading = ref(false)
const rows = ref<RuleChangeRequest[]>([])
const total = ref(0)
const pager = usePagination('qc-rule-approvals')

/** 加载列表（后端按租户 + 筛选条件分页）。 */
async function load(resetPage = false): Promise<void> {
  if (resetPage) {
    pager.resetToFirstPage()
  }
  loading.value = true
  try {
    const result = await listRuleChangeRequests({
      status: filters.status || undefined,
      keyword: filters.keyword.trim() || undefined,
      scope: view.value,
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

/** 切换视角（回第一页重新查询）。 */
function switchView(next: 'all' | 'mine'): void {
  view.value = next
  void load(true)
}

/** 重置筛选条件。 */
function resetFilters(): void {
  filters.status = ''
  filters.keyword = ''
  view.value = 'all'
  void load(true)
}

/** 详情对话框。 */
const detailDialog = reactive({
  visible: false,
  loading: false,
  item: null as RuleChangeRequest | null,
})

/** 打开详情（重新拉取最新状态，避免列表数据过期）。 */
async function openDetail(row: RuleChangeRequest): Promise<void> {
  detailDialog.visible = true
  detailDialog.loading = true
  detailDialog.item = row
  try {
    detailDialog.item = await getRuleChangeRequest(row.request_id)
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    detailDialog.loading = false
  }
}

/** 当前行的动作可用性（权限 + 状态 + 职责分离）。 */
function actionsOf(row: RuleChangeRequest): { canReview: boolean; canWithdraw: boolean } {
  return {
    canReview: canReviewRuleChange(row, username.value, canPublish.value),
    canWithdraw: canWithdrawRuleChange(row, username.value, canEdit.value),
  }
}

/** 通过申请（必须填审批意见；闸口未通过时展示逐项明细并保持待审）。 */
async function approve(row: RuleChangeRequest): Promise<void> {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt(
      `通过申请 #${row.request_id}（${row.rule_code} ${row.rule_name ?? ''}）？\n` +
        '通过后将立即复用发布闸口发布该规则；若闸口未通过，申请保持待审并显示失败明细' +
        '（待审期间草稿不可编辑，需先驳回，由提交人按意见修改后重新提交审批）。',
      '通过规则变更申请',
      {
        inputPlaceholder: '审批意见（必填，写入申请单与审计）',
        inputValidator: (value: string) => validateDecisionComment(value, 'approve') ?? true,
      },
    )
    comment = result.value
  } catch {
    return
  }
  try {
    await approveRuleChangeRequest(row.request_id, comment)
    ElMessage.success('已通过：规则已按发布闸口发布')
    await load()
    if (detailDialog.visible) {
      await openDetail(row)
    }
  } catch (error) {
    const apiError = error as ApiError
    const report = gateReportFromError(apiError.details)
    if (report) {
      gateDialog.visible = true
      gateDialog.requestID = row.request_id
      gateDialog.report = report
      await load()
      return
    }
    ElMessage.error(apiError.message)
  }
}

/** 驳回申请（必须填驳回原因）。 */
async function reject(row: RuleChangeRequest): Promise<void> {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt(
      `驳回申请 #${row.request_id}（${row.rule_code} ${row.rule_name ?? ''}）？驳回后规则保持草稿，提交人可修改后重新提交。`,
      '驳回规则变更申请',
      {
        inputPlaceholder: '驳回原因（必填）',
        inputValidator: (value: string) => validateDecisionComment(value, 'reject') ?? true,
        type: 'warning',
      },
    )
    comment = result.value
  } catch {
    return
  }
  try {
    await rejectRuleChangeRequest(row.request_id, comment)
    ElMessage.success('已驳回')
    await load()
    if (detailDialog.visible) {
      await openDetail(row)
    }
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 撤回自己的待审申请。 */
async function withdraw(row: RuleChangeRequest): Promise<void> {
  try {
    await ElMessageBox.confirm(
      `撤回申请 #${row.request_id}（${row.rule_code}）？撤回后规则保持草稿，可重新提交审批。`,
      '撤回规则变更申请',
      { type: 'warning' },
    )
  } catch {
    return
  }
  try {
    await withdrawRuleChangeRequest(row.request_id)
    ElMessage.success('已撤回')
    await load()
    if (detailDialog.visible) {
      await openDetail(row)
    }
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 发布闸口未通过对话框（申请保持待审）。 */
const gateDialog = reactive({
  visible: false,
  requestID: 0,
  report: null as PublishRuleReport | null,
})
const gateSummary = computed(() => summarizeGate(gateDialog.report))
const describeItem = describeGateItem

/** 从规则页/详情页跳转过来时带上 keyword/status（如「去审批」链接）。 */
function applyRouteQuery(): void {
  const keyword = String(route.query.keyword ?? route.query.rule_code ?? '').trim()
  if (keyword) {
    filters.keyword = keyword
  }
  const status = String(route.query.status ?? '').trim()
  if (isRuleChangeStatus(status)) {
    filters.status = status
  }
}

function goRules(): void {
  void router.push('/qc/rules')
}

onMounted(() => {
  applyRouteQuery()
  void load()
})
</script>

<template>
  <div class="rule-approval">
    <el-card shadow="never">
      <template #header>
        <div class="rule-approval__header">
          <span>规则变更审批（{{ total }}）</span>
          <div class="rule-approval__actions">
            <el-button size="small" :icon="Refresh" @click="load()">刷新</el-button>
            <el-button size="small" :icon="View" @click="goRules">查看质控规则</el-button>
          </div>
        </div>
      </template>

      <el-alert
        class="rule-approval__notice"
        type="info"
        :closable="false"
        show-icon
        title="规则变更审批流程：当平台配置开启「质控规则修改是否需要审批」时，规则发布必须先由具备 qc_rule:edit 权限的用户提交申请，再由其他具备 qc_rule:publish 权限的用户审批通过后自动发布；提交人不能审批自己的申请；待审期间该草稿不可编辑/删除（保证审批内容与发布内容一致）。"
      />

      <el-radio-group :model-value="view" size="small" @change="switchView($event as 'all' | 'mine')">
        <el-radio-button value="all">全部申请</el-radio-button>
        <el-radio-button value="mine">我的申请</el-radio-button>
      </el-radio-group>
      <span v-if="!canPublish" class="rule-approval__hint">
        当前账号无 qc_rule:publish 权限：可查看与撤回自己的待审申请，不能审批。
      </span>

      <el-form inline class="rule-approval__filters" @submit.prevent="load(true)">
        <el-form-item label="状态">
          <el-select v-model="filters.status" clearable placeholder="全部" style="width: 130px">
            <el-option
              v-for="status in RULE_CHANGE_STATUSES"
              :key="status"
              :label="ruleChangeStatusLabel(status)"
              :value="status"
            />
          </el-select>
        </el-form-item>
        <el-form-item label="规则">
          <el-input
            v-model="filters.keyword"
            clearable
            placeholder="规则编码 / 名称"
            style="width: 220px"
          />
        </el-form-item>
        <el-form-item>
          <el-button type="primary" size="small" :icon="Search" :loading="loading" @click="load(true)">
            查询
          </el-button>
          <el-button size="small" @click="resetFilters">重置</el-button>
        </el-form-item>
      </el-form>

      <el-table v-loading="loading" :data="rows" size="small" border stripe>
        <el-table-column prop="request_id" label="#" width="70" />
        <el-table-column label="规则" min-width="200">
          <template #default="{ row }">
            <div>{{ row.rule_code }} · {{ row.rule_name || '—' }}</div>
            <div class="rule-approval__muted">版本 {{ row.rule_version || '—' }}</div>
          </template>
        </el-table-column>
        <el-table-column label="状态" width="100">
          <template #default="{ row }">
            <el-tag :type="ruleChangeStatusType(row.status)" size="small" effect="plain">
              {{ ruleChangeStatusLabel(row.status) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column label="提交" min-width="190">
          <template #default="{ row }">
            <div>{{ row.submitted_by }}</div>
            <div class="rule-approval__muted">{{ formatDateTime(row.submitted_at) }}</div>
          </template>
        </el-table-column>
        <el-table-column label="审批" min-width="220">
          <template #default="{ row }">
            <template v-if="row.reviewed_by">
              <div>{{ row.reviewed_by }}</div>
              <div class="rule-approval__muted">
                {{ formatDateTime(row.reviewed_at) }} · {{ row.review_comment || '—' }}
              </div>
            </template>
            <span v-else class="rule-approval__muted">—</span>
          </template>
        </el-table-column>
        <el-table-column label="发布时间" width="170">
          <template #default="{ row }">
            {{ row.published_at ? formatDateTime(row.published_at) : '—' }}
          </template>
        </el-table-column>
        <el-table-column label="操作" width="230" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" size="small" :icon="View" @click="openDetail(row)">
              详情
            </el-button>
            <template v-if="actionsOf(row).canReview">
              <el-button link type="success" size="small" :icon="Check" @click="approve(row)">
                通过
              </el-button>
              <el-button link type="danger" size="small" :icon="Close" @click="reject(row)">
                驳回
              </el-button>
            </template>
            <el-button
              v-if="actionsOf(row).canWithdraw"
              link
              size="small"
              :icon="RefreshLeft"
              @click="withdraw(row)"
            >
              撤回
            </el-button>
          </template>
        </el-table-column>
      </el-table>

      <el-empty
        v-if="rows.length === 0 && !loading"
        description="没有符合条件的规则变更申请"
        :image-size="70"
      />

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

    <!-- 详情 -->
    <el-dialog v-model="detailDialog.visible" title="规则变更申请详情" width="680px">
      <div v-loading="detailDialog.loading">
        <template v-if="detailDialog.item">
          <el-descriptions :column="2" border size="small">
            <el-descriptions-item label="申请编号">
              #{{ detailDialog.item.request_id }}
            </el-descriptions-item>
            <el-descriptions-item label="状态">
              <el-tag :type="ruleChangeStatusType(detailDialog.item.status)" size="small" effect="plain">
                {{ ruleChangeStatusLabel(detailDialog.item.status) }}
              </el-tag>
            </el-descriptions-item>
            <el-descriptions-item label="规则编码">
              {{ detailDialog.item.rule_code }}
            </el-descriptions-item>
            <el-descriptions-item label="规则名">
              {{ detailDialog.item.rule_name || '—' }}
            </el-descriptions-item>
            <el-descriptions-item label="版本">
              {{ detailDialog.item.rule_version || '—' }}
            </el-descriptions-item>
            <el-descriptions-item label="规则版本 ID">
              {{ detailDialog.item.rule_version_id }}
            </el-descriptions-item>
            <el-descriptions-item label="提交人">
              {{ detailDialog.item.submitted_by }}
            </el-descriptions-item>
            <el-descriptions-item label="提交时间">
              {{ formatDateTime(detailDialog.item.submitted_at) }}
            </el-descriptions-item>
            <el-descriptions-item label="审批人">
              {{ detailDialog.item.reviewed_by || '—' }}
            </el-descriptions-item>
            <el-descriptions-item label="审批时间">
              {{ formatDateTime(detailDialog.item.reviewed_at) }}
            </el-descriptions-item>
            <el-descriptions-item label="发布时间">
              {{ formatDateTime(detailDialog.item.published_at) }}
            </el-descriptions-item>
            <el-descriptions-item label="审批意见 / 驳回原因" :span="2">
              {{ detailDialog.item.review_comment || '—' }}
            </el-descriptions-item>
            <el-descriptions-item label="变更原因" :span="2">
              {{ detailDialog.item.reason }}
            </el-descriptions-item>
          </el-descriptions>
        </template>
      </div>
      <template #footer>
        <el-button size="small" @click="detailDialog.visible = false">关闭</el-button>
      </template>
    </el-dialog>

    <!-- 发布闸口未通过明细（申请保持待审） -->
    <el-dialog v-model="gateDialog.visible" title="发布闸口未通过（申请保持待审）" width="640px">
      <el-alert
        type="warning"
        :closable="false"
        show-icon
        class="rule-approval__notice"
        :title="`申请 #${gateDialog.requestID} 未通过规则发布闸口：申请仍为待审，规则仍为草稿。待审期间草稿不可编辑——请驳回并按意见修改规则后重新提交审批（仅复核清位等非内容前置条件满足时可直接重新批准）。`"
      />
      <template v-if="gateDialog.report">
        <el-alert
          :type="gateSummary.passed ? 'success' : 'warning'"
          :closable="false"
          show-icon
          :title="gateSummary.passed ? '发布闸口通过' : '发布闸口未通过'"
          class="rule-approval__notice"
        />
        <el-table :data="gateDialog.report.items" size="small" border>
          <el-table-column label="检查项" min-width="230">
            <template #default="{ row }">{{ describeItem(row) }}</template>
          </el-table-column>
          <el-table-column label="结论" width="100">
            <template #default="{ row }">
              <el-tag v-if="row.skipped" type="info" size="small" effect="plain">跳过</el-tag>
              <el-tag v-else :type="row.passed ? 'success' : 'danger'" size="small" effect="plain">
                {{ row.passed ? '通过' : '未通过' }}
              </el-tag>
            </template>
          </el-table-column>
        </el-table>
      </template>
      <template #footer>
        <el-button size="small" @click="gateDialog.visible = false">关闭</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.rule-approval__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.rule-approval__actions {
  display: flex;
  gap: 8px;
}

.rule-approval__notice {
  margin-bottom: 8px;
}

.rule-approval__hint {
  margin-left: 10px;
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}

.rule-approval__filters {
  margin: 8px 0;
}

.rule-approval__muted {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}
</style>
