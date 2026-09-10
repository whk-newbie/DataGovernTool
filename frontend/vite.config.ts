/**
 * Vite 配置（技术栈与架构拓扑 §3.2）。
 *
 * 开发态：Vite Dev Server 通过代理直连后端，避免浏览器跨域；
 * 生产态：构建产物由 Nginx 托管，/api、/sse、/ws 由 Nginx 反代（deploy/nginx/default.conf）。
 */
import { fileURLToPath, URL } from 'node:url'

import vue from '@vitejs/plugin-vue'
import { defineConfig } from 'vite'

// 开发态后端地址，可用 VITE_DEV_PROXY_TARGET 覆盖。
const devProxyTarget = process.env.VITE_DEV_PROXY_TARGET ?? 'http://127.0.0.1:8080'

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  server: {
    host: '0.0.0.0',
    port: 5173,
    proxy: {
      '/api': { target: devProxyTarget, changeOrigin: true },
      '/healthz': { target: devProxyTarget, changeOrigin: true },
      '/readyz': { target: devProxyTarget, changeOrigin: true },
      '/sse': { target: devProxyTarget, changeOrigin: true },
      '/ws': { target: devProxyTarget, changeOrigin: true, ws: true },
    },
  },
  build: {
    outDir: 'dist',
    sourcemap: false,
    chunkSizeWarningLimit: 1500,
  },
})
