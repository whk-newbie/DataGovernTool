/**
 * 目标系统凭证管理页纯逻辑单测（20 §七、25 §3.6）。
 *
 * 重点：① 引用格式校验与后端同口径，且**错误信息不回显输入**（误贴明文不泄漏）；
 *      ② 元数据修改载荷**绝不包含 secret_ref**（引用只能通过轮换变更）；
 *      ③ 吊销/轮换确认文案明确不可恢复/旧版本保留；
 *      ④ 页面固定提示"只登记引用，值放外部 secret 存储；本平台不显示明文"。
 */
import { describe, expect, it } from 'vitest'

import { layoutChildren } from '@/router'
import {
  SECRET_REF_FORMATS_TEXT,
  SECRET_REF_NOTICE,
  buildCreatePayload,
  buildRotatePayload,
  buildUpdatePayload,
  canOperate,
  credentialStatusLabel,
  credentialStatusTagType,
  emptyCredentialForm,
  nextRotationHint,
  revokeConfirmMessage,
  rotateConfirmMessage,
  secretRefKind,
  toIsoInput,
  toOptionalIso,
  validateCredentialName,
  validateSecretRef,
  versionStatusLabel,
  versionStatusTagType,
} from '@/views/System/credentials'

describe('引用格式校验', () => {
  it('接受 env:变量名、file:///绝对路径 与 vault://挂载名/路径#字段名（去首尾空白）', () => {
    expect(validateSecretRef('env:TARGET_PASSWORD')).toBe('')
    expect(validateSecretRef('  env:lower_case_2  ')).toBe('')
    expect(validateSecretRef('file:///run/secrets/target')).toBe('')
    expect(validateSecretRef('file:///var/run/secrets/data.json')).toBe('')
    expect(validateSecretRef('vault://secret/target#password')).toBe('')
    expect(validateSecretRef('vault://kv/team/app/prod#api_key')).toBe('')
    expect(validateSecretRef('  vault://secret/a.b_c-d#pass.word  ')).toBe('')
    expect(validateSecretRef('vault://secret/target#p@ss')).toBe('')
  })

  it('拒绝空值、明文与不支持的引用', () => {
    const invalid = [
      '',
      '   ',
      'plain-secret-value',
      'P@ssw0rd-raw',
      'env:',
      'env:1ABC',
      'env:A-B',
      'env:A B',
      'file://',
      'file://relative/path',
      'file:///run/secrets/',
      'file:///run/../etc/passwd',
      'file:///run/./secret',
      // vault:// 格式非法：缺字段/缺路径/空挂载/空段/.. 段/空字段/多个 #/非法字段字符
      'vault://',
      'vault://secret/target',
      'vault://secret#password',
      'vault:///target#password',
      'vault://secret/#password',
      'vault://secret//target#password',
      'vault://secret/../target#password',
      'vault://secret/./target#password',
      'vault://secret/target#',
      'vault://secret/target#a#b',
      'vault://secret/target#a/b',
      'vault://secret/target#a?b',
      'vault://secret/target#a&b',
      'vault://se cret/target#password',
      'a'.repeat(501),
    ]
    for (const input of invalid) {
      expect(validateSecretRef(input), `应拒绝 ${JSON.stringify(input)}`).not.toBe('')
    }
  })

  it('错误提示不回显用户输入（误贴明文不泄漏）', () => {
    const inputs = [
      'plain-secret-value',
      'P@ssw0rd-raw-password',
      'vault://topsecret#value',
      'vault://secret/target#bad field',
      'file://relative/secret-xyz',
      'env:bad-name-xyz',
    ]
    for (const input of inputs) {
      const message = validateSecretRef(input)
      expect(message).not.toBe('')
      expect(message).not.toContain(input)
    }
  })

  it('vault:// 格式错误提示不含「尚未接入」，且说明正确形态', () => {
    expect(validateSecretRef('vault://secret/target')).toContain('vault://挂载名/路径#字段名')
    expect(validateSecretRef('vault://secret/target#a/b')).toContain('字段名非法')
    expect(validateSecretRef('vault://secret/../target#password')).toContain('挂载名/路径非法')
    expect(validateSecretRef('vault://secret/target#password')).toBe('')
    expect(validateSecretRef('vault://secret/target')).not.toContain('尚未接入')
  })

  it('识别引用前缀', () => {
    expect(secretRefKind('env:FOO')).toBe('env')
    expect(secretRefKind('file:///run/secrets/x')).toBe('file')
    expect(secretRefKind('vault://secret/x')).toBe('vault')
    expect(secretRefKind('raw-secret')).toBe('')
  })
})

describe('凭证名称校验', () => {
  it('必填且限长', () => {
    expect(validateCredentialName('广州妇幼登录凭证')).toBe('')
    expect(validateCredentialName('   ')).not.toBe('')
    expect(validateCredentialName('名'.repeat(151))).not.toBe('')
  })
})

