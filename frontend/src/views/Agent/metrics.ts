/**
 * Agent 详情页纯逻辑（指标序列与摘要）——便于单测。
 *
 * 数据来源：`GET /agents/{id}/metrics`（09 §5.2 资源曲线）。后端 `AgentMetricPoint` 未加 json tag，
 * 字段为 PascalCase（`MetricTime/CPUUsagePercent/MemoryUsageMB/WorkerCount`），这里统一转成前端形态。
 */
import type { AgentMetricPoint } from '@/api/monitor'

/** 规范化后的指标点（字段名与绘图/表格解耦）。 */
export interface MetricSample {
  /** 采样时间（原样保留，展示层格式化）。 */
  time: string
  cpu: number
  memoryMB: number
  workers: number
}

/** 把后端指标点转为前端样本（缺字段按 0，避免曲线断点）。 */
export function normalizeMetrics(points: AgentMetricPoint[] | null | undefined): MetricSample[] {
  return (points ?? []).map((point) => ({
    time: point.MetricTime,
    cpu: Number.isFinite(point.CPUUsagePercent) ? point.CPUUsagePercent : 0,
    memoryMB: Number.isFinite(point.MemoryUsageMB) ? point.MemoryUsageMB : 0,
    workers: Number.isFinite(point.WorkerCount) ? point.WorkerCount : 0,
  }))
}

/** 指标摘要（详情页顶部卡片：当前值 + 峰值/均值）。 */
export interface MetricSummary {
  samples: number
  cpuCurrent: number
  cpuPeak: number
  cpuAvg: number
  memoryCurrentMB: number
  memoryPeakMB: number
  workersCurrent: number
  workersPeak: number
  /** 数据是否为空（界面显示"暂无采样"）。 */
  empty: boolean
}

/** 汇总指标序列。 */
export function summarizeMetrics(samples: MetricSample[]): MetricSummary {
  if (samples.length === 0) {
    return {
      samples: 0,
      cpuCurrent: 0,
      cpuPeak: 0,
      cpuAvg: 0,
      memoryCurrentMB: 0,
      memoryPeakMB: 0,
      workersCurrent: 0,
      workersPeak: 0,
      empty: true,
    }
  }
  const cpuValues = samples.map((item) => item.cpu)
  const memoryValues = samples.map((item) => item.memoryMB)
  const workerValues = samples.map((item) => item.workers)
  const last = samples[samples.length - 1]
  return {
    samples: samples.length,
    cpuCurrent: round1(last.cpu),
    cpuPeak: round1(Math.max(...cpuValues)),
    cpuAvg: round1(cpuValues.reduce((sum, value) => sum + value, 0) / cpuValues.length),
    memoryCurrentMB: last.memoryMB,
    memoryPeakMB: Math.max(...memoryValues),
    workersCurrent: last.workers,
    workersPeak: Math.max(...workerValues),
    empty: false,
  }
}

/** 保留一位小数（展示用）。 */
function round1(value: number): number {
  return Math.round(value * 10) / 10
}

/** 心跳年龄 → 可读文案（09 §6：心跳超时判定）。 */
export function heartbeatText(ageSeconds: number | null | undefined, timeoutSeconds = 120): string {
  const age = Number.isFinite(ageSeconds ?? NaN) ? Number(ageSeconds) : null
  if (age === null || age < 0) {
    return '从未上报'
  }
  const text = age < 60 ? `${Math.round(age)} 秒前` : `${Math.round(age / 60)} 分钟前`
  return age > timeoutSeconds ? `${text}（已超时）` : text
}

/** 资源使用率色板：CPU/磁盘占用越高越警示（与 24 §五 告警阈值口径一致：CPU 90%）。 */
export function usageTagType(
  percent: number | null | undefined,
  warn = 90,
): 'success' | 'warning' | 'danger' {
  const value = Number.isFinite(percent ?? NaN) ? Number(percent) : 0
  if (value >= warn) {
    return 'danger'
  }
  if (value >= warn * 0.8) {
    return 'warning'
  }
  return 'success'
}

/** 内存使用率（后端给的是已用/总量 MB；总量为 0 时返回 null，界面显示"—"）。 */
export function memoryPercent(usedMB: number, totalMB: number): number | null {
  if (!Number.isFinite(usedMB) || !Number.isFinite(totalMB) || totalMB <= 0) {
    return null
  }
  return Math.round((usedMB / totalMB) * 1000) / 10
}
