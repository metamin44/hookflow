# HookFlow Web Control Plane (`web/`)

Frontend workspace foundation for the HookFlow Control Plane (React 19 + TypeScript strict + Vite + npm).

## Local Development

The frontend sends same-origin requests to `/v1/*` with `credentials: "include"`. In development, Vite proxies `/v1` to the local Go API server (`HOOKFLOW_DEV_API_TARGET`, default `http://127.0.0.1:8080`) with `changeOrigin: false` so the forwarded `Host` matches the browser `Origin` (`http://127.0.0.1:5173`).

When running `cmd/api` locally over HTTP, enable `HOOKFLOW_SESSION_COOKIE_INSECURE_DEV=true` per `docs/operations/configuration.md` so the API issues `hookflow_session_dev` and validates same-origin HTTP `Origin` headers without weakening CSRF enforcement.

## Scripts

Run from `web/`:

- `npm install` — install workspace dependencies
- `npm run dev` — start Vite dev server on `http://127.0.0.1:5173`
- `npm run api:generate` — regenerate `src/lib/api/generated/schema.d.ts` from `../api/openapi.yaml`
- `npm run api:check` — verify generated types match `../api/openapi.yaml` without modifying files
- `npm run typecheck` — run strict TypeScript checking
- `npm run test:run` — run Vitest suite once
- `npm run build` — typecheck and produce production bundle in `web/dist/`
