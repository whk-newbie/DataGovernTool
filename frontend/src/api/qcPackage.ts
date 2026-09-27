/**
 * 规则包导入导出接口（12 §四/§5、22）。
 *
 * 与设计文档（frontend-design/02 §六）的对应关系需要说明：设计按 22 号给出
 * `preview → batches/{id} → confirm → import` 的六步端点；M5 实现把这些**合并**为
 * `POST /qc/packages/import`（上传即预览，直接返回静态校验/字段核验/冲突与 preview_token）
 * 与 `POST /qc/packages/imports/{id}/apply`（确认执行，可异步转后台作业）。
 * 因此向导的第 2/3 步读的是同一次预览响应，第 5 步（confirm）的令牌由预览直接下发。
 *
 * 权限：预览/导入 `qc_package:import`，批次查看 `qc_package:preview`，导出 `qc_package:export`。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 对象冲突（rulespkg.ObjectConflict）。 */
export interface PackageConflict {
  object_type: string
  object_code: string
  status: string
  message?: string
  existing_version?: string
  incoming_version?: string
  [key: string]: unknown
}

/**
 * 导入预览结果（service.ImportPreviewResult）——**注意与批次详情是两个形状**：
 * 预览只返回本次解析结论与预览令牌，不含 parse_status/apply_status/created_at 等落库字段。
 */
export interface ImportPreview {
  import_batch_id: number
  package_name?: string
  format_version?: string
  total_rules: number
  total_rule_groups?: number
  total_templates: number
  referenced_asset_codes?: string[]
  static_check_status: string
  field_check_status: string
  field_check_report?: Record<string, string[]>
  conflict_analysis?: PackageConflict[]
  /** 预览令牌（30 分钟有效；确认执行需回传，12 §5.5）。 */
  preview_token?: string
  /** 预览令牌过期时间（RFC3339）。 */
  preview_expires_at?: string
}

/** 导入批次视图（dto.ImportBatchResponse，12 §5.5）。 */
export interface ImportBatch {
  import_batch_id: number
  source_format: string
  format_version?: string
  package_name?: string
  file_size_bytes?: number
  parse_status: string
  parse_error?: string
  total_rules: number
  total_templates: number
  referenced_asset_codes?: string[]
  field_dependencies?: Record<string, string[]>
  static_check_status: string
  field_check_status: string
  field_check_report?: Record<string, unknown>
  conflict_analysis?: PackageConflict[]
  apply_status: string
  apply_stats?: Record<string, number>
  background_job_id?: number
  /** 预览令牌（30 分钟有效；确认执行需回传，12 §5.5）。 */
  preview_token?: string
  /** 预览令牌过期时间（RFC3339）。 */
  preview_expires_at?: string
  created_by?: string
  created_at: string
}

/**
 * 同步执行结果（service.ApplyImportResult）。
 *
 * 注意字段名是 `apply_stats`（与批次详情的 `apply_stats` 一致），不是 `stats`——
 * 实测（容器环境）确认过该形状，前端按此解析。
 */
export interface ApplyImportResult {
  import_batch_id: number
  apply_status: string
  apply_stats: Record<string, number>
}

/** 异步执行响应（apply?async=true）。 */
export interface ApplyImportAsync {
  job_id: number
  status: string
  async: boolean
  progress_channel: string
}

/** 预览上传选项。 */
export interface PreviewOptions {
  /** 包格式（yaml/xlsx），缺省 yaml。 */
  format?: string
  /** 严格字段核验：未通过即整包拒绝。 */
  strictFieldCheck?: boolean
}

/**
 * 包体来源：浏览器用 `File`（走 multipart，由浏览器流式读取，整包不驻留内存）；
 * 自动化/脚本可直接给包体文本（走原始请求体，后端同样支持，Content-Type=application/yaml）。
 */
export type PackageSource = File | string

/** 构造上传请求体与请求头。 */
function packageBody(source: PackageSource): { body: unknown; headers: Record<string, string> } {
  if (typeof source === 'string') {
    return { body: source, headers: { 'Content-Type': 'application/yaml' } }
  }
  const form = new FormData()
  form.append('file', source)
  return { body: form, headers: {} }
}

/** POST /api/v1/qc/packages/import（上传即预览）。 */
export function previewImport(
  source: PackageSource,
  options: PreviewOptions = {},
): Promise<ImportPreview> {
  const params = new URLSearchParams({ format: options.format ?? 'yaml' })
  if (options.strictFieldCheck) {
    params.set('strict_field_check', 'true')
  }
  const { body, headers } = packageBody(source)
  return api.post<ImportPreview>(`/qc/packages/import?${params.toString()}`, body, headers)
}

/** GET /api/v1/qc/packages/imports（需 qc_package:preview）。 */
export function listImportBatches(page = 1, pageSize = 20): Promise<PageResult<ImportBatch>> {
  return api.get<PageResult<ImportBatch>>('/qc/packages/imports', { page, page_size: pageSize })
}

