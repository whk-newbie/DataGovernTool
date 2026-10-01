/**
 * 资产与契约接口（02 §4、06 §十~§十九、19 §二权限）。
 *
 * 路由与权限对应（backend/internal/api/router/router.go）：
 *   GET    /assets                        asset:view            资产列表
 *   POST   /assets                        asset:create          新建资产
 *   GET    /assets/{id}                   asset:view            资产详情 + 契约版本列表
 *   PUT    /assets/{id}                   asset:create          修改资产
 *   GET    /assets/{id}/contracts         asset:view            某资产的契约版本
 *   POST   /assets/{id}/contracts         asset:create          上报契约（触发解析/自动发布判定）
 *   POST   /assets/{id}/verify-fields     asset:view            字段核验（不落库）
 *   GET    /contracts?status=…            asset:view            跨资产契约列表（审批页取 status=review）
 *   GET    /contracts/{id}                asset:view            契约详情（含字段）
 *   POST   /contracts/{id}/review         asset:contract.review 送审
 *   POST   /contracts/{id}/approve        asset:contract.review 批准并发布（触发 DDL）
 *   POST   /contracts/{id}/reject         asset:contract.review 驳回
 *   POST   /contracts/{id}/publish        asset:contract.publish 直接发布（兼容变更）
 *   POST   /contracts/{id}/deprecate      asset:contract.deprecate 停用
 *
 * 注意：契约字段里的 `sensitivity_level` 决定界面是否掩码（20 号合规），
 * 掩码逻辑在 `@/components/FieldMask.vue` 与 `@/views/Asset/contract.ts` 中统一处理。
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 资产视图（dto.AssetResponse，02 §4.1）。 */
export interface DataAsset {
  asset_id: number
  code: string
  name: string
  category?: string
  description?: string
  business_domain?: string
  is_system: boolean
  created_by?: string
  created_at: string
  updated_at: string
}

/** 契约字段（dto.ContractField，与 contract.Field 同构）。 */
export interface ContractField {
  field_code: string
  field_name?: string
  field_type: string
  physical_column_name?: string
  max_length?: number
  precision_scale?: string
  is_nullable: boolean
  is_natural_key: boolean
  default_value?: string
  validation_rules?: Record<string, unknown>
  dictionary_code?: string
  /** 敏感级别（20 §4.1）：public/internal/confidential/secret。 */
  sensitivity_level?: string
  is_indexed: boolean
  is_qc_enabled: boolean
  is_exportable: boolean
  is_fillable: boolean
  fill_strategy?: string
  field_order: number
  description?: string
}

/** 契约版本视图（dto.ContractResponse，06 §十一 状态机）。 */
export interface ContractVersion {
  contract_version_id: number
  asset_id: number
  asset_code?: string
  asset_name?: string
  version: string
  /** submitted | draft | review | published | deprecated */
  status: string
  change_summary?: string
  /** 变更级别（06 §十二）：patch | minor | major。 */
  change_grade?: string
  submitted_by?: string
  reviewed_by?: string
  review_comment?: string
  published_by?: string
  deprecated_by?: string
  submitted_at?: string
  reviewed_at?: string
  published_at?: string
  deprecated_at?: string
  previous_version_id?: number
  fields?: ContractField[]
  created_at: string
  updated_at: string
}

/** 资产详情响应（GET /assets/{id}：资产 + 契约版本列表）。 */
export interface AssetDetail {
  asset: DataAsset
  contracts: ContractVersion[] | null
}

/** 契约上报请求（dto.ContractSubmitRequest）。 */
export interface ContractSubmitRequest {
  asset_code?: string
  asset_name?: string
  asset_category?: string
  business_domain?: string
  change_summary?: string
  fields: ContractField[]
}

/** 字段变更明细（contract.FieldModification，06 §5.1）。 */
export interface FieldModification {
  field_code: string
  /** type_widen | type_narrow | type_change | nullable_relax | nullable_tighten | default_change | rule_change */
  kind: string
  before: string
  after: string
}

/** 字段重命名识别结果（contract.FieldRename）。 */
export interface FieldRename {
  from_code: string
  to_code: string
  column: string
}

/** 两次字段集对比结果（contract.SchemaChanges）。 */
export interface SchemaChanges {
  is_initial: boolean
  added?: ContractField[] | null
  removed?: ContractField[] | null
  modified?: FieldModification[] | null
  renamed?: FieldRename[] | null
}

/**
 * 契约上报结果（handler 的匿名响应体）。
 *
 * 字段与后端 `SubmitContractResult` + handler 组装的 `changes` 一一对应；
 * `auto_published=false && requires_review=true` 表示已进入 review 等待审批（06 §十二）。
 */
export interface ContractSubmitResult {
  asset: DataAsset
  contract: ContractVersion
  /** 变更级别：patch | minor | major。 */
  change_grade: string
  auto_published: boolean
  requires_review: boolean
  ddl_plan?: DDLPlan | null
  changes: SchemaChanges
}

/** DDL 计划（dto.DDLPlanResponse，发布前人工复核用）。 */
export interface DDLPlan {
  table_name: string
  is_new_table: boolean
  statements: string[] | null
  warnings?: string[] | null
}

