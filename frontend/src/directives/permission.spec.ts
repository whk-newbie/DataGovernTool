/**
 * v-permission 指令单测（19 §五：按钮级权限，无权限移除元素）。
 */
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it } from 'vitest'
import { defineComponent, h, withDirectives } from 'vue'

import { permission } from '@/directives/permission'
import { useAuthStore } from '@/stores/auth'

/** 挂载一个带按钮的被测组件。 */
function mountButton(value: string | string[]) {
  const target = defineComponent({
    directives: { permission },
    setup() {
      return () => h('div', [withDirectives(h('button', null, '操作'), [[permission, value]])])
    },
  })
  return mount(target)
}

describe('v-permission', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
  })

  it('无权限时移除元素', () => {
    const authStore = useAuthStore()
    authStore.applyLoginResult({
      user: { user_id: 1, username: 'viewer' },
      tenant: { tenant_id: 1, code: 'demo', name: '演示' },
      roles: [],
      permissions: ['qc_rule:view'],
      org_unit_scopes: [],
      tokens: { access_token: 'a', refresh_token: 'r' },
    })
    const wrapper = mountButton('qc_rule:publish')
    expect(wrapper.find('button').exists()).toBe(false)
  })

  it('有权限时保留元素', () => {
    const authStore = useAuthStore()
    authStore.applyLoginResult({
      user: { user_id: 1, username: 'editor' },
      tenant: { tenant_id: 1, code: 'demo', name: '演示' },
      roles: [],
      permissions: ['qc_rule:publish'],
      org_unit_scopes: [],
      tokens: { access_token: 'a', refresh_token: 'r' },
    })
    const wrapper = mountButton('qc_rule:publish')
    expect(wrapper.find('button').exists()).toBe(true)
  })

  it('数组语义为“任一满足即可”', () => {
    const authStore = useAuthStore()
    authStore.applyLoginResult({
      user: { user_id: 1, username: 'editor' },
      tenant: { tenant_id: 1, code: 'demo', name: '演示' },
      roles: [],
      permissions: ['qc_rule:edit'],
      org_unit_scopes: [],
      tokens: { access_token: 'a', refresh_token: 'r' },
    })
    expect(mountButton(['qc_rule:edit', 'qc_rule:publish']).find('button').exists()).toBe(true)
    expect(mountButton(['qc_rule:deprecate', 'qc_rule:publish']).find('button').exists()).toBe(
      false,
    )
  })

  it('平台管理员放行全部权限点', () => {
    const authStore = useAuthStore()
    authStore.applyLoginResult({
      user: { user_id: 1, username: 'admin', is_platform_admin: true },
      tenant: { tenant_id: 0, code: 'platform', name: '平台' },
      roles: [],
      permissions: [],
      org_unit_scopes: [],
      tokens: { access_token: 'a', refresh_token: 'r' },
    })
    expect(mountButton('system:tenant.manage').find('button').exists()).toBe(true)
  })
})
