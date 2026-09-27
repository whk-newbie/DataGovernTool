/**
 * 规则包导入向导端到端联调（打真实后端）。
 *
 * 全链路（与页面点击等价，仅少一层 DOM）：
 *   导出已发布包（拿到可再次导入的 YAML）→ 上传预览（静态校验/冲突/预览令牌）
 *   → 异步确认执行（返回 job_id）→ 轮询作业终态 → 回读批次 apply_status。
 * 另外覆盖 XLSX 往返（12 §3.3）：导出 XLSX（base64 承载，二进制不得放文本字段）
 *   → 还原字节 → 以二进制请求体上传预览（必须显式给 format=xlsx）。
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { api, http } from '@/api/client'
import {
  applyImport,
  exportPackage,
  getFieldReport,
  getImportBatch,
  getJob,
  isAsyncApply,
  previewImport,
  recheckImport,
  toExportArtifact,
} from '@/api/qcPackage'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

/** 轮询作业直到终态。 */
async function waitJob(jobId: number, timeoutMs = 60_000): Promise<string> {
  const started = Date.now()
  for (;;) {
    const job = await getJob(jobId)
    if (job.status === 'succeeded') {
      return 'succeeded'
    }
    if (job.status === 'failed') {
      return `failed:${job.error_message ?? ''}`
    }
    if (Date.now() - started > timeoutMs) {
      return `timeout:${job.status}`
    }
    await new Promise((resolve) => setTimeout(resolve, 1000))
  }
}

/** 读取下载产物字节（jsdom 的 Blob 未实现 arrayBuffer()，回退 FileReader）。 */
async function readArtifactBytes(blob: Blob): Promise<Uint8Array> {
  if (typeof blob.arrayBuffer === 'function') {
    return new Uint8Array(await blob.arrayBuffer())
  }
  const buffer = await new Promise<ArrayBuffer>((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(reader.result as ArrayBuffer)
    reader.onerror = () => reject(reader.error)
    reader.readAsArrayBuffer(blob)
  })
  return new Uint8Array(buffer)
}

