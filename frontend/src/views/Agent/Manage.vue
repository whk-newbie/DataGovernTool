<script setup lang="ts">
/**
 * Agent 管理（25 §三 `/agent/manage`，16 §3.1 注册签发、§四 轮换与吊销）。
 *
 * 三张卡片对应机器身份生命周期的三步：
 *   ① **签发注册码**（`agent:register`）：一次性注册码（默认 15 分钟）→ 在 Agent 主机执行生成的
 *      注册命令：token 注册码换取 per-agent Key（明文仅一次）；mtls 注册码执行 `register --mtls`
 *      由后端内部 CA 签发客户端证书（16 §3.1/§4.1）；
 *   ② **轮换凭证**（`agent:manage`）：旧 Key 立即失效 → 复制新 Key → 按提示重启 Agent；
 *   ③ **吊销凭证**（`agent:revoke`）：终态动作，吊销后需重新签发注册码注册（16 §4.3）。
 *
 * 安全约定（20 §三）：明文凭证只在下发那一刻展示，**不写入任何浏览器存储**；界面醒目提示"仅显示一次"。
 */
import { CopyDocument, Key, Refresh, RefreshRight } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, reactive, ref } from 'vue'

import {
  createEnrollment,
  revokeAgent,
  rotateAgentCredential,
  type EnrollmentResult,
  type RotateCredentialResult,
} from '@/api/agent'
import { listAgentOverview, type AgentOverview } from '@/api/monitor'
import StatusTag from '@/components/StatusTag.vue'
import { useAuthStore } from '@/stores/auth'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  canRevoke,
  canRotate,
  copyText,
  enrollmentAuthHint,
  enrollmentCommand,
  ENROLLMENT_TTL_OPTIONS,
  maskCredential,
  rotateHint,
} from '@/views/Agent/manage'

const authStore = useAuthStore()
const canRegister = computed(() => authStore.hasPermission('agent:register'))
const canManage = computed(() => authStore.hasPermission('agent:manage'))
const canRevokePermission = computed(() => authStore.hasPermission('agent:revoke'))

/** 平台管理员可指定租户；普通用户固定本租户（后端仍按会话校验）。 */
const tenantID = ref(authStore.tenant?.tenant_id ?? 0)

const agents = ref<AgentOverview[]>([])
const loadingAgents = ref(false)

/** ① 签发注册码。 */
const enroll = reactive({ agentName: '', ttlMinutes: 15, authType: 'token', issuing: false })
const enrollResult = ref<EnrollmentResult | null>(null)

/** ② 轮换。 */
const rotate = reactive({ agentID: 0, rotating: false })
const rotateResult = ref<RotateCredentialResult | null>(null)

/** ③ 吊销。 */
const revokeTarget = ref<AgentOverview | null>(null)
const revoking = ref(false)

/** 后端基址（生成 Agent 侧命令用；浏览器同源时用当前 origin）。 */
const backendBase = computed(() => {
  if (typeof window !== 'undefined' && window.location?.origin) {
    return window.location.origin
  }
  return 'http://127.0.0.1:8080'
})

/** 加载 Agent 列表（供轮换/吊销选择）。 */
async function loadAgents(): Promise<void> {
  loadingAgents.value = true
  try {
    const result = await listAgentOverview()
    agents.value = result.items ?? []
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loadingAgents.value = false
  }
}

/** 签发一次性注册码（16 §3.1 第 1 步）。 */
async function issueEnrollment(): Promise<void> {
  if (!tenantID.value) {
    ElMessage.warning('缺少租户上下文（请重新登录）')
    return
  }
  if (!enroll.agentName.trim()) {
    ElMessage.warning('请填写 Agent 名称（注册码与该名称绑定，防冒名注册）')
    return
  }
  enroll.issuing = true
  try {
    enrollResult.value = await createEnrollment({
      tenant_id: tenantID.value,
      agent_name: enroll.agentName.trim(),
      auth_type: enroll.authType,
      ttl_minutes: enroll.ttlMinutes,
    })
    ElMessage.success('注册码已签发：请立即复制并在 Agent 主机执行下方命令（仅显示一次）')
    await loadAgents()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    enroll.issuing = false
  }
}

