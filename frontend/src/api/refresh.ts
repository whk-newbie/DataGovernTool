/**
 * 令牌刷新的单飞（single-flight）协调器。
 *
 * 背景：页面并发的多个请求可能同时收到 401。若每个请求各自刷新，会触发 N 次
 * `/auth/refresh`——而刷新是**令牌轮换**语义（14 §4.9：旧 refresh jti 立即失效），
 * 并发刷新会导致除一个之外的其余刷新失败并把用户踢下线。
 *
 * 方案：全局只保留一个进行中的刷新 Promise，所有 401 请求共享其结果。
 * 为避免循环依赖（auth store ← client ← auth store），刷新动作由 auth store 注册。
 */
type Refresher = () => Promise<string | null>

let refresher: Refresher | null = null
let inFlight: Promise<string | null> | null = null

/** 由 stores/auth.ts 注册刷新实现（应用启动时调用一次）。 */
export function registerRefresher(fn: Refresher): void {
  refresher = fn
}

/** 执行一次共享刷新；无注册实现时返回 null（视为刷新失败）。 */
export function refreshAccessToken(): Promise<string | null> {
  if (!refresher) {
    return Promise.resolve(null)
  }
  if (!inFlight) {
    inFlight = refresher().finally(() => {
      inFlight = null
    })
  }
  return inFlight
}

/** 重置单飞状态（登出/测试用）。 */
export function resetRefresher(): void {
  inFlight = null
  refresher = null
}
