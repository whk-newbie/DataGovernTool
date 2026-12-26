<script setup lang="ts">
/**
 * 目标系统凭证管理（25 §3.6 `/system/credentials`；20 §七；迁移 000027）。
 *
 * 定位：管理「平台/Agent↔目标业务系统」的凭证**引用**（secret 引用），不管理、不接收、不显示明文：
 *   - 登记：只填引用（env:变量名 / file:///绝对路径 / vault://挂载名/路径#字段名），明文放外部 secret 存储；
 *   - 轮换：登记新引用并推进版本，旧版本退役保留（可追溯）；
 *   - 吊销：终态、不可恢复（原因必填写入审计；记录与版本历史保留）；
 *   - 可用性检查：只回答引用当前是否可解析，**不返回/不显示密钥值**。
 *
 * 权限：setting:manage（25 §3.6）；凭证按租户隔离，平台管理员需先在页面顶部选择目标租户。
 * 边界：本页只管理引用，不显示解析值；Agent 运行时在服务端启用凭证获取后可按名称取用凭证，
 * 每次取用写 credential.use 审计（不含值）；引用可用性检查只回答"能否解析"。
 */
import { Lock, Plus, Refresh, RefreshRight, Search, View } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'

import {
  checkCredentialRef,
  createCredential,
  getCredential,
  listCredentials,
  revokeCredential,
  rotateCredential,
  updateCredential,
  type Credential,
  type CredentialDetail,
  type CredentialRefCheck,
} from '@/api/credentials'
import ListPagination from '@/components/ListPagination.vue'
import { usePagination } from '@/composables/usePagination'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  SECRET_REF_FORMATS_TEXT,
  SECRET_REF_NOTICE,
  buildCreatePayload,
  buildRotatePayload,
  buildUpdatePayload,
  canOperate,
  credentialStatusLabel,
  credentialStatusTagType,
  emptyCredentialForm,
  nextRotationHint,
  revokeConfirmMessage,
  rotateConfirmMessage,
  toIsoInput,
  validateCredentialName,
  validateSecretRef,
  versionStatusLabel,
  versionStatusTagType,
  type CredentialForm,
  type RotateForm,
} from '@/views/System/credentials'

const authStore = useAuthStore()
const tenantStore = useTenantStore()
const pager = usePagination('system-credentials')

const credentials = ref<Credential[]>([])
const total = ref(0)
const loading = ref(false)
const filters = reactive({ keyword: '', status: '' })

/** 平台管理员未选择目标租户时：凭证按租户隔离，全部操作都要先选租户。 */
const needsTenant = computed(() => authStore.isPlatformAdmin && !tenantStore.hasTarget)

/** 错误提示（附 trace_id 便于排障）。 */
function showError(error: unknown): void {
  const apiError = error as ApiError
  ElMessage.error(
    `${apiError.message}${apiError.traceId ? `（trace_id: ${apiError.traceId}）` : ''}`,
  )
}

/** 加载列表。 */
async function load(): Promise<void> {
  if (needsTenant.value) {
    credentials.value = []
    total.value = 0
    pager.setTotal(0)
    return
  }
  loading.value = true
  try {
    const result = await listCredentials({
      keyword: filters.keyword.trim() || undefined,
      status: filters.status || undefined,
      page: pager.page.value,
      page_size: pager.pageSize.value,
    })
    credentials.value = result.items ?? []
    total.value = result.total ?? 0
    pager.setTotal(total.value)
  } catch (error) {
    showError(error)
  } finally {
    loading.value = false
  }
}

/** 筛选：回到第 1 页再查。 */
function search(): void {
  pager.resetToFirstPage()
  void load()
}

/** 重置筛选。 */
function resetFilters(): void {
  filters.keyword = ''
  filters.status = ''
  search()
}

// ---------------- 登记 ----------------
const createDialog = reactive({ visible: false, saving: false })
const createForm = reactive<CredentialForm>(emptyCredentialForm())
const createCheck = ref<CredentialRefCheck | null>(null)
const checking = ref(false)

