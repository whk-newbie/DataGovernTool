/**
 * 任务下发与下发模板联调（打真实后端）：覆盖 25 §三 `/task/dispatch`、`/task/templates` 的数据源。
 *
 * 链路：已发布工作流列表 → 模板 CRUD（含同名冲突的错误语义）→ 下发（幂等键 + 执行配置边界）
 *   → Agent 状态前置条件（离线 Agent 必须给出业务冲突而非 500）。
 *
 * 说明：**完整下发闭环**（真正建批次/发任务）在后端集成用例中覆盖（那里会注册并置 idle 的 Agent）；
 * 联调环境里的 Agent 均为 offline，故此处断言"前置条件被明确拒绝"这一界面必须正确展示的语义。
 *
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import {
  createDispatchTemplate,
  deleteDispatchTemplate,
  dispatchTask,
  listDispatchTemplates,
  listWorkflows,
  updateDispatchTemplate,
} from '@/api/dispatch'
import { listAgentOverview } from '@/api/monitor'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

describe('任务下发与模板联调', () => {
  beforeAll(async () => {
    try {
      reachable = (await fetch(`${ROOT_BASE}/healthz`)).ok
    } catch {
      reachable = false
    }
    if (!reachable) {
      return
    }
    http.defaults.adapter = 'http'
    http.defaults.baseURL = API_BASE
    setActivePinia(createPinia())
    await useAuthStore().login('admin', 'Admin@12345')
  })

  afterAll(() => {
    clearTokens()
  })

  it('已发布工作流列表（下发目标参照数据）', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const page = await listWorkflows({ status: 'published', page: 1, page_size: 20 })
    expect(page.total).toBeGreaterThan(0)
    const first = page.items?.[0]
    expect(first?.workflow_code).toBeTruthy()
    expect(first?.status).toBe('published')
    expect(first?.version).toBeTruthy()
  })

  it('模板 CRUD：创建 → 列表命中 → 更新 → 同名冲突 → 删除', async () => {
    if (!reachable) {
      return
    }
    const workflows = await listWorkflows({ status: 'published', page: 1, page_size: 1 })
    const workflowCode = workflows.items?.[0]?.workflow_code
    expect(workflowCode).toBeTruthy()
    if (!workflowCode) {
      return
    }
    const name = `it_dispatch_tmpl_${Date.now()}`

    const created = await createDispatchTemplate({
      template_name: name,
      workflow_code: workflowCode,
      agent_execution_config: { process_count: 2, task_timeout_seconds: 120, max_retries: 1 },
      workflow_runtime_config: { page_size: 200 },
      data_source_type: 'query',
    })
    expect(created.template_id).toBeGreaterThan(0)
    expect(created.workflow_code).toBe(workflowCode)
    // jsonb 往返：数值能读回（界面靠它回填表单）。
    expect(Number(created.agent_execution_config?.process_count)).toBe(2)

    const list = await listDispatchTemplates({ page: 1, page_size: 100 })
    expect((list.items ?? []).some((item) => item.template_id === created.template_id)).toBe(true)

    // 同名冲突：必须给 409 业务冲突（前端据此提示"换个名称"）。
    const conflict = await createDispatchTemplate({
      template_name: name,
      workflow_code: workflowCode,
      agent_execution_config: { process_count: 1, task_timeout_seconds: 60 },
    }).then(
      () => 'ok',
      (error: { code?: string; message?: string }) => error.code ?? 'error',
    )
    expect(conflict).toBe('COMMON_CONFLICT')

    const updated = await updateDispatchTemplate(created.template_id, {
      template_name: `${name}_v2`,
      workflow_code: workflowCode,
      agent_execution_config: { process_count: 6, task_timeout_seconds: 600, max_retries: 2 },
      data_source_type: 'manual',
    })
    expect(updated.template_name).toBe(`${name}_v2`)
    expect(Number(updated.agent_execution_config?.process_count)).toBe(6)

    // 越界的执行配置必须被拒（模板是复用件，污染后续每次下发）。
    const invalid = await createDispatchTemplate({
      template_name: `${name}_bad`,
      workflow_code: workflowCode,
      agent_execution_config: { process_count: 99, task_timeout_seconds: 60 },
    }).then(
      () => 'ok',
      (error: { code?: string; message?: string }) => error.code ?? 'error',
    )
    expect(invalid).not.toBe('ok')
    expect(invalid).not.toBe('COMMON_INTERNAL')

    await deleteDispatchTemplate(created.template_id)
    const after = await listDispatchTemplates({ page: 1, page_size: 100 })
    expect((after.items ?? []).some((item) => item.template_id === created.template_id)).toBe(false)
  })

  it('下发：Agent 前置条件不满足时给出业务冲突（而非 500）', async () => {
    if (!reachable) {
      return
    }
    const [workflows, agents] = await Promise.all([
      listWorkflows({ status: 'published', page: 1, page_size: 1 }),
      listAgentOverview(),
    ])
    const workflow = workflows.items?.[0]
    const agent = (agents.items ?? [])[0]
    if (!workflow || !agent) {
      console.warn('跳过：缺少已发布工作流或 Agent')
      return
    }

    const outcome = await dispatchTask({
      idempotency_key: `ui-it-${Date.now()}`,
      workflow_code: workflow.workflow_code,
      workflow_version: workflow.version,
      agent_id: agent.agent_id,
      business_batch_name: '联调业务批次',
      capture_batch_name: '联调采集批次',
      agent_execution_config: { process_count: 1, task_timeout_seconds: 120, max_retries: 0 },
      data_source: {
        type: 'manual',
        items: [{ task_name: 'it-task-1', payload: { record_id: '1' } }],
      },
    }).then(
      (result) => ({ kind: 'ok' as const, result }),
      (error: { code?: string; message?: string }) => ({ kind: 'error' as const, error }),
    )

    if (outcome.kind === 'ok') {
      // 若环境里恰好有 idle Agent，则验证真实下发结果形状。
      expect(outcome.result.run_no).toBeTruthy()
      expect(outcome.result.total_tasks).toBeGreaterThan(0)
      expect(outcome.result.idempotency_key).toContain('ui-it-')
      return
    }
    // Agent 非 idle 时必须明确说明原因（界面直接展示该文案）。
    expect(outcome.error.code).not.toBe('COMMON_INTERNAL')
    expect(String(outcome.error.message)).toMatch(/offline|idle|不能接收新任务|工作流/)
    console.warn(`说明：当前环境无 idle Agent，下发被前置条件拒绝：${outcome.error.message}`)
  })
})
