<script setup lang="ts">
/**
 * 规则组新建/编辑对话框（可复用组件）。
 *
 * 为什么抽成组件：模板页的「+ 规则组」过去是**跳转到规则组页并带 create=1 参数**再弹窗，
 * 用户会离开当前页（业务方 2026-10-02 反馈：期望就地弹窗）。把对话框抽出来后，
 * 规则组页与模板页都能就地弹窗，且**只有一份表单逻辑**（避免两处实现各自漂移）。
 *
 * 归属模板：由 `templateVersionId` 传入并**锁定**（严格父子：规则组必属一个模板）。
 * 从规则组页直接新建时该 prop 为空，由用户在下拉中选择。
 */
import { ElMessage } from 'element-plus'
import { computed, reactive, ref, watch } from 'vue'

import {
  createRuleGroup,
  updateRuleGroup,
  type RuleGroupVersion,
  type SaveRuleGroupInput,
} from '@/api/qcConfig'
import {
  loadAssetOptions,
  loadFieldOptions,
  loadTemplateOptions,
  type Option,
} from '@/views/Qc/parentOptions'
import type { ApiError } from '@/types/api'

const props = withDefaults(
  defineProps<{
    /** 是否可见（v-model）。 */
    modelValue: boolean
    /** 锁定的归属模板（模板页使用）；为空表示由用户选择。 */
    templateVersionId?: number
    /** 编辑对象；为空表示新建。 */
    editing?: RuleGroupVersion | null
  }>(),
  { templateVersionId: 0, editing: null },
)

const emit = defineEmits<{
  (event: 'update:modelValue', value: boolean): void
  (event: 'saved'): void
}>()

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

/** 归属模板是否被锁定（来自模板页上下文）。 */
const templateLocked = computed(() => props.templateVersionId > 0)
const isEditing = computed(() => Boolean(props.editing))
const saving = ref(false)

const form = reactive({
  groupCode: '',
  groupName: '',
  templateVersionId: 0,
  logicOperator: 'AND',
  targetAssetCode: '',
  targetFieldCode: '',
  groupScoreDeduction: 0,
})

const templateOptions = ref<Option[]>([])
const assetOptions = ref<Option[]>([])
const fieldOptions = ref<Option[]>([])

/** 载入下拉（模板/资产）。 */
async function loadOptions(): Promise<void> {
  try {
    const [templates, assets] = await Promise.all([loadTemplateOptions(), loadAssetOptions()])
    templateOptions.value = templates
    assetOptions.value = assets
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  }
}

/** 切换资产 → 重新加载该资产已发布契约的字段。 */
async function onAssetChange(assetCode: string): Promise<void> {
  form.targetFieldCode = ''
  try {
    fieldOptions.value = assetCode ? await loadFieldOptions(assetCode) : []
  } catch {
    fieldOptions.value = []
  }
}

/** 打开时初始化表单（新建清空；编辑回填）。 */
watch(
  () => props.modelValue,
  async (opened) => {
    if (!opened) {
      return
    }
    await loadOptions()
    if (props.editing) {
      const row = props.editing
      Object.assign(form, {
        groupCode: row.group_code,
        groupName: row.group_name,
        templateVersionId: row.parent_template_version_id ?? props.templateVersionId,
        logicOperator: row.logic_operator || 'AND',
        targetAssetCode: row.target_asset_code ?? '',
        targetFieldCode: row.target_field_code ?? '',
        groupScoreDeduction: Number(row.group_score_deduction ?? 0),
      })
      fieldOptions.value = form.targetAssetCode ? await loadFieldOptions(form.targetAssetCode) : []
      return
    }
    Object.assign(form, {
      groupCode: '',
      groupName: '',
      templateVersionId: props.templateVersionId,
      logicOperator: 'AND',
      targetAssetCode: '',
      targetFieldCode: '',
      groupScoreDeduction: 0,
    })
    fieldOptions.value = []
  },
)

/** 保存（新建或更新草稿）。 */
async function save(): Promise<void> {
  if (!form.groupName.trim()) {
    ElMessage.warning('规则组名称必填')
    return
  }
  if (!form.templateVersionId) {
    ElMessage.warning('请选择所属模板（规则组必须归属一个模板）')
    return
  }
  if (!form.targetAssetCode) {
    ElMessage.warning('请选择目标资产（表）')
    return
  }
  if (!form.targetFieldCode) {
    ElMessage.warning('请选择目标字段')
    return
  }
  const payload: SaveRuleGroupInput = {
    group_name: form.groupName.trim(),
    template_version_id: form.templateVersionId,
    logic_operator: form.logicOperator,
    target_asset_code: form.targetAssetCode,
    target_field_code: form.targetFieldCode,
    group_score_deduction: form.groupScoreDeduction,
  }
  if (form.groupCode.trim()) {
    payload.group_code = form.groupCode.trim()
  }
  saving.value = true
  try {
    if (props.editing) {
      const updated = await updateRuleGroup(props.editing.rule_group_version_id, payload)
      ElMessage.success(`规则组「${updated.group_name}」草稿已更新`)
    } else {
      const created = await createRuleGroup(payload)
      ElMessage.success(`规则组已新建：${created.group_code}（草稿，待发布）`)
    }
    visible.value = false
    emit('saved')
  } catch (error) {
    ElMessage.error((error as ApiError).message)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" :title="isEditing ? '编辑规则组草稿' : '新建规则组'" width="620px">
    <el-form label-width="140px" size="small">
      <el-form-item label="所属模板" required>
        <el-select
          v-model="form.templateVersionId"
          filterable
          placeholder="选择模板（必选）"
          style="width: 100%"
          :disabled="templateLocked"
        >
          <el-option
            v-for="item in templateOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
        <div v-if="templateLocked" class="dialog-hint">
          模板归属来自模板页上下文，已锁定不可更改。
        </div>
      </el-form-item>
      <el-form-item label="规则组名称" required>
        <el-input v-model="form.groupName" placeholder="如 身份证字段校验组" />
      </el-form-item>
      <el-form-item label="规则组编号">
        <el-input v-model="form.groupCode" placeholder="留空由系统生成（G0001）" />
      </el-form-item>
      <el-form-item label="目标资产（表）" required>
        <el-select
          v-model="form.targetAssetCode"
          filterable
          placeholder="选择数据资产"
          style="width: 100%"
          @change="onAssetChange"
        >
          <el-option
            v-for="item in assetOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="目标字段" required>
        <el-select
          v-model="form.targetFieldCode"
          filterable
          placeholder="先选资产，再从已发布契约字段中选择"
          style="width: 100%"
        >
          <el-option
            v-for="item in fieldOptions"
            :key="item.value"
            :label="item.label"
            :value="item.value"
          />
        </el-select>
      </el-form-item>
      <el-form-item label="组内逻辑">
        <el-select v-model="form.logicOperator" style="width: 100%">
          <el-option label="且（全部通过才合格）" value="AND" />
          <el-option label="或（任一通过即合格）" value="OR" />
        </el-select>
      </el-form-item>
      <el-form-item label="组扣分">
        <el-input-number v-model="form.groupScoreDeduction" :min="0" :step="1" />
      </el-form-item>
    </el-form>
    <template #footer>
      <el-button size="small" @click="visible = false">取消</el-button>
      <el-button size="small" type="primary" :loading="saving" @click="save">保存草稿</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.dialog-hint {
  color: var(--el-text-color-placeholder);
  font-size: 12px;
  margin-top: 4px;
}
</style>
