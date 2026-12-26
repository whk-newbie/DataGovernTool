<script setup lang="ts">
/**
 * 「提交规则变更审批」对话框（规则页与规则详情页复用，000026）。
 *
 * 设计依据：approval.qc_rule_change.required 开启后，规则发布必须走
 * "提交申请 → 审批/驳回 → 获批后自动发布"；把提交表单抽成组件，两处入口只有一份校验与文案。
 */
import { ElMessage } from 'element-plus'
import { computed, ref, watch } from 'vue'

import { submitRuleChangeRequest, type RuleChangeRequest } from '@/api/qcRuleApproval'
import type { RuleVersion } from '@/api/qcConfig'
import type { ApiError } from '@/types/api'
import { validateSubmitReason } from '@/views/Qc/ruleApproval'

const props = withDefaults(
  defineProps<{
    modelValue: boolean
    rule?: RuleVersion | null
  }>(),
  { rule: null },
)

const emit = defineEmits<{
  (event: 'update:modelValue', value: boolean): void
  (event: 'submitted', request: RuleChangeRequest): void
}>()

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

const reason = ref('')
const submitting = ref(false)
const errorMessage = ref('')

/** 打开时重置表单状态。 */
watch(
  () => props.modelValue,
  (opened) => {
    if (opened) {
      reason.value = ''
      errorMessage.value = ''
      submitting.value = false
    }
  },
)

async function submit(): Promise<void> {
  const rule = props.rule
  if (!rule) {
    ElMessage.warning('未选择规则版本')
    return
  }
  const problem = validateSubmitReason(reason.value)
  if (problem) {
    errorMessage.value = problem
    ElMessage.warning(problem)
    return
  }
  errorMessage.value = ''
  submitting.value = true
  try {
    const created = await submitRuleChangeRequest({
      rule_version_id: rule.rule_version_id,
      reason: reason.value.trim(),
    })
    ElMessage.success(
      `变更申请已提交（#${created.request_id}）：等待具备 qc_rule:publish 权限的其他用户审批，获批后自动发布`,
    )
    emit('submitted', created)
    visible.value = false
  } catch (error) {
    const apiError = error as ApiError
    errorMessage.value = apiError.message
    ElMessage.error(apiError.message)
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" title="提交规则变更审批" width="600px">
    <el-alert
      type="info"
      :closable="false"
      show-icon
      class="rule-approval-submit__notice"
      title="提交后将由具备 qc_rule:publish 权限的其他用户审批（提交人不能审批自己的申请）；批准后复用发布闸口自动发布，闸口未通过时申请保持待审。"
    />
    <el-descriptions v-if="rule" :column="2" border size="small" class="rule-approval-submit__info">
      <el-descriptions-item label="规则编码">{{ rule.rule_code }}</el-descriptions-item>
      <el-descriptions-item label="规则名">{{ rule.rule_name }}</el-descriptions-item>
      <el-descriptions-item label="版本">{{ rule.version }}</el-descriptions-item>
      <el-descriptions-item label="当前状态">草稿（待发布）</el-descriptions-item>
    </el-descriptions>
    <el-alert
      v-if="errorMessage"
      type="error"
      :closable="false"
      show-icon
      :title="errorMessage"
      class="rule-approval-submit__notice"
    />
    <el-form label-width="90px" size="small">
      <el-form-item label="变更原因" required>
        <el-input
          v-model="reason"
          type="textarea"
          :rows="4"
          maxlength="500"
          show-word-limit
          placeholder="必填：说明本次修改/发布这条规则的原因（写入申请单与审计）"
        />
      </el-form-item>
    </el-form>
    <template #footer>
      <el-button size="small" @click="visible = false">取消</el-button>
      <el-button size="small" type="primary" :loading="submitting" @click="submit">
        提交审批
      </el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.rule-approval-submit__notice {
  margin-bottom: 12px;
}

.rule-approval-submit__info {
  margin-bottom: 12px;
}
</style>
