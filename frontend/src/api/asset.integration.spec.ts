/**
 * 资产与契约联调（打真实后端）：覆盖 25 §三「资产与契约」四页所需接口全链路。
 *
 * 链路：
 *   新建资产 → 列表检索 → 详情（无契约）→ 上报初始契约（兼容 → 自动发布，返回 DDL 计划）
 *   → 契约列表按状态过滤 → 上报兼容变更（新版本）→ 上报不兼容变更（major → review）
 *   → **评审期间再上报被拒且报错可操作**（06 §十一 C-1）
 *   → 提交人批准被拒（职责分离 19 §3.2）→ 平台管理员批准发布。
 *
 * 后端不可达时自动跳过。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import {
  createAsset,
  getAsset,
  listAssets,
  listContracts,
  submitContract,
  transitionContract,
  transitionedContract,
  type ContractField,
} from '@/api/asset'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

/** 构造契约字段（默认全部可空，保证首版兼容可自动发布）。 */
function field(code: string, order: number, overrides: Partial<ContractField> = {}): ContractField {
  return {
    field_code: code,
    field_name: code,
    field_type: 'string',
    is_nullable: true,
    is_natural_key: false,
    is_indexed: false,
    is_qc_enabled: true,
    is_exportable: true,
    is_fillable: false,
    sensitivity_level: 'internal',
    field_order: order,
    ...overrides,
  }
}

describe('资产与契约联调', () => {
  beforeAll(async () => {
    try {
      reachable = (await fetch(`${ROOT_BASE}/healthz`)).ok
    } catch {
      reachable = false
    }
    if (!reachable) {
      return
    }
    // 联调打真实后端：jsdom 下 axios 默认走 XHR（受 CORS 限制且 baseURL 为相对路径），
    // 与其它 *.integration.spec 一致改用 Node HTTP 适配器并显式指定基址。
    http.defaults.adapter = 'http'
    http.defaults.baseURL = API_BASE
    setActivePinia(createPinia())
    await useAuthStore().login('admin', 'Admin@12345')
  })

  afterAll(() => {
    clearTokens()
  })

  it('新建 → 检索 → 详情 → 上报契约 → 自动发布 → 状态过滤（25 §三 资产与契约）', async () => {
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    const assetCode = `it_asset_${Date.now()}`

    // 1) 新建资产（asset:create）。
    const created = await createAsset({
      code: assetCode,
      name: '联调资产',
      category: 'resident_archive',
      business_domain: '公共卫生',
    })
    expect(created.code).toBe(assetCode)
    expect(created.asset_id).toBeGreaterThan(0)

    // 2) 列表检索（asset:view）与详情：新资产尚无契约。
    const page = await listAssets({ keyword: assetCode, page: 1, page_size: 20 })
    expect((page.items ?? []).some((item) => item.code === assetCode)).toBe(true)
    const detail = await getAsset(created.asset_id)
    expect(detail.asset.code).toBe(assetCode)
    expect(detail.contracts ?? []).toHaveLength(0)

    // 3) 上报初始契约：全部可空 → 首版兼容（06 §十二）→ 自动发布并返回 DDL 计划。
    const initial = await submitContract(created.asset_id, {
      change_summary: '初始契约',
      fields: [field('person_name', 1), field('id_card', 2, { sensitivity_level: 'secret' })],
    })
    expect(initial.auto_published).toBe(true)
    expect(initial.requires_review).toBe(false)
    expect(initial.contract.status).toBe('published')
    expect(initial.ddl_plan?.table_name).toBeTruthy()
    expect(initial.changes.is_initial).toBe(true)
    const firstVersion = initial.contract.version

    // 4) 契约列表按状态过滤：published 能查到，且带出资产编码/名称（审批页与浏览页共用）。
    const published = await listContracts({ status: 'published', page: 1, page_size: 50 })
    const publishedRow = (published.items ?? []).find((item) => item.asset_code === assetCode)
    expect(publishedRow).toBeTruthy()
    expect(publishedRow?.asset_name).toBe('联调资产')

    // 5) 详情里的契约版本列表应包含该版本。
    const afterFirst = await getAsset(created.asset_id)
    expect((afterFirst.contracts ?? []).some((item) => item.version === firstVersion)).toBe(true)

    // 6) 兼容变更（新增可空字段）→ 自动发布且版本号推进。
    const compatible = await submitContract(created.asset_id, {
      change_summary: '新增可空字段',
      fields: [
        field('person_name', 1),
        field('id_card', 2, { sensitivity_level: 'secret' }),
        field('phone', 3),
      ],
    })
    expect(compatible.auto_published).toBe(true)
    expect(compatible.contract.version).not.toBe(firstVersion)

    // 7) 不兼容变更（删除字段 → major）→ 进入 review，出现在待审列表。
    const breaking = await submitContract(created.asset_id, {
      change_summary: '删除身份证字段',
      fields: [field('person_name', 1), field('phone', 3)],
    })
    expect(breaking.change_grade).toBe('major')
    expect(breaking.requires_review).toBe(true)
    expect(breaking.contract.status).toBe('review')

    const pending = await listContracts({ status: 'review', page: 1, page_size: 50 })
    const pendingRow = (pending.items ?? []).find((item) => item.asset_code === assetCode)
    expect(pendingRow?.contract_version_id).toBe(breaking.contract.contract_version_id)
    expect(pendingRow?.submitted_by).toBe('admin')

    // 8) 评审期间再次上报：必须被拒且报错可操作（06 §十一 C-1，不再只是"版本已存在"）。
    const conflict = await submitContract(created.asset_id, {
      change_summary: '评审期间再报',
      fields: [field('person_name', 1)],
    }).then(
      () => 'ok',
      (error: { message?: string }) => error.message ?? 'error',
    )
    expect(String(conflict)).toContain('请先完成评审并发布')

    // 9) 职责分离（19 §3.2）：提交人自己批准被拒。
    const selfApprove = await transitionContract(breaking.contract.contract_version_id, 'approve', {
      comment: '自己批准自己',
    }).then(
      () => 'ok',
      (error: { code?: string; status?: number }) => error.code ?? error.status,
    )
    expect(['PERMISSION_DENIED', 403]).toContain(selfApprove)

    // 10) 换平台管理员批准并发布（触发 DDL）。
    await useAuthStore().login('sysadmin', 'Platform@12345')
    const approved = await transitionContract(breaking.contract.contract_version_id, 'approve', {
      comment: '联调：字段核对通过',
    })
    const approvedContract = transitionedContract(approved)
    expect(approvedContract.status).toBe('published')

    // 11) 批准后不再出现在待审列表。
    const pendingAfter = await listContracts({ status: 'review', page: 1, page_size: 50 })
    expect(
      (pendingAfter.items ?? []).some(
        (item) => item.contract_version_id === breaking.contract.contract_version_id,
      ),
    ).toBe(false)
  })
})
