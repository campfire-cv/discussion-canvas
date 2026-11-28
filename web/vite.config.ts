import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { defineConfig } from 'vite'

/**
 * The Go server, for the dev proxy. Keeping `/api` and `/ws` same-origin means
 * no CORS, no base URL in the client, and `ws_url` (a path) resolving against
 * the page.
 */
const proxyTarget = process.env.VITE_PROXY_TARGET ?? 'http://localhost:8080'

// https://vite.dev/config/
//
// @cloudflare/vite-plugin is deliberately not loaded: with it in the chain the
// dev server dropped roughly a quarter of proxied WebSocket connections — the
// session socket opened, delivered `canvas.snapshot`, then died with 1006 and
// no close frame (measured: 12/12 connections survived without it, 9/12 with).
// Vite serves the SPA fallback itself, so client-side routes like
// /c/{sessionId} resolve without the worker.
export default defineConfig({
  plugins: [react(), tailwindcss()],
  server: {
    proxy: {
      '/api': { target: proxyTarget, changeOrigin: false },
      // `ws: true` upgrades the session socket instead of answering the
      // handshake as a normal request.
      '/ws': { target: proxyTarget, ws: true, changeOrigin: false },
    },
  },
})