/** 轮换凭证（16 §四）。 */
async function rotateCredential(): Promise<void> {
  const agent = agents.value.find((item) => item.agent_id === rotate.agentID)
  if (!agent) {
    ElMessage.warning('请选择要轮换凭证的 Agent')
    return
  }
  try {
    await ElMessageBox.confirm(
      `轮换后「${agent.agent_name}」的旧凭证**立即失效**（库里只存哈希，无法双活）。\n` +
        '该 Agent 在注入新 Key 并重启前无法领取任务。确认继续？',
      '轮换 Agent 凭证',
      { type: 'warning', confirmButtonText: '确认轮换' },
    )
  } catch {
    return
  }
  rotate.rotating = true
  try {
    rotateResult.value = await rotateAgentCredential(agent.agent_id, {
      tenant_id: tenantIdOf(agent),
      reason: '管理端主动轮换',
    })
    ElMessage.success('新凭证已生成：请立即复制并注入 Agent 运行环境（仅显示一次）')
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    rotate.rotating = false
  }
}

/** 取 Agent 所属租户：监控视图不带 tenant_id，故用页面租户上下文。 */
function tenantIdOf(_agent: AgentOverview): number {
  return tenantID.value
}

/** 吊销凭证（16 §4.3，终态）。 */
async function doRevoke(): Promise<void> {
  const agent = revokeTarget.value
  if (!agent) {
    return
  }
  let reason = ''
  try {
    const result = await ElMessageBox.prompt(
      `吊销「${agent.agent_name}」的凭证后，该 Agent 立即无法领取任务，且**不能恢复**（需重新签发注册码注册）。`,
      '吊销 Agent 凭证',
      {
        inputPlaceholder: '吊销原因（必填，写入审计）',
        inputValidator: (value: string) => (value?.trim() ? true : '原因必填'),
        type: 'warning',
      },
    )
    reason = result.value
  } catch {
    return
  }
  revoking.value = true
  try {
    await revokeAgent(agent.agent_id, { tenant_id: tenantID.value, reason })
    ElMessage.success(`已吊销「${agent.agent_name}」的凭证`)
    revokeTarget.value = null
    await loadAgents()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    revoking.value = false
  }
}

/** 复制到剪贴板（失败时提示手工复制，避免"以为复制了"）。 */
async function copy(value: string): Promise<void> {
  const ok = await copyText(value)
  if (ok) {
    ElMessage.success('已复制到剪贴板')
  } else {
    ElMessage.warning('当前环境不支持自动复制，请手动选中后复制')
  }
}

/** 参与轮换/吊销的 Agent 选项（已吊销的仅展示不可选）。 */
const selectableAgents = computed(() =>
  agents.value.map((agent) => ({
    agent,
    disabled: agent.status === 'revoked',
  })),
)

onMounted(loadAgents)
</script>

