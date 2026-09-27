/**
 * 任务下发页纯逻辑（幂等键、执行配置校验、数据源解析、模板映射）——便于单测。
 *
 * 权威来源：14 §4.1（下发契约：幂等键 + 统一执行配置 + 数据源）与 08 §五/§六
 * （配置模板保存与复用、敏感信息不进 payload）。
 */
import type {
  AgentExecutionConfig,
  DispatchDataSource,
  DispatchRequest,
  DispatchTemplate,
} from '@/api/dispatch'

/** 统一执行配置的边界（与后端 DTO binding 同口径，14 §4.1 R-4）。 */
export const EXECUTION_LIMITS = {
  processCountMin: 1,
  processCountMax: 32,
  timeoutMinSeconds: 30,
  maxRetriesMax: 10,
} as const

/**
 * 生成幂等键（14 §4.1：同键重放返回原结果）。
 *
 * 前缀 `ui-` 便于在审计里区分"页面下发"与脚本/Agent 下发；同一份表单只在**首次提交**时生成，
 * 重试同一笔下发应复用同一个键（页面里由 `keepIdempotencyKey` 控制）。
 */
export function newIdempotencyKey(
  now: number = Date.now(),
  random: number = Math.random(),
): string {
  const suffix = Math.floor(random * 1e9)
    .toString(36)
    .padStart(6, '0')
  return `ui-${now.toString(36)}-${suffix}`
}

/** 校验执行配置；返回错误文案（空串表示通过）。 */
export function validateExecutionConfig(config: AgentExecutionConfig): string {
  const count = Number(config.process_count)
  if (
    !Number.isFinite(count) ||
    count < EXECUTION_LIMITS.processCountMin ||
    count > EXECUTION_LIMITS.processCountMax
  ) {
    return `并发进程数需为 ${EXECUTION_LIMITS.processCountMin}~${EXECUTION_LIMITS.processCountMax}（14 §4.1 R-4）`
  }
  const timeout = Number(config.task_timeout_seconds)
  if (!Number.isFinite(timeout) || timeout < EXECUTION_LIMITS.timeoutMinSeconds) {
    return `单任务超时需 ≥${EXECUTION_LIMITS.timeoutMinSeconds} 秒（14 §4.1 R-4）`
  }
  const retries = Number(config.max_retries ?? 0)
  if (!Number.isFinite(retries) || retries < 0 || retries > EXECUTION_LIMITS.maxRetriesMax) {
    return `失败重试次数需为 0~${EXECUTION_LIMITS.maxRetriesMax}`
  }
  return ''
}

/** 下发表单（页面状态）。 */
export interface DispatchForm {
  workflowCode: string
  workflowVersion: string
  agentID: number
  businessBatchName: string
  captureBatchName: string
  processCount: number
  taskTimeoutSeconds: number
  maxRetries: number
  /** 运行时配置（JSON 文本，Agent 按 runtime_config_schema 消费）。 */
  runtimeConfigText: string
  /** 数据源类型（query | manual）。 */
  dataSourceType: string
  /** 查询参数（JSON 文本）。 */
  queryParamsText: string
  /** 任务项（JSON 数组文本，元素形如 {"task_name": "...", "payload": {...}}）。 */
  itemsText: string
}

/** 默认表单（首次进入时的稳妥默认值）。 */
export function defaultDispatchForm(): DispatchForm {
  return {
    workflowCode: '',
    workflowVersion: '1.0',
    agentID: 0,
    businessBatchName: '',
    captureBatchName: '',
    processCount: 4,
    taskTimeoutSeconds: 300,
    maxRetries: 1,
    runtimeConfigText: '{\n  "page_size": 500\n}',
    dataSourceType: 'query',
    queryParamsText: '{\n  "limit": 100\n}',
    itemsText: '[\n  {\n    "task_name": "task-1",\n    "payload": { "record_id": "1" }\n  }\n]',
  }
}

/** 解析 JSON 文本；空文本返回 undefined（不报错）。 */
export function parseJSONObject(text: string): Record<string, unknown> | undefined {
  const raw = text.trim()
  if (raw === '') {
    return undefined
  }
  const parsed: unknown = JSON.parse(raw)
  if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error('应为 JSON 对象（形如 {"key": "value"}）')
  }
  return parsed as Record<string, unknown>
}

/** 解析任务项数组（14 §4.1 data_source.items）。 */
export function parseItems(
  text: string,
): Array<{ task_name?: string; payload: Record<string, unknown> }> {
  const raw = text.trim()
  if (raw === '') {
    throw new Error('任务项不能为空（至少一条）')
  }
  const parsed: unknown = JSON.parse(raw)
  if (!Array.isArray(parsed) || parsed.length === 0) {
    throw new Error('任务项应为非空 JSON 数组')
  }
  return parsed.map((item, index) => {
    if (item === null || typeof item !== 'object' || Array.isArray(item)) {
      throw new Error(`第 ${index + 1} 条任务项应为对象`)
    }
    const record = item as Record<string, unknown>
    const payload = record.payload
    if (
      payload === undefined ||
      payload === null ||
      typeof payload !== 'object' ||
      Array.isArray(payload)
    ) {
      throw new Error(`第 ${index + 1} 条任务项缺少 payload 对象`)
    }
    return {
      task_name: typeof record.task_name === 'string' ? record.task_name : undefined,
      payload: payload as Record<string, unknown>,
    }
  })
}

