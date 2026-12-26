/**
 * 后端枚举 → 中文展示（19/02/14/18/12/24 各状态机与配置枚举）。
 *
 * 背景（用户反馈）：筛选下拉里是一排英文（`draft` / `error` / `custom_sql` / `capture_completed`…），
 * 业务人员看不懂。枚举**值**必须保持后端原文（它是接口契约、参与过滤与写库），
 * 变的只是**展示层**——所以这里集中维护"值 → 中文名"，由各页面调用 `enumLabel()` 渲染。
 *
 * 约定：
 *   1. 每个映射表的键必须是后端真实取值（对照 `internal/domain/entity` 常量与迁移里的 CHECK/注释）；
 *   2. 未登记的值回退显示原文，**不隐藏、不猜译**——后端新增枚举时界面不会白屏或丢失该项；
 *   3. `enums.spec.ts` 会拿 `@/api/*` 里的枚举常量逐个断言"有中文名"，防止新增枚举时漏配。
 */

/** 枚举映射表：后端值 → 中文名。 */
export type EnumLabels = Record<string, string>

/** 取枚举中文名；未登记或空值回退原文（空值返回 dash）。 */
export function enumLabel(
  labels: EnumLabels,
  value: string | null | undefined,
  dash = '—',
): string {
  const raw = (value ?? '').trim()
  if (raw === '') {
    return dash
  }
  return labels[raw] ?? raw
}

/** 规则/模板/规则组版本状态（21 号生命周期）。 */
export const RULE_STATUS_LABELS: EnumLabels = {
  draft: '草稿',
  published: '已发布',
  deprecated: '已停用',
}

/** 契约状态（06 §十一 唯一权威状态机）。 */
export const CONTRACT_STATUS_LABELS: EnumLabels = {
  submitted: '待解析',
  draft: '草稿',
  review: '评审中',
  published: '已发布',
  deprecated: '已停用',
}

/** 变更级别（06 §十二：兼容/不兼容策略）。 */
export const CHANGE_GRADE_LABELS: EnumLabels = {
  patch: '兼容（补丁）',
  minor: '兼容（新增）',
  major: '不兼容（需审批）',
}

/** 规则类型（05 号编译器支持的六类）。 */
/**
 * 规则类型标签。
 *
 * 同时覆盖**规范类型**（编译器/库内实际存储：not_null、field_regex…）与
 * **业务叫法**（界面表单提交：required、regex、range…）——因为列表读到的可能是历史数据里的
 * 规范值，而表单填的是业务值，两套都要能翻译，否则界面会出现英文枚举。
 */
export const RULE_TYPE_LABELS: EnumLabels = {
  // 规范类型（库内存储）
  not_null: '非空',
  field_regex: '格式（正则）',
  field_range: '范围',
  enum: '枚举值',
  uniqueness: '唯一性',
  custom_sql: '自定义 SQL',
  // 业务叫法（表单提交）
  required: '非空',
  is_empty: '空检查',
  eq: '等于固定值',
  ne: '不等于固定值',
  regex: '格式（正则）',
  range: '范围',
  date_range: '时间范围',
  not_in: '禁止值',
  unique: '唯一性',
  compare: '字段比较',
  contains: '包含',
  not_contains: '不包含',
  field_dependency: '字段依赖',
  conditional: '条件规则',
}

/** 严重度（02 §5）。 */
export const SEVERITY_LABELS: EnumLabels = {
  error: '错误',
  warning: '警告',
  info: '提示',
}

/** 规则类别（02 §5 质控维度）。 */
export const RULE_CATEGORY_LABELS: EnumLabels = {
  completeness: '完整性',
  accuracy: '准确性',
  consistency: '一致性',
  timeliness: '及时性',
  uniqueness: '唯一性',
  validity: '有效性',
}

/** 整改策略（05 §八）。 */
export const REMEDIATION_LABELS: EnumLabels = {
  fill_candidate: '生成回填候选值',
  manual_review: '转人工复核',
  auto_fix: '自动修正',
  none: '不处理',
}

/** 规则组逻辑运算（05 §六）。 */
export const LOGIC_OPERATOR_LABELS: EnumLabels = {
  AND: '且（AND）',
  OR: '或（OR）',
}

