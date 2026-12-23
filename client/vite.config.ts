import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { developmentPort, siteURL, uiPolicy } from '../e2e/ports.ts'

export default defineConfig(({ mode }) => ({
  base: '/',
  plugins: [react(), tailwindcss()],
  server: {
    host: 'localhost',
    port: developmentPort(5174),
    strictPort: true,
    // Development only: API paths go to a running native gateway. In mock
    // mode the development stand-in in src/dev answers instead.
    proxy:
      mode === 'mock'
        ? undefined
        : { '^/((inventory|orders|reports|accounts)(/|$)|support/)': { target: siteURL } },
  },
  // `npx vite preview` serves a build with the gateway's own content policy, so
  // policy violations show up before the gateway serves the app.
  preview: { host: '127.0.0.1', port: 5175, strictPort: true, headers: { 'Content-Security-Policy': uiPolicy } },
  build: {
    outDir: mode === 'mock' ? 'dist-mock' : 'dist',
    emptyOutDir: true,
    // Nothing may be inlined: the policy allows only the app's own files.
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    sourcemap: false,
  },
}))
