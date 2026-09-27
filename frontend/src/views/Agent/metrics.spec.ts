/**
 * Agent 详情页指标纯逻辑单测（序列规范化、摘要、心跳文案、阈值色板）。
 *
 * 重点：后端 `AgentMetricPoint` 是 PascalCase 且可能缺字段——规范化错了会让曲线静默画平线，
 * 心跳文案错了会误导运维判断"Agent 是否失联"。
 */
import { describe, expect, it } from 'vitest'

import type { AgentMetricPoint } from '@/api/monitor'
import {
  heartbeatText,
  memoryPercent,
  normalizeMetrics,
  summarizeMetrics,
  usageTagType,
} from '@/views/Agent/metrics'

/** 构造后端指标点（PascalCase）。 */
function point(time: string, cpu: number, memory: number, workers: number): AgentMetricPoint {
  return { MetricTime: time, CPUUsagePercent: cpu, MemoryUsageMB: memory, WorkerCount: workers }
}

describe('normalizeMetrics', () => {
  it('把 PascalCase 字段转成前端样本', () => {
    const samples = normalizeMetrics([point('2026-09-27T10:00:00Z', 12.5, 256, 2)])
    expect(samples).toEqual([
      { time: '2026-09-27T10:00:00Z', cpu: 12.5, memoryMB: 256, workers: 2 },
    ])
  })

  it('空输入与非有限数值降级为 0（曲线不断点）', () => {
    expect(normalizeMetrics(null)).toEqual([])
    expect(normalizeMetrics(undefined)).toEqual([])
    const samples = normalizeMetrics([
      {
        MetricTime: 't',
        CPUUsagePercent: Number.NaN,
        MemoryUsageMB: Number.NaN,
        WorkerCount: Number.NaN,
      },
    ])
    expect(samples[0]).toEqual({ time: 't', cpu: 0, memoryMB: 0, workers: 0 })
  })
})

describe('summarizeMetrics', () => {
  it('给出当前值/峰值/均值', () => {
    const summary = summarizeMetrics(
      normalizeMetrics([point('t1', 10, 100, 1), point('t2', 30, 300, 3), point('t3', 20, 200, 2)]),
    )
    expect(summary.samples).toBe(3)
    expect(summary.cpuCurrent).toBe(20)
    expect(summary.cpuPeak).toBe(30)
    expect(summary.cpuAvg).toBe(20)
    expect(summary.memoryCurrentMB).toBe(200)
    expect(summary.memoryPeakMB).toBe(300)
    expect(summary.workersCurrent).toBe(2)
    expect(summary.workersPeak).toBe(3)
    expect(summary.empty).toBe(false)
  })

  it('空序列返回 empty=true（界面显示"暂无采样"）', () => {
    const summary = summarizeMetrics([])
    expect(summary.empty).toBe(true)
    expect(summary.samples).toBe(0)
  })
})

describe('heartbeatText（09 §6 心跳超时）', () => {
  it('分钟/秒级文案与超时标记', () => {
    expect(heartbeatText(30)).toBe('30 秒前')
    expect(heartbeatText(90)).toBe('2 分钟前')
    expect(heartbeatText(300)).toBe('5 分钟前（已超时）')
  })

  it('缺心跳与非法值显示"从未上报"，阈值可配', () => {
    expect(heartbeatText(null)).toBe('从未上报')
    expect(heartbeatText(undefined)).toBe('从未上报')
    expect(heartbeatText(-1)).toBe('从未上报')
    expect(heartbeatText(100, 60)).toBe('2 分钟前（已超时）')
  })
})

describe('阈值色板与内存占比', () => {
  it('CPU/磁盘使用率按 90% 阈值分档', () => {
    expect(usageTagType(10)).toBe('success')
    expect(usageTagType(75)).toBe('warning')
    expect(usageTagType(95)).toBe('danger')
    expect(usageTagType(null)).toBe('success')
  })

  it('内存占比在总量缺失时返回 null（界面显示 —）', () => {
    expect(memoryPercent(512, 1024)).toBe(50)
    expect(memoryPercent(256, 0)).toBeNull()
  })
})
