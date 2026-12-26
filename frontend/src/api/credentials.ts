/**
 * 目标系统凭证管理接口（20 §七、25 §3.6 `/system/credentials`；迁移 000027）。
 *
 * 契约来源：后端 `internal/api/dto/credential.go`；权限统一 `setting:manage`。
 * 安全约定：**前端永不接收/展示明文**——请求只提交 `secret_ref`（secret 引用），
 * 响应只含引用与元数据；引用可用性检查只返回布尔与原因，不返回密钥值。
 *
 * 路由：
 *   GET    /system/credentials                          列表（筛选/分页）
 *   POST   /system/credentials                          登记（只提交 secret 引用）
 *   GET    /system/credentials/{credential_id}          详情（元数据 + 版本历史）
 *   PUT    /system/credentials/{credential_id}          修改元数据（不可改引用）
 *   POST   /system/credentials/{credential_id}/rotate   轮换（登记新引用、推进版本）
 *   POST   /system/credentials/{credential_id}/revoke   吊销（不可恢复，原因必填）
 *   POST   /system/credential-refs/check                引用可用性检查（不返回密钥值）
 */
import { api } from '@/api/client'
import type { PageResult } from '@/types/api'

/** 凭证视图（dto.CredentialResponse，只含引用，不含明文）。 */
export interface Credential {
  credential_id: number
  name: string
  target_system?: string
  description?: string
  /** 密钥引用（env:VAR / file:///abs/path / vault://mount/path#field），**不是**密钥本身。 */
  secret_ref: string
  /** active | revoked */
  status: string
  current_version: number
  last_rotated_at?: string
  next_rotation_at?: string
  revoked_at?: string
  revoked_by?: string
  revoke_reason?: string
  created_by?: string
  updated_by?: string
  created_at: string
  updated_at: string
}

/** 凭证版本视图（dto.CredentialVersionResponse，含已退役版本；只含引用）。 */
export interface CredentialVersion {
  version: number
  secret_ref: string
  /** active | retired */
  status: string
  note?: string
  created_by?: string
  created_at: string
  retired_at?: string
  retired_by?: string
  retire_reason?: string
}

/** 凭证详情：元数据 + 版本历史（dto.CredentialDetailResponse）。 */
export interface CredentialDetail extends Credential {
  versions: CredentialVersion[]
}

/** 引用可用性检查结果（dto.CredentialRefCheckResponse，**绝不含密钥值**）。 */
export interface CredentialRefCheck {
  secret_ref?: string
  /** env | file | vault */
  prefix?: string
  format_valid: boolean
  resolvable: boolean
  reason?: string
}

/** 列表查询参数。 */
export interface ListCredentialsQuery {
  keyword?: string
  target_system?: string
  status?: string
  page?: number
  page_size?: number
}

/** 登记请求体（只提交 secret 引用）。 */
export interface CreateCredentialPayload {
  name: string
  target_system?: string
  description?: string
  secret_ref: string
  next_rotation_at?: string | null
}

/** 修改元数据请求体（不包含 secret_ref：引用只能通过轮换变更）。 */
export interface UpdateCredentialPayload {
  name: string
  target_system?: string
  description?: string
  next_rotation_at?: string | null
}

/** 轮换请求体：登记新的 secret 引用并推进版本。 */
export interface RotateCredentialPayload {
  secret_ref: string
  reason?: string
  next_rotation_at?: string | null
}

/** 吊销请求体（原因必填写入审计；不可恢复）。 */
export interface RevokeCredentialPayload {
  reason: string
}

/** GET /api/v1/system/credentials（需 setting:manage）。 */
export function listCredentials(query: ListCredentialsQuery = {}): Promise<PageResult<Credential>> {
  const params: Record<string, string | number> = {
    page: query.page ?? 1,
    page_size: query.page_size ?? 20,
  }
  if (query.keyword) {
    params.keyword = query.keyword
  }
  if (query.target_system) {
    params.target_system = query.target_system
  }
  if (query.status) {
    params.status = query.status
  }
  return api.get<PageResult<Credential>>('/system/credentials', params)
}

/** GET /api/v1/system/credentials/{credential_id}（详情 + 版本历史）。 */
export function getCredential(credentialId: number): Promise<CredentialDetail> {
  return api.get<CredentialDetail>(`/system/credentials/${credentialId}`)
}

/** POST /api/v1/system/credentials（登记；只提交 secret 引用）。 */
export function createCredential(payload: CreateCredentialPayload): Promise<Credential> {
  return api.post<Credential>('/system/credentials', payload)
}

/** PUT /api/v1/system/credentials/{credential_id}（修改元数据；引用只能走轮换）。 */
export function updateCredential(
  credentialId: number,
  payload: UpdateCredentialPayload,
): Promise<Credential> {
  return api.put<Credential>(`/system/credentials/${credentialId}`, payload)
}

/** POST /api/v1/system/credentials/{credential_id}/rotate（轮换；旧版本退役保留）。 */
export function rotateCredential(
  credentialId: number,
  payload: RotateCredentialPayload,
): Promise<Credential> {
  return api.post<Credential>(`/system/credentials/${credentialId}/rotate`, payload)
}

/** POST /api/v1/system/credentials/{credential_id}/revoke（吊销；不可恢复）。 */
export function revokeCredential(
  credentialId: number,
  payload: RevokeCredentialPayload,
): Promise<Credential> {
  return api.post<Credential>(`/system/credentials/${credentialId}/revoke`, payload)
}

/** POST /api/v1/system/credential-refs/check（只检查引用是否可解析，不返回/不落库密钥值）。 */
export function checkCredentialRef(secretRef: string): Promise<CredentialRefCheck> {
  return api.post<CredentialRefCheck>('/system/credential-refs/check', { secret_ref: secretRef })
}
