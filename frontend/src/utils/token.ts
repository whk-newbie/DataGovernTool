/**
 * 令牌存取（14 §4.9）。
 *
 * 仅在此处读写令牌，避免各组件散落存储键；存储后端由 utils/storage.ts 抽象
 * （localStorage 不可用时退回内存，见该文件说明）。
 * 后续若改为 httpOnly Cookie，只需替换本文件实现。
 */
import { getStorage } from '@/utils/storage'

const ACCESS_TOKEN_KEY = 'dgp.access_token'
const REFRESH_TOKEN_KEY = 'dgp.refresh_token'

/** 读取访问令牌。 */
export function readAccessToken(): string | null {
  return getStorage().getItem(ACCESS_TOKEN_KEY)
}

/** 保存访问令牌与刷新令牌。 */
export function saveTokens(accessToken: string, refreshToken?: string): void {
  getStorage().setItem(ACCESS_TOKEN_KEY, accessToken)
  if (refreshToken) {
    getStorage().setItem(REFRESH_TOKEN_KEY, refreshToken)
  }
}

/** 仅覆盖访问令牌（用于静默刷新后同步内存态，不改动刷新令牌）。 */
export function writeAccessToken(accessToken: string): void {
  getStorage().setItem(ACCESS_TOKEN_KEY, accessToken)
}

/** 读取刷新令牌。 */
export function readRefreshToken(): string | null {
  return getStorage().getItem(REFRESH_TOKEN_KEY)
}

/** 清空令牌（登出或令牌失效）。 */
export function clearTokens(): void {
  getStorage().removeItem(ACCESS_TOKEN_KEY)
  getStorage().removeItem(REFRESH_TOKEN_KEY)
}
