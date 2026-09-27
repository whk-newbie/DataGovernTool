/**
 * 404 路由与兜底行为单测（25 §三：`/404` 公开路由 + 通配重定向）。
 *
 * 用真实路由表 + 内存历史做断言，避免"页面存在但没接上路由"这类低级问题。
 */
import { createMemoryHistory, createRouter } from 'vue-router'
import { describe, expect, it } from 'vitest'

import { routes } from '@/router'

/** 构造仅含路由表（不含守卫）的测试路由实例。 */
function testRouter() {
  return createRouter({ history: createMemoryHistory(), routes })
}

describe('404 路由', () => {
  it('显式 /404 命中 404 页面', async () => {
    const router = testRouter()
    await router.push('/404')
    await router.isReady()
    expect(router.currentRoute.value.name).toBe('HttpNotFound')
    expect(router.currentRoute.value.meta.title).toBe('页面不存在')
  })

  it('未知路径由通配兜底到同一页面', async () => {
    const router = testRouter()
    await router.push('/this/path/does/not/exist')
    await router.isReady()
    expect(router.currentRoute.value.name).toBe('NotFound')
    expect(String(router.currentRoute.value.matched[0]?.path)).toContain('pathMatch')
  })

  it('通配兜底不影响已声明路由', async () => {
    const router = testRouter()
    await router.push('/login')
    await router.isReady()
    expect(router.currentRoute.value.name).toBe('Login')
  })
})
