<script setup lang="ts">
/**
 * 字段级差异视图（11 §4.3；25 §五 公共组件 DiffViewer）。
 *
 * 用于规则/模板的变更历史：逐字段展示 before → after，并按新增/修改/删除着色。
 * 默认隐藏"未变化"字段（草稿快照里大量字段 before 为空，全量渲染噪音过大）。
 */
import { computed, ref } from 'vue'

import { displayValue, normalizeDiff, type FieldChange } from '@/utils/diff'

const props = withDefaults(
  defineProps<{
    /** 后端 diff 数组（形态兼容见 utils/diff.ts）。 */
    diff?: unknown
    /** 是否默认展示未变化字段。 */
    showUnchanged?: boolean
  }>(),
  { showUnchanged: false },
)

const includeUnchanged = ref(props.showUnchanged)

const changes = computed(() => normalizeDiff(props.diff))
const visible = computed(() =>
  includeUnchanged.value
    ? changes.value
    : changes.value.filter((change) => change.kind !== 'unchanged'),
)
const changedCount = computed(
  () => changes.value.filter((change) => change.kind !== 'unchanged').length,
)

/** 变更类型 → 展示样式与文案。 */
const KIND_META: Record<
  FieldChange['kind'],
  { text: string; type: 'success' | 'warning' | 'danger' | 'info' }
> = {
  added: { text: '新增', type: 'success' },
  changed: { text: '修改', type: 'warning' },
  removed: { text: '删除', type: 'danger' },
  unchanged: { text: '未变', type: 'info' },
}
</script>

<template>
  <div class="diff-viewer">
    <div class="diff-viewer__toolbar">
      <span class="diff-viewer__summary">变更字段 {{ changedCount }} / {{ changes.length }}</span>
      <el-switch v-model="includeUnchanged" size="small" active-text="显示未变化字段" />
    </div>

    <el-empty v-if="visible.length === 0" description="无字段级差异" :image-size="50" />
    <el-table v-else :data="visible" size="small" border>
      <el-table-column prop="field" label="字段" width="180" />
      <el-table-column label="类型" width="80">
        <template #default="{ row }">
          <el-tag
            :type="KIND_META[row.kind as FieldChange['kind']].type"
            size="small"
            effect="plain"
          >
            {{ KIND_META[row.kind as FieldChange['kind']].text }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column label="变更前" min-width="180">
        <template #default="{ row }">
          <span class="diff-viewer__before">{{ displayValue(row.before) }}</span>
        </template>
      </el-table-column>
      <el-table-column label="变更后" min-width="180">
        <template #default="{ row }">
          <span class="diff-viewer__after">{{ displayValue(row.after) }}</span>
        </template>
      </el-table-column>
    </el-table>
  </div>
</template>

<style scoped>
.diff-viewer__toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;
}

.diff-viewer__summary {
  color: var(--el-text-color-secondary);
  font-size: 13px;
}

.diff-viewer__before {
  color: var(--el-color-danger);
  text-decoration: line-through;
  word-break: break-all;
}

.diff-viewer__after {
  color: var(--el-color-success);
  word-break: break-all;
}
</style>
