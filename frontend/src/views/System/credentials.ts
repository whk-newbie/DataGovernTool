/**
 * 目标系统凭证管理页纯逻辑（引用格式校验、表单载荷、状态/时间文案）——便于单测。
 *
 * 权威来源：20 §七（凭证管理：统一 secret 引用，前端永不收明文）、
 * 25 §3.6（`/system/credentials`，permission setting:manage，值不显示）。
 *
 * 与后端 `service.ValidateSecretRef` 同口径：只接受 `env:变量名` 与 `file:///绝对路径`；
 * 拒绝裸字符串/明文与 `vault://`（解析器尚未接入）。**校验提示不回显用户输入**——
 * 用户可能误把真实口令粘进引用框，回显会把明文带进界面提示/日志。
 */
import type {
  CreateCredentialPayload,
  Credential,
  RotateCredentialPayload,
  UpdateCredentialPayload,
} from '@/api/credentials'

/** 页面固定提示：只登记引用，值放外部 secret 存储；本平台不显示明文。 */
export const SECRET_REF_NOTICE = '只登记引用，值放外部 secret 存储；本平台不显示明文。'

/** 支持的引用格式（界面说明用）。 */
export const SECRET_REF_FORMATS = [
  { kind: 'env', label: '环境变量', example: 'env:TARGET_PASSWORD' },
  { kind: 'file', label: '挂载的密钥文件', example: 'file:///run/secrets/target' },
] as const

/** 支持格式的一句话说明（页面提示用）。 */
export const SECRET_REF_FORMATS_TEXT = 'env:变量名（环境变量）、file:///绝对路径（挂载的密钥文件）'

/** 引用类型标签。 */
export type SecretRefKind = 'env' | 'file' | 'vault' | ''

const ENV_NAME_PATTERN = /^[A-Za-z_][A-Za-z0-9_]*$/
const MAX_REF_LENGTH = 500
/** 空白或控制字符（含换行/制表符）：引用必须是单个 token。 */
const WHITESPACE_OR_CONTROL = /[\s\u0000-\u001f\u007f]/

/** 识别引用前缀（仅用于展示，不回显整条引用）。 */
export function secretRefKind(raw: string): SecretRefKind {
  const value = raw.trim()
  if (value.startsWith('env:')) {
    return 'env'
  }
  if (value.startsWith('file://')) {
    return 'file'
  }
  if (value.startsWith('vault://')) {
    return 'vault'
  }
  return ''
}

/**
 * 校验 secret 引用格式：返回错误提示，合法返回空串。
 *
 * 与后端同口径；错误信息**绝不包含输入内容**（避免误贴明文时在界面回显）。
 */
export function validateSecretRef(raw: string): string {
  const value = raw.trim()
  if (!value) {
    return '请填写密钥引用（如 env:TARGET_PASSWORD、file:///run/secrets/target），不是密钥本身'
  }
  if (value.length > MAX_REF_LENGTH) {
    return `密钥引用过长（最多 ${MAX_REF_LENGTH} 个字符）`
  }
  if (WHITESPACE_OR_CONTROL.test(value)) {
    return '密钥引用不能包含空白或控制字符'
  }
  if (value.startsWith('env:')) {
    const name = value.slice('env:'.length)
    if (!ENV_NAME_PATTERN.test(name)) {
      return 'env: 引用格式非法：应为 env:变量名（变量名以字母或下划线开头，只含字母、数字、下划线）'
    }
    return ''
  }
  if (value.startsWith('file://')) {
    const path = value.slice('file://'.length)
    if (!path) {
      return 'file:// 引用缺少文件路径（示例：file:///run/secrets/target）'
    }
    if (!path.startsWith('/')) {
      return 'file:// 引用必须使用绝对路径（示例：file:///run/secrets/target）'
    }
    if (path.endsWith('/')) {
      return 'file:// 引用必须指向具体密钥文件，不能是目录'
    }
    if (path.split('/').some((segment) => segment === '.' || segment === '..')) {
      return 'file:// 引用不能包含 . 或 .. 路径段，请写绝对路径的规范形式'
    }
    return ''
  }
  if (value.startsWith('vault://')) {
    return 'vault:// 引用尚未接入解析器，本平台暂不支持登记：请改用 env: 或 file:// 引用（明文仍放外部 secret 存储）'
  }
  return '密钥引用必须以 env: 或 file:// 开头（示例：env:TARGET_PASSWORD、file:///run/secrets/target）；本平台不接受明文或其它格式，明文请放外部 secret 存储'
}

/** 凭证状态中文标签（界面不展示 active/revoked 内部值）。 */
export function credentialStatusLabel(status: string): string {
  switch (status) {
    case 'active':
      return '启用'
    case 'revoked':
      return '已吊销'
    default:
      return status || '-'
  }
}

/** 凭证名称校验（与后端同名规则：必填、去首尾空白、最多 150 字符）。 */
export function validateCredentialName(raw: string): string {
  const name = raw.trim()
  if (!name) {
    return '凭证名称必填'
  }
  if (name.length > 150) {
    return '凭证名称过长（最多 150 个字符）'
  }
  return ''
}

