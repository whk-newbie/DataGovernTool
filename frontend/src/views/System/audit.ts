/**
 * 审计检索页纯逻辑（动作中文化、敏感读取口径、变更摘要）——便于单测。
 *
 * 权威来源：
 *   - 审计动作命名：11 §4.1（`域.对象.动作`，如 `qc.rule.publish`）；
 *   - 读取审计面：20 §4.2（"谁查过敏感数据" = 过滤 `action=data.read.*` 与 `artifact.download`）；
 *   - 对象变更：11 §4.5（before/after 快照 + 字段级 diff）。
 */
import { enumLabel, OBJECT_TYPE_LABELS, type EnumLabels } from '@/utils/enums'

import type { AuditLog, ObjectChange } from '@/api/audit'

/**
 * 审计动作**精确**中文名（库里实际出现的动作 + 设计中的关键动作）。
 *
 * 只登记"能确认语义"的动作；未登记的动作按域前缀回退（见 `auditActionLabel`），
 * 再不行就显示原文——不猜测（猜错比显示英文更糟）。
 */
export const AUDIT_ACTION_LABELS: EnumLabels = {
  'auth.login': '登录',
  'auth.logout': '登出',
  'auth.refresh': '刷新令牌',
  'data.read': '读取数据',
  'artifact.download': '下载文件',
  'tasks.dispatch.post': '下发任务',
  'agents.enrollment.post': '签发 Agent 注册码',
  'agents.revoke': '吊销 Agent 凭证',
  'agent.cert.issue': '签发 Agent 客户端证书（mTLS 入网）',
  'agent.cert.renew': '续期 Agent 客户端证书',
  'agent.cert.bind': '绑定 Agent 客户端证书指纹',
  'agent.workflow.register': '注册 Agent 工作流',
  'credential.create': '登记目标系统凭证',
  'credential.update': '修改凭证元数据',
  'credential.rotate': '轮换凭证引用',
  'credential.revoke': '吊销凭证',
  'credential.use': 'Agent 取用目标系统凭证',
  'qc.run.execute': '执行质控',
  'qc.config.export': '导出质控配置',
  'qc_rule.approval.submit': '提交规则变更审批',
  'qc_rule.approval.approve': '规则变更审批通过',
  'qc_rule.approval.reject': '驳回规则变更审批',
  'qc_rule.approval.withdraw': '撤回规则变更审批',
  'qc_rule.approval.gate_failed': '规则变更审批（发布闸口未通过）',
  'qc.package.import_preview': '规则包导入预览',
  'qc.package.import_apply': '规则包导入执行',
  'qc.packages.import.post': '规则包上传',
  'qc.packages.imports.apply.post': '规则包确认执行',
  'contract.submit': '上报契约',
  'contract.publish': '发布契约',
  'contract.review': '评审契约',
  'contract.deprecate': '停用契约',
  'agent.alert.high_cpu': 'Agent CPU 告警',
  'agent.alert.high_memory': 'Agent 内存告警',
  'agent.alert.browser_leak': 'Agent 浏览器泄漏告警',
  'agent.alert.agent_offline': 'Agent 离线告警',
}

/** 审计动作**域前缀**中文名（用于未登记动作的可读回退）。 */
export const AUDIT_DOMAIN_LABELS: EnumLabels = {
  auth: '认证',
  data: '数据读取',
  artifact: '文件与产物',
  tasks: '任务下发',
  task: '任务',
  agents: 'Agent',
  agent: 'Agent',
  credential: '凭证',
  qc: '质控',
  contract: '契约',
  asset: '资产',
  system: '系统管理',
  audit: '审计',
}

/**
 * 审计动作中文名。
 *
 * 回退链：精确名 → `域.` 前缀名 + 原文动作（便于排障时仍能看到机器标识）→ 原文。
 */
export function auditActionLabel(action: string | null | undefined): string {
  const raw = (action ?? '').trim()
  if (raw === '') {
    return '—'
  }
  const exact = AUDIT_ACTION_LABELS[raw]
  if (exact) {
    return exact
  }
  const domain = raw.split('.')[0] ?? ''
  const domainLabel = AUDIT_DOMAIN_LABELS[domain]
  return domainLabel ? `${domainLabel}·${raw}` : raw
}

/** 对象类型中文名（复用权限/审计共用映射）。 */
export function objectTypeLabel(objType: string | null | undefined): string {
  return enumLabel(OBJECT_TYPE_LABELS, objType, '—')
}