describe('规则包导入向导联调', () => {
  beforeAll(async () => {
    try {
      reachable = (await fetch(`${ROOT_BASE}/healthz`)).ok
    } catch {
      reachable = false
    }
    if (!reachable) {
      return
    }
    http.defaults.adapter = 'http'
    http.defaults.baseURL = API_BASE
    setActivePinia(createPinia())
    await useAuthStore().login('admin', 'Admin@12345')
  })

  afterAll(() => {
    clearTokens()
  })

  it('导出 → 预览 → 异步执行 → 守护作业终态 → 批次 applied', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const exported = await exportPackage({ include_dicts: false })
    expect(exported.content).toContain('format_version')

    // 自动化路径走原始包体（application/yaml）；浏览器路径（File → multipart）由容器 curl 用例覆盖。
    const preview = await previewImport(exported.content, { strictFieldCheck: false })
    expect(preview.static_check_status).toBe('passed')
    expect(preview.preview_token).toBeTruthy()
    expect(preview.import_batch_id).toBeGreaterThan(0)

    const applied = await applyImport(preview.import_batch_id, exported.content, {
      previewToken: preview.preview_token as string,
      async: true,
    })
    expect(isAsyncApply(applied)).toBe(true)
    if (!isAsyncApply(applied)) {
      return
    }
    expect(applied.job_id).toBeGreaterThan(0)
    expect(applied.progress_channel).toBe('pkg_import_progress')

    const outcome = await waitJob(applied.job_id)
    expect(outcome).toBe('succeeded')

    const batch = await getImportBatch(preview.import_batch_id)
    expect(batch.apply_status).toBe('applied')
    expect(batch.background_job_id).toBe(applied.job_id)
  })

  it('复核：未通过不清位，资产同步后通过并清位（12 §5.3.3）', async () => {
    if (!reachable) {
      return
    }
    // 造一个引用"不存在的资产"的包：预览应给出 asset_missing（软校验，草稿带 needs_verify）。
    const missingAsset = `e2e_recheck_${Date.now()}`
    const pkg = `format_version: "1.0"
package:
  name: e2e_recheck_pkg_${Date.now()}
  description: 复核用例
  exported_by: e2e
templates:
  - ref: templates.TPL_${missingAsset}
    template_code: TPL_${missingAsset}
    template_name: 复核用例模板
    category: test
    assets:
      - {asset_code: ${missingAsset}, asset_alias: archive, required_for_run: true}
    rules:
      - {ref: rules.R_${missingAsset}, order: 1}
rules:
  - ref: rules.R_${missingAsset}
    rule_code: R_${missingAsset}
    rule_name: 姓名非空
    rule_type: custom_sql
    severity: error
    category: completeness
    target_field_code: person_name
    error_message_template: 姓名为空
    score_deduction: 1
    remediation_strategy: fill_candidate
    sql_template: |
      SELECT id AS record_id, 'person_name' AS field_code
      FROM {{asset:archive}} WHERE person_name IS NULL
`
    const preview = await previewImport(pkg, { strictFieldCheck: false })
    expect(preview.field_check_status).not.toBe('verified')
    await applyImport(preview.import_batch_id, pkg, {
      previewToken: preview.preview_token as string,
    })

    // 1) 字段核验明细接口：给出缺失资产。
    const fieldReport = await getFieldReport(preview.import_batch_id)
    expect(Object.keys(fieldReport.missing_fields ?? {}).length).toBeGreaterThan(0)

    // 2) 复核（资产未同步）：不通过、不清位。
    const failed = await recheckImport(preview.import_batch_id)
    expect(failed.verified).toBe(false)
    expect(failed.cleared_rules).toBe(0)
    expect(Object.keys(failed.missing_fields ?? {}).length).toBeGreaterThan(0)

    // 3) 同步资产契约（走资产接口：先建资产，再提交契约并发布）后复核通过并清位。
    const assetCode = missingAsset
    const created = await api.post<{ asset_id: number }>('/assets', {
      code: assetCode,
      name: '复核用例资产',
      category: 'basic_info',
      business_domain: 'verify',
    })
    const submitted = await api.post<{
      contract: { contract_version_id: number }
      auto_published: boolean
    }>(`/assets/${created.asset_id}/contracts`, {
      asset_code: assetCode,
      asset_name: '复核用例资产',
      asset_category: 'basic_info',
      fields: [
        {
          field_code: 'person_name',
          field_name: '姓名',
          field_type: 'string',
          is_nullable: true,
          is_qc_enabled: true,
          is_exportable: true,
        },
      ],
    })
    // 契约需为 published 才认为"资产已同步"；后端对兼容变更会自动发布（auto_published）。
    if (!submitted.auto_published) {
      await api.post(`/contracts/${submitted.contract.contract_version_id}/publish`)
    }
    const passed = await recheckImport(preview.import_batch_id)
    expect(passed.verified).toBe(true)
    expect(passed.cleared_rules).toBeGreaterThan(0)

    // 4) 批次核验结论回写 verified。
    const batch = await getImportBatch(preview.import_batch_id)
    expect(batch.field_check_status).toBe('verified')
  })

  it('预览令牌不匹配时拒绝执行（12 §5.5 令牌校验）', async () => {
    if (!reachable) {
      return
    }
    const exported = await exportPackage({ include_dicts: false })
    const preview = await previewImport(exported.content, { strictFieldCheck: false })

    const outcome = await applyImport(preview.import_batch_id, exported.content, {
      previewToken: 'not-the-token',
      async: true,
    }).then(
      () => 'ok',
      (error: { code?: string; status?: number }) => error.code ?? error.status,
    )
    expect(['PERMISSION_DENIED', 403]).toContain(outcome)
  })

  it('XLSX 导出 → 二进制上传预览（12 §3.3 双向）', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const exported = await exportPackage({ include_dicts: false, format: 'xlsx' })
    expect(exported.format).toBe('xlsx')
    // 二进制走 base64，文本字段必须留空（否则 JSON 编码会把非法 UTF-8 替换成 U+FFFD）。
    expect(exported.content).toBe('')
    expect(exported.content_base64).toBeTruthy()

    const artifact = toExportArtifact(exported)
    expect(artifact.fileName.endsWith('.xlsx')).toBe(true)
    const bytes = await readArtifactBytes(artifact.blob)
    // ZIP 魔数：证明二进制没有被编码路径破坏。
    expect([bytes[0], bytes[1]]).toEqual([0x50, 0x4b])
    expect(exported.file_size_bytes).toBe(bytes.byteLength)

    const preview = await previewImport(bytes, { format: 'xlsx', strictFieldCheck: false })
    expect(preview.static_check_status).toBe('passed')
    expect(preview.total_rules).toBeGreaterThan(0)
    expect(preview.preview_token).toBeTruthy()

    // 格式与内容不符必须明确失败（不做静默降级）。
    await expect(previewImport(bytes, { format: 'yaml' })).rejects.toBeTruthy()
  })
})