/** 字段核验结果（service.VerifyFieldsResult，POST /assets/{id}/verify-fields）。 */
export interface VerifyFieldsResult {
  /** verified | missing_fields | asset_missing */
  status: string
  asset_code: string
  contract_version?: string
  missing_fields?: string[] | null
  available_field_count: number
}

/** 新建资产请求（dto.AssetCreateRequest）。 */
export interface AssetCreateRequest {
  code: string
  name: string
  category?: string
  description?: string
  business_domain?: string
}

/** 修改资产请求（dto.AssetUpdateRequest）。 */
export interface AssetUpdateRequest {
  name: string
  category?: string
  description?: string
  business_domain?: string
}

/** GET /api/v1/assets（需 asset:view）。 */
export function listAssets(
  query: {
    keyword?: string
    /** 所属类别（精确匹配，2026-10 新增后端筛选参数）。 */
    category?: string
    /** 业务域（精确匹配，2026-10 新增后端筛选参数）。 */
    business_domain?: string
    page?: number
    page_size?: number
  } = {},
): Promise<PageResult<DataAsset>> {
  return api.get<PageResult<DataAsset>>('/assets', { ...query })
}

/** GET /api/v1/assets/{asset_id}（需 asset:view）。 */
export function getAsset(assetId: number): Promise<AssetDetail> {
  return api.get<AssetDetail>(`/assets/${assetId}`)
}

/** POST /api/v1/assets（需 asset:create）。 */
export function createAsset(payload: AssetCreateRequest): Promise<DataAsset> {
  return api.post<DataAsset>('/assets', payload)
}

/** PUT /api/v1/assets/{asset_id}（需 asset:create）。 */
export function updateAsset(assetId: number, payload: AssetUpdateRequest): Promise<DataAsset> {
  return api.put<DataAsset>(`/assets/${assetId}`, payload)
}

/** GET /api/v1/assets/{asset_id}/contracts（需 asset:view；后端按 PageResult 包络返回）。 */
export function listAssetContracts(assetId: number): Promise<PageResult<ContractVersion>> {
  return api.get<PageResult<ContractVersion>>(`/assets/${assetId}/contracts`)
}

/** POST /api/v1/assets/{asset_id}/contracts（需 asset:create）。 */
export function submitContract(
  assetId: number,
  payload: ContractSubmitRequest,
): Promise<ContractSubmitResult> {
  return api.post<ContractSubmitResult>(`/assets/${assetId}/contracts`, payload)
}

/** POST /api/v1/assets/{asset_id}/verify-fields（需 asset:view，不落库）。 */
export function verifyFields(
  assetId: number,
  payload: { tenant_id: number; required_fields: string[] },
): Promise<VerifyFieldsResult> {
  return api.post<VerifyFieldsResult>(`/assets/${assetId}/verify-fields`, payload)
}

/** GET /api/v1/contracts（需 asset:view）：契约列表，status 为空表示全部。 */
export function listContracts(
  query: {
    status?: string
    /** 关键字：资产编码 / 资产名（服务端筛选，审批页按资产定位待审契约）。 */
    keyword?: string
    page?: number
    page_size?: number
  } = {},
): Promise<PageResult<ContractVersion>> {
  return api.get<PageResult<ContractVersion>>('/contracts', { ...query })
}

/** GET /api/v1/contracts/{contract_version_id}（需 asset:view，含字段）。 */
export function getContract(contractVersionId: number): Promise<ContractVersion> {
  return api.get<ContractVersion>(`/contracts/${contractVersionId}`)
}

/** 契约状态流转动作（review/approve/reject/publish/deprecate）。 */
export type ContractAction = 'review' | 'approve' | 'reject' | 'publish' | 'deprecate'

/**
 * 契约状态流转（POST /contracts/{id}/{action}）。
 *
 * 语义差异（06 §十一/§十三）：
 *   - review：送审（draft → review）；
 *   - approve：批准**并发布**（review → published，触发 DDL），必须填评审意见；
 *   - reject：驳回（review → draft），必须填原因；
 *   - publish：兼容变更直接发布；deprecate：停用（存量批次按版本钉住，不受影响）。
 */
export function transitionContract(
  contractVersionId: number,
  action: ContractAction,
  payload: { comment?: string; reason?: string } = {},
): Promise<ContractVersion | { contract: ContractVersion; ddl_plan?: DDLPlan | null }> {
  // approve 返回 {contract, ddl_plan}；review/reject/publish/deprecate 直接返回契约版本。
  return api.post<ContractVersion | { contract: ContractVersion; ddl_plan?: DDLPlan | null }>(
    `/contracts/${contractVersionId}/${action}`,
    payload,
  )
}

/** 归一化流转响应：统一取出 ContractVersion（approve 的 ddl_plan 由调用方另取）。 */
export function transitionedContract(
  result: ContractVersion | { contract: ContractVersion; ddl_plan?: DDLPlan | null },
): ContractVersion {
  return 'contract' in result ? result.contract : result
}
