/**
 * 图表纯函数（组件与单测共用）。
 */

/** 折线几何结果。 */
export interface SparkGeometry {
  /** SVG polyline 的 points 属性。 */
  points: string
  /** 末点坐标（用于高亮圆点）。 */
  lastX: number
  lastY: number
  /** 归一化上界。 */
  max: number
}

/**
 * 计算折线路径。
 *
 * 规则：
 *   1. 空序列返回空 points 与 (0,0)，调用方据此不渲染；
 *   2. 单点序列画在水平中线（有值可读，但不产生斜线）；
 *   3. 纵轴按 `max`（缺省取序列最大值，至少 1）归一化，并**反转**为 SVG 坐标（0 在顶部）；
 *   4. 横轴按索引等距分布（首点 x=0，末点 x=width），避免依赖时间戳。
 */
export function buildSparkPath(
  values: number[],
  width: number,
  height: number,
  max?: number,
): SparkGeometry {
  if (values.length === 0) {
    return { points: '', lastX: 0, lastY: 0, max: 1 }
  }
  const upper = Math.max(max ?? Math.max(...values), 1)
  const step = values.length > 1 ? width / (values.length - 1) : 0
  const points = values.map((value, index) => {
    const x = values.length > 1 ? index * step : width
    const ratio = Math.min(Math.max(value / upper, 0), 1)
    const y = height - ratio * height
    return `${round(x)},${round(y)}`
  })
  const last = values.length - 1
  return {
    points: points.join(' '),
    lastX: values.length > 1 ? last * step : width,
    lastY: height - Math.min(Math.max(values[last] / upper, 0), 1) * height,
    max: upper,
  }
}

/** 保留两位小数，避免 SVG 属性过长。 */
function round(value: number): number {
  return Number(value.toFixed(2))
}