function openCreate(): void {
  Object.assign(createForm, emptyCredentialForm())
  createCheck.value = null
  createDialog.visible = true
}

/** 调用无状态可用性检查（只返回布尔/原因，不返回密钥值）。 */
async function runRefCheck(
  rawRef: string,
  apply: (result: CredentialRefCheck) => void,
): Promise<void> {
  const error = validateSecretRef(rawRef)
  if (error) {
    ElMessage.warning(error)
    return
  }
  checking.value = true
  try {
    const result = await checkCredentialRef(rawRef.trim())
    apply(result)
    if (result.resolvable) {
      ElMessage.success('引用当前可解析（不会显示解析后的值）')
    } else {
      ElMessage.warning(`引用当前不可解析：${result.reason || '未知原因'}`)
    }
  } catch (error) {
    showError(error)
  } finally {
    checking.value = false
  }
}

async function submitCreate(): Promise<void> {
  const nameError = validateCredentialName(createForm.name)
  if (nameError) {
    ElMessage.warning(nameError)
    return
  }
  const refError = validateSecretRef(createForm.secretRef)
  if (refError) {
    ElMessage.warning(refError)
    return
  }
  createDialog.saving = true
  try {
    await createCredential(buildCreatePayload(createForm))
    ElMessage.success('凭证已登记：只登记了引用，未保存明文')
    createDialog.visible = false
    await load()
  } catch (error) {
    showError(error)
  } finally {
    createDialog.saving = false
  }
}

// ---------------- 修改元数据（不可改引用） ----------------
const editDialog = reactive({ visible: false, saving: false, credentialID: 0 })
const editForm = reactive<CredentialForm>(emptyCredentialForm())

function openEdit(row: Credential): void {
  Object.assign(editForm, {
    name: row.name,
    targetSystem: row.target_system ?? '',
    description: row.description ?? '',
    secretRef: '',
    nextRotationAt: toIsoInput(row.next_rotation_at),
  })
  editDialog.credentialID = row.credential_id
  editDialog.visible = true
}

async function submitEdit(): Promise<void> {
  const nameError = validateCredentialName(editForm.name)
  if (nameError) {
    ElMessage.warning(nameError)
    return
  }
  editDialog.saving = true
  try {
    await updateCredential(editDialog.credentialID, buildUpdatePayload(editForm))
    ElMessage.success('凭证信息已更新（引用未改动；如需换引用请用「轮换」）')
    editDialog.visible = false
    await load()
  } catch (error) {
    showError(error)
  } finally {
    editDialog.saving = false
  }
}

// ---------------- 轮换 ----------------
const rotateDialog = reactive({
  visible: false,
  saving: false,
  credential: null as Credential | null,
})
const rotateForm = reactive<RotateForm>({ secretRef: '', reason: '', nextRotationAt: '' })
const rotateCheck = ref<CredentialRefCheck | null>(null)

function openRotate(row: Credential): void {
  rotateDialog.credential = row
  rotateForm.secretRef = ''
  rotateForm.reason = ''
  rotateForm.nextRotationAt = toIsoInput(row.next_rotation_at)
  rotateCheck.value = null
  rotateDialog.visible = true
}

async function submitRotate(): Promise<void> {
  const target = rotateDialog.credential
  if (!target) {
    return
  }
  const refError = validateSecretRef(rotateForm.secretRef)
  if (refError) {
    ElMessage.warning(refError)
    return
  }
  if (rotateForm.secretRef.trim() === target.secret_ref) {
    ElMessage.warning('新引用必须与当前引用不同：轮换会登记新引用并推进版本')
    return
  }
  try {
    await ElMessageBox.confirm(rotateConfirmMessage(target), '轮换确认', {
      type: 'warning',
      confirmButtonText: '确认轮换',
      cancelButtonText: '取消',
    })
  } catch {
    return
  }
  rotateDialog.saving = true
  try {
    const updated = await rotateCredential(target.credential_id, buildRotatePayload(rotateForm))
    ElMessage.success(`已轮换到 v${updated.current_version}（旧版本已退役并保留）`)
    rotateDialog.visible = false
    await load()
    if (detail.data?.credential_id === target.credential_id) {
      await refreshDetail(target.credential_id)
    }
  } catch (error) {
    showError(error)
  } finally {
    rotateDialog.saving = false
  }
}

