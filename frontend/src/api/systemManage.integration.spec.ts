/**
 * 系统管理联调（打真实后端，19 §五/§六）。
 *
 * 覆盖：用户列表（角色/机构范围聚合）→ 启停往返 → 角色与权限点目录 → **授权替换往返（自恢复）**
 * → 组织单元 → 字典 → 租户（非平台管理员 403 / 平台管理员可见）。
 */
import { createPinia, setActivePinia } from 'pinia'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import { http } from '@/api/client'
import {
  listDictionaries,
  listOrgUnits,
  listPermissions,
  listRoles,
  listTenants,
  listUsers,
  updateRolePermissions,
  updateUserStatus,
} from '@/api/systemManage'
import { useAuthStore } from '@/stores/auth'
import { clearTokens } from '@/utils/token'
import { diffPermissions, groupPermissions } from '@/views/System/manage'

const API_BASE = process.env.VITE_E2E_API_BASE ?? 'http://127.0.0.1:8080/api/v1'
const ROOT_BASE = API_BASE.replace(/\/api\/v1\/?$/, '')

let reachable = false

/** 以指定账号登录（独立 pinia）。 */
async function loginAs(username: string, password: string): Promise<boolean> {
  setActivePinia(createPinia())
  try {
    await useAuthStore().login(username, password)
    return true
  } catch {
    return false
  }
}

describe('系统管理联调', () => {
  beforeAll(async () => {
    try {
      reachable = (await fetch(`${ROOT_BASE}/healthz`)).ok
    } catch {
      reachable = false
    }
    if (!reachable) {
      console.warn(`跳过：后端不可达（${API_BASE}）`)
      return
    }
    http.defaults.adapter = 'http'
    http.defaults.baseURL = API_BASE
    expect(await loginAs('admin', 'Admin@12345')).toBe(true)
  })

  afterAll(() => {
    clearTokens()
  })

  it('用户列表含角色与机构范围；启停往返生效', async () => {
    if (!reachable) {
      return
    }
    const users = await listUsers({ page: 1, page_size: 50 })
    expect(users.total).toBeGreaterThan(0)
    const admin = (users.items ?? []).find((item) => item.username === 'admin')
    expect(admin?.roles.length).toBeGreaterThan(0)

    // 启停 org_user 往返（用例自恢复，避免影响其它验证）。
    const target = (users.items ?? []).find((item) => item.username === 'org_user')
    if (target) {
      await updateUserStatus(target.user_id, false)
      const disabled = await listUsers({ keyword: 'org_user', page: 1, page_size: 5 })
      expect(disabled.items?.[0]?.is_active).toBe(false)
      await updateUserStatus(target.user_id, true)
      const enabled = await listUsers({ keyword: 'org_user', page: 1, page_size: 5 })
      expect(enabled.items?.[0]?.is_active).toBe(true)
    }
  })

  it('权限点目录可分组；角色授权替换可往返', async () => {
    if (!reachable) {
      return
    }
    const [rolesResult, permissionsResult] = await Promise.all([listRoles(), listPermissions()])
    const roles = rolesResult.items ?? []
    const permissions = permissionsResult.items ?? []
    expect(permissions.length).toBeGreaterThan(50)
    const groups = groupPermissions(permissions)
    expect(groups.length).toBeGreaterThan(3)
    // 每个分组内的权限点都应存在且唯一。
    const codes = groups.flatMap((group) => group.items.map((item) => item.code))
    expect(new Set(codes).size).toBe(codes.length)

    const role = roles.find((item) => item.code === 'org_qc_user')
    expect(role).toBeTruthy()
    if (!role) {
      return
    }
    const original = [...role.permissions]
    expect(diffPermissions(original, ['qc_run:view']).removed.length).toBeGreaterThan(0)

    // 替换为最小集合 → 校验 → 恢复原集合（自清理）。
    const updated = await updateRolePermissions(role.role_id, ['qc_run:view', 'qc_issue:view'])
    expect(updated.permission_count).toBe(2)
    const afterUpdate = (await listRoles()).items?.find((item) => item.role_id === role.role_id)
    expect(afterUpdate?.permissions.sort()).toEqual(['qc_issue:view', 'qc_run:view'])

    const restored = await updateRolePermissions(role.role_id, original)
    expect(restored.permission_count).toBe(original.length)
  })

  it('组织单元与字典可读；租户列表按平台管理员鉴权', async () => {
    if (!reachable) {
      return
    }
    const orgs = await listOrgUnits()
    expect((orgs.items ?? []).length).toBeGreaterThan(0)
    expect((orgs.items ?? []).some((unit) => unit.code === 'HQ')).toBe(true)

    const dicts = await listDictionaries()
    expect(Array.isArray(dicts.items)).toBe(true)

    // 非平台管理员：403；平台管理员：可见。
    const denied = await listTenants().then(
      () => 'ok',
      (error: { status?: number }) => error.status,
    )
    expect(denied).toBe(403)

    expect(await loginAs('sysadmin', 'Platform@12345')).toBe(true)
    const tenants = await listTenants()
    expect((tenants.items ?? []).length).toBeGreaterThan(0)
    expect(tenants.items?.[0]?.tenant_id).toBeGreaterThan(0)
  })
})
