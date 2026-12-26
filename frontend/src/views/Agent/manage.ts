/**
 * Agent 管理页纯逻辑（凭证展示、注册/接入命令、可用动作判定）——便于单测。
 *
 * 权威来源：16 §三（注册引导：注册码 → 换 per-agent Key）、§四（凭证 90 天轮换 + 吊销）。
 *
 * 安全约定（20 §三）：明文凭证只在签发/轮换响应中出现一次，界面必须醒目提示"仅显示一次"，
 * 且**不写入浏览器存储**（不落 localStorage/sessionStorage），离开页面即不可再取。
 */
import type { AgentOverview } from '@/api/monitor'

/** 掩码显示凭证（只保留前缀与末尾 4 位；用于列表/回执二次确认，避免整屏明文）。 */
export function maskCredential(value: string | null | undefined): string {
  const raw = (value ?? '').trim()
  if (raw === '') {
    return '—'
  }
  if (raw.length <= 12) {
    return `${raw.slice(0, 4)}****`
  }
  return `${raw.slice(0, 12)}****${raw.slice(-4)}`
}

/** 注册码有效期选项（分钟）；后端缺省 15 分钟（16 §3.1 enrollment_ttl）。 */
export const ENROLLMENT_TTL_OPTIONS = [
  { label: '15 分钟（默认）', value: 15 },
  { label: '30 分钟', value: 30 },
  { label: '60 分钟', value: 60 },
] as const

/**
 * Agent 侧注册命令（16 §3.1 第 2 步）。
 *
 * 生成的命令可直接粘贴到 Agent 主机执行，**按注册码的 auth_type 区分**：
 *   - token：用注册码换取 per-agent Key（明文只打印一次，需立即保存为 DGP_API_KEY）；
 *   - mtls：执行 `register --mtls`，在 Agent 本机生成私钥+CSR（需要 openssl），由后端内部 CA
 *     签发客户端证书并保存（私钥 0600），随后按输出设置 DGP_AGENT_TLS_CERT/KEY/CA。
 *     mTLS 注册码不会返回 API Key，命令不能误导为普通 `register`。
 */
export function enrollmentCommand(
  backendBase: string,
  token: string,
  agentName: string,
  authType: string = 'token',
): string {
  const base = (backendBase || 'http://127.0.0.1:8080').replace(/\/+$/, '')
  const lines = [
    `DGP_BACKEND_URL=${base} \\`,
    `DGP_AGENT_NAME=${agentName || '<agent_name>'} \\`,
    `DGP_ENROLLMENT_TOKEN=${token || '<enrollment_token>'} \\`,
  ]
  if ((authType || '').trim().toLowerCase() === 'mtls') {
    lines.push('  python3 -m dgp_agent register --mtls')
  } else {
    lines.push('  python3 -m dgp_agent register')
  }
  return lines.join('\n')
}

/** 注册回执的认证方式说明（按 auth_type 区分，避免 mTLS 注册码被当成 token 使用）。 */
export function enrollmentAuthHint(authType: string | null | undefined): string {
  if ((authType || '').trim().toLowerCase() === 'mtls') {
    return [
      'mTLS 注册码：命令会在 Agent 本机生成私钥与 CSR（需要 openssl，无需 pip 依赖），由后端内部 CA',
      '签发客户端证书并保存到 ~/.dgp-agent/certs（agent.key 权限 0600）；随后按命令输出设置',
      'DGP_AGENT_TLS_CERT / DGP_AGENT_TLS_KEY / DGP_AGENT_TLS_CA 再运行（mTLS 不返回 API Key）。',
    ].join('')
  }
  return 'Token 注册码：命令会用注册码换取 per-agent API Key（明文仅显示一次），请立即保存为 DGP_API_KEY 后运行。'
}

/** 轮换后 Agent 侧重启提示（新 Key 注入方式）。 */
export function rotateHint(agentName: string): string {
  return [
    `① 在 Agent 主机上把新的 DGP_API_KEY 注入运行环境（如 systemd EnvironmentFile 或容器挂载的 secret 文件）；`,
    `② 重启 Agent：DGP_AGENT_NAME=${agentName || '<agent_name>'} python3 -m dgp_agent run；`,
 '③ 旧 Key 已立即失效，重启前该 Agent 无法领取任务。',
  ].join('\n')
}

/** 可轮换的 Agent 判定：已吊销不可轮换（吊销为终态）。 */
export function canRotate(agent: AgentOverview | null | undefined): boolean {
  return Boolean(agent) && agent?.status !== 'revoked'
}

/** 可吊销的 Agent 判定：已吊销的无需再吊销。 */
export function canRevoke(agent: AgentOverview | null | undefined): boolean {
  return Boolean(agent) && agent?.status !== 'revoked'
}

/** 凭证过期剩余天数（负数表示已过期；null 表示未登记过期时间）。 */
export function credentialDaysLeft(expiresAt: string | null | undefined): number | null {
  const raw = (expiresAt ?? '').trim()
  if (raw === '') {
    return null
  }
  const target = new Date(raw).getTime()
  if (Number.isNaN(target)) {
    return null
  }
  return Math.floor((target - Date.now()) / 86_400_000)
}

/** 过期提示文案（界面用）。 */
export function credentialExpiryText(expiresAt: string | null | undefined): string {
  const days = credentialDaysLeft(expiresAt)
  if (days === null) {
    return '未登记过期时间'
  }
  if (days < 0) {
    return `已过期 ${Math.abs(days)} 天（需轮换）`
  }
  if (days <= 14) {
    return `${days} 天后过期（建议轮换）`
  }
  return `${days} 天后过期`
}

/** 复制到剪贴板（浏览器环境；jsdom/无 navigator.clipboard 时回退为返回 false 由调用方提示手工复制）。 */
export async function copyText(value: string): Promise<boolean> {
  const text = (value ?? '').trim()
  if (text === '') {
    return false
  }
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    return false
  }
  return false
}