// ---------------- 吊销（二次确认；不可恢复） ----------------
async function revoke(row: Credential): Promise<void> {
  if (!canOperate(row)) {
    ElMessage.warning('凭证已吊销，不可恢复')
    return
  }
  let reason = ''
  try {
    const result = await ElMessageBox.prompt(revokeConfirmMessage(row), '吊销凭证', {
      inputPlaceholder: '吊销原因（必填，写入审计）',
      inputValidator: (value: string) => (value?.trim() ? true : '原因必填'),
      type: 'warning',
      confirmButtonText: '下一步',
      cancelButtonText: '取消',
    })
    reason = (result.value ?? '').trim()
  } catch {
    return
  }
  try {
    await ElMessageBox.confirm(
      `最后确认：吊销「${row.name}」后不可恢复，且不能再修改、轮换或重复吊销。`,
      '最终确认',
      { type: 'warning', confirmButtonText: '确认吊销', cancelButtonText: '返回' },
    )
  } catch {
    return
  }
  try {
    await revokeCredential(row.credential_id, { reason })
    ElMessage.success('凭证已吊销：记录与版本历史已保留，不可恢复')
    await load()
    if (detail.visible && detail.data?.credential_id === row.credential_id) {
      await refreshDetail(row.credential_id)
    }
  } catch (error) {
    showError(error)
  }
}

// ---------------- 详情（元数据 + 版本历史） ----------------
const detail = reactive({
  visible: false,
  loading: false,
  data: null as CredentialDetail | null,
})

async function refreshDetail(credentialID: number): Promise<void> {
  detail.loading = true
  try {
    detail.data = await getCredential(credentialID)
  } catch (error) {
    showError(error)
  } finally {
    detail.loading = false
  }
}

async function openDetail(row: Credential): Promise<void> {
  detail.visible = true
  detail.data = null
  await refreshDetail(row.credential_id)
}

/** 检查当前凭证的引用是否可解析（只调用无状态检查，不显示值）。 */
async function checkCurrent(row: Credential): Promise<void> {
  await runRefCheck(row.secret_ref, () => undefined)
}

onMounted(load)
</script>

