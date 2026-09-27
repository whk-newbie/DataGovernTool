<script setup lang="ts">
/**
 * 敏感字段掩码（20 §三；25 §五 公共组件）。
 *
 * 默认掩码显示：secret/confidential 字段在列表中不应明文展示；
 * 点击"查看"后临时揭示，并给出审计提示（服务端读取审计为 20 号要求，
 * 此处只负责 UI 层默认不泄露）。
 */
import { computed, ref, watch } from 'vue'

const props = withDefaults(
  defineProps<{
    /** 原始值。 */
    value?: string | null
    /** 敏感级别：secret（完全掩码）/ confidential（保留前 2 后 2）/ pii。 */
    sensitivity?: 'secret' | 'confidential' | 'pii' | 'public'
    /** 是否允许揭示（无权限时可置 false）。 */
    revealable?: boolean
  }>(),
  { sensitivity: 'confidential', revealable: true },
)

const revealed = ref(false)

/** 值变化时重新掩码（避免翻页/换行后残留揭示状态）。 */
watch(
  () => props.value,
  () => {
    revealed.value = false
  },
)

/** 掩码规则：secret 全掩码；confidential 保留首尾各 2 位；pii 保留末 4 位。 */
const masked = computed(() => {
  const raw = props.value ?? ''
  if (raw === '') {
    return '-'
  }
  switch (props.sensitivity) {
    case 'public':
      return raw
    case 'pii':
      return raw.length <= 4
        ? '*'.repeat(raw.length)
        : `${'*'.repeat(raw.length - 4)}${raw.slice(-4)}`
    case 'secret':
      return '*'.repeat(Math.min(raw.length, 8))
    case 'confidential':
    default:
      if (raw.length <= 4) {
        return '*'.repeat(raw.length)
      }
      return `${raw.slice(0, 2)}${'*'.repeat(Math.max(raw.length - 4, 2))}${raw.slice(-2)}`
  }
})

const display = computed(() => (revealed.value ? (props.value ?? '-') : masked.value))
</script>

<template>
  <span class="field-mask">
    <span class="field-mask__value">{{ display }}</span>
    <el-button
      v-if="revealable && sensitivity !== 'public' && value"
      link
      type="primary"
      size="small"
      @click="revealed = !revealed"
    >
      {{ revealed ? '隐藏' : '查看' }}
    </el-button>
    <el-tooltip v-if="revealed" content="已展示敏感值；服务端读取审计（20 §三）" placement="top">
      <el-tag type="warning" size="small" effect="plain">已揭示</el-tag>
    </el-tooltip>
  </span>
</template>

<style scoped>
.field-mask {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.field-mask__value {
  font-family: var(--el-font-family-mono, monospace);
}
</style>
