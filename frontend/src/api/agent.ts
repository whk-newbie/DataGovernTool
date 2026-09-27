/**
 * Agent 管理与监控接口（09 §5、16 §3）。
 *
 * 复用 `api/monitor.ts` 的监控视图与指标曲线（同一后端资源），此处补充管理动作：
 *   注册码签发 `POST /agents/enrollment`（`agent:register`，16 §3.1）
 *   凭证轮换   `POST /agents/{id}/rotate`（`agent:manage`，16 §四）
 *   凭证吊销   `POST /agents/{id}/revoke`（`agent:revoke`，16 §3.3）
 * 契约来源：后端 `internal/api/dto/agent.go`。
 *
 * 注意：**明文凭证只在签发/轮换响应里出现一次**（库里只存 bcrypt 哈希），
 * 因此界面必须提供"立即复制"并明确提示关闭后无法再次查看。
 */
import { api } from '@/api/client'

/** 注册码签发请求（dto.EnrollmentRequest）。 */
export interface EnrollmentRequest {
  tenant_id: number
  agent_name: string
  /** 认证方式：mtls | token（缺省由后端决定）。 */
  auth_type?: string
  /** 有效期（分钟，缺省后端默认）。 */
  ttl_minutes?: number
}

/** 注册码签发结果（service.CreateEnrollmentResult，仅返回一次）。 */
export interface EnrollmentResult {
  enrollment_token: string
  agent_name: string
  tenant_id: number
  auth_type: string
  expires_at: string
}

/** 吊销请求（dto.RevokeAgentRequest）。 */
export interface RevokeRequest {
  tenant_id: number
  reason?: string
}

/** POST /api/v1/agents/enrollment（需 agent:register）。 */
export function createEnrollment(payload: EnrollmentRequest): Promise<EnrollmentResult> {
  return api.post<EnrollmentResult>('/agents/enrollment', payload)
}

/** POST /api/v1/agents/{agent_id}/revoke（需 agent:revoke）。 */
export function revokeAgent(agentId: number, payload: RevokeRequest): Promise<unknown> {
  return api.post(`/agents/${agentId}/revoke`, payload)
}

/** 凭证轮换请求（dto.RotateCredentialRequest，16 §四）。 */
export interface RotateCredentialRequest {
  tenant_id: number
  /** 轮换原因（写审计；可选）。 */
  reason?: string
}

/** 凭证轮换结果（service.RotateCredentialResult）——api_key 仅此一次返回。 */
export interface RotateCredentialResult {
  agent_id: number
  agent_name: string
  api_key: string
  api_key_prefix: string
  auth_type: string
  expires_at: string
}

/**
 * POST /api/v1/agents/{agent_id}/rotate（需 agent:manage）。
 *
 * 语义（16 §四）：旧 Key 在本次调用后**立即失效**（无法双活），Agent 需重启并注入新
 * `DGP_API_KEY`；已吊销的 Agent 不可轮换（返回 409，需重新签发注册码）。
 */
export function rotateAgentCredential(
  agentId: number,
  payload: RotateCredentialRequest,
): Promise<RotateCredentialResult> {
  return api.post<RotateCredentialResult>(`/agents/${agentId}/rotate`, payload)
}
