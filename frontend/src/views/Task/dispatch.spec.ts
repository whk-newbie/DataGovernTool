/**
 * 任务下发纯逻辑单测（幂等键、执行配置边界、数据源解析、模板映射、请求组装）。
 *
 * 重点：① 幂等键必须稳定可复用（重试同一笔下发不能换键，否则会重复建批次，14 §4.1）；
 *      ② 执行配置边界与后端 binding 同口径（组件里放行、后端拒绝会造成"点了才报错"）。
 */
import { describe, expect, it } from 'vitest'

import type { DispatchTemplate } from '@/api/dispatch'
import {
  applyTemplate,
  buildDispatchRequest,
  buildTemplateRequest,
  defaultDispatchForm,
  EXECUTION_LIMITS,
  idempotencyHint,
  newIdempotencyKey,
  parseItems,
  parseJSONObject,
  validateExecutionConfig,
} from '@/views/Task/dispatch'

/** 构造可提交的表单。 */
function form(overrides: Record<string, unknown> = {}) {
  return {
    ...defaultDispatchForm(),
    workflowCode: 'wf_capture_basic',
    workflowVersion: '1.0',
    agentID: 7,
    businessBatchName: '业务批次',
    captureBatchName: '采集批次',
    ...overrides,
  }
}

/** 构造模板。 */
function template(overrides: Partial<DispatchTemplate> = {}): DispatchTemplate {
  return {
    template_id: 1,
    template_name: '标准配置',
    workflow_code: 'wf_capture_basic',
    agent_execution_config: { process_count: 8, task_timeout_seconds: 600, max_retries: 3 },
    workflow_runtime_config: { page_size: 1000 },
    data_source_type: 'query',
    created_at: '2026-09-01T00:00:00Z',
    updated_at: '2026-09-01T00:00:00Z',
    ...overrides,
  }
}

describe('幂等键', () => {
  it('带 ui- 前缀且同一时刻不同随机数不重复', () => {
    const first = newIdempotencyKey(1_700_000_000_000, 0.123456)
    const second = newIdempotencyKey(1_700_000_000_000, 0.654321)
    expect(first.startsWith('ui-')).toBe(true)
    expect(first).not.toBe(second)
  })

  it('相同入参生成相同键（可复用于重试）', () => {
    expect(newIdempotencyKey(1, 0.5)).toBe(newIdempotencyKey(1, 0.5))
  })
})

describe('执行配置校验（14 §4.1 R-4 边界）', () => {
  it('合法配置通过', () => {
    expect(
      validateExecutionConfig({ process_count: 4, task_timeout_seconds: 300, max_retries: 2 }),
    ).toBe('')
  })

  it('并发进程数越界被拒', () => {
    expect(validateExecutionConfig({ process_count: 0, task_timeout_seconds: 300 })).toContain(
      '并发进程数',
    )
    expect(
      validateExecutionConfig({
        process_count: EXECUTION_LIMITS.processCountMax + 1,
        task_timeout_seconds: 300,
      }),
    ).toContain('并发进程数')
  })

  it('超时过小与重试越界被拒', () => {
    expect(validateExecutionConfig({ process_count: 1, task_timeout_seconds: 10 })).toContain(
      '单任务超时',
    )
    expect(
      validateExecutionConfig({ process_count: 1, task_timeout_seconds: 60, max_retries: 99 }),
    ).toContain('失败重试次数')
  })
})

describe('JSON 解析', () => {
  it('空文本视为未填（undefined）', () => {
    expect(parseJSONObject('')).toBeUndefined()
    expect(parseJSONObject('   ')).toBeUndefined()
  })

  it('数组/标量被拒（运行时配置必须是对象）', () => {
    expect(() => parseJSONObject('[1,2]')).toThrow('JSON 对象')
    expect(() => parseJSONObject('"text"')).toThrow('JSON 对象')
  })

  it('任务项必须为非空数组且每条带 payload 对象', () => {
    expect(parseItems('[{"task_name":"t1","payload":{"a":1}}]')).toHaveLength(1)
    expect(() => parseItems('')).toThrow('不能为空')
    expect(() => parseItems('[]')).toThrow('非空 JSON 数组')
    expect(() => parseItems('[{"task_name":"t1"}]')).toThrow('缺少 payload')
    expect(() => parseItems('["t1"]')).toThrow('应为对象')
  })
})

