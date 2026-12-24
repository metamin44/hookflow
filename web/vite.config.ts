import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

const DEFAULT_DEV_API_TARGET = "http://127.0.0.1:8080";

/**
 * Validates the non-secret development API proxy target.
 * Accepts only a canonical http:// or https:// origin with no credentials,
 * path, query string, or fragment.
 */
function resolveDevApiTarget(rawTarget: string | undefined): string {
  const candidate = (rawTarget ?? "").trim() || DEFAULT_DEV_API_TARGET;
  let parsed: URL;
  try {
    parsed = new URL(candidate);
  } catch {
    throw new Error(
      "HOOKFLOW_DEV_API_TARGET must be a valid http:// or https:// origin",
    );
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
    throw new Error("HOOKFLOW_DEV_API_TARGET must use http:// or https://");
  }
  if (
    parsed.username !== "" ||
    parsed.password !== "" ||
    parsed.pathname !== "/" ||
    parsed.search !== "" ||
    parsed.hash !== ""
  ) {
    throw new Error(
      "HOOKFLOW_DEV_API_TARGET must be an origin only (no credentials, path, query, or fragment)",
    );
  }
  return parsed.origin;
}

const apiTarget = resolveDevApiTarget(process.env["HOOKFLOW_DEV_API_TARGET"]);

export default defineConfig({
  plugins: [react()],
  server: {
    host: "127.0.0.1",
    port: 5173,
    strictPort: true,
    proxy: {
      // Same-origin /v1 proxy for local development (OD-16F-2).
      // changeOrigin MUST remain false so Vite forwards the browser's Host
      // (e.g. 127.0.0.1:5173) matching the browser's Origin header.
      // HookFlow's SessionAuthenticator.expectedSelfOrigin compares Origin
      // against http://<Host> (when HOOKFLOW_SESSION_COOKIE_INSECURE_DEV=true),
      // preserving CSRF Origin validation and full ETag/Retry-After visibility
      // without adding backend CORS headers or weakening Origin checks.
      "/v1": {
        target: apiTarget,
        changeOrigin: false,
      },
    },
  },
  test: {
    environment: "node",
    include: ["src/**/*.test.ts", "src/**/*.test.tsx"],
  },
});
