/**
 * 令牌存取（M1 接入登录后使用）。
 *
 * 仅在此处读写 localStorage，避免各组件散落存储键；
 * 后续若改为 httpOnly Cookie，只需替换本文件实现。
 */
const ACCESS_TOKEN_KEY = 'dgp.access_token'
const REFRESH_TOKEN_KEY = 'dgp.refresh_token'

/** 读取访问令牌。 */
export function readAccessToken(): string | null {
  return localStorage.getItem(ACCESS_TOKEN_KEY)
}

/** 保存访问令牌与刷新令牌。 */
export function saveTokens(accessToken: string, refreshToken?: string): void {
  localStorage.setItem(ACCESS_TOKEN_KEY, accessToken)
  if (refreshToken) {
    localStorage.setItem(REFRESH_TOKEN_KEY, refreshToken)
  }
}

/** 读取刷新令牌。 */
export function readRefreshToken(): string | null {
  return localStorage.getItem(REFRESH_TOKEN_KEY)
}

/** 清空令牌（登出或令牌失效）。 */
export function clearTokens(): void {
  localStorage.removeItem(ACCESS_TOKEN_KEY)
  localStorage.removeItem(REFRESH_TOKEN_KEY)
}
