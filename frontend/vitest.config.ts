/**
 * Vitest 配置（27-testing-acceptance.md：前端逻辑单测）。
 *
 * 环境为 jsdom（组件/指令需要 DOM）；别名与 vite.config.ts 保持一致。
 */
import { fileURLToPath, URL } from 'node:url'

import vue from '@vitejs/plugin-vue'
import { defineConfig } from 'vitest/config'

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.spec.ts'],
    globals: true,
    restoreMocks: true,
  },
})