describe('组装下发请求', () => {
  it('合法表单生成完整请求（query 数据源带查询参数）', () => {
    const built = buildDispatchRequest(form(), 'ui-key')
    expect('error' in built).toBe(false)
    if ('error' in built) {
      return
    }
    const request = built.request
    expect(request.idempotency_key).toBe('ui-key')
    expect(request.workflow_code).toBe('wf_capture_basic')
    expect(request.workflow_version).toBe('1.0')
    expect(request.agent_id).toBe(7)
    expect(request.agent_execution_config.process_count).toBe(4)
    expect(request.data_source.type).toBe('query')
    expect(request.data_source.query_params).toEqual({ limit: 100 })
    expect(request.data_source.items).toHaveLength(1)
  })

  it('manual 数据源不带查询参数', () => {
    const built = buildDispatchRequest(form({ dataSourceType: 'manual' }), 'ui-key')
    if ('error' in built) {
      throw new Error(built.error)
    }
    expect(built.request.data_source.query_params).toBeUndefined()
  })

  it('必填缺失逐项报错（不会静默发出半成品请求）', () => {
    expect(buildDispatchRequest(form({ workflowCode: '' }), 'k')).toEqual({
      error: '请选择目标工作流',
    })
    expect(buildDispatchRequest(form({ agentID: 0 }), 'k')).toEqual({ error: '请选择执行 Agent' })
    expect(buildDispatchRequest(form({ businessBatchName: '' }), 'k')).toEqual({
      error: '业务批次名称必填',
    })
    expect(buildDispatchRequest(form({ captureBatchName: '' }), 'k')).toEqual({
      error: '采集批次名称必填',
    })
  })

  it('执行配置越界与 JSON 错误都转成可读文案', () => {
    const bad = buildDispatchRequest(form({ processCount: 64 }), 'k')
    expect('error' in bad && bad.error).toContain('并发进程数')

    const badJSON = buildDispatchRequest(form({ runtimeConfigText: '{oops' }), 'k')
    expect('error' in badJSON && badJSON.error).toContain('JSON 解析失败')
  })
})

describe('模板映射', () => {
  it('套用模板覆盖工作流/执行配置/数据源类型，但保留批次名与 Agent', () => {
    const applied = applyTemplate(form({ businessBatchName: '本次批次', agentID: 9 }), template())
    expect(applied.workflowCode).toBe('wf_capture_basic')
    expect(applied.processCount).toBe(8)
    expect(applied.taskTimeoutSeconds).toBe(600)
    expect(applied.maxRetries).toBe(3)
    expect(applied.runtimeConfigText).toContain('1000')
    expect(applied.businessBatchName).toBe('本次批次')
    expect(applied.agentID).toBe(9)
  })

  it('模板缺字段时保留表单原值（不把配置清成 0）', () => {
    const applied = applyTemplate(
      form({ processCount: 2 }),
      template({ agent_execution_config: {} }),
    )
    expect(applied.processCount).toBe(2)
  })

  it('由表单生成模板请求：批次名不入模板、名称必填', () => {
    const built = buildTemplateRequest(form(), '标准配置')
    if ('error' in built) {
      throw new Error(built.error)
    }
    expect(built.payload.template_name).toBe('标准配置')
    expect(built.payload.workflow_code).toBe('wf_capture_basic')
    expect(built.payload.agent_execution_config.process_count).toBe(4)
    expect(JSON.stringify(built.payload)).not.toContain('采集批次')

    expect(buildTemplateRequest(form(), '  ')).toEqual({ error: '模板名称必填' })
    expect(buildTemplateRequest(form({ workflowCode: '' }), 'x')).toEqual({
      error: '请先选择目标工作流（模板必须绑定工作流）',
    })
  })
})

describe('幂等提示', () => {
  it('命中与新建文案不同（避免误判重复下发）', () => {
    expect(idempotencyHint(true, 'RUN-1')).toContain('幂等命中')
    expect(idempotencyHint(false, 'RUN-1')).toContain('已下发新运行')
  })
})
