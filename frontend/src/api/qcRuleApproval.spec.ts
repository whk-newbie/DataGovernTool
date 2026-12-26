/**
 * 规则变更审批 API 单测（000026）。
 *
 * 用自定义 axios adapter 断言各接口的 HTTP 方法、路径、查询参数与请求体（不依赖真实后端）；
 * 重点覆盖 latest 的空列表短路与非法 id 过滤，避免把 0/负数/小数传给后端触发参数错误。
 */
import { afterAll, beforeEach, describe, expect, it } from 'vitest'
import type { AxiosRequestConfig } from 'axios'

import { http } from '@/api/client'
import {
  approveRuleChangeRequest,
  getRuleChangeRequest,
  latestRuleChangeRequests,
  listRuleChangeRequests,
  rejectRuleChangeRequest,
  submitRuleChangeRequest,
  withdrawRuleChangeRequest,
} from '@/api/qcRuleApproval'

interface Recorded {
  method?: string
  url?: string
  params?: Record<string, unknown>
  data?: unknown
}

describe('规则变更审批 API', () => {
  const originalAdapter = http.defaults.adapter
  let recorded: Recorded[]

  beforeEach(() => {
    recorded = []
    http.defaults.adapter = async (config: AxiosRequestConfig) => {
      recorded.push({
        method: config.method,
        url: config.url,
        params: config.params as Record<string, unknown> | undefined,
        data: typeof config.data === 'string' && config.data !== '' ? JSON.parse(config.data) : config.data,
      })
      const data =
        config.url?.endsWith('/latest') || config.method === 'get'
          ? { items: [], total: 0, page: 1, page_size: 20 }
          : {
              request_id: 1,
              rule_version_id: 11,
              rule_code: 'R0001',
              status: 'pending',
              reason: '修订',
              submitted_by: 'alice',
              submitted_at: '2026-10-03T10:00:00Z',
              created_at: '2026-10-03T10:00:00Z',
              updated_at: '2026-10-03T10:00:00Z',
            }
      return {
        data: { code: 'OK', message: 'success', data },
        status: 200,
        statusText: 'OK',
        headers: {},
        config,
      } as never
    }
  })

  afterAll(() => {
    http.defaults.adapter = originalAdapter
  })

  it('列表：透传状态/关键字/视角/分页参数', async () => {
    await listRuleChangeRequests({
      status: 'pending',
      keyword: 'R0001',
      scope: 'mine',
      page: 2,
      page_size: 10,
    })
    expect(recorded[0]).toMatchObject({
      method: 'get',
      url: '/qc/rule-change-requests',
      params: {
        status: 'pending',
        keyword: 'R0001',
        scope: 'mine',
        page: 2,
        page_size: 10,
      },
    })
  })

  it('latest：空列表不发请求；非空时过滤非法 id 并以逗号拼接', async () => {
    const empty = await latestRuleChangeRequests([])
    expect(empty).toEqual({ items: [] })
    expect(recorded).toHaveLength(0)

    const result = await latestRuleChangeRequests([3, 0, -1, 1.5, 1])
    expect(recorded).toHaveLength(1)
    expect(recorded[0]).toMatchObject({
      method: 'get',
      url: '/qc/rule-change-requests/latest',
      params: { rule_version_ids: '3,1' },
    })
    expect(result.items).toEqual([])
  })

  it('详情/提交/通过/驳回/撤回：方法与载荷正确', async () => {
    await getRuleChangeRequest(5)
    await submitRuleChangeRequest({ rule_version_id: 11, reason: '修订' })
    await approveRuleChangeRequest(5, '同意')
    await rejectRuleChangeRequest(5, '理由不充分')
    await withdrawRuleChangeRequest(5)

    expect(recorded[0]).toMatchObject({
      method: 'get',
      url: '/qc/rule-change-requests/5',
    })
    expect(recorded[1]).toMatchObject({
      method: 'post',
      url: '/qc/rule-change-requests',
      data: { rule_version_id: 11, reason: '修订' },
    })
    expect(recorded[2]).toMatchObject({
      method: 'post',
      url: '/qc/rule-change-requests/5/approve',
      data: { comment: '同意' },
    })
    expect(recorded[3]).toMatchObject({
      method: 'post',
      url: '/qc/rule-change-requests/5/reject',
      data: { comment: '理由不充分' },
    })
    expect(recorded[4]).toMatchObject({
      method: 'post',
      url: '/qc/rule-change-requests/5/withdraw',
    })
  })
})