/**
 * 判断是否属于"敏感数据读取面"（20 §4.2）。
 *
 * 口径：`data.read*`（读取业务数据）与 `artifact.download`（下载产物/导出文件）——
 * 审计检索页据此提供快捷筛选，回答"谁查过敏感数据"。
 */
export function isSensitiveRead(action: string | null | undefined): boolean {
  const raw = (action ?? '').trim()
  return raw.startsWith('data.read') || raw === 'artifact.download'
}

/** 快捷筛选预设（值为传给后端的 `action`；`*` 结尾表示前缀匹配）。 */
export interface AuditPreset {
  label: string
  action: string
  hint: string
}

export const AUDIT_PRESETS: AuditPreset[] = [
 { label: '敏感数据读取', action: 'data.read*', hint: '谁查过敏感数据' },
  { label: '文件下载', action: 'artifact.download', hint: '产物与导出文件下载审计' },
  { label: '登录审计', action: 'auth.login', hint: '登录成功/失败记录' },
  { label: '任务下发', action: 'tasks.dispatch.post', hint: '人工下发动作' },
  { label: '规则包导入', action: 'qc.package.*', hint: '导入预览与执行' },
  { label: '规则变更审批', action: 'qc_rule.approval.*', hint: '提交/审批/驳回/撤回' },
  { label: '契约变更', action: 'contract.*', hint: '契约上报/评审/发布/停用' },
  { label: 'Agent 告警', action: 'agent.alert.*', hint: '资源与离线告警留痕' },
]

/** 结果色板（成功/失败）。 */
export function actionResultType(result: string | null | undefined): 'success' | 'danger' | 'info' {
  switch ((result ?? '').trim()) {
    case 'success':
      return 'success'
    case 'failure':
    case 'failed':
      return 'danger'
    default:
      return 'info'
  }
}

/** 结果中文名。 */
export function actionResultLabel(result: string | null | undefined): string {
  switch ((result ?? '').trim()) {
    case 'success':
      return '成功'
    case 'failure':
    case 'failed':
      return '失败'
    case '':
      return '—'
    default:
      return String(result)
  }
}

/** 单条审计的摘要行（表格下方的次要信息）。 */
export function auditSummary(log: AuditLog): string {
  const parts: string[] = []
  if (log.resource_type) {
    parts.push(
      `${objectTypeLabel(log.resource_type)}${log.resource_name ? `：${log.resource_name}` : ''}`,
    )
  }
  if (log.request_method && log.request_path) {
    parts.push(`${log.request_method} ${log.request_path}`)
  }
  if (typeof log.response_status === 'number' && log.response_status > 0) {
    parts.push(`HTTP ${log.response_status}`)
  }
  if (typeof log.execution_time_ms === 'number' && log.execution_time_ms > 0) {
    parts.push(`${log.execution_time_ms}ms`)
  }
  return parts.join(' · ')
}

/** 对象变更摘要：字段级变更条数 + 来源 + 导入批次。 */
export function objectChangeSummary(record: ObjectChange): string {
  const parts: string[] = []
  const diffCount = diffChangeCount(record.diff)
  parts.push(diffCount > 0 ? `字段变更 ${diffCount} 项` : '无字段级差异')
  if (record.source) {
    parts.push(`来源 ${record.source === 'import' ? '规则包导入' : record.source}`)
  }
  if (typeof record.import_batch_id === 'number' && record.import_batch_id > 0) {
    parts.push(`导入批次 #${record.import_batch_id}`)
  }
  if (record.change_reason) {
    parts.push(record.change_reason)
  }
  return parts.join(' · ')
}

/**
 * 统计 diff 中"真正发生变化"的字段数。
 *
 * 兼容多种形态（与 `utils/diff.ts` 的 normalizeDiff 同口径）：`before === after` 视为未变化。
 */
export function diffChangeCount(diff: unknown): number {
  if (!Array.isArray(diff)) {
    return 0
  }
  let count = 0
  for (const item of diff) {
    if (!item || typeof item !== 'object') {
      continue
    }
    const record = item as Record<string, unknown>
    const before = record.before ?? null
    const after = record.after ?? null
    if (JSON.stringify(before) !== JSON.stringify(after)) {
      count += 1
    }
  }
  return count
}

/** 对象变更是否来自规则包导入（12 §11.1：可反查批次）。 */
export function isImportSourced(record: ObjectChange): boolean {
  return record.source === 'import' || (record.import_batch_id ?? 0) > 0
}