/** GET /api/v1/qc/packages/imports/{id}（需 qc_package:preview）。 */
export function getImportBatch(batchId: number): Promise<ImportBatch> {
  return api.get<ImportBatch>(`/qc/packages/imports/${batchId}`)
}

/**
 * POST /api/v1/qc/packages/imports/{id}/apply（确认执行，12 §5.5）。
 *
 * 执行需**重新提交包体**（预览令牌 + 内容），故这里同样接收包体来源；
 * `async=true` 时后端仅入队并返回 job_id（进度经 SSE `pkg_import_progress` 推送）。
 */
export function applyImport(
  batchId: number,
  source: PackageSource,
  options: { previewToken: string; allowPartial?: boolean; async?: boolean },
): Promise<ApplyImportResult | ApplyImportAsync> {
  const params = new URLSearchParams({ preview_token: options.previewToken })
  if (options.allowPartial) {
    params.set('allow_partial', 'true')
  }
  if (options.async) {
    params.set('async', 'true')
  }
  const { body, headers } = packageBody(source)
  return api.post<ApplyImportResult | ApplyImportAsync>(
    `/qc/packages/imports/${batchId}/apply?${params.toString()}`,
    body,
    headers,
  )
}

/**
 * 把批次详情映射为预览视图（历史批次回看用）。
 *
 * 历史批次**不含预览令牌**：只能回看结论，要再次执行必须重新上传预览。
 */
export function toPreviewView(detail: ImportBatch): ImportPreview {
  return {
    import_batch_id: detail.import_batch_id,
    package_name: detail.package_name,
    format_version: detail.format_version,
    total_rules: detail.total_rules,
    total_templates: detail.total_templates,
    referenced_asset_codes: detail.referenced_asset_codes,
    static_check_status: detail.static_check_status,
    field_check_status: detail.field_check_status,
    field_check_report: detail.field_check_report
      ? Object.fromEntries(
          Object.entries(detail.field_check_report).map(([key, value]) => [
            key,
            Array.isArray(value) ? value.map(String) : [],
          ]),
        )
      : undefined,
    conflict_analysis: detail.conflict_analysis,
  }
}

/** 判断异步响应（含 job_id）。 */
export function isAsyncApply(
  result: ApplyImportResult | ApplyImportAsync,
): result is ApplyImportAsync {
  return (result as ApplyImportAsync).job_id !== undefined
}

/** 后台作业视图（dto.JobResponse，03 §7.1）。 */
export interface BackgroundJob {
  job_id: number
  job_type: string
  job_name?: string
  status: string
  retry_count: number
  max_retries: number
  error_message?: string
  started_at?: string
  completed_at?: string
  created_at: string
  updated_at: string
}

/** GET /api/v1/jobs/{job_id}（需 task:view）。 */
export function getJob(jobId: number): Promise<BackgroundJob> {
  return api.get<BackgroundJob>(`/jobs/${jobId}`)
}

/** 导出请求（dto.ExportPackageRequest）。 */
export interface ExportRequest {
  template_codes?: string[]
  include_dicts?: boolean
}

/** 导出结果（service.ExportResult，内含 YAML 文本）。 */
export interface ExportResult {
  export_job_id: number
  package_name: string
  format: string
  content: string
  total_rules: number
  total_rule_groups: number
  total_templates: number
}

/** POST /api/v1/qc/packages/export（需 qc_package:export）。 */
export function exportPackage(payload: ExportRequest = {}): Promise<ExportResult> {
  return api.post<ExportResult>('/qc/packages/export', payload)
}

/** 导入批次复核结果（service.ImportRecheckResult，12 §5.3.3）。 */
export interface ImportRecheckResult {
  import_batch_id: number
  field_check_status: string
  field_check_report?: Record<string, string[]>
  missing_fields?: Record<string, string[]>
  verified: boolean
  cleared_rules: number
  cleared_groups: number
  cleared_templates: number
  imported_objects: number
}

/** 字段核验明细（GET /imports/{id}/field-report）。 */
export interface ImportFieldReport {
  import_batch_id: number
  field_check_status: string
  field_check_report?: Record<string, string[]>
  missing_fields?: Record<string, string[]>
  referenced_assets?: string[]
  field_dependencies?: Record<string, string[]>
  apply_status: string
}

/**
 * POST /api/v1/qc/packages/imports/{id}/recheck（需 qc_package:recheck）。
 *
 * 复核是**重新核验**：按当前已发布契约再跑一次字段核验，通过才清 needs_verify。
 */
export function recheckImport(batchId: number): Promise<ImportRecheckResult> {
  return api.post<ImportRecheckResult>(`/qc/packages/imports/${batchId}/recheck`)
}

/** GET /api/v1/qc/packages/imports/{id}/field-report（需 qc_package:preview）。 */
export function getFieldReport(batchId: number): Promise<ImportFieldReport> {
  return api.get<ImportFieldReport>(`/qc/packages/imports/${batchId}/field-report`)
}
