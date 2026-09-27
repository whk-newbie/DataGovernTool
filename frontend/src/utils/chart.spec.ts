/**
 * 折线几何纯函数单测（SparkLine 的绘制口径）。
 */
import { describe, expect, it } from 'vitest'

import { buildSparkPath } from '@/utils/chart'

describe('buildSparkPath', () => {
  it('空序列返回空路径', () => {
    expect(buildSparkPath([], 100, 40)).toMatchObject({ points: '', max: 1 })
  })

  it('单点画在中线附近且 max 至少为 1（避免除零）', () => {
    const geometry = buildSparkPath([0], 100, 40)
    expect(geometry.max).toBe(1)
    expect(geometry.lastX).toBe(100)
    expect(geometry.lastY).toBe(40)
  })

  it('按索引等距分布，纵轴按最大值归一化并反转（0 在顶部）', () => {
    const geometry = buildSparkPath([0, 50, 100], 100, 40)
    expect(geometry.max).toBe(100)
    const points = geometry.points.split(' ')
    expect(points[0]).toBe('0,40')
    expect(points[1]).toBe('50,20')
    expect(points[2]).toBe('100,0')
    expect(geometry.lastY).toBe(0)
  })

  it('显式 max 用于跨序列同刻度（如内存按总容量）', () => {
    const geometry = buildSparkPath([512], 100, 40, 1024)
    expect(geometry.max).toBe(1024)
    expect(geometry.lastY).toBe(20)
  })

  it('超出上界的值被裁剪到边界，不越出画布', () => {
    const geometry = buildSparkPath([200], 100, 40, 100)
    expect(geometry.lastY).toBe(0)
  })
})
