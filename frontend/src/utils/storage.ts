/**
 * 键值存储访问层（浏览器 localStorage 的容错封装）。
 *
 * 为什么需要它：
 *   1. 隐私模式/禁用 Cookie 场景下 `localStorage` 可能**存在但写入抛异常**（配额 0）；
 *   2. 非浏览器或受限运行环境（单测、SSR 预渲染）可能根本没有 `localStorage`；
 *   3. Node 22+ 在全局定义了一个未启用的 `localStorage`（值为 undefined），
 *      直接引用会得到 undefined 并在调用时报错。
 *
 * 策略：可用则用浏览器存储，不可用则退回进程内内存实现（同进程内行为一致，
 * 只是刷新页面后丢失——此时用户重新登录即可，不阻塞页面渲染）。
 */

/** 存储抽象（与 Storage 的最小交集）。 */
export interface KeyValueStorage {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
}

/** 内存兜底实现。 */
function createMemoryStorage(): KeyValueStorage {
  const memory = new Map<string, string>()
  return {
    getItem: (key) => (memory.has(key) ? (memory.get(key) as string) : null),
    setItem: (key, value) => {
      memory.set(key, value)
    },
    removeItem: (key) => {
      memory.delete(key)
    },
  }
}

/** 探测浏览器 localStorage 是否真的可用（存在且可写）。 */
function detectBrowserStorage(): KeyValueStorage | null {
  try {
    const candidate = globalThis.localStorage as KeyValueStorage | undefined
    if (!candidate || typeof candidate.setItem !== 'function') {
      return null
    }
    const probe = '__dgp_probe__'
    candidate.setItem(probe, '1')
    candidate.removeItem(probe)
    return candidate
  } catch {
    return null
  }
}

let storage: KeyValueStorage | null = null

/** 获取存储实现（首次调用时探测并缓存）。 */
export function getStorage(): KeyValueStorage {
  if (!storage) {
    storage = detectBrowserStorage() ?? createMemoryStorage()
  }
  return storage
}

/** 重置探测结果（测试用）。 */
export function resetStorage(): void {
  storage = null
}
