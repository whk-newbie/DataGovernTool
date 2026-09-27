/**
 * 附件下载单测（11 §5.6）：文件名解析、错误包络归一、不把令牌拼进 URL。
 */
import { describe, expect, it, vi } from 'vitest'

import { downloadFile, parseFileName } from '@/utils/download'
import { saveTokens } from '@/utils/token'

describe('parseFileName', () => {
  it('优先解析 filename*（UTF-8 编码）', () => {
    const name = parseFileName(
      "attachment; filename*=UTF-8''%E6%97%A5%E5%BF%97.txt; filename=fallback.txt",
      'x',
    )
    expect(name).toBe('日志.txt')
  })

  it('回退到 filename 与默认名', () => {
    expect(parseFileName('attachment; filename="task-logs.txt"', 'x')).toBe('task-logs.txt')
    expect(parseFileName(null, 'fallback.txt')).toBe('fallback.txt')
  })
})

describe('downloadFile', () => {
  it('带认证头下载并从响应头取名', async () => {
    saveTokens('token-1')
    const clicked: string[] = []
    vi.stubGlobal('URL', {
      createObjectURL: () => 'blob:mock',
      revokeObjectURL: () => {},
    })
    const fetchImpl = vi.fn(async (url: string, init?: RequestInit) => {
      expect(url).toBe('http://backend/api/v1/task-logs/export?task_id=7')
      expect((init?.headers as Record<string, string>).Authorization).toBe('Bearer token-1')
      return {
        ok: true,
        status: 200,
        headers: new Headers({ 'Content-Disposition': "attachment; filename*=UTF-8''logs.txt" }),
        blob: async () => new Blob(['a']),
      } as unknown as Response
    })
    const originalCreateElement = document.createElement.bind(document)
    vi.spyOn(document, 'createElement').mockImplementation((tag: string) => {
      const element = originalCreateElement(tag)
      if (tag === 'a') {
        const anchor = element as HTMLAnchorElement
        anchor.click = () => clicked.push(anchor.download)
      }
      return element
    })

    const name = await downloadFile('/task-logs/export?task_id=7', {
      fetchImpl: fetchImpl as unknown as typeof fetch,
      baseUrl: 'http://backend/api/v1',
    })
    expect(name).toBe('logs.txt')
    expect(clicked).toEqual(['logs.txt'])
  })

  it('失败时抛出保留错误码与 trace_id 的 ApiError', async () => {
    const fetchImpl = vi.fn(async () => ({
      ok: false,
      status: 403,
      json: async () => ({ code: 'PERMISSION_DENIED', message: '无导出权限', trace_id: 't-9' }),
    })) as unknown as typeof fetch
    await expect(
      downloadFile('/task-logs/export', { fetchImpl, baseUrl: 'http://backend/api/v1' }),
    ).rejects.toMatchObject({ code: 'PERMISSION_DENIED', traceId: 't-9', status: 403 })
  })
})
