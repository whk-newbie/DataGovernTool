/**
 * Agent 管理与监控接口（09 §5、16 §3）。
 *
 * 复用 `api/monitor.ts` 的监控视图与指标曲线（同一后端资源），此处补充管理动作：
 * 注册码签发（`agent:register`，16 §3.1）与吊销（`agent:revoke`，16 §3.3）。
 * 契约来源：后端 `internal/api/dto/agent.go`。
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