/** 批次状态（01 §3.6、18 §3.2；封存态由 seal/unseal 写入 status）。 */
export const BATCH_STATUS_LABELS: EnumLabels = {
  draft: '草稿',
  pending: '待开始',
  in_progress: '采集中',
  capture_completed: '采集完成',
  sealing: '封存中',
  sealed: '已封存',
  failed: '失败',
}

/** 任务/run 状态（14 §4.8、18 §6.1）。 */
export const RUN_STATUS_LABELS: EnumLabels = {
  pending: '待领取',
  queued: '排队中',
  accepted: '已受理',
  running: '执行中',
  retry_wait: '待重试',
  succeeded: '成功',
  completed: '已完成',
  failed: '失败',
  rejected: '已拒绝',
  cancelled: '已取消',
  timed_out: '超时',
}

/** 质控问题状态（02 §5.11）。 */
export const ISSUE_STATUS_LABELS: EnumLabels = {
  open: '待处理',
  resolved: '已解决',
  waived: '已豁免',
  remaining: '仍存在',
}

/** 后台作业状态（03 §7.1）。 */
export const JOB_STATUS_LABELS: EnumLabels = {
  pending: '待执行',
  queued: '排队中',
  running: '执行中',
  retry_wait: '待重试',
  succeeded: '成功',
  failed: '失败',
  cancelled: '已取消',
  timeout: '超时',
}

/** 实体启用状态（用户/组织/租户）。 */
export const ENTITY_STATUS_LABELS: EnumLabels = {
  active: '启用',
  inactive: '停用',
  disabled: '已停用',
  suspended: '已暂停',
}

/** 质控运行模式（02 §5 / 05 §八）。 */
export const EXECUTION_MODE_LABELS: EnumLabels = {
  sync: '同步执行',
  async: '异步执行',
  scheduled: '定时执行',
  manual: '手动触发',
}

/** 审计对象类型（11 §4.5 变更历史的 obj_type）。 */
export const OBJECT_TYPE_LABELS: EnumLabels = {
  qc_rule: '质控规则',
  qc_rule_change_request: '规则变更申请',
  qc_rule_group: '规则组',
  qc_template: '质控模板',
  qc_package: '规则包',
  data_contract: '数据契约',
  data_asset: '数据资产',
  user: '用户',
  role: '角色',
  tenant: '租户',
  org_unit: '组织机构',
  dictionary: '数据字典',
}

/** 组织机构类型（01 §3.4）。 */
export const ORG_TYPE_LABELS: EnumLabels = {
  hospital: '医院',
  center: '中心',
  department: '科室',
  group: '机构组',
  team: '小组',
}

/** 日志级别（11 §5）。 */
export const LOG_LEVEL_LABELS: EnumLabels = {
  debug: '调试',
  info: '信息',
  warn: '警告',
  error: '错误',
  fatal: '致命',
}

/** 运行日志的任务类型（11 §5.6）。 */
export const LOG_TASK_TYPE_LABELS: EnumLabels = {
  capture_task: '采集任务',
  qc_run: '质控运行',
  import_run: '规则包导入',
  export_job: '导出作业',
  fill_item: '回填项',
}

/** 规则包字段核验结论（12 §5.3）。 */
export const FIELD_CHECK_LABELS: EnumLabels = {
  verified: '核验通过',
  missing_fields: '契约缺字段',
  asset_missing: '目标无此资产',
  not_run: '未执行',
}

/** 导入冲突结论（12 §5.4）。 */
export const CONFLICT_LABELS: EnumLabels = {
  will_create: '将新建',
  new_version: '将生成新版本',
  skip: '将跳过',
  conflict: '冲突',
}

/** 导入批次状态（解析/静态校验/执行）。 */
export const IMPORT_STATUS_LABELS: EnumLabels = {
  parsing: '解析中',
  parsed: '已解析',
  parse_failed: '解析失败',
  passed: '通过',
  failed: '未通过',
  pending: '待执行',
  applying: '执行中',
  applied: '已执行',
}

/**
 * 状态标签的色板与文案（供 `components/StatusTag.vue` 消费）。
 *
 * 取值来源：`internal/domain/entity` 的状态常量（14 §4.8 任务与 Agent、18 §6.1 run、
 * 01 §3.6 批次、17 契约版本、03 §7.1 作业、02 §5.11 质控问题）+ 12 §四 导入批次。
 * 这里是**唯一**的状态展示源：StatusTag 只负责渲染，中文化集中在本表（便于单测覆盖"有没有漏"）。
 */