<template>
  <div class="agent-manage">
    <el-card shadow="never">
      <template #header>
        <div class="agent-manage__header">
          <span>Agent 管理（机器身份生命周期）</span>
          <el-button size="small" :icon="Refresh" @click="loadAgents">刷新 Agent</el-button>
        </div>
      </template>

      <el-alert
        class="agent-manage__notice"
        type="warning"
        :closable="false"
        show-icon
 title="明文凭证只在下发那一刻显示一次（库里仅存哈希）：请立即复制保存；本页不写入浏览器存储。"
      />

      <el-row :gutter="12">
        <el-col :span="8">
          <el-card shadow="never" class="agent-manage__card">
            <template #header>
              <div class="agent-manage__card-head">
                <el-icon><Key /></el-icon>
                <span>① 签发注册码</span>
                <el-tag v-if="canRegister" size="small" type="success" effect="plain"
                  >可操作</el-tag
                >
                <el-tag v-else size="small" type="info" effect="plain">无权限</el-tag>
              </div>
            </template>
            <el-form label-width="90px" size="small">
              <el-form-item label="租户 ID">
                <el-input-number v-model="tenantID" :min="1" :disabled="!canRegister" />
              </el-form-item>
              <el-form-item label="Agent 名称">
                <el-input
                  v-model="enroll.agentName"
                  :disabled="!canRegister"
                  placeholder="如 resident-archive-01"
                />
              </el-form-item>
              <el-form-item label="认证方式">
                <el-select v-model="enroll.authType" :disabled="!canRegister" style="width: 100%">
                  <el-option label="Token（轻量，默认）" value="token" />
                  <el-option label="mTLS（由后端 CA 签发客户端证书）" value="mtls" />
                </el-select>
              </el-form-item>
              <el-form-item label="有效期">
                <el-select v-model="enroll.ttlMinutes" :disabled="!canRegister" style="width: 100%">
                  <el-option
                    v-for="item in ENROLLMENT_TTL_OPTIONS"
                    :key="item.value"
                    :label="item.label"
                    :value="item.value"
                  />
                </el-select>
              </el-form-item>
              <el-form-item>
                <el-button
                  type="primary"
                  :disabled="!canRegister"
                  :loading="enroll.issuing"
                  @click="issueEnrollment"
                >
                  签发注册码
                </el-button>
              </el-form-item>
            </el-form>

            <div v-if="enrollResult" class="agent-manage__secret">
              <div class="agent-manage__secret-row">
                <span class="agent-manage__label">注册码（仅显示一次）</span>
                <el-button
                  link
                  type="primary"
                  :icon="CopyDocument"
                  @click="copy(enrollResult.enrollment_token)"
                >
                  复制
                </el-button>
              </div>
              <div class="agent-manage__mono">{{ enrollResult.enrollment_token }}</div>
              <div class="agent-manage__meta">
                {{ enrollResult.agent_name }} · {{ enrollResult.auth_type }} · 过期
                {{ formatDateTime(enrollResult.expires_at) }}
              </div>
              <div class="agent-manage__label">
                {{
                  String(enrollResult.auth_type).toLowerCase() === 'mtls'
                    ? '在 Agent 主机执行（生成私钥与 CSR，由后端 CA 签发客户端证书）：'
                    : '在 Agent 主机执行（换取 API Key）：'
                }}
              </div>
              <pre class="agent-manage__code">{{
                enrollmentCommand(
                  backendBase,
                  enrollResult.enrollment_token,
                  enrollResult.agent_name,
                  enrollResult.auth_type,
                )
              }}</pre>
              <div class="agent-manage__meta">{{ enrollmentAuthHint(enrollResult.auth_type) }}</div>
            </div>
          </el-card>
        </el-col>

        <el-col :span="8">
          <el-card shadow="never" class="agent-manage__card">
            <template #header>
              <div class="agent-manage__card-head">
                <el-icon><RefreshRight /></el-icon>
                <span>② 轮换凭证</span>
                <el-tag v-if="canManage" size="small" type="success" effect="plain">可操作</el-tag>
                <el-tag v-else size="small" type="info" effect="plain">无权限</el-tag>
              </div>
            </template>
            <el-form label-width="90px" size="small">
              <el-form-item label="选择 Agent">
                <el-select
                  v-model="rotate.agentID"
                  :disabled="!canManage"
                  filterable
                  placeholder="按名称搜索"
                  style="width: 100%"
                >
                  <el-option
                    v-for="item in selectableAgents"
                    :key="item.agent.agent_id"
                    :label="`${item.agent.agent_name}（${item.agent.status}）`"
                    :value="item.agent.agent_id"
                    :disabled="item.disabled"
                  />
                </el-select>
              </el-form-item>
              <el-form-item>
                <el-button
                  type="warning"
                  :disabled="
                    !canManage || !canRotate(agents.find((a) => a.agent_id === rotate.agentID))
                  "
                  :loading="rotate.rotating"
                  @click="rotateCredential"
                >
                  轮换凭证
                </el-button>
              </el-form-item>
            </el-form>

            <div v-if="rotateResult" class="agent-manage__secret">
              <div class="agent-manage__secret-row">
                <span class="agent-manage__label">新 API Key（仅显示一次）</span>
                <el-button
                  link
                  type="primary"
                  :icon="CopyDocument"
                  @click="copy(rotateResult.api_key)"
                >
                  复制
                </el-button>
              </div>
              <div class="agent-manage__mono">{{ rotateResult.api_key }}</div>
              <div class="agent-manage__meta">
                {{ rotateResult.agent_name }} · 前缀 {{ rotateResult.api_key_prefix }} · 过期
                {{ formatDateTime(rotateResult.expires_at) }}
              </div>
              <div class="agent-manage__label">后续步骤：</div>
              <pre class="agent-manage__code">{{ rotateHint(rotateResult.agent_name) }}</pre>
            </div>
            <el-empty
              v-else
              description="选择 Agent 后轮换：旧 Key 立即失效，需重启 Agent 注入新 Key"
              :image-size="60"
            />
          </el-card>
        </el-col>

        <el-col :span="8">
          <el-card shadow="never" class="agent-manage__card">
            <template #header>
              <div class="agent-manage__card-head">
                <el-icon><Key /></el-icon>
                <span>③ 吊销凭证</span>
                <el-tag v-if="canRevokePermission" size="small" type="success" effect="plain"
                  >可操作</el-tag
                >
                <el-tag v-else size="small" type="info" effect="plain">无权限</el-tag>
              </div>
            </template>

            <el-table
              v-loading="loadingAgents"
              :data="agents"
              size="small"
              border
              height="320"
              highlight-current-row
              @current-change="(row: AgentOverview | null) => (revokeTarget = row)"
            >
              <el-table-column prop="agent_name" label="Agent" min-width="140" />
              <el-table-column label="状态" width="90">
                <template #default="{ row }"><StatusTag :status="row.status" /></template>
              </el-table-column>
              <el-table-column label="操作" width="90">
                <template #default="{ row }">
                  <el-button
                    link
                    type="danger"
                    size="small"
                    :disabled="!canRevokePermission || !canRevoke(row)"
                    @click.stop="((revokeTarget = row), doRevoke())"
                  >
                    吊销
                  </el-button>
                </template>
              </el-table-column>
            </el-table>

            <div class="agent-manage__meta">
              当前选中：{{ revokeTarget ? revokeTarget.agent_name : '—' }}（
              {{ revokeTarget ? maskCredential(String(revokeTarget.agent_id)) : '未选择' }} 号 ）
            </div>
            <el-alert
              class="agent-manage__notice"
              type="error"
              :closable="false"
              show-icon
 title="吊销是终态：不可恢复，需重新签发注册码注册。"
            />
          </el-card>
        </el-col>
      </el-row>
    </el-card>
  </div>
</template>

<style scoped>
.agent-manage__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.agent-manage__notice {
  margin-bottom: 8px;
}

.agent-manage__card {
  height: 100%;
}

.agent-manage__card-head {
  display: flex;
  align-items: center;
  gap: 8px;
}

.agent-manage__secret {
  margin-top: 8px;
  padding: 8px;
  background: var(--el-fill-color-lighter);
  border-radius: 4px;
}

.agent-manage__secret-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.agent-manage__label {
  color: var(--el-text-color-secondary);
  font-size: 12px;
}

.agent-manage__mono {
  margin: 4px 0;
  font-family: var(--el-font-family-mono, monospace);
  font-size: 12px;
  word-break: break-all;
}

.agent-manage__code {
  margin: 4px 0 0;
  padding: 6px;
  background: var(--el-fill-color-dark);
  border-radius: 4px;
  font-size: 12px;
  white-space: pre-wrap;
  word-break: break-all;
}

.agent-manage__meta {
  margin-top: 6px;
  color: var(--el-text-color-placeholder);
  font-size: 12px;
}
</style>
