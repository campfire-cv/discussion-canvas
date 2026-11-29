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
// Plain Vite: no Cloudflare plugin, no worker. The frontend was scaffolded as
// a Cloudflare Worker, and two things ended that. @cloudflare/vite-plugin in
// the chain dropped roughly a quarter of proxied WebSocket connections — the
// session socket opened, delivered `canvas.snapshot`, then died with 1006 and
// no close frame (measured: 12/12 connections survived without it, 9/12 with).
// And the worker's only remaining job, serving the app shell for client-side
// routes like /c/{sessionId}, is one Vite's own SPA fallback does in dev. The
// worker, wrangler.jsonc and the generated Env types were deleted with this
// comment; Cloudflare is still in the stack for R2 blob storage, which the Go
// server reaches over the S3-compatible API and needs none of that toolchain.
//
// So a deployed build still needs a host for `dist`: the open question is the
// Go server embedding it, which would make this proxy a dev-only concern.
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