/** 凭证状态标签类型。 */
export function credentialStatusTagType(status: string): 'success' | 'danger' | 'info' {
  switch (status) {
    case 'active':
      return 'success'
    case 'revoked':
      return 'danger'
    default:
      return 'info'
  }
}

/** 版本状态中文标签。 */
export function versionStatusLabel(status: string): string {
  switch (status) {
    case 'active':
      return '生效中'
    case 'retired':
      return '已退役'
    default:
      return status || '-'
  }
}

/** 版本状态标签类型。 */
export function versionStatusTagType(status: string): 'success' | 'info' {
  return status === 'active' ? 'success' : 'info'
}

/** 是否允许修改元数据/轮换/吊销：只有 active 可以；吊销是终态（不可恢复）。 */
export function canOperate(credential: Pick<Credential, 'status'> | null | undefined): boolean {
  return credential?.status === 'active'
}

/** 表单初值（新建/编辑/轮换共用部分字段）。 */
export interface CredentialForm {
  name: string
  targetSystem: string
  description: string
  secretRef: string
  /** ISO 时间串；空串表示未设置（提交为 null）。 */
  nextRotationAt: string
}

/** 空表单。 */
export function emptyCredentialForm(): CredentialForm {
  return { name: '', targetSystem: '', description: '', secretRef: '', nextRotationAt: '' }
}

/** 把 Date / ISO 字符串归一化为 ISO 字符串或空串（供表单回填）。 */
export function toIsoInput(value: Date | string | null | undefined): string {
  if (!value) {
    return ''
  }
  if (value instanceof Date) {
    return Number.isNaN(value.getTime()) ? '' : value.toISOString()
  }
  return value
}

/** 空串 → null；否则原样提交 ISO 串（省略或 null 表示清空下次轮换时间）。 */
export function toOptionalIso(value: string | null | undefined): string | null {
  const trimmed = (value ?? '').trim()
  return trimmed ? trimmed : null
}

/** 构造登记载荷（只含引用，绝不含明文；空串字段亦可提交）。 */
export function buildCreatePayload(form: CredentialForm): CreateCredentialPayload {
  return {
    name: form.name.trim(),
    target_system: form.targetSystem.trim(),
    description: form.description.trim(),
    secret_ref: form.secretRef.trim(),
    next_rotation_at: toOptionalIso(form.nextRotationAt),
  }
}

/**
 * 构造元数据修改载荷：**不包含 secret_ref**（引用只能通过轮换变更）。
 */
export function buildUpdatePayload(form: CredentialForm): UpdateCredentialPayload {
  return {
    name: form.name.trim(),
    target_system: form.targetSystem.trim(),
    description: form.description.trim(),
    next_rotation_at: toOptionalIso(form.nextRotationAt),
  }
}

/** 轮换表单。 */
export interface RotateForm {
  secretRef: string
  reason: string
  /** ISO 时间串；空串表示清空下次轮换时间。 */
  nextRotationAt: string
}

/** 构造轮换载荷（新 secret 引用 + 原因 + 下次轮换时间）。 */
export function buildRotatePayload(form: RotateForm): RotateCredentialPayload {
  return {
    secret_ref: form.secretRef.trim(),
    reason: form.reason.trim(),
    next_rotation_at: toOptionalIso(form.nextRotationAt),
  }
}

/**
 * 下次轮换时间提示（列表列展示，便于运维识别逾期项）。
 * 仅做提醒，不触发自动轮换。
 */
export function nextRotationHint(
  nextRotationAt: string | undefined | null,
  now: Date = new Date(),
): string {
  if (!nextRotationAt) {
    return '—'
  }
  const target = new Date(nextRotationAt)
  if (Number.isNaN(target.getTime())) {
    return '—'
  }
  const diffMs = target.getTime() - now.getTime()
  if (diffMs <= 0) {
    return '已逾期'
  }
  const days = Math.ceil(diffMs / 86_400_000)
  if (days <= 1) {
    return '24 小时内'
  }
  return `${days} 天后`
}

/** 吊销/轮换确认文案（二次确认用；明确不可恢复与外部 secret 责任）。 */
export function revokeConfirmMessage(credential: Pick<Credential, 'name'>): string {
  return (
    `确认吊销凭证「${credential.name}」？\n\n` +
    '吊销后该凭证**不可恢复**：不能再修改、轮换或恢复；版本历史与审计记录会保留。' +
    '请同时确认外部 secret 存储中的对应值已停用或删除。'
  )
}

/** 轮换确认文案（说明旧版本保留、新引用需在外部 secret 存储中就绪）。 */
export function rotateConfirmMessage(
  credential: Pick<Credential, 'name' | 'current_version'>,
): string {
  return (
    `确认轮换凭证「${credential.name}」？\n\n` +
    `当前版本 v${credential.current_version} 将退役并保留在版本历史中；` +
    '新引用必须已在外部 secret 存储中就绪（例如对应环境变量已设置、密钥文件已挂载）。'
  )
}
