/**
 * 带认证头的文件下载（11 §5.6 日志导出、12 §5 规则包导出）。
 *
 * 为什么不用 <a :href>：导出接口需要 Authorization 头，而拼 URL 传令牌
 * 会把凭据留在浏览器历史/代理日志中（20 §三 合规要求）。
 * 这里用 fetch + Blob 下载，并从 Content-Disposition 解析文件名。
 */
import { ApiError, type ApiEnvelope } from '@/types/api'
import { readAccessToken } from '@/utils/token'

/** 从 Content-Disposition 解析文件名（兼容 filename* 与 filename）。 */
export function parseFileName(disposition: string | null, fallback: string): string {
  if (!disposition) {
    return fallback
  }
  const encoded = /filename\*=UTF-8''([^;]+)/i.exec(disposition)
  if (encoded?.[1]) {
    try {
      return decodeURIComponent(encoded[1])
    } catch {
      return fallback
    }
  }
  const plain = /filename="?([^";]+)"?/i.exec(disposition)
  return plain?.[1] ?? fallback
}

/**
 * 下载二进制/文本附件。
 *
 * 失败时若响应体是统一包络，则抛出带错误码与 trace_id 的 ApiError（便于排障）。
 */
export async function downloadFile(
  url: string,
  options: { fallbackName?: string; baseUrl?: string; fetchImpl?: typeof fetch } = {},
): Promise<string> {
  const baseUrl = options.baseUrl ?? import.meta.env.VITE_API_BASE_URL ?? '/api/v1'
  const doFetch = options.fetchImpl ?? globalThis.fetch.bind(globalThis)
  const token = readAccessToken()

  const response = await doFetch(`${baseUrl}${url}`, {
    method: 'GET',
    headers: token ? { Authorization: `Bearer ${token}` } : {},
  })
  if (!response.ok) {
    let envelope: ApiEnvelope<unknown> | null = null
    try {
      envelope = (await response.json()) as ApiEnvelope<unknown>
    } catch {
      envelope = null
    }
    throw new ApiError(
      envelope?.code ?? 'DOWNLOAD_FAILED',
      envelope?.message ?? `下载失败（HTTP ${response.status}）`,
      envelope?.trace_id,
      undefined,
      response.status,
    )
  }

  const fileName = parseFileName(
    response.headers.get('Content-Disposition'),
    options.fallbackName ?? 'download',
  )
  const blob = await response.blob()
  const objectUrl = URL.createObjectURL(blob)
  try {
    const link = document.createElement('a')
    link.href = objectUrl
    link.download = fileName
    document.body.appendChild(link)
    link.click()
    link.remove()
  } finally {
    URL.revokeObjectURL(objectUrl)
  }
  return fileName
}