/** 组装下发请求（校验不过返回错误；数据源按类型裁剪字段）。 */
export function buildDispatchRequest(
  form: DispatchForm,
  idempotencyKey: string,
): { request: DispatchRequest } | { error: string } {
  if (!form.workflowCode.trim()) {
    return { error: '请选择目标工作流' }
  }
  if (!form.workflowVersion.trim()) {
    return { error: '请填写工作流版本' }
  }
  if (!form.agentID) {
    return { error: '请选择执行 Agent' }
  }
  if (!form.businessBatchName.trim()) {
    return { error: '业务批次名称必填' }
  }
  if (!form.captureBatchName.trim()) {
    return { error: '采集批次名称必填' }
  }
  const configError = validateExecutionConfig({
    process_count: form.processCount,
    task_timeout_seconds: form.taskTimeoutSeconds,
    max_retries: form.maxRetries,
  })
  if (configError) {
    return { error: configError }
  }

  let runtimeConfig: Record<string, unknown> | undefined
  let queryParams: Record<string, unknown> | undefined
  let items: Array<{ task_name?: string; payload: Record<string, unknown> }>
  try {
    runtimeConfig = parseJSONObject(form.runtimeConfigText)
    queryParams = parseJSONObject(form.queryParamsText)
    items = parseItems(form.itemsText)
  } catch (error) {
    return { error: `JSON 解析失败：${(error as Error).message}` }
  }

  const dataSource: DispatchDataSource = {
    type: form.dataSourceType || 'query',
    items,
  }
  if (dataSource.type === 'query') {
    dataSource.query_params = queryParams
  }

  return {
    request: {
      idempotency_key: idempotencyKey,
      workflow_code: form.workflowCode.trim(),
      workflow_version: form.workflowVersion.trim(),
      agent_id: form.agentID,
      business_batch_name: form.businessBatchName.trim(),
      capture_batch_name: form.captureBatchName.trim(),
      agent_execution_config: {
        process_count: form.processCount,
        task_timeout_seconds: form.taskTimeoutSeconds,
        max_retries: form.maxRetries,
      },
      workflow_runtime_config: runtimeConfig,
      data_source: dataSource,
    },
  }
}

/** 把模板套用到表单（保留批次名与 Agent —— 这两项是每次下发都要变的）。 */
export function applyTemplate(form: DispatchForm, template: DispatchTemplate): DispatchForm {
  const config = template.agent_execution_config ?? {}
  const numberOr = (value: unknown, fallback: number): number =>
    Number.isFinite(Number(value)) ? Number(value) : fallback
  return {
    ...form,
    workflowCode: template.workflow_code,
    processCount: numberOr(config.process_count, form.processCount),
    taskTimeoutSeconds: numberOr(config.task_timeout_seconds, form.taskTimeoutSeconds),
    maxRetries: numberOr(config.max_retries, form.maxRetries),
    dataSourceType: template.data_source_type || form.dataSourceType,
    runtimeConfigText: JSON.stringify(template.workflow_runtime_config ?? {}, null, 2),
  }
}

/** 由当前表单生成模板请求（保存为模板用；批次名不入模板）。 */
export function buildTemplateRequest(
  form: DispatchForm,
  templateName: string,
): { payload: import('@/api/dispatch').DispatchTemplateRequest } | { error: string } {
  if (!templateName.trim()) {
    return { error: '模板名称必填' }
  }
  if (!form.workflowCode.trim()) {
    return { error: '请先选择目标工作流（模板必须绑定工作流）' }
  }
  const configError = validateExecutionConfig({
    process_count: form.processCount,
    task_timeout_seconds: form.taskTimeoutSeconds,
    max_retries: form.maxRetries,
  })
  if (configError) {
    return { error: configError }
  }
  let runtimeConfig: Record<string, unknown> | undefined
  try {
    runtimeConfig = parseJSONObject(form.runtimeConfigText)
  } catch (error) {
    return { error: `运行时配置 JSON 解析失败：${(error as Error).message}` }
  }
  return {
    payload: {
      template_name: templateName.trim(),
      workflow_code: form.workflowCode.trim(),
      agent_execution_config: {
        process_count: form.processCount,
        task_timeout_seconds: form.taskTimeoutSeconds,
        max_retries: form.maxRetries,
      },
      workflow_runtime_config: runtimeConfig,
      data_source_type: form.dataSourceType,
    },
  }
}

/** 幂等提示：重放同一键会返回原结果（界面据此提示"未重复下发"）。 */
export function idempotencyHint(reused: boolean, runNo: string): string {
  return reused ? `幂等命中：未重复下发，复用既有运行 ${runNo}` : `已下发新运行 ${runNo}`
}