<template>
  <div class="credentials">
    <el-card shadow="never">
      <template #header>
        <div class="credentials__header">
          <span>目标系统凭证（{{ total }}）</span>
          <div class="credentials__actions">
            <el-button
              v-permission="'setting:manage'"
              size="small"
              type="primary"
              :icon="Plus"
              :disabled="needsTenant"
              @click="openCreate"
              >登记凭证</el-button
            >
            <el-button size="small" :icon="Refresh" :loading="loading" @click="load"
              >刷新</el-button
            >
          </div>
        </div>
      </template>

      <el-alert
        class="credentials__notice"
        type="info"
        :closable="false"
        show-icon
        :title="SECRET_REF_NOTICE"
      >
        <template #default>
          <span class="credentials__muted">
            只登记 secret 引用（{{ SECRET_REF_FORMATS_TEXT }}），明文放外部 secret 存储 （Vault/KMS
            或挂载的密钥文件）。引用不是密钥本身，本页不接收、不显示解析后的值；
            引用可用性检查只返回"能否解析"，不返回密钥值。vault:// 解析需要后端配置 Vault 连接
            （DGP_VAULT_ADDRESS / DGP_VAULT_TOKEN_REF）；未配置时登记仍可保存，可用性检查会提示不可解析。
            Agent 运行时在服务端启用凭证获取后可按名称取用凭证，每次取用写 credential.use 审计，审计只含引用/用途；
            本页仍不显示任何解析后的值。
          </span>
        </template>
      </el-alert>

      <el-alert
        v-if="needsTenant"
        class="credentials__notice"
        type="warning"
        :closable="false"
        show-icon
        title="凭证按租户隔离：请先在页面顶部选择目标租户，再管理凭证。"
      />

      <el-form :inline="true" @submit.prevent="search">
        <el-form-item label="关键字">
          <el-input
            v-model="filters.keyword"
            clearable
            placeholder="名称 / 目标系统 / 引用 / 说明"
            style="width: 260px"
          />
        </el-form-item>
        <el-form-item label="状态">
          <el-select v-model="filters.status" clearable placeholder="全部" style="width: 130px">
            <el-option label="启用" value="active" />
            <el-option label="已吊销" value="revoked" />
          </el-select>
        </el-form-item>
        <el-form-item>
          <el-button
            type="primary"
            :icon="Search"
            :loading="loading"
            :disabled="needsTenant"
            @click="search"
            >查询</el-button
          >
          <el-button @click="resetFilters">重置</el-button>
        </el-form-item>
      </el-form>

      <el-table v-loading="loading" :data="credentials" stripe>
        <el-table-column label="凭证名称" min-width="170">
          <template #default="{ row }">
            <div class="credentials__name">{{ row.name }}</div>
            <div v-if="row.description" class="credentials__muted">{{ row.description }}</div>
          </template>
        </el-table-column>
        <el-table-column label="目标系统" min-width="120">
          <template #default="{ row }">{{ row.target_system || '—' }}</template>
        </el-table-column>
        <el-table-column label="当前引用（不是密钥）" min-width="220">
          <template #default="{ row }">
            <code class="credentials__ref">{{ row.secret_ref }}</code>
          </template>
        </el-table-column>
        <el-table-column label="版本" width="80">
          <template #default="{ row }">v{{ row.current_version }}</template>
        </el-table-column>
        <el-table-column label="状态" width="100">
          <template #default="{ row }">
            <el-tag :type="credentialStatusTagType(row.status)" size="small" effect="plain">
              {{ credentialStatusLabel(row.status) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column label="最近轮换" width="170">
          <template #default="{ row }">{{ formatDateTime(row.last_rotated_at) }}</template>
        </el-table-column>
        <el-table-column label="下次轮换" width="150">
          <template #default="{ row }">
            <span v-if="row.next_rotation_at">
              {{ formatDateTime(row.next_rotation_at) }}
              <el-tag
                v-if="nextRotationHint(row.next_rotation_at) === '已逾期'"
                type="danger"
                size="small"
                effect="plain"
                >已逾期</el-tag
              >
              <div v-else class="credentials__muted">
                {{ nextRotationHint(row.next_rotation_at) }}
              </div>
            </span>
            <span v-else class="credentials__muted">—</span>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="300" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" size="small" :icon="View" @click="openDetail(row)"
              >详情</el-button
            >
            <el-button link type="primary" size="small" :icon="Lock" @click="checkCurrent(row)"
              >检查</el-button
            >
            <el-button
              v-permission="'setting:manage'"
              link
              type="primary"
              size="small"
              :disabled="!canOperate(row)"
              @click="openEdit(row)"
              >编辑</el-button
            >
            <el-button
              v-permission="'setting:manage'"
              link
              type="warning"
              size="small"
              :icon="RefreshRight"
              :disabled="!canOperate(row)"
              @click="openRotate(row)"
              >轮换</el-button
            >
            <el-button
              v-permission="'setting:manage'"
              link
              type="danger"
              size="small"
              :disabled="!canOperate(row)"
              @click="revoke(row)"
              >吊销</el-button
            >
          </template>
        </el-table-column>
      </el-table>

      <el-empty
        v-if="!loading && credentials.length === 0"
        :description="needsTenant ? '请先选择目标租户' : '暂未登记凭证'"
        :image-size="70"
      />

      <ListPagination
        :total="total"
        :page="pager.page.value"
        :page-size="pager.pageSize.value"
        :disabled="loading || needsTenant"
        @update:page="pager.onPageChange"
        @update:page-size="pager.onSizeChange"
        @change="load()"
      />
    </el-card>

    <!-- 登记 -->
    <el-dialog
      v-model="createDialog.visible"
      title="登记目标系统凭证"
      width="600px"
      :close-on-click-modal="false"
    >
      <el-alert type="info" :closable="false" show-icon :title="SECRET_REF_NOTICE" />
      <el-form label-width="110px" size="small" class="credentials__form">
        <el-form-item label="凭证名称" required>
          <el-input v-model="createForm.name" maxlength="150" placeholder="如 广州妇幼登录凭证" />
        </el-form-item>
        <el-form-item label="目标系统">
          <el-input
            v-model="createForm.targetSystem"
            maxlength="100"
            placeholder="如 gz_jcws（可空，便于筛选）"
          />
        </el-form-item>
        <el-form-item label="密钥引用" required>
          <el-input
            v-model="createForm.secretRef"
            maxlength="500"
            placeholder="env:TARGET_PASSWORD、file:///run/secrets/target 或 vault://secret/target#password"
          />
          <div class="credentials__hint">
            只填引用，<strong>不要填密钥本身</strong>。支持 {{ SECRET_REF_FORMATS_TEXT }}。
          </div>
          <div class="credentials__check">
            <el-button
              size="small"
              :loading="checking"
              @click="runRefCheck(createForm.secretRef, (result) => (createCheck = result))"
              >检查引用可用性</el-button
            >
            <el-tag
              v-if="createCheck"
              size="small"
              :type="createCheck.resolvable ? 'success' : 'danger'"
              effect="plain"
            >
              {{
                createCheck.resolvable
                  ? '当前可解析（不显示值）'
                  : `当前不可解析：${createCheck.reason || '未知原因'}`
              }}
            </el-tag>
          </div>
        </el-form-item>
        <el-form-item label="说明">
          <el-input
            v-model="createForm.description"
            type="textarea"
            :rows="2"
            maxlength="500"
            placeholder="用途说明（如：窗口采集登录账号）"
          />
        </el-form-item>
        <el-form-item label="下次轮换时间">
          <el-date-picker
            v-model="createForm.nextRotationAt"
            type="datetime"
            value-format="YYYY-MM-DDTHH:mm:ssZ"
            placeholder="可选，仅作提醒（不自动轮换）"
            style="width: 100%"
          />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="createDialog.visible = false">取消</el-button>
        <el-button type="primary" :loading="createDialog.saving" @click="submitCreate"
          >登记</el-button
        >
      </template>
    </el-dialog>

    <!-- 修改元数据（引用只能走轮换） -->
    <el-dialog
      v-model="editDialog.visible"
      title="编辑凭证信息"
      width="560px"
      :close-on-click-modal="false"
    >
      <el-alert
        type="warning"
        :closable="false"
        show-icon
        title="此处只改元数据；密钥引用不能在这里修改——换引用请用「轮换」（会推进版本并保留旧版本）。"
      />
      <el-form label-width="110px" size="small" class="credentials__form">
        <el-form-item label="凭证名称" required>
          <el-input v-model="editForm.name" maxlength="150" />
        </el-form-item>
        <el-form-item label="目标系统">
          <el-input v-model="editForm.targetSystem" maxlength="100" placeholder="可空" />
        </el-form-item>
        <el-form-item label="说明">
          <el-input v-model="editForm.description" type="textarea" :rows="2" maxlength="500" />
        </el-form-item>
        <el-form-item label="下次轮换时间">
          <el-date-picker
            v-model="editForm.nextRotationAt"
            type="datetime"
            value-format="YYYY-MM-DDTHH:mm:ssZ"
            placeholder="清空表示不再设置提醒"
            style="width: 100%"
          />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="editDialog.visible = false">取消</el-button>
        <el-button type="primary" :loading="editDialog.saving" @click="submitEdit">保存</el-button>
      </template>
    </el-dialog>

    <!-- 轮换 -->
    <el-dialog
      v-model="rotateDialog.visible"
      :title="`轮换凭证${rotateDialog.credential ? `：${rotateDialog.credential.name}` : ''}`"
      width="620px"
      :close-on-click-modal="false"
    >
      <el-alert type="info" :closable="false" show-icon :title="SECRET_REF_NOTICE" />
      <el-form
        v-if="rotateDialog.credential"
        label-width="110px"
        size="small"
        class="credentials__form"
      >
        <el-form-item label="当前版本">
          <code class="credentials__ref">{{ rotateDialog.credential.secret_ref }}</code>
          <el-tag size="small" type="info" effect="plain" class="credentials__version-tag"
            >v{{ rotateDialog.credential.current_version }}</el-tag
          >
        </el-form-item>
        <el-form-item label="新密钥引用" required>
          <el-input
            v-model="rotateForm.secretRef"
            maxlength="500"
            placeholder="env:TARGET_PASSWORD_V2、file:///run/secrets/target-v2 或 vault://secret/target-v2#password"
          />
          <div class="credentials__hint">
            只登记新引用；请先在外部 secret 存储准备对应值。旧版本会退役并保留在版本历史中。
          </div>
          <div class="credentials__check">
            <el-button
              size="small"
              :loading="checking"
              @click="runRefCheck(rotateForm.secretRef, (result) => (rotateCheck = result))"
              >检查引用可用性</el-button
            >
            <el-tag
              v-if="rotateCheck"
              size="small"
              :type="rotateCheck.resolvable ? 'success' : 'danger'"
              effect="plain"
            >
              {{
                rotateCheck.resolvable
                  ? '当前可解析（不显示值）'
                  : `当前不可解析：${rotateCheck.reason || '未知原因'}`
              }}
            </el-tag>
          </div>
        </el-form-item>
        <el-form-item label="轮换原因">
          <el-input
            v-model="rotateForm.reason"
            maxlength="500"
            placeholder="如：季度例行轮换（选填，写入审计）"
          />
        </el-form-item>
        <el-form-item label="下次轮换时间">
          <el-date-picker
            v-model="rotateForm.nextRotationAt"
            type="datetime"
            value-format="YYYY-MM-DDTHH:mm:ssZ"
            placeholder="清空表示不再设置提醒"
            style="width: 100%"
          />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="rotateDialog.visible = false">取消</el-button>
        <el-button type="primary" :loading="rotateDialog.saving" @click="submitRotate"
          >轮换</el-button
        >
      </template>
    </el-dialog>

    <!-- 详情 + 版本历史 -->
    <el-drawer v-model="detail.visible" title="凭证详情" size="760px">
      <div v-loading="detail.loading" class="credentials__detail">
        <template v-if="detail.data">
          <el-alert
            class="credentials__notice"
            type="info"
            :closable="false"
            show-icon
            :title="SECRET_REF_NOTICE"
          />
          <el-descriptions :column="2" border size="small">
            <el-descriptions-item label="凭证名称">{{ detail.data.name }}</el-descriptions-item>
            <el-descriptions-item label="目标系统">
              {{ detail.data.target_system || '—' }}
            </el-descriptions-item>
            <el-descriptions-item label="状态">
              <el-tag
                :type="credentialStatusTagType(detail.data.status)"
                size="small"
                effect="plain"
              >
                {{ credentialStatusLabel(detail.data.status) }}
              </el-tag>
            </el-descriptions-item>
            <el-descriptions-item label="当前版本">
              v{{ detail.data.current_version }}
            </el-descriptions-item>
            <el-descriptions-item label="当前引用（不是密钥）" :span="2">
              <code class="credentials__ref">{{ detail.data.secret_ref }}</code>
            </el-descriptions-item>
            <el-descriptions-item label="说明" :span="2">
              {{ detail.data.description || '—' }}
            </el-descriptions-item>
            <el-descriptions-item label="最近轮换">
              {{ formatDateTime(detail.data.last_rotated_at) }}
            </el-descriptions-item>
            <el-descriptions-item label="下次轮换">
              {{
                detail.data.next_rotation_at ? formatDateTime(detail.data.next_rotation_at) : '—'
              }}
            </el-descriptions-item>
            <el-descriptions-item label="创建">
              {{ detail.data.created_by || '—' }} @ {{ formatDateTime(detail.data.created_at) }}
            </el-descriptions-item>
            <el-descriptions-item label="更新">
              {{ detail.data.updated_by || '—' }} @ {{ formatDateTime(detail.data.updated_at) }}
            </el-descriptions-item>
            <el-descriptions-item v-if="detail.data.status === 'revoked'" label="吊销" :span="2">
              {{ detail.data.revoked_by || '—' }} @
              {{ formatDateTime(detail.data.revoked_at) }} ——{{
                detail.data.revoke_reason || '未填写原因'
              }}
            </el-descriptions-item>
          </el-descriptions>

          <div class="credentials__versions-title">
            版本历史（轮换/吊销保留旧版本，供审计追溯；只含引用）
          </div>
          <el-table :data="detail.data.versions" size="small" stripe>
            <el-table-column label="版本" width="70">
              <template #default="{ row }">v{{ row.version }}</template>
            </el-table-column>
            <el-table-column label="引用（不是密钥）" min-width="200">
              <template #default="{ row }">
                <code class="credentials__ref">{{ row.secret_ref }}</code>
              </template>
            </el-table-column>
            <el-table-column label="状态" width="90">
              <template #default="{ row }">
                <el-tag :type="versionStatusTagType(row.status)" size="small" effect="plain">
                  {{ versionStatusLabel(row.status) }}
                </el-tag>
              </template>
            </el-table-column>
            <el-table-column label="登记" min-width="150">
              <template #default="{ row }">
                {{ row.created_by || '—' }}
                <div class="credentials__muted">{{ formatDateTime(row.created_at) }}</div>
              </template>
            </el-table-column>
            <el-table-column label="退役" min-width="150">
              <template #default="{ row }">
                <template v-if="row.retired_at">
                  {{ row.retired_by || '—' }}
                  <div class="credentials__muted">{{ formatDateTime(row.retired_at) }}</div>
                </template>
                <span v-else class="credentials__muted">—</span>
              </template>
            </el-table-column>
            <el-table-column label="说明 / 原因" min-width="150">
              <template #default="{ row }">{{ row.retire_reason || row.note || '—' }}</template>
            </el-table-column>
          </el-table>
        </template>
        <el-empty v-else-if="!detail.loading" description="暂无数据" :image-size="70" />
      </div>
    </el-drawer>
  </div>
</template>

<style scoped>
.credentials__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.credentials__actions {
  display: flex;
  gap: 8px;
}

.credentials__notice {
  margin-bottom: 12px;
}

.credentials__form {
  margin-top: 12px;
}

.credentials__muted {
  color: var(--el-text-color-secondary);
  font-size: 12px;
}

.credentials__name {
  font-weight: 600;
}

.credentials__ref {
  word-break: break-all;
  font-size: 12px;
  color: var(--el-color-primary);
}

.credentials__hint {
  color: var(--el-text-color-secondary);
  font-size: 12px;
  line-height: 1.6;
  margin-top: 4px;
}

.credentials__check {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 6px;
}

.credentials__version-tag {
  margin-left: 8px;
}

.credentials__detail {
  min-height: 120px;
}

.credentials__versions-title {
  font-weight: 600;
  margin: 16px 0 8px;
}
</style>
