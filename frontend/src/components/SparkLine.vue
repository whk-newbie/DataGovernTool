<script setup lang="ts">
/**
 * 轻量折线图（无第三方依赖；09 §5.2 Agent 资源曲线）。
 *
 * 为什么不用 ECharts：监控曲线只需"趋势可读"，引入 1MB+ 图表库不划算；
 * 这里用内联 SVG 绘制，配 `buildSparkPath` 纯函数（可单测）。
 */
import { computed } from 'vue'

import { buildSparkPath } from '@/utils/chart'

const props = withDefaults(
  defineProps<{
    /** 数值序列（按时间升序）。 */
    values: number[]
    /** 图宽（像素）。 */
    width?: number
    /** 图高（像素）。 */
    height?: number
    /** 归一化上界：缺省取序列最大值（最小 1，避免除零）。 */
    max?: number
    /** 线色。 */
    color?: string
    /** 单位（用于提示）。 */
    unit?: string
  }>(),
  { width: 160, height: 40, color: '#409eff', unit: '' },
)

/** 折线路径与末值。 */
const path = computed(() => buildSparkPath(props.values, props.width, props.height, props.max))
const latest = computed(() =>
  props.values.length > 0 ? props.values[props.values.length - 1] : null,
)
</script>

<template>
  <span class="spark-line">
    <svg
      v-if="values.length > 1"
      :width="width"
      :height="height"
      :viewBox="`0 0 ${width} ${height}`"
      class="spark-line__svg"
      role="img"
      :aria-label="`趋势图，最新值 ${latest ?? '-'}${unit}`"
    >
      <polyline :points="path.points" fill="none" :stroke="color" stroke-width="1.5" />
      <circle :cx="path.lastX" :cy="path.lastY" r="2" :fill="color" />
    </svg>
    <span class="spark-line__value">{{ latest === null ? '-' : `${latest}${unit}` }}</span>
  </span>
</template>

<style scoped>
.spark-line {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.spark-line__svg {
  display: block;
}

.spark-line__value {
  color: var(--el-text-color-regular);
  font-size: 12px;
  white-space: nowrap;
}
</style>