export type StatusTagType = 'primary' | 'success' | 'warning' | 'danger' | 'info'

export interface StatusTagMeta {
  type: StatusTagType
  label: string
}

export const STATUS_TAG_META: Record<string, StatusTagMeta> = {
  // 任务队列 / run / 批次通用
  pending: { type: 'info', label: '待处理' },
  queued: { type: 'info', label: '排队中' },
  leased: { type: 'primary', label: '已领取' },
  accepted: { type: 'primary', label: '已受理' },
  running: { type: 'primary', label: '执行中' },
  retry_wait: { type: 'warning', label: '待重试' },
  succeeded: { type: 'success', label: '成功' },
  completed: { type: 'success', label: '已完成' },
  failed: { type: 'danger', label: '失败' },
  cancelled: { type: 'info', label: '已取消' },
  timed_out: { type: 'danger', label: '超时' },
  rejected: { type: 'danger', label: '已拒绝' },
  skipped: { type: 'info', label: '已跳过' },
  // 批次（18 §3.2）
  draft: { type: 'info', label: '草稿' },
  in_progress: { type: 'primary', label: '进行中' },
  capture_completed: { type: 'success', label: '采集完成' },
  sealing: { type: 'warning', label: '封存中' },
  sealed: { type: 'success', label: '已封存' },
  unsealed: { type: 'warning', label: '未封存' },
  // 契约（06 §十一 状态机：submitted/draft/review/published/deprecated）
  // 实现期修正：原写成 `in_review`，后端实际是 `review`——契约送审后在界面上会显示原始英文。
  submitted: { type: 'info', label: '待解析' },
  review: { type: 'warning', label: '评审中' },
  // 规则/契约版本共用
  deprecated: { type: 'danger', label: '已停用' },
  published: { type: 'success', label: '已发布' },
  // 规则包导入（12 §四）
  parsing: { type: 'primary', label: '解析中' },
  parsed: { type: 'primary', label: '已解析' },
  parse_failed: { type: 'danger', label: '解析失败' },
  applying: { type: 'primary', label: '执行中' },
  applied: { type: 'success', label: '已执行' },
  // Agent（14 §4.8 / 16）
  idle: { type: 'info', label: '空闲' },
  online: { type: 'success', label: '在线' },
  offline: { type: 'info', label: '离线' },
  draining: { type: 'warning', label: '排空中' },
  error: { type: 'danger', label: '异常' },
  revoked: { type: 'danger', label: '已吊销' },
  // 质控问题（02/05）
  open: { type: 'danger', label: '待处理' },
  resolved: { type: 'success', label: '已解决' },
  remaining: { type: 'warning', label: '仍存在' },
  waived: { type: 'info', label: '已豁免' },
}

/** 取状态标签元数据；未登记的状态按中性色显示原文（新增状态不会白屏）。 */
export function statusTagMeta(status: string | null | undefined, fallback = ''): StatusTagMeta {
  const raw = (status ?? '').trim()
  return STATUS_TAG_META[raw] ?? { type: 'info', label: fallback || raw }
}

/** 探针整体状态（24 §七 /readyz）。 */
export const HEALTH_STATUS_LABELS: EnumLabels = {
  ready: '就绪',
  ok: '正常',
  healthy: '正常',
  degraded: '降级',
  unavailable: '不可用',
  unreachable: '不可达',
  not_ready: '未就绪',
}

/** 依赖组件状态（/readyz details 里的 up/down）。 */
export const DEPENDENCY_STATUS_LABELS: EnumLabels = {
  up: '正常',
  down: '异常',
  unknown: '未知',
  disabled: '未启用',
}

/** 依赖组件名（/readyz details 的键 → 中文名）。 */
export const DEPENDENCY_NAME_LABELS: EnumLabels = {
  status: '整体状态',
  postgres: 'PostgreSQL',
  redis: 'Redis',
  mongo: 'MongoDB',
  rabbitmq: 'RabbitMQ',
  storage: '对象存储',
  migrations: '迁移版本',
}
