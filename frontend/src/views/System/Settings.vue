<script setup lang="ts">
/**
 * 平台配置（19 §二 setting:manage；20 §4.2 审批策略 / §4.3 脱敏策略）。
 *
 * 交互要点：
 *   - 配置项由后端元数据驱动渲染（bool → 开关，enum → 下拉），**新增配置项无需改前端**；
 *   - 只提交发生变化的项（避免全量覆盖误改）；
 *   - 关闭类开关（免审批 / 不脱敏）在提交前二次确认，并明示"会写审计"；
 *   - 顶部展示"当前生效策略"摘要，避免管理员在多个开关之间来回推算。
 */
import { Refresh, WarningFilled } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, ref } from 'vue'

import {
  getPolicies,
  listSettings,
  updateSettings,
  type PlatformSetting,
  type Policies,
} from '@/api/settings'
import type { ApiError } from '@/types/api'
import { formatDateTime } from '@/utils/format'
import {
  buildUpdatePayload,
  groupSettings,
  policySummary,
  riskHint,
  toFormValue,
} from '@/views/System/settings'

const loading = ref(false)
const saving = ref(false)
const items = ref<PlatformSetting[]>([])
const policies = ref<Policies | null>(null)
/** 表单值（key → bool/string）。 */
const form = ref<Record<string, boolean | string>>({})

/** 分组渲染。 */
const groups = computed(() => groupSettings(items.value))

/** 当前生效策略摘要。 */
const summary = computed(() => (policies.value ? policySummary(policies.value) : ''))

/** 加载配置与策略快照。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    const [settings, snapshot] = await Promise.all([listSettings(), getPolicies()])
    items.value = settings.items ?? []
    policies.value = snapshot
    const next: Record<string, boolean | string> = {}
    for (const item of items.value) {
      next[item.setting_key] = toFormValue(item)
    }
    form.value = next
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    loading.value = false
  }
}

/** 保存（仅提交变化项；高风险变更二次确认）。 */
async function save(): Promise<void> {
  const payload = buildUpdatePayload(items.value, form.value)
  const keys = Object.keys(payload)
  if (keys.length === 0) {
    ElMessage.info('没有需要保存的变更')
    return
  }

  const risks = keys
    .map((key) => riskHint(key, payload[key] as boolean | string))
    .filter((hint) => hint !== '')
  if (risks.length > 0) {
    try {
      await ElMessageBox.confirm(
        `本次变更包含以下影响：\n\n${risks.join('\n\n')}\n\n变更会写入审计日志（setting.update，含改动前后值）。确认保存？`,
        '合规确认',
        { type: 'warning', confirmButtonText: '确认保存', cancelButtonText: '取消' },
      )
    } catch {
      return
    }
  }

  saving.value = true
  try {
    await updateSettings(payload)
    ElMessage.success(`已保存 ${keys.length} 项配置`)
    await load()
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    saving.value = false
  }
}

/** 是否有未保存变更（用于禁用保存按钮与提示）。 */
const dirtyKeys = computed(() => Object.keys(buildUpdatePayload(items.value, form.value)))

onMounted(load)
</script>

<template>
  <div class="settings">
    <el-card shadow="never">
      <template #header>
        <div class="settings__header">
          <span>平台配置</span>
          <div class="settings__actions">
            <el-button size="small" :icon="Refresh" @click="load">刷新</el-button>
            <el-button
              type="primary"
              size="small"
              :loading="saving"
              :disabled="dirtyKeys.length === 0"
              @click="save"
            >
              保存{{ dirtyKeys.length > 0 ? `（${dirtyKeys.length} 项变更）` : '' }}
            </el-button>
          </div>
        </div>
      </template>

      <el-alert
        class="settings__summary"
        type="info"
        :closable="false"
        show-icon
        :title="`当前生效策略：${summary || '加载中…'}`"
      >
        <template #default>
          <span class="settings__muted">
            配置来源：{{ policies?.source === 'db' ? '平台配置表' : '默认值（配置表不可用）' }}。
            关闭审批后流程"直接下一步、默认通过审核"，审批记录仍留痕（审批人记为 policy:auto）。
          </span>
        </template>
      </el-alert>

      <el-alert
        v-if="policies && policies.source !== 'db'"
        class="settings__summary"
        type="warning"
        :closable="false"
        show-icon
        title="配置表读取失败，当前使用编译期默认值：修改可能不会生效，请检查后端日志。"
      />

      <div v-loading="loading">
        <div v-for="group in groups" :key="group.category" class="settings__group">
          <div class="settings__group-title">{{ group.title }}</div>
          <div v-if="group.hint" class="settings__group-hint">{{ group.hint }}</div>

          <el-form label-width="220px" size="small">
            <el-form-item
              v-for="item in group.items"
              :key="item.setting_key"
              :label="item.display_name"
            >
              <el-switch
                v-if="item.value_type === 'bool'"
                v-model="form[item.setting_key] as boolean"
                :disabled="saving"
              />
              <el-select
                v-else-if="item.value_type === 'enum'"
                v-model="form[item.setting_key] as string"
                style="width: 240px"
                :disabled="saving"
              >
                <el-option
                  v-for="option in item.enum_options ?? []"
                  :key="option.value"
                  :label="option.label"
                  :value="option.value"
                />
              </el-select>
              <el-input v-else v-model="form[item.setting_key] as string" style="width: 240px" />

              <div class="settings__meta">
                <div>{{ item.description }}</div>
                <div class="settings__muted">
                  键：<code>{{ item.setting_key }}</code>
                  <span v-if="item.updated_by">
                    · 最后修改：{{ item.updated_by }} @ {{ formatDateTime(item.updated_at) }}
                  </span>
                </div>
                <div
                  v-if="riskHint(item.setting_key, form[item.setting_key] as boolean | string)"
                  class="settings__risk"
                >
                  <el-icon><WarningFilled /></el-icon>
                  {{ riskHint(item.setting_key, form[item.setting_key] as boolean | string) }}
                </div>
              </div>
            </el-form-item>
          </el-form>
        </div>
      </div>

      <el-empty v-if="!loading && items.length === 0" description="没有可配置项" :image-size="70" />
    </el-card>
  </div>
</template>

<style scoped>
.settings__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.settings__actions {
  display: flex;
  gap: 8px;
}

.settings__summary {
  margin-bottom: 12px;
}

.settings__group {
  margin-bottom: 20px;
}

.settings__group-title {
  font-weight: 600;
  margin-bottom: 4px;
}

.settings__group-hint {
  color: var(--el-text-color-secondary);
  font-size: 12px;
  margin-bottom: 8px;
}

.settings__meta {
  margin-left: 12px;
  color: var(--el-text-color-regular);
  font-size: 12px;
  line-height: 1.7;
}

.settings__muted {
  color: var(--el-text-color-placeholder);
}

.settings__risk {
  color: var(--el-color-warning);
  display: flex;
  align-items: center;
  gap: 4px;
}
</style>