describe('载荷构造', () => {
  it('登记载荷只含允许字段并做 trim；空时间提交 null', () => {
    const payload = buildCreatePayload({
      ...emptyCredentialForm(),
      name: '  凭证甲  ',
      targetSystem: ' sys-a ',
      description: ' 说明 ',
      secretRef: ' env:FOO ',
      nextRotationAt: '',
    })
    expect(payload).toEqual({
      name: '凭证甲',
      target_system: 'sys-a',
      description: '说明',
      secret_ref: 'env:FOO',
      next_rotation_at: null,
    })
    expect(Object.keys(payload).sort()).toEqual(
      ['description', 'name', 'next_rotation_at', 'secret_ref', 'target_system'].sort(),
    )
  })

  it('修改元数据载荷绝不包含 secret_ref（引用只能走轮换）', () => {
    const payload = buildUpdatePayload({
      ...emptyCredentialForm(),
      name: '新名称',
      targetSystem: 'sys-b',
      description: '新说明',
      // 即使表单里残留了引用，也不得进入元数据修改载荷
      secretRef: 'env:SHOULD_NOT_BE_SENT',
      nextRotationAt: '2026-12-31T00:00:00+08:00',
    })
    expect(payload).toEqual({
      name: '新名称',
      target_system: 'sys-b',
      description: '新说明',
      next_rotation_at: '2026-12-31T00:00:00+08:00',
    })
    expect('secret_ref' in payload).toBe(false)
    expect(JSON.stringify(payload)).not.toContain('SHOULD_NOT_BE_SENT')
  })

  it('轮换载荷含新引用/原因/下次轮换时间', () => {
    const payload = buildRotatePayload({
      secretRef: ' env:NEW_REF ',
      reason: ' 季度轮换 ',
      nextRotationAt: '',
    })
    expect(payload).toEqual({
      secret_ref: 'env:NEW_REF',
      reason: '季度轮换',
      next_rotation_at: null,
    })
  })

  it('时间归一化', () => {
    expect(toOptionalIso('')).toBeNull()
    expect(toOptionalIso('   ')).toBeNull()
    expect(toOptionalIso('2026-12-31T00:00:00Z')).toBe('2026-12-31T00:00:00Z')
    expect(toIsoInput(undefined)).toBe('')
    expect(toIsoInput(new Date('2026-12-31T00:00:00Z'))).toBe('2026-12-31T00:00:00.000Z')
  })
})

describe('状态与操作判定', () => {
  it('只有 active 可修改/轮换/吊销（吊销是终态）', () => {
    expect(canOperate({ status: 'active' })).toBe(true)
    expect(canOperate({ status: 'revoked' })).toBe(false)
    expect(canOperate(null)).toBe(false)
  })

  it('中文标签与标签类型', () => {
    expect(credentialStatusLabel('active')).toBe('启用')
    expect(credentialStatusLabel('revoked')).toBe('已吊销')
    expect(credentialStatusTagType('active')).toBe('success')
    expect(credentialStatusTagType('revoked')).toBe('danger')
    expect(versionStatusLabel('active')).toBe('生效中')
    expect(versionStatusLabel('retired')).toBe('已退役')
    expect(versionStatusTagType('active')).toBe('success')
    expect(versionStatusTagType('retired')).toBe('info')
  })
})

describe('下次轮换提示与确认文案', () => {
  const now = new Date('2026-10-01T00:00:00Z')

  it('逾期/24 小时内/未来 N 天/未设置', () => {
    expect(nextRotationHint(undefined, now)).toBe('—')
    expect(nextRotationHint(null, now)).toBe('—')
    expect(nextRotationHint('not-a-date', now)).toBe('—')
    expect(nextRotationHint('2026-09-30T00:00:00Z', now)).toBe('已逾期')
    expect(nextRotationHint('2026-10-01T12:00:00Z', now)).toBe('24 小时内')
    expect(nextRotationHint('2026-10-11T00:00:00Z', now)).toBe('10 天后')
  })

  it('吊销文案明确不可恢复；轮换文案说明旧版本保留', () => {
    expect(revokeConfirmMessage({ name: '凭证甲' })).toContain('不可恢复')
    const rotateMessage = rotateConfirmMessage({ name: '凭证甲', current_version: 2 })
    expect(rotateMessage).toContain('v2')
    expect(rotateMessage).toContain('退役')
    expect(rotateMessage).toContain('保留')
  })
})

describe('固定提示文案', () => {
  it('明确「只登记引用，值放外部 secret 存储；本平台不显示明文」', () => {
    expect(SECRET_REF_NOTICE).toContain('只登记引用')
    expect(SECRET_REF_NOTICE).toContain('外部 secret 存储')
    expect(SECRET_REF_NOTICE).toContain('不显示明文')
    expect(SECRET_REF_FORMATS_TEXT).toContain('env:')
    expect(SECRET_REF_FORMATS_TEXT).toContain('file:///')
    expect(SECRET_REF_FORMATS_TEXT).toContain('vault://')
  })
})

describe('路由与菜单登记', () => {
  it('/system/credentials 已接入路由表，权限 setting:manage、分组「Agent 与系统」', () => {
    const route = layoutChildren.find((item) => item.path === '/system/credentials')
    expect(route).toBeTruthy()
    expect(route?.meta?.title).toBe('凭证管理')
    expect(route?.meta?.permission).toBe('setting:manage')
    expect(route?.meta?.menuGroup).toBe('Agent 与系统')
    expect(route?.meta?.hidden).toBeFalsy()
  })
})
