import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// 子路径部署：默认根路径；经地址后缀发布时（如 /rulehub/）由构建环境注入 RULEHUB_BASE。
function basePath(raw: string | undefined) {
  if (!raw) return '/'
  let base = raw.trim()
  if (!base.startsWith('/')) base = '/' + base
  if (!base.endsWith('/')) base = base + '/'
  return base
}

const base = basePath(process.env.RULEHUB_BASE)

export default defineConfig({
  base,
  define: {
    __RULEHUB_BASE__: JSON.stringify(base),
  },
  plugins: [react()],
  server: {
    proxy: {
      '/api/': process.env.RULEHUB_API_TARGET || 'http://127.0.0.1:8080',
    },
  },
})
