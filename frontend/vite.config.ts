import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// The API is proxied, so the app, the API and the Fortnox callback all share one origin and the
// session cookie just works. Both addresses come from .env, through make.
const api = `http://${process.env.SPLITTA_ADDR ?? '127.0.0.1:28081'}`
const port = Number(new URL(process.env.SPLITTA_APP_URL ?? 'http://localhost:5010').port || 80)

const proxy = {
  // Reading a month's vouchers can take minutes; the proxy waits as long as the backend.
  '/api': { target: api, timeout: 5 * 60_000, proxyTimeout: 5 * 60_000 },
  '/auth': api,
  '/fnx': api,
}

// The page's own headers. The API's responses carry the backend's stricter set.
const headers = {
  'X-Content-Type-Options': 'nosniff',
  'X-Frame-Options': 'DENY',
  'Referrer-Policy': 'strict-origin-when-cross-origin',
  'Cross-Origin-Opener-Policy': 'same-origin',
  'Permissions-Policy': 'camera=(), microphone=(), geolocation=(), payment=()',
}

// Everything from our own origin and nothing else. Only on the built app (`vite preview`): the
// dev server injects inline scripts for hot reload, which this would block. Wherever the built
// app is served in production has to send the same policy.
const contentSecurityPolicy = [
  "default-src 'self'",
  "script-src 'self'",
  "style-src 'self'",
  "img-src 'self' data:",
  "connect-src 'self'",
  "frame-ancestors 'none'",
  "base-uri 'self'",
  "form-action 'self'",
  "object-src 'none'",
].join('; ')

export default defineConfig({
  plugins: [react()],
  server: {
    port,
    strictPort: true,
    proxy,
    headers,
  },
  preview: {
    port,
    strictPort: true,
    proxy,
    headers: { ...headers, 'Content-Security-Policy': contentSecurityPolicy },
  },
})
