/**
 * 通用格式化工具。
 */
const DATE_TIME_FORMATTER = new Intl.DateTimeFormat('zh-CN', {
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hour12: false,
})

/** 格式化时间戳为 yyyy/MM/dd HH:mm:ss，空值返回占位符。 */
export function formatDateTime(value?: string | number | Date | null): string {
  if (value === undefined || value === null || value === '') {
    return '-'
  }
  const date = value instanceof Date ? value : new Date(value)
  if (Number.isNaN(date.getTime())) {
    return String(value)
  }
  return DATE_TIME_FORMATTER.format(date)
}

/** 格式化持续时长（毫秒 → 人类可读）。 */
export function formatDuration(milliseconds?: number | null): string {
  if (milliseconds === undefined || milliseconds === null || milliseconds < 0) {
    return '-'
  }
  const totalSeconds = Math.floor(milliseconds / 1000)
  const hours = Math.floor(totalSeconds / 3600)
  const minutes = Math.floor((totalSeconds % 3600) / 60)
  const seconds = totalSeconds % 60
  if (hours > 0) {
    return `${hours}小时${minutes}分`
  }
  if (minutes > 0) {
    return `${minutes}分${seconds}秒`
  }
  return `${seconds}秒`
}

/** 格式化秒级"年龄"（心跳年龄等）：刚刚 / N 秒 / N 分钟 / N 小时 / N 天。 */
export function formatAgeSeconds(seconds?: number | null): string {
  if (seconds === undefined || seconds === null || Number.isNaN(seconds)) {
    return '-'
  }
  if (seconds < 0) {
    return '-'
  }
  if (seconds < 60) {
    return `${Math.floor(seconds)}秒前`
  }
  if (seconds < 3600) {
    return `${Math.floor(seconds / 60)}分钟前`
  }
  if (seconds < 86400) {
    return `${Math.floor(seconds / 3600)}小时前`
  }
  return `${Math.floor(seconds / 86400)}天前`
}

/** 计算百分比（保留 1 位），分母为 0 时返回 0。 */
export function percentOf(part: number, total: number): number {
  if (!total) {
    return 0
  }
  return Number(((part / total) * 100).toFixed(1))
}
