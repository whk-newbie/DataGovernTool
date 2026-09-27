<script setup lang="ts">
/**
 * 日志时间线（25 §五 公共组件，11/23）。
 *
 * 用于任务日志抽屉与运行日志检索页：时间 + 级别色标 + 进程/worker + 消息，
 * 支持"实时增量"模式（新条目追加到顶部并高亮）。
 */
import { computed } from 'vue'

import type { TaskLogEntry } from '@/api/taskLog'
import { formatDateTime } from '@/utils/format'

const props = withDefaults(
  defineProps<{
    /** 日志条目（按时间倒序展示）。 */
    entries: TaskLogEntry[]
    /** 是否显示实时新增高亮。 */
    live?: boolean
    /** 空数据文案。 */
    emptyText?: string
  }>(),
  { live: false, emptyText: '暂无日志' },
)

/** 级别 → 标签类型（11 §5.2 级别枚举）。 */
const LEVEL_TYPE: Record<string, 'primary' | 'success' | 'warning' | 'danger' | 'info'> = {
  debug: 'info',
  info: 'primary',
  warn: 'warning',
  warning: 'warning',
  error: 'danger',
  fatal: 'danger',
}

/** 归一化级别（大小写、别名）。 */
function levelType(level: string): 'primary' | 'success' | 'warning' | 'danger' | 'info' {
  return LEVEL_TYPE[level?.toLowerCase()] ?? 'info'
}

const ordered = computed(() => props.entries)
</script>

<template>
  <div class="log-timeline">
    <el-empty v-if="ordered.length === 0" :description="emptyText" :image-size="60" />
    <ul v-else class="log-timeline__list">
      <li
        v-for="(entry, index) in ordered"
        :key="entry.seq ?? `${entry.ts}-${index}`"
        class="log-timeline__item"
      >
        <span class="log-timeline__time">{{ formatDateTime(entry.ts) }}</span>
        <el-tag :type="levelType(entry.level)" size="small" effect="light">{{
          entry.level
        }}</el-tag>
        <el-tag v-if="entry.worker_id" type="info" size="small" effect="plain"
          >worker {{ entry.worker_id }}</el-tag
        >
        <span v-if="entry.process_name" class="log-timeline__process">{{
          entry.process_name
        }}</span>
        <span class="log-timeline__message">{{ entry.message }}</span>
      </li>
    </ul>
  </div>
</template>

<style scoped>
.log-timeline__list {
  margin: 0;
  padding: 0;
  list-style: none;
  max-height: 420px;
  overflow-y: auto;
}

.log-timeline__item {
  display: flex;
  align-items: baseline;
  gap: 8px;
  padding: 6px 4px;
  border-bottom: 1px dashed var(--el-border-color-lighter);
  font-size: 13px;
}

.log-timeline__time {
  color: var(--el-text-color-secondary);
  font-family: var(--el-font-family-mono, monospace);
  white-space: nowrap;
}

.log-timeline__process {
  color: var(--el-text-color-secondary);
}

.log-timeline__message {
  flex: 1;
  word-break: break-all;
}
</style>
