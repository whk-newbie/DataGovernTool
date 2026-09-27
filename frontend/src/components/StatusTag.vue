<script setup lang="ts">
/**
 * 状态标签（25-frontend-page-map.md §五 公共组件）：统一任务/批次/run/契约/作业/问题的状态文案与色板。
 *
 * 文案与色板集中在 `@/utils/enums` 的 `STATUS_TAG_META`（唯一来源，便于单测核对覆盖度）；
 * 未登记的状态按中性色显示原文，避免后端新增状态时前端白屏或丢失该项。
 */
import { computed } from 'vue'

import { statusTagMeta } from '@/utils/enums'

const props = defineProps<{
  /** 状态原文（后端枚举值）。 */
  status: string
  /** 可选的展示文案覆盖（默认取状态中文名）。 */
  label?: string
}>()

const mapped = computed(() => statusTagMeta(props.status, props.label))
const tagType = computed(() => mapped.value.type)
const text = computed(() => props.label ?? mapped.value.label)
</script>

<template>
  <el-tag :type="tagType" effect="light" size="small">{{ text }}</el-tag>
</template>
