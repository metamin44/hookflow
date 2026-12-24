import { afterEach, describe, expect, it, vi } from "vitest";

import {
  clearAllSessionCaches,
  clearOrganizationCaches,
  createAppQueryClient,
  invalidateAfterPasswordChange,
  shouldRetryQuery,
} from "../../app/queryClient.ts";
import { ApiError } from "../api/index.ts";
import {
  createAuthBroadcastCoordinator,
  isAuthBroadcastMessage,
  type AuthBroadcastMessage,
} from "./broadcast.ts";
import { authKeys, orgKeys } from "./queryKeys.ts";
import { buildLoginRedirectPath, sanitizeReturnTo } from "./returnTo.ts";

describe("returnTo sanitization (OD-16F2-03)", () => {
  it("preserves safe internal paths and query strings", () => {
    expect(sanitizeReturnTo("/orgs/org-1")).toBe("/orgs/org-1");
    expect(sanitizeReturnTo("/orgs/org-1/endpoints?page_size=25")).toBe(
      "/orgs/org-1/endpoints?page_size=25",
    );
    expect(buildLoginRedirectPath("/orgs/org-1/deliveries", "?state=failed")).toBe(
      "/login?returnTo=%2Forgs%2Forg-1%2Fdeliveries%3Fstate%3Dfailed",
    );
  });

  it("rejects external, protocol-relative, traversal, control, and /login loop URLs", () => {
    expect(sanitizeReturnTo("https://evil.example/phish")).toBeUndefined();
    expect(sanitizeReturnTo("http://evil.example")).toBeUndefined();
    expect(sanitizeReturnTo("//evil.example/orgs/1")).toBeUndefined();
    expect(sanitizeReturnTo("/\\evil.example")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/../admin")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/%2e%2e/admin")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/1#frag")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/1\r\nSet-Cookie: a=b")).toBeUndefined();
    expect(sanitizeReturnTo("/login")).toBeUndefined();
    expect(sanitizeReturnTo("/login?returnTo=/orgs/1")).toBeUndefined();
    expect(sanitizeReturnTo("")).toBeUndefined();
  });

  it("rejects double/triple-encoded traversal, encoded separators/controls, malformed escapes, and /LOGIN case variants (F16F2-04)", () => {
    expect(sanitizeReturnTo("/orgs/%252e%252e/admin")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/%25252e%25252e/admin")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/%2fadmin")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/%252fadmin")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/%5cadmin")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/%255cadmin")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/1%0d%0aSet-Cookie:a=b")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/1?q=%00evil")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/1?q=%c2%85evil")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/%ZZ")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/%2")).toBeUndefined();
    expect(sanitizeReturnTo("/LOGIN")).toBeUndefined();
    expect(sanitizeReturnTo("/Login/")).toBeUndefined();
    expect(sanitizeReturnTo("/LoGiN/callback?x=1")).toBeUndefined();
    expect(
      sanitizeReturnTo("/orgs/0194f474-7f65-7b4d-a9a7-6f59e0d3a001/deliveries?state=failed&page_size=50"),
    ).toBe(
      "/orgs/0194f474-7f65-7b4d-a9a7-6f59e0d3a001/deliveries?state=failed&page_size=50",
    );
  });

  it("rejects percent-encoded /login variants and residual encoding past max depth while preserving safe paths (F16F2B-06)", () => {
    // Single-encoded & mixed-case percent-encoded /login variants
    expect(sanitizeReturnTo("/%6cogin")).toBeUndefined();
    expect(sanitizeReturnTo("/%4cogin")).toBeUndefined();
    expect(sanitizeReturnTo("/%6C%4F%67%49%6E")).toBeUndefined();
    expect(sanitizeReturnTo("/%6cogin/callback?x=1")).toBeUndefined();
    expect(sanitizeReturnTo("/l%6fgin")).toBeUndefined();

    // Repeatedly encoded /login equivalents
    expect(sanitizeReturnTo("/%256cogin")).toBeUndefined();
    expect(sanitizeReturnTo("/%25256cogin")).toBeUndefined();
    expect(sanitizeReturnTo("/%2525256cogin/next")).toBeUndefined();

    // Residual encoding beyond MAX_DECODE_ITERATIONS (6-layer encoding) in path & query
    expect(sanitizeReturnTo("/%25252525256cogin")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/%25252525252e%25252525252e/admin")).toBeUndefined();
    expect(
      sanitizeReturnTo("/orgs/1?q=%25252525250d%25252525250aSet-Cookie:a=b"),
    ).toBeUndefined();

    // Malformed percent sequences in path & query, and encoded slash/backslash
    expect(sanitizeReturnTo("/orgs/1?q=%ZZ")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/1?q=%E0%A4%A")).toBeUndefined();
    expect(sanitizeReturnTo("/%2flogin")).toBeUndefined();
    expect(sanitizeReturnTo("/%5clogin")).toBeUndefined();

    // Safe internal paths & legitimate query strings must NOT be over-rejected
    expect(sanitizeReturnTo("/select-org")).toBe("/select-org");
    expect(sanitizeReturnTo("/orgs/login-settings")).toBe("/orgs/login-settings");
    expect(sanitizeReturnTo("/login-help")).toBe("/login-help");
    expect(
      sanitizeReturnTo("/orgs/org.1/endpoints?page_size=25&cursor=abc%3D&q=hello%20world"),
    ).toBe("/orgs/org.1/endpoints?page_size=25&cursor=abc%3D&q=hello%20world");
  });

  it("preserves valid single-encoded literal percent query values while rejecting nested, malformed, or excessive residual encoding (F16F2F-01)", () => {
    // Valid RFC 3986 literal-percent query values preserved verbatim
    expect(sanitizeReturnTo("/orgs/org-1/deliveries?q=100%25")).toBe(
      "/orgs/org-1/deliveries?q=100%25",
    );
    expect(sanitizeReturnTo("/orgs/org-1/deliveries?q=50%25%20off")).toBe(
      "/orgs/org-1/deliveries?q=50%25%20off",
    );
    expect(
      sanitizeReturnTo(
        "/orgs/org-1/deliveries?q=100%25&cursor=abc%3D&note=50%25%20off",
      ),
    ).toBe("/orgs/org-1/deliveries?q=100%25&cursor=abc%3D&note=50%25%20off");

    // Nested encoded dangerous values, mixed literal-% + encoded control, and >5-layer residual encoding still rejected
    expect(sanitizeReturnTo("/orgs/org-1/deliveries?q=%250d")).toBeUndefined();
    expect(
      sanitizeReturnTo("/orgs/org-1/deliveries?q=%25252525250d"),
    ).toBeUndefined();
    expect(
      sanitizeReturnTo("/orgs/org-1/deliveries?q=100%25%20%250d"),
    ).toBeUndefined();
    expect(
      sanitizeReturnTo("/orgs/org-1/deliveries?q=100%25&bad=%250d"),
    ).toBeUndefined();
    expect(
      sanitizeReturnTo("/orgs/org-1/deliveries?q=%252525252561"),
    ).toBeUndefined();

    // Malformed raw & nested UTF-8 escapes and pathname bypasses still rejected
    expect(sanitizeReturnTo("/orgs/org-1/deliveries?q=%ZZ")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/org-1/deliveries?q=%2")).toBeUndefined();
    expect(sanitizeReturnTo("/orgs/org-1/deliveries?q=%E0%A4%A")).toBeUndefined();
    expect(
      sanitizeReturnTo("/orgs/org-1/deliveries?q=%25E0%25A4%25A"),
    ).toBeUndefined();
    expect(sanitizeReturnTo("/%6cogin?q=100%25")).toBeUndefined();
  });
});

describe("BroadcastChannel auth coordinator (OD-16F2-07)", () => {
  const originalBroadcastChannel = globalThis.BroadcastChannel;

  afterEach(() => {
    globalThis.BroadcastChannel = originalBroadcastChannel;
  });

  it("validates only non-sensitive message shapes and rejects malformed payloads", () => {
    expect(
      isAuthBroadcastMessage({
        type: "auth:logout",
        sourceTabId: "tab-1",
        timestamp: 12345,
      }),
    ).toBe(true);
    expect(
      isAuthBroadcastMessage({
        type: "auth:org_switched",
        sourceTabId: "tab-1",
        activeOrganizationId: "org-1",
        timestamp: 12345,
      }),
    ).toBe(true);
    expect(
      isAuthBroadcastMessage({
        type: "auth:org_switched",
        sourceTabId: "tab-1",
        timestamp: 12345,
      }),
    ).toBe(false);
    expect(isAuthBroadcastMessage({ type: "unknown", sourceTabId: "t", timestamp: 1 })).toBe(
      false,
    );
  });

  it("falls back cleanly when BroadcastChannel is unavailable", () => {
    // @ts-expect-error simulating environment without BroadcastChannel
    globalThis.BroadcastChannel = undefined;

    const coordinator = createAuthBroadcastCoordinator();
    expect(coordinator.available).toBe(false);
    const listener = vi.fn();
    const unsub = coordinator.subscribe(listener);
    expect(() => coordinator.publish({ type: "auth:logout" })).not.toThrow();
    unsub();
    expect(() => coordinator.close()).not.toThrow();
  });

  it("delivers non-sensitive cross-tab events, suppresses self-echo, and cleans up on close", () => {
    const channels = new Set<FakeBroadcastChannel>();
    class FakeBroadcastChannel {
      readonly name: string;
      private readonly listeners = new Set<(ev: MessageEvent<unknown>) => void>();
      closed = false;

      constructor(name: string) {
        this.name = name;
        channels.add(this);
      }
      addEventListener(_type: string, fn: (ev: MessageEvent<unknown>) => void) {
        this.listeners.add(fn);
      }
      removeEventListener(_type: string, fn: (ev: MessageEvent<unknown>) => void) {
        this.listeners.delete(fn);
      }
      postMessage(data: unknown) {
        for (const ch of channels) {
          if (ch !== this && !ch.closed && ch.name === this.name) {
            const ev = { data } as MessageEvent<unknown>;
            for (const fn of ch.listeners) {
              fn(ev);
            }
          }
        }
      }
      close() {
        this.closed = true;
        this.listeners.clear();
        channels.delete(this);
      }
    }

    globalThis.BroadcastChannel =
      FakeBroadcastChannel as unknown as typeof BroadcastChannel;

    const tabA = createAuthBroadcastCoordinator("hookflow-auth");
    const tabB = createAuthBroadcastCoordinator("hookflow-auth");

    const receivedA: AuthBroadcastMessage[] = [];
    const receivedB: AuthBroadcastMessage[] = [];
    tabA.subscribe((m) => receivedA.push(m));
    tabB.subscribe((m) => receivedB.push(m));

    tabA.publish({ type: "auth:org_switched", activeOrganizationId: "org-2" });

    expect(receivedA).toHaveLength(0);
    expect(receivedB).toHaveLength(1);
    const msg = receivedB[0];
    expect(msg?.type).toBe("auth:org_switched");
    // Verify no sensitive fields (tokens, cookies, passwords, email) exist on the wire message.
    const serialized = JSON.stringify(msg);
    expect(serialized).not.toMatch(/cookie|token|password|secret|email/i);

    tabB.close();
    tabA.publish({ type: "auth:logout" });
    expect(receivedB).toHaveLength(1);
    tabA.close();
  });
});

describe("QueryClient retry and cache boundaries (OD-16F2-02, OD-16F2-05)", () => {
  it("never retries 401, 403, 4xx, or invalid_response errors", () => {
    const mkErr = (status: number, code: string) =>
      new ApiError({
        kind: "http",
        status,
        code,
        title: "Error",
        detail: "Error",
        type: "about:blank",
        headers: { idempotentReplay: false },
        isProblemDetails: true,
      });

    expect(shouldRetryQuery(0, mkErr(401, "invalid_session"))).toBe(false);
    expect(shouldRetryQuery(0, mkErr(403, "insufficient_scope"))).toBe(false);
    expect(shouldRetryQuery(0, mkErr(429, "rate_limit_exceeded"))).toBe(false);
    expect(shouldRetryQuery(0, mkErr(500, "internal_error"))).toBe(true);
    expect(shouldRetryQuery(1, mkErr(500, "internal_error"))).toBe(false);
  });

  it("clears both query and mutation caches on logout and isolates org caches on switch/password change", async () => {
    const qc = createAppQueryClient();
    qc.setQueryData(authKeys.me, { session_id: "s1" });
    qc.setQueryData(authKeys.sessions, { sessions: [] });
    qc.setQueryData([...orgKeys.scope("org-1"), "endpoints"], [{ id: "ep-1" }]);

    // Seed a mutation entry to verify MutationCache is also cleared.
    const mutation = qc.getMutationCache().build(qc, {
      mutationFn: async () => "ok",
    });
    await mutation.execute(undefined);
    expect(qc.getMutationCache().getAll().length).toBe(1);

    clearOrganizationCaches(qc);
    expect(qc.getQueryData([...orgKeys.scope("org-1"), "endpoints"])).toBeUndefined();
    expect(qc.getQueryData(authKeys.me)).toEqual({ session_id: "s1" });

    qc.setQueryData([...orgKeys.scope("org-2"), "deliveries"], [{ id: "d-1" }]);
    await invalidateAfterPasswordChange(qc);
    expect(qc.getQueryData([...orgKeys.scope("org-2"), "deliveries"])).toBeUndefined();
    expect(qc.getQueryData(authKeys.sessions)).toBeUndefined();

    clearAllSessionCaches(qc);
    expect(qc.getQueryCache().getAll()).toHaveLength(0);
    expect(qc.getMutationCache().getAll()).toHaveLength(0);
  });
});
