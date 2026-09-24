<script setup lang="ts">
/**
 * 状态标签（25-frontend-page-map.md §五 公共组件）：统一任务/批次/run/契约/作业状态色板。
 *
 * 取值来自后端状态机（14 §4.8 任务与 Agent、17 契约版本、18 批次、03 §7.1 作业），
 * 未登记的状态按中性色展示原文，避免新增状态时前端白屏。
 */
import { computed } from 'vue'

const props = defineProps<{
  /** 状态原文（后端枚举值）。 */
  status: string
  /** 可选的展示文案覆盖（默认显示原文）。 */
  label?: string
}>()

type TagType = 'primary' | 'success' | 'warning' | 'danger' | 'info'

/** 状态 → 标签类型/中文名映射。 */
const STATUS_MAP: Record<string, { type: TagType; label: string }> = {
  // 任务 / run / 批次
  pending: { type: 'info', label: '待处理' },
  queued: { type: 'info', label: '排队中' },
  running: { type: 'primary', label: '执行中' },
  retry_wait: { type: 'warning', label: '待重试' },
  succeeded: { type: 'success', label: '成功' },
  completed: { type: 'success', label: '已完成' },
  failed: { type: 'danger', label: '失败' },
  cancelled: { type: 'info', label: '已取消' },
  timed_out: { type: 'danger', label: '超时' },
  // 批次封存（18）
  sealed: { type: 'success', label: '已封存' },
  unsealed: { type: 'warning', label: '未封存' },
  // 契约版本（17）
  draft: { type: 'info', label: '草稿' },
  in_review: { type: 'warning', label: '待审批' },
  published: { type: 'success', label: '已发布' },
  deprecated: { type: 'danger', label: '已废弃' },
  // 规则包导入（12）
  parsed: { type: 'primary', label: '已解析' },
  applied: { type: 'success', label: '已执行' },
  rejected: { type: 'danger', label: '已拒绝' },
  // Agent（14 §4.8 / 16）
  online: { type: 'success', label: '在线' },
  offline: { type: 'info', label: '离线' },
  draining: { type: 'warning', label: '排空中' },
  revoked: { type: 'danger', label: '已吊销' },
  // 质控问题（02/05）
  resolved: { type: 'success', label: '已解决' },
  remaining: { type: 'warning', label: '仍存在' },
  waived: { type: 'info', label: '已豁免' },
  open: { type: 'danger', label: '待处理' },
}

const mapped = computed(() => STATUS_MAP[props.status])
const tagType = computed<TagType>(() => mapped.value?.type ?? 'info')
const text = computed(() => props.label ?? mapped.value?.label ?? props.status)
</script>

<template>
  <el-tag :type="tagType" effect="light" size="small">{{ text }}</el-tag>
</template>
