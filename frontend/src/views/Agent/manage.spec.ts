/**
 * Agent 管理页纯逻辑单测（凭证掩码、注册/接入命令、可用动作、过期提示、复制降级）。
 *
 * 重点：① 明文凭证的出现位置与提示不能有歧义（错一次就是凭证泄露）；
 *      ② 已吊销 Agent 不可轮换/重吊销（与后端终态语义一致）。
 */
import { describe, expect, it, vi } from 'vitest'

import type { AgentOverview } from '@/api/monitor'
import {
  canRevoke,
  canRotate,
  copyText,
  credentialDaysLeft,
  credentialExpiryText,
  enrollmentAuthHint,
  enrollmentCommand,
  ENROLLMENT_TTL_OPTIONS,
  maskCredential,
  rotateHint,
} from '@/views/Agent/manage'

/** 构造监控视图行。 */
function agent(overrides: Partial<AgentOverview> = {}): AgentOverview {
  return {
    agent_id: 1,
    agent_name: 'resident-archive-01',
    status: 'idle',
    cpu_usage_percent: 0,
    memory_usage_mb: 0,
    memory_total_mb: 0,
    disk_usage_percent: 0,
    browser_process_count: 0,
    heartbeat_age_seconds: 5,
    alerts: null,
    ...overrides,
  }
}

describe('maskCredential', () => {
  it('保留前缀与末尾 4 位，中间掩码', () => {
    expect(maskCredential('agentak_abcdefghijklmnop')).toBe('agentak_abcd****mnop')
  })

  it('短值与空值降级显示', () => {
    expect(maskCredential('short')).toBe('shor****')
    expect(maskCredential('')).toBe('—')
    expect(maskCredential(null)).toBe('—')
  })
})

describe('注册与轮换提示', () => {
  it('注册命令包含后端地址/名称/注册码三要素，且末行是 register', () => {
    const command = enrollmentCommand('http://127.0.0.1:8080/', 'enroll_abc', 'agent-1')
    expect(command).toContain('DGP_BACKEND_URL=http://127.0.0.1:8080')
    expect(command).toContain('DGP_AGENT_NAME=agent-1')
    expect(command).toContain('DGP_ENROLLMENT_TOKEN=enroll_abc')
    expect(command.trimEnd().endsWith('python3 -m dgp_agent register')).toBe(true)
    expect(command).not.toContain('--mtls')
  })

  it('mTLS 注册码的命令末行是 register --mtls（不再误导为 token register）', () => {
    const command = enrollmentCommand('http://127.0.0.1:8080/', 'enroll_mtls', 'agent-mtls', 'mtls')
    expect(command).toContain('DGP_BACKEND_URL=http://127.0.0.1:8080')
    expect(command).toContain('DGP_AGENT_NAME=agent-mtls')
    expect(command).toContain('DGP_ENROLLMENT_TOKEN=enroll_mtls')
    expect(command.trimEnd().endsWith('python3 -m dgp_agent register --mtls')).toBe(true)
    // 大小写不敏感：后端按枚举返回小写，但界面数据异常时也不能退化为 token 命令。
    expect(
      enrollmentCommand('http://127.0.0.1:8080', 'enroll_mtls', 'agent-mtls', 'MTLS').trimEnd(),
    ).toMatch(/register --mtls$/)
    // 缺省/未知认证方式保持 token 行为（向后兼容旧调用方）。
    expect(enrollmentCommand('http://127.0.0.1:8080', 'e', 'a', '').trimEnd()).toMatch(/register$/)
  })

  it('回执说明按 auth_type 区分：mTLS 说明私钥/CSR/环境变量，token 说明 API Key', () => {
    const mtls = enrollmentAuthHint('mtls')
    expect(mtls).toContain('openssl')
    expect(mtls).toContain('DGP_AGENT_TLS_CERT')
    expect(mtls).toContain('不返回 API Key')
    expect(mtls).not.toContain('DGP_API_KEY')
    const token = enrollmentAuthHint('token')
    expect(token).toContain('DGP_API_KEY')
    expect(enrollmentAuthHint(null)).toBe(token)
  })

  it('缺省参数用占位符（避免生成一条会误执行的命令）', () => {
    const command = enrollmentCommand('', '', '')
    expect(command).toContain('<agent_name>')
    expect(command).toContain('<enrollment_token>')
    expect(command).toContain('http://127.0.0.1:8080')
  })

  it('轮换提示覆盖三步（注入新 Key / 重启 / 旧 Key 已失效）', () => {
    const hint = rotateHint('agent-1')
    expect(hint).toContain('DGP_API_KEY')
    expect(hint).toContain('DGP_AGENT_NAME=agent-1')
    expect(hint).toContain('旧 Key 已立即失效')
  })

  it('注册码有效期选项含后端默认 15 分钟', () => {
    expect(ENROLLMENT_TTL_OPTIONS.some((item) => item.value === 15)).toBe(true)
  })
})

describe('动作可用性（与后端终态语义一致）', () => {
  it('已吊销不可轮换/重吊销', () => {
    expect(canRotate(agent({ status: 'revoked' }))).toBe(false)
    expect(canRevoke(agent({ status: 'revoked' }))).toBe(false)
  })

  it('在线/离线/排空等状态可轮换可吊销', () => {
    for (const status of ['idle', 'running', 'draining', 'offline', 'error']) {
      expect(canRotate(agent({ status }))).toBe(true)
      expect(canRevoke(agent({ status }))).toBe(true)
    }
  })

  it('空值不可操作（未选择 Agent）', () => {
    expect(canRotate(null)).toBe(false)
    expect(canRevoke(undefined)).toBe(false)
  })
})

describe('凭证过期提示', () => {
  it('按剩余天数给出不同口径（含已过期与建议轮换）', () => {
    // 加 +1 小时偏移：构造与断言各自调用 Date.now()，正好取整到天时可能跨毫秒边界
    // 导致 59.9999 天 → 取整后变成 59 天（实测出现的偶发失败）。偏移后不再依赖时序。
    const inDays = (days: number): string =>
      new Date(Date.now() + days * 86_400_000 + 3_600_000).toISOString()
    expect(credentialExpiryText(inDays(60))).toContain('60 天后过期')
    expect(credentialExpiryText(inDays(10))).toContain('建议轮换')
    expect(credentialExpiryText(inDays(-3))).toContain('已过期')
    expect(credentialExpiryText('')).toBe('未登记过期时间')
    expect(credentialExpiryText('not-a-date')).toBe('未登记过期时间')
  })

  it('剩余天数计算容错', () => {
    expect(credentialDaysLeft('')).toBeNull()
    expect(credentialDaysLeft('not-a-date')).toBeNull()
    expect(
      credentialDaysLeft(new Date(Date.now() + 2 * 86_400_000).toISOString()),
    ).toBeGreaterThanOrEqual(1)
  })
})

describe('copyText 降级', () => {
  it('空值直接失败（不提示"已复制"）', async () => {
    await expect(copyText('  ')).resolves.toBe(false)
  })

  it('无剪贴板能力时返回 false 由调用方提示手工复制', async () => {
    const original = navigator.clipboard
    // jsdom 默认无 clipboard 实现：显式置空模拟不支持的环境
    Object.defineProperty(navigator, 'clipboard', { value: undefined, configurable: true })
    await expect(copyText('agentak_x')).resolves.toBe(false)
    Object.defineProperty(navigator, 'clipboard', { value: original, configurable: true })
  })

  it('有剪贴板能力时写入并返回 true', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    await expect(copyText('agentak_y')).resolves.toBe(true)
    expect(writeText).toHaveBeenCalledWith('agentak_y')
  })
})
