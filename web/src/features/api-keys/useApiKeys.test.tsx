// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import { StrictMode, useState } from "react";
import { flushSync } from "react-dom";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import type { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../../app/AppProviders.tsx";
import { useTransientSecret } from "../../components/security/OneTimeSecretDisclosure.tsx";
import {
  CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS,
  useAuth,
} from "../../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../../lib/api/auth.ts";
import type { ApiKey, ApiKeyStatusFilter } from "../../lib/api/apiKeys.ts";
import { createApiClient, isApiError } from "../../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
} from "../../lib/auth/broadcast.ts";
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import { useOrgKeysetPagination } from "../../lib/pagination/useKeysetPagination.ts";
import {
  DEFAULT_API_KEYS_PAGE_SIZE,
  useApiKeyDetailQuery,
  useApiKeysListQuery,
  useCreateApiKeyMutation,
  useRevokeApiKeyMutation,
} from "./useApiKeys.ts";

const ORG_A: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a001",
  organization_name: "Org Alpha",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
  role: "owner",
};

const ORG_B: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a002",
  organization_name: "Org Beta",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b002",
  role: "admin",
};

const USER_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3d001";

function makeSyntheticApiKeyFixture(label: string): string {
  return `synthetic_fixture_${label}_`.padEnd(43, "a").slice(0, 43);
}

const KEY_1: ApiKey = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f001",
  organization_id: ORG_A.organization_id,
  name: "Ingest Key",
  key_prefix: "k1Prefix",
  hash_algorithm: "argon2id",
  scopes: ["events:write"],
  last_used_at: null,
  expires_at: null,
  revoked_at: null,
  created_by_user_id: USER_ID,
  revoked_by_user_id: null,
  created_at: "2026-06-01T10:00:00Z",
};

const KEY_2: ApiKey = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f002",
  organization_id: ORG_A.organization_id,
  name: "Ops Reader",
  key_prefix: "k2Prefix",
  hash_algorithm: "argon2id",
  scopes: ["operations:read"],
  last_used_at: "2026-06-02T11:00:00Z",
  expires_at: "2027-01-01T00:00:00Z",
  revoked_at: null,
  created_by_user_id: USER_ID,
  revoked_by_user_id: null,
  created_at: "2026-06-02T10:00:00Z",
};

const KEY_3: ApiKey = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f003",
  organization_id: ORG_A.organization_id,
  name: "Audit Key",
  key_prefix: "k3Prefix",
  hash_algorithm: "argon2id",
  scopes: ["audit:read"],
  last_used_at: null,
  expires_at: null,
  revoked_at: null,
  created_by_user_id: USER_ID,
  revoked_by_user_id: null,
  created_at: "2026-06-03T10:00:00Z",
};

interface DeferredEntry<T> {
  readonly promise: Promise<T>;
  readonly resolve: (value: T) => void;
  readonly reject: (reason?: unknown) => void;
}

interface DeferredRequestQueue<T> {
  readonly enqueue: () => Promise<T>;
  readonly count: () => number;
  readonly waitForCount: (expected: number) => Promise<void>;
  readonly resolveAt: (index: number, value: T) => void;
}

/**
 * Deterministic per-request deferred queue so tests wait until each HTTP
 * request has explicitly entered `mockFetch` before triggering race conditions.
 */
function createDeferredRequestQueue<T>(): DeferredRequestQueue<T> {
  const entries: DeferredEntry<T>[] = [];
  const waiters: Array<{ expected: number; resolve: () => void }> = [];

  const notifyWaiters = () => {
    for (let i = waiters.length - 1; i >= 0; i -= 1) {
      const waiter = waiters[i];
      if (waiter !== undefined && entries.length >= waiter.expected) {
        waiters.splice(i, 1);
        waiter.resolve();
      }
    }
  };

  return {
    enqueue: () => {
      let resolveFn!: (value: T) => void;
      let rejectFn!: (reason?: unknown) => void;
      const promise = new Promise<T>((resolve, reject) => {
        resolveFn = resolve;
        rejectFn = reject;
      });
      entries.push({ promise, resolve: resolveFn, reject: rejectFn });
      notifyWaiters();
      return promise;
    },
    count: () => entries.length,
    waitForCount: (expected: number) => {
      if (entries.length >= expected) {
        return Promise.resolve();
      }
      return new Promise<void>((resolve) => {
        waiters.push({ expected, resolve });
      });
    },
    resolveAt: (index: number, value: T) => {
      const entry = entries[index];
      if (entry === undefined) {
        throw new Error(`No deferred request recorded at index ${index}`);
      }
      entry.resolve(value);
    },
  };
}

function jsonResp(
  body: unknown,
  status = 200,
  extraHeaders: Record<string, string> = {},
): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      "Content-Type": "application/json",
      "Cache-Control": "no-store",
      ...extraHeaders,
    },
  });
}

function makeMe(
  orgs: readonly UserOrganization[],
  activeOrgId: string,
  sessionId = "0194f474-7f65-7b4d-a9a7-6f59e0d3c001",
): AuthMeResponse {
  return {
    user: {
      id: USER_ID,
      email: "alice@example.test",
      name: "Alice Operator",
      status: "active",
      mfa_enabled: false,
      created_at: "2026-01-01T00:00:00Z",
    },
    session_id: sessionId,
    active_organization_id: activeOrgId,
    organizations: [...orgs],
  };
}

function createFakeBroadcastCoordinator(): AuthBroadcastCoordinator & {
  emit: (message: AuthBroadcastMessage) => void;
} {
  const listeners = new Set<(message: AuthBroadcastMessage) => void>();
  return {
    tabId: "local-tab",
    available: true,
    publish: () => {},
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    close: () => {
      listeners.clear();
    },
    emit: (message) => {
      for (const listener of listeners) {
        listener(message);
      }
    },
  };
}

/**
 * Verifies a raw one-time token never appears in TanStack Query caches,
 * browser storage, or URL — without embedding the token in any assertion string.
 */
function assertRawTokenAbsentFromPersistence(
  queryClient: QueryClient | undefined,
  rawToken: string,
) {
  const querySerialized = JSON.stringify(
    queryClient
      ?.getQueryCache()
      .getAll()
      .map((q) => ({ key: q.queryKey, data: q.state.data })) ?? [],
  );
  const mutationSerialized = JSON.stringify(
    queryClient
      ?.getMutationCache()
      .getAll()
      .map((m) => ({ data: m.state.data, variables: m.state.variables })) ?? [],
  );

  expect(
    querySerialized.includes(rawToken),
    "raw API key must never enter TanStack QueryCache",
  ).toBe(false);
  expect(
    mutationSerialized.includes(rawToken),
    "raw API key must never enter TanStack MutationCache",
  ).toBe(false);
  expect(
    JSON.stringify(window.localStorage).includes(rawToken),
    "raw API key must never enter localStorage",
  ).toBe(false);
  expect(
    JSON.stringify(window.sessionStorage).includes(rawToken),
    "raw API key must never enter sessionStorage",
  ).toBe(false);
  expect(
    window.location.href.includes(rawToken),
    "raw API key must never enter URL",
  ).toBe(false);
}

afterEach(() => {
  cleanup();
  window.localStorage.clear();
  window.sessionStorage.clear();
});

describe("API Keys React Query hooks (Phase 16F-3B Batch 1R)", () => {
  it("separates query keys by org/status, resets cursor on status change, normalizes out-of-range pageSize consistently, and gates list/detail queries during transitions", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const coordinator = createFakeBroadcastCoordinator();
      const requestedListUrls: string[] = [];
      const requestedDetailUrls: string[] = [];

      const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
        const url = String(input);
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id)),
          );
        }
        if (url === `/v1/organizations/${ORG_A.organization_id}/api-keys/${KEY_1.id}`) {
          requestedDetailUrls.push(url);
          return Promise.resolve(jsonResp(KEY_1));
        }
        if (url === `/v1/organizations/${ORG_A.organization_id}/api-keys/${KEY_2.id}`) {
          requestedDetailUrls.push(url);
          return Promise.resolve(jsonResp(KEY_2));
        }
        if (url.startsWith(`/v1/organizations/${ORG_A.organization_id}/api-keys`)) {
          requestedListUrls.push(url);
          if (url.includes("status=all") && !url.includes("cursor=")) {
            return Promise.resolve(
              jsonResp({ api_keys: [KEY_1], next_cursor: "cur_all_p2" }),
            );
          }
          if (url.includes("cursor=cur_all_p2")) {
            return Promise.resolve(jsonResp({ api_keys: [KEY_2] }));
          }
          return Promise.resolve(jsonResp({ api_keys: [] }));
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });

      const client = createApiClient({ fetchImpl: mockFetch });
      let capturedQC: QueryClient | undefined;
      let setStatusExternal!: (s: ApiKeyStatusFilter) => void;
      let setPageSizeExternal!: (n: number | undefined) => void;
      let setDetailIdExternal!: (id: string) => void;
      let goNextExternal!: (cursor: string | undefined) => void;

      function Harness() {
        const [status, setStatus] = useState<ApiKeyStatusFilter>("all");
        const [pageSize, setPageSize] = useState<number | undefined>(
          DEFAULT_API_KEYS_PAGE_SIZE,
        );
        const [detailId, setDetailId] = useState<string>(KEY_1.id);
        setStatusExternal = setStatus;
        setPageSizeExternal = setPageSize;
        setDetailIdExternal = setDetailId;

        const pagination = useOrgKeysetPagination({
          status,
          pageSize,
        });
        goNextExternal = pagination.goToNextPage;

        const listQuery = useApiKeysListQuery(ORG_A.organization_id, {
          status,
          cursor: pagination.cursor,
          pageSize,
        });

        const detailQuery = useApiKeyDetailQuery(
          ORG_A.organization_id,
          detailId,
        );

        return (
          <div>
            <span data-testid="list-count">
              {listQuery.data?.api_keys.length ?? -1}
            </span>
            <span data-testid="detail-name">{detailQuery.data?.name ?? ""}</span>
          </div>
        );
      }

      render(
        <AppProviders
          client={client}
          broadcastCoordinator={coordinator}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <Harness />
        </AppProviders>,
      );

      // Both list and detail queries succeed in a valid context
      await waitFor(() => {
        expect(screen.getByTestId("list-count")).toHaveTextContent("1");
        expect(screen.getByTestId("detail-name")).toHaveTextContent(KEY_1.name);
      });
      expect(requestedListUrls[0]).toBe(
        `/v1/organizations/${ORG_A.organization_id}/api-keys?status=all&page_size=50`,
      );
      expect(requestedDetailUrls).toEqual([
        `/v1/organizations/${ORG_A.organization_id}/api-keys/${KEY_1.id}`,
      ]);

      // Out-of-range page sizes (0, 101, 12.5) normalize to undefined — sharing the exact same cache key and HTTP URL
      await act(async () => {
        setPageSizeExternal(undefined);
      });
      await waitFor(() =>
        expect(
          requestedListUrls.some(
            (u) =>
              u === `/v1/organizations/${ORG_A.organization_id}/api-keys?status=all`,
          ),
        ).toBe(true),
      );
      const countAfterUndefinedPageSize = requestedListUrls.length;
      for (const invalidSize of [0, -5, 101, 12.5]) {
        await act(async () => {
          setPageSizeExternal(invalidSize);
          await Promise.resolve();
        });
      }
      // Fresh data from `pageSize: undefined` is reused — zero redundant fetches or divergent cache keys!
      expect(requestedListUrls.length).toBe(countAfterUndefinedPageSize);
      const allNormalizedListKeys = (
        capturedQC?.getQueryCache().getAll() ?? []
      )
        .map((q) => q.queryKey)
        .filter((k) => k[2] === "api-keys" && k[3] === "list");
      expect(allNormalizedListKeys).toEqual([
        orgKeys.apiKeys(ORG_A.organization_id, { status: "all", pageSize: 50 }),
        orgKeys.apiKeys(ORG_A.organization_id, { status: "all" }),
      ]);

      // Restore pageSize=50, navigate to page 2 under status=all, then switch to status=active
      await act(async () => {
        setPageSizeExternal(50);
      });
      await act(async () => {
        goNextExternal("cur_all_p2");
      });
      await waitFor(() =>
        expect(
          requestedListUrls.some((u) =>
            u.includes("status=all&cursor=cur_all_p2"),
          ),
        ).toBe(true),
      );

      await act(async () => {
        setStatusExternal("active");
      });
      await waitFor(() =>
        expect(
          requestedListUrls.some(
            (u) =>
              u ===
              `/v1/organizations/${ORG_A.organization_id}/api-keys?status=active&page_size=50`,
          ),
        ).toBe(true),
      );
      expect(
        requestedListUrls.some(
          (u) => u.includes("status=active") && u.includes("cursor=cur_all_p2"),
        ),
      ).toBe(false);

      // During a cross-tab org transition, neither list nor detail queries may fire
      const listCallsBeforeTransition = requestedListUrls.length;
      const detailCallsBeforeTransition = requestedDetailUrls.length;
      await act(async () => {
        coordinator.emit({
          type: "auth:org_switch_started",
          sourceTabId: "peer-tab",
          timestamp: Date.now(),
        });
        await Promise.resolve();
      });
      await act(async () => {
        setStatusExternal("revoked");
        setDetailIdExternal(KEY_2.id);
        await Promise.resolve();
      });
      expect(requestedListUrls.length).toBe(listCallsBeforeTransition);
      expect(requestedDetailUrls.length).toBe(detailCallsBeforeTransition);

      // Once transition safety timeout completes in same org, both queries resume cleanly
      await act(async () => {
        await vi.advanceTimersByTimeAsync(
          CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS + 50,
        );
      });
      await waitFor(() => {
        expect(
          requestedListUrls.some(
            (u) =>
              u ===
              `/v1/organizations/${ORG_A.organization_id}/api-keys?status=revoked&page_size=50`,
          ),
        ).toBe(true);
        expect(screen.getByTestId("detail-name")).toHaveTextContent(KEY_2.name);
      });
    } finally {
      vi.useRealTimers();
    }
  });

  it("strips raw api_key from create result, delivers it only via transient callback, scopes invalidation to org A, never auto-retries, and works under StrictMode", async () => {
    const syntheticToken = makeSyntheticApiKeyFixture("basic");
    let postCalls = 0;
    let listOrgACalls = 0;
    let failFirstPost = true;
    let capturedQC: QueryClient | undefined;
    let createMutationRef!: ReturnType<typeof useCreateApiKeyMutation>;
    let revealedCount = 0;
    let revealedMatchesToken = false;
    let createdCount = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id)),
        );
      }
      if (
        url.startsWith(`/v1/organizations/${ORG_A.organization_id}/api-keys`) &&
        method === "GET"
      ) {
        listOrgACalls += 1;
        return Promise.resolve(jsonResp({ api_keys: [KEY_1] }));
      }
      if (
        url === `/v1/organizations/${ORG_A.organization_id}/api-keys` &&
        method === "POST"
      ) {
        postCalls += 1;
        if (failFirstPost) {
          failFirstPost = false;
          return Promise.resolve(
            new Response(
              JSON.stringify({
                type: "about:blank",
                status: 500,
                code: "internal_error",
                title: "Internal Server Error",
                detail: "transient failure",
              }),
              {
                status: 500,
                headers: { "Content-Type": "application/problem+json" },
              },
            ),
          );
        }
        return Promise.resolve(
          jsonResp({ ...KEY_2, api_key: syntheticToken }, 201, {
            Location: `/v1/organizations/${ORG_A.organization_id}/api-keys/${KEY_2.id}`,
          }),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    function Harness() {
      const { secret, revealSecret } = useTransientSecret();
      useApiKeysListQuery(ORG_A.organization_id, {
        status: "all",
        pageSize: DEFAULT_API_KEYS_PAGE_SIZE,
      });
      createMutationRef = useCreateApiKeyMutation(ORG_A.organization_id, {
        onSecretCreated: (token) => {
          revealedCount += 1;
          revealedMatchesToken = token === syntheticToken;
          revealSecret(token);
        },
        onCreated: () => {
          createdCount += 1;
        },
      });
      return (
        <span data-testid="has-transient-secret">
          {secret !== null ? "yes" : "no"}
        </span>
      );
    }

    render(
      <StrictMode>
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <Harness />
        </AppProviders>
      </StrictMode>,
    );

    await waitFor(() => expect(listOrgACalls).toBeGreaterThanOrEqual(1));
    const listCallsBeforeCreate = listOrgACalls;

    const orgBKey = orgKeys.apiKeys(ORG_B.organization_id, {
      status: "all",
      pageSize: 50,
    });
    capturedQC?.setQueryData(orgBKey, { api_keys: [] });
    const orgBStateBefore = capturedQC?.getQueryState(orgBKey);

    // 1. Failing create must NOT auto-retry (non-idempotent POST)
    let firstError: unknown;
    await act(async () => {
      try {
        await createMutationRef.mutateAsync({
          name: "Ops Reader",
          scopes: ["operations:read"],
        });
      } catch (err) {
        firstError = err;
      }
    });
    expect(isApiError(firstError)).toBe(true);
    expect(postCalls).toBe(1);
    expect(revealedCount).toBe(0);
    expect(createdCount).toBe(0);

    // 2. Successful create strips raw api_key and delivers via transient callback
    let returnedMetadata: ApiKey | undefined;
    await act(async () => {
      returnedMetadata = await createMutationRef.mutateAsync({
        name: "Ops Reader",
        scopes: ["operations:read"],
      });
    });

    expect(postCalls).toBe(2);
    expect(returnedMetadata).toEqual(KEY_2);
    expect(
      "api_key" in (returnedMetadata as unknown as Record<string, unknown>),
    ).toBe(false);
    expect(revealedCount).toBe(1);
    expect(revealedMatchesToken).toBe(true);
    expect(createdCount).toBe(1);
    expect(screen.getByTestId("has-transient-secret")).toHaveTextContent("yes");

    assertRawTokenAbsentFromPersistence(capturedQC, syntheticToken);

    expect(
      capturedQC?.getQueryData(
        orgKeys.apiKeyDetail(ORG_A.organization_id, KEY_2.id),
      ),
    ).toEqual(KEY_2);
    await waitFor(() =>
      expect(listOrgACalls).toBeGreaterThan(listCallsBeforeCreate),
    );
    expect(capturedQC?.getQueryState(orgBKey)?.isInvalidated).toBe(false);
    expect(capturedQC?.getQueryState(orgBKey)?.dataUpdatedAt).toBe(
      orgBStateBefore?.dataUpdatedAt,
    );
  });

  it("fails closed before sending POST when transition is active, session/org context is stale, or disclosure is already open, and allows create once cleared (F16F3B1-02)", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const coordinator = createFakeBroadcastCoordinator();
      const postToken = "VaLiDtOkEn_1234567890abcdefghijklmnopqrstuv";
      let postCalls = 0;
      let disclosureOpen = false;
      let targetOrgProp = ORG_A.organization_id;
      let setTargetOrgPropExternal!: (orgId: string) => void;
      let createMutationRef!: ReturnType<typeof useCreateApiKeyMutation>;
      let revealedCount = 0;
      let capturedQC: QueryClient | undefined;

      const mockFetch = vi
        .fn<typeof fetch>()
        .mockImplementation((input, init) => {
          const url = String(input);
          const method = init?.method ?? "GET";
          if (url === "/v1/auth/me") {
            return Promise.resolve(
              jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id)),
            );
          }
          if (url.endsWith("/api-keys") && method === "POST") {
            postCalls += 1;
            return Promise.resolve(
              jsonResp({ ...KEY_1, api_key: postToken }, 201),
            );
          }
          return Promise.resolve(new Response(null, { status: 404 }));
        });

      const client = createApiClient({ fetchImpl: mockFetch });

      function Harness() {
        const [orgProp, setOrgProp] = useState(targetOrgProp);
        setTargetOrgPropExternal = setOrgProp;
        const { status } = useAuth();
        createMutationRef = useCreateApiKeyMutation(orgProp, {
          hasActiveDisclosure: () => disclosureOpen,
          onSecretCreated: () => {
            revealedCount += 1;
          },
        });
        return <span data-testid="auth-status">{status}</span>;
      }

      render(
        <AppProviders
          client={client}
          broadcastCoordinator={coordinator}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <Harness />
        </AppProviders>,
      );

      await waitFor(() =>
        expect(screen.getByTestId("auth-status")).toHaveTextContent(
          "authenticated",
        ),
      );

      // 1. Active disclosure open -> preflight rejects with 0 POST calls
      disclosureOpen = true;
      let disclosureErr: unknown;
      await act(async () => {
        try {
          await createMutationRef.mutateAsync({
            name: "Blocked By Disclosure",
            scopes: ["events:write"],
          });
        } catch (err) {
          disclosureErr = err;
        }
      });
      expect(disclosureErr).toBeInstanceOf(Error);
      expect((disclosureErr as Error).message).toMatch(/disclosure/i);
      expect(postCalls).toBe(0);
      expect(revealedCount).toBe(0);

      // 2. Stale organizationId prop (ORG_B while active org is ORG_A) -> preflight rejects with 0 POST calls
      disclosureOpen = false;
      targetOrgProp = ORG_B.organization_id;
      await act(async () => {
        setTargetOrgPropExternal(ORG_B.organization_id);
      });
      let staleContextErr: unknown;
      await act(async () => {
        try {
          await createMutationRef.mutateAsync({
            name: "Blocked By Stale Org",
            scopes: ["events:write"],
          });
        } catch (err) {
          staleContextErr = err;
        }
      });
      expect(staleContextErr).toBeInstanceOf(Error);
      expect((staleContextErr as Error).message).toMatch(/context/i);
      expect(postCalls).toBe(0);
      expect(revealedCount).toBe(0);

      // Restore valid org prop
      await act(async () => {
        setTargetOrgPropExternal(ORG_A.organization_id);
      });

      // 3. Active cross-tab transition -> preflight rejects with 0 POST calls
      await act(async () => {
        coordinator.emit({
          type: "auth:org_switch_started",
          sourceTabId: "peer-tab",
          timestamp: Date.now(),
        });
        await Promise.resolve();
      });
      let transitionErr: unknown;
      await act(async () => {
        try {
          await createMutationRef.mutateAsync({
            name: "Blocked By Transition",
            scopes: ["events:write"],
          });
        } catch (err) {
          transitionErr = err;
        }
      });
      expect(transitionErr).toBeInstanceOf(Error);
      expect((transitionErr as Error).message).toMatch(/transition/i);
      expect(postCalls).toBe(0);
      expect(revealedCount).toBe(0);

      // 4. Once transition finishes and disclosure is closed, create succeeds normally
      await act(async () => {
        await vi.advanceTimersByTimeAsync(
          CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS + 50,
        );
      });
      await act(async () => {
        const created = await createMutationRef.mutateAsync({
          name: "Allowed After Recovery",
          scopes: ["events:write"],
        });
        expect(created).toEqual(KEY_1);
      });
      expect(postCalls).toBe(1);
      expect(revealedCount).toBe(1);
      assertRawTokenAbsentFromPersistence(capturedQC, postToken);
    } finally {
      vi.useRealTimers();
    }
  });

  it("suppresses secret delivery when in-flight create resolves during cross-tab org_switch_started, after org switch, or after logout using deterministic request queue (F16F3B1-03)", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const coordinator = createFakeBroadcastCoordinator();
      const postQueue = createDeferredRequestQueue<Response>();
      const transitionToken = makeSyntheticApiKeyFixture("transition");
      const recoveryToken = makeSyntheticApiKeyFixture("recovery");
      const staleOrgToken = makeSyntheticApiKeyFixture("stale_org");
      const postLogoutToken = makeSyntheticApiKeyFixture("post_logout");

      let activeOrg = ORG_A.organization_id;
      let capturedQC: QueryClient | undefined;
      let authApi!: ReturnType<typeof useAuth>;
      let createMutationRef!: ReturnType<typeof useCreateApiKeyMutation>;
      let deliveredCount = 0;
      let lastDeliveredMatchedRecovery = false;

      const mockFetch = vi
        .fn<typeof fetch>()
        .mockImplementation((input, init) => {
          const url = String(input);
          const method = init?.method ?? "GET";
          if (url === "/v1/auth/me") {
            return Promise.resolve(
              jsonResp(makeMe([ORG_A, ORG_B], activeOrg, `sess-${activeOrg}`)),
            );
          }
          if (
            url === "/v1/auth/sessions/current/organization" &&
            method === "POST"
          ) {
            activeOrg = ORG_B.organization_id;
            return Promise.resolve(
              jsonResp({
                active_organization_id: ORG_B.organization_id,
                organization: ORG_B,
              }),
            );
          }
          if (url === "/v1/auth/logout" && method === "POST") {
            return Promise.resolve(new Response(null, { status: 204 }));
          }
          if (url.endsWith("/api-keys") && method === "POST") {
            return postQueue.enqueue();
          }
          return Promise.resolve(new Response(null, { status: 404 }));
        });

      const client = createApiClient({ fetchImpl: mockFetch });

      function Harness() {
        authApi = useAuth();
        createMutationRef = useCreateApiKeyMutation(
          authApi.session?.active_organization_id,
          {
            onSecretCreated: (token) => {
              deliveredCount += 1;
              lastDeliveredMatchedRecovery = token === recoveryToken;
            },
          },
        );
        return null;
      }

      render(
        <AppProviders
          client={client}
          broadcastCoordinator={coordinator}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <Harness />
        </AppProviders>,
      );

      await waitFor(() =>
        expect(authApi.session?.active_organization_id).toBe(
          ORG_A.organization_id,
        ),
      );

      // 1. In-flight POST resolves during cross-tab auth:org_switch_started -> secret suppressed
      let req1Promise!: Promise<ApiKey>;
      act(() => {
        req1Promise = createMutationRef.mutateAsync({
          name: "Cross-Tab Race",
          scopes: ["events:write"],
        });
      });
      await postQueue.waitForCount(1);

      await act(async () => {
        coordinator.emit({
          type: "auth:org_switch_started",
          sourceTabId: "peer-tab",
          timestamp: Date.now(),
        });
        await Promise.resolve();
      });

      await act(async () => {
        postQueue.resolveAt(0, jsonResp({ ...KEY_1, api_key: transitionToken }, 201));
        await req1Promise;
      });
      expect(deliveredCount).toBe(0);
      assertRawTokenAbsentFromPersistence(capturedQC, transitionToken);

      // Transition aborts in same org -> next create delivers secret cleanly
      await act(async () => {
        await vi.advanceTimersByTimeAsync(
          CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS + 50,
        );
      });
      let req2Promise!: Promise<ApiKey>;
      act(() => {
        req2Promise = createMutationRef.mutateAsync({
          name: "Post Recovery",
          scopes: ["events:write"],
        });
      });
      await postQueue.waitForCount(2);
      await act(async () => {
        postQueue.resolveAt(1, jsonResp({ ...KEY_2, api_key: recoveryToken }, 201));
        await req2Promise;
      });
      expect(deliveredCount).toBe(1);
      expect(lastDeliveredMatchedRecovery).toBe(true);
      assertRawTokenAbsentFromPersistence(capturedQC, recoveryToken);

      // 2. In-flight POST resolves after org switch -> secret suppressed, org B cache untouched
      let req3Promise!: Promise<ApiKey>;
      act(() => {
        req3Promise = createMutationRef.mutateAsync({
          name: "Stale Org Key",
          scopes: ["events:write"],
        });
      });
      await postQueue.waitForCount(3);
      await act(async () => {
        await authApi.switchOrganization(ORG_B.organization_id);
      });
      await act(async () => {
        postQueue.resolveAt(2, jsonResp({ ...KEY_3, api_key: staleOrgToken }, 201));
        await req3Promise;
      });
      expect(deliveredCount).toBe(1);
      assertRawTokenAbsentFromPersistence(capturedQC, staleOrgToken);
      expect(
        capturedQC?.getQueryData(
          orgKeys.apiKeyDetail(ORG_B.organization_id, KEY_3.id),
        ),
      ).toBeUndefined();

      // 3. In-flight POST resolves after logout -> secret suppressed
      let req4Promise!: Promise<ApiKey>;
      act(() => {
        req4Promise = createMutationRef.mutateAsync({
          name: "Post Logout Key",
          scopes: ["events:write"],
        });
      });
      await postQueue.waitForCount(4);
      await act(async () => {
        await authApi.logout();
      });
      await act(async () => {
        postQueue.resolveAt(3, jsonResp({ ...KEY_3, api_key: postLogoutToken }, 201));
        await req4Promise;
      });
      expect(deliveredCount).toBe(1);
      assertRawTokenAbsentFromPersistence(capturedQC, postLogoutToken);
    } finally {
      vi.useRealTimers();
    }
  });

  it("delivers only the latest invocation secret when concurrent creates settle out of order (F16F3B1-03)", async () => {
    const postQueue = createDeferredRequestQueue<Response>();
    const token1 = makeSyntheticApiKeyFixture("first");
    const token2 = makeSyntheticApiKeyFixture("second");
    const token3 = makeSyntheticApiKeyFixture("third");
    const token4 = makeSyntheticApiKeyFixture("fourth");

    let capturedQC: QueryClient | undefined;
    let authApi!: ReturnType<typeof useAuth>;
    let createMutationRef!: ReturnType<typeof useCreateApiKeyMutation>;
    const deliveredMatches: string[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A], ORG_A.organization_id)),
        );
      }
      if (url.endsWith("/api-keys") && method === "POST") {
        return postQueue.enqueue();
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    function Harness() {
      authApi = useAuth();
      createMutationRef = useCreateApiKeyMutation(ORG_A.organization_id, {
        onSecretCreated: (token) => {
          if (token === token1) deliveredMatches.push("first");
          else if (token === token2) deliveredMatches.push("second");
          else if (token === token3) deliveredMatches.push("third");
          else if (token === token4) deliveredMatches.push("fourth");
          else deliveredMatches.push("unknown");
        },
      });
      return null;
    }

    render(
      <AppProviders
        client={client}
        onQueryClientReady={(qc) => {
          capturedQC = qc;
        }}
      >
        <Harness />
      </AppProviders>,
    );

    await waitFor(() =>
      expect(authApi.session?.active_organization_id).toBe(
        ORG_A.organization_id,
      ),
    );

    // Scenario A: req1 and req2 both start; req2 finishes first, req1 finishes second -> only req2 delivers
    let req1!: Promise<ApiKey>;
    let req2!: Promise<ApiKey>;
    act(() => {
      req1 = createMutationRef.mutateAsync({ name: "K1", scopes: ["events:write"] });
    });
    await postQueue.waitForCount(1);
    act(() => {
      req2 = createMutationRef.mutateAsync({ name: "K2", scopes: ["events:write"] });
    });
    await postQueue.waitForCount(2);

    await act(async () => {
      postQueue.resolveAt(1, jsonResp({ ...KEY_2, api_key: token2 }, 201));
      await req2;
    });
    await act(async () => {
      postQueue.resolveAt(0, jsonResp({ ...KEY_1, api_key: token1 }, 201));
      await req1;
    });
    expect(deliveredMatches).toEqual(["second"]);

    // Scenario B: req3 and req4 both start; req3 finishes while req4 is still pending -> req3 suppressed, req4 delivers
    let req3!: Promise<ApiKey>;
    let req4!: Promise<ApiKey>;
    act(() => {
      req3 = createMutationRef.mutateAsync({ name: "K3", scopes: ["events:write"] });
    });
    await postQueue.waitForCount(3);
    act(() => {
      req4 = createMutationRef.mutateAsync({ name: "K4", scopes: ["events:write"] });
    });
    await postQueue.waitForCount(4);

    await act(async () => {
      postQueue.resolveAt(2, jsonResp({ ...KEY_1, api_key: token3 }, 201));
      await req3;
    });
    expect(deliveredMatches).toEqual(["second"]);

    await act(async () => {
      postQueue.resolveAt(3, jsonResp({ ...KEY_3, api_key: token4 }, 201));
      await req4;
    });
    expect(deliveredMatches).toEqual(["second", "fourth"]);

    for (const token of [token1, token2, token3, token4]) {
      assertRawTokenAbsentFromPersistence(capturedQC, token);
    }
  });

  it("suppresses component callbacks after unmount for in-flight create and revoke while preserving valid active-org QueryCache updates (F16F3B1-01)", async () => {
    const postQueue = createDeferredRequestQueue<Response>();
    const deleteQueue = createDeferredRequestQueue<Response>();
    const unmountedToken = makeSyntheticApiKeyFixture("unmounted");
    let listOrgACalls = 0;
    let capturedQC: QueryClient | undefined;
    let setShowChildExternal!: (visible: boolean) => void;
    let createMutationRef!: ReturnType<typeof useCreateApiKeyMutation>;
    let revokeMutationRef!: ReturnType<typeof useRevokeApiKeyMutation>;
    let secretCallbacks = 0;
    let createdCallbacks = 0;
    let revokedCallbacks = 0;

    const revokedKey1: ApiKey = {
      ...KEY_1,
      revoked_at: "2026-06-05T08:00:00Z",
      revoked_by_user_id: USER_ID,
    };

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A], ORG_A.organization_id)),
        );
      }
      if (
        url.startsWith(`/v1/organizations/${ORG_A.organization_id}/api-keys`) &&
        method === "GET"
      ) {
        listOrgACalls += 1;
        return Promise.resolve(jsonResp({ api_keys: [KEY_1] }));
      }
      if (
        url === `/v1/organizations/${ORG_A.organization_id}/api-keys` &&
        method === "POST"
      ) {
        return postQueue.enqueue();
      }
      if (
        url ===
          `/v1/organizations/${ORG_A.organization_id}/api-keys/${KEY_1.id}` &&
        method === "DELETE"
      ) {
        return deleteQueue.enqueue();
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    function ChildHost() {
      createMutationRef = useCreateApiKeyMutation(ORG_A.organization_id, {
        onSecretCreated: () => {
          secretCallbacks += 1;
        },
        onCreated: () => {
          createdCallbacks += 1;
        },
      });
      revokeMutationRef = useRevokeApiKeyMutation(ORG_A.organization_id, {
        onRevoked: () => {
          revokedCallbacks += 1;
        },
      });
      return <span data-testid="child-mounted">mounted</span>;
    }

    function ParentShell() {
      const [showChild, setShowChild] = useState(true);
      setShowChildExternal = setShowChild;
      useApiKeysListQuery(ORG_A.organization_id, {
        status: "all",
        pageSize: DEFAULT_API_KEYS_PAGE_SIZE,
      });
      return showChild ? <ChildHost /> : <span data-testid="child-gone">gone</span>;
    }

    render(
      <StrictMode>
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <ParentShell />
        </AppProviders>
      </StrictMode>,
    );

    await waitFor(() => expect(listOrgACalls).toBeGreaterThanOrEqual(1));
    expect(screen.getByTestId("child-mounted")).toBeInTheDocument();

    // Start both create and revoke while child is mounted
    let createPromise!: Promise<ApiKey>;
    let revokePromise!: Promise<ApiKey>;
    act(() => {
      createPromise = createMutationRef.mutateAsync({
        name: "In-Flight Create",
        scopes: ["events:write"],
      });
      revokePromise = revokeMutationRef.mutateAsync({ apiKeyId: KEY_1.id });
    });
    await postQueue.waitForCount(1);
    await deleteQueue.waitForCount(1);

    // Unmount child synchronously within the SAME org and SAME session and
    // immediately resolve both in-flight requests before passive effects run
    // (exercises F16F3B1R-01 synchronous useLayoutEffect unmount cleanup).
    const listCallsBeforeResolve = listOrgACalls;
    await act(async () => {
      flushSync(() => {
        setShowChildExternal(false);
      });
      postQueue.resolveAt(0, jsonResp({ ...KEY_2, api_key: unmountedToken }, 201));
      deleteQueue.resolveAt(0, jsonResp(revokedKey1, 200));
      await Promise.all([createPromise, revokePromise]);
    });
    expect(screen.getByTestId("child-gone")).toBeInTheDocument();

    // Component-owned callbacks MUST NOT fire after unmount
    expect(secretCallbacks).toBe(0);
    expect(createdCallbacks).toBe(0);
    expect(revokedCallbacks).toBe(0);
    assertRawTokenAbsentFromPersistence(capturedQC, unmountedToken);

    // Valid active-org QueryCache detail & list invalidations MUST still apply
    expect(
      capturedQC?.getQueryData(
        orgKeys.apiKeyDetail(ORG_A.organization_id, KEY_2.id),
      ),
    ).toEqual(KEY_2);
    expect(
      capturedQC?.getQueryData(
        orgKeys.apiKeyDetail(ORG_A.organization_id, KEY_1.id),
      ),
    ).toEqual(revokedKey1);
    await waitFor(() =>
      expect(listOrgACalls).toBeGreaterThan(listCallsBeforeResolve),
    );
  });

  it("rejects malformed 201 create responses safely without invoking secret callback, exposing payload internals, or writing cache entries (F16F3B1-04, F16F3B1R-02)", async () => {
    const validSecretInMalformedBody =
      "MaLfOrMeDrEsP_1234567890abcdefghijklmnopqrs";
    const payloads: unknown[] = [
      { ...KEY_1 }, // missing api_key
      { ...KEY_1, api_key: "" }, // empty api_key
      { ...KEY_1, api_key: 12345 }, // non-string api_key
      "unexpected-raw-string-body-marker", // non-object JSON payload
      { ...KEY_1, id: "", api_key: validSecretInMalformedBody }, // empty id
      { ...KEY_1, organization_id: "", api_key: validSecretInMalformedBody }, // empty org id
      { ...KEY_1, name: "", api_key: validSecretInMalformedBody }, // empty name
      { ...KEY_1, key_prefix: "", api_key: validSecretInMalformedBody }, // empty key_prefix
      { ...KEY_1, created_at: "", api_key: validSecretInMalformedBody }, // empty created_at
      { ...KEY_1, scopes: "events:write", api_key: validSecretInMalformedBody }, // non-array scopes
      { ...KEY_1, scopes: ["events:write", 42], api_key: validSecretInMalformedBody }, // non-string scope item
      {
        ...KEY_1,
        revoked_at: undefined,
        api_key: validSecretInMalformedBody,
      }, // missing revoked_at (omitted in JSON)
      {
        ...KEY_1,
        expires_at: 1700000000,
        api_key: validSecretInMalformedBody,
      }, // non-string/non-null expires_at
    ];
    let payloadIndex = 0;
    let capturedQC: QueryClient | undefined;
    let authApi!: ReturnType<typeof useAuth>;
    let createMutationRef!: ReturnType<typeof useCreateApiKeyMutation>;
    let secretCallbackCount = 0;
    let createdCallbackCount = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A], ORG_A.organization_id)),
        );
      }
      if (url.endsWith("/api-keys") && method === "POST") {
        const body = payloads[payloadIndex];
        payloadIndex += 1;
        return Promise.resolve(jsonResp(body, 201));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    function Harness() {
      authApi = useAuth();
      createMutationRef = useCreateApiKeyMutation(ORG_A.organization_id, {
        onSecretCreated: () => {
          secretCallbackCount += 1;
        },
        onCreated: () => {
          createdCallbackCount += 1;
        },
      });
      return null;
    }

    render(
      <AppProviders
        client={client}
        onQueryClientReady={(qc) => {
          capturedQC = qc;
        }}
      >
        <Harness />
      </AppProviders>,
    );

    await waitFor(() =>
      expect(authApi.session?.active_organization_id).toBe(
        ORG_A.organization_id,
      ),
    );

    for (let i = 0; i < payloads.length; i += 1) {
      let caught: unknown;
      await act(async () => {
        try {
          await createMutationRef.mutateAsync({
            name: `Malformed ${i}`,
            scopes: ["events:write"],
          });
        } catch (err) {
          caught = err;
        }
      });

      expect(isApiError(caught)).toBe(true);
      if (isApiError(caught)) {
        expect(caught.kind).toBe("invalid_response");
        expect(caught.detail).not.toContain("unexpected-raw-string-body-marker");
        expect(caught.detail).not.toContain("12345");
        expect(
          caught.detail.includes(validSecretInMalformedBody),
          "error detail must never expose raw api_key",
        ).toBe(false);
        expect(
          caught.message.includes(validSecretInMalformedBody),
          "error message must never expose raw api_key",
        ).toBe(false);
      }
    }

    expect(secretCallbackCount).toBe(0);
    expect(createdCallbackCount).toBe(0);
    assertRawTokenAbsentFromPersistence(capturedQC, validSecretInMalformedBody);
    expect(
      capturedQC?.getQueryData(
        orgKeys.apiKeyDetail(ORG_A.organization_id, KEY_1.id),
      ),
    ).toBeUndefined();
  });

  it("updates detail cache and invalidates only the affected org on revoke, and drops stale revokes after org switch", async () => {
    const deleteQueue = createDeferredRequestQueue<Response>();
    let activeOrg = ORG_A.organization_id;
    let listOrgACalls = 0;
    let capturedQC: QueryClient | undefined;
    let authApi!: ReturnType<typeof useAuth>;
    let revokeMutationRef!: ReturnType<typeof useRevokeApiKeyMutation>;
    const revokedCallbacks: string[] = [];

    const revokedKey1: ApiKey = {
      ...KEY_1,
      revoked_at: "2026-06-05T08:00:00Z",
      revoked_by_user_id: USER_ID,
    };

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A, ORG_B], activeOrg, `sess-${activeOrg}`)),
        );
      }
      if (url === "/v1/auth/sessions/current/organization" && method === "POST") {
        activeOrg = ORG_B.organization_id;
        return Promise.resolve(
          jsonResp({
            active_organization_id: ORG_B.organization_id,
            organization: ORG_B,
          }),
        );
      }
      if (
        url.startsWith(`/v1/organizations/${ORG_A.organization_id}/api-keys`) &&
        method === "GET"
      ) {
        listOrgACalls += 1;
        return Promise.resolve(jsonResp({ api_keys: [KEY_1] }));
      }
      if (
        url ===
          `/v1/organizations/${ORG_A.organization_id}/api-keys/${KEY_1.id}` &&
        method === "DELETE"
      ) {
        return deleteQueue.enqueue();
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    function Harness() {
      authApi = useAuth();
      useApiKeysListQuery(ORG_A.organization_id, {
        status: "all",
        pageSize: DEFAULT_API_KEYS_PAGE_SIZE,
      });
      revokeMutationRef = useRevokeApiKeyMutation(
        authApi.session?.active_organization_id,
        {
          onRevoked: (_revoked, apiKeyId) => {
            revokedCallbacks.push(apiKeyId);
          },
        },
      );
      return null;
    }

    render(
      <AppProviders
        client={client}
        onQueryClientReady={(qc) => {
          capturedQC = qc;
        }}
      >
        <Harness />
      </AppProviders>,
    );

    await waitFor(() => expect(listOrgACalls).toBe(1));

    const orgBListKey = orgKeys.apiKeys(ORG_B.organization_id, {
      status: "all",
      pageSize: 50,
    });
    capturedQC?.setQueryData(orgBListKey, { api_keys: [] });

    // 1. Successful revoke updates detail cache with HTTP 200 payload and invalidates org A list only
    let pendingRevoke1!: Promise<ApiKey>;
    act(() => {
      pendingRevoke1 = revokeMutationRef.mutateAsync({ apiKeyId: KEY_1.id });
    });
    await deleteQueue.waitForCount(1);
    await act(async () => {
      deleteQueue.resolveAt(0, jsonResp(revokedKey1, 200));
      await pendingRevoke1;
    });

    expect(revokedCallbacks).toEqual([KEY_1.id]);
    expect(
      capturedQC?.getQueryData(
        orgKeys.apiKeyDetail(ORG_A.organization_id, KEY_1.id),
      ),
    ).toEqual(revokedKey1);
    await waitFor(() => expect(listOrgACalls).toBeGreaterThanOrEqual(2));
    expect(capturedQC?.getQueryState(orgBListKey)?.isInvalidated).toBe(false);

    // 2. Stale revoke resolving after org switch must not fire onRevoked or touch org B cache
    let pendingRevoke2!: Promise<ApiKey>;
    act(() => {
      pendingRevoke2 = revokeMutationRef.mutateAsync({ apiKeyId: KEY_1.id });
    });
    await deleteQueue.waitForCount(2);
    await act(async () => {
      await authApi.switchOrganization(ORG_B.organization_id);
    });
    await act(async () => {
      deleteQueue.resolveAt(1, jsonResp(revokedKey1, 200));
      await pendingRevoke2;
    });
    expect(revokedCallbacks).toEqual([KEY_1.id]);
    expect(
      capturedQC?.getQueryData(
        orgKeys.apiKeyDetail(ORG_B.organization_id, KEY_1.id),
      ),
    ).toBeUndefined();
  });

  it("aligns create and revoke capability matrix with backend role and org-status rules", () => {
    expect(getOrganizationCapabilities("owner", "active")).toMatchObject({
      canReadApiKeys: true,
      canCreateApiKey: true,
      canRevokeApiKey: true,
    });
    expect(getOrganizationCapabilities("admin", "suspended")).toMatchObject({
      canReadApiKeys: true,
      canCreateApiKey: false,
      canRevokeApiKey: true,
    });
    expect(getOrganizationCapabilities("owner", "archived")).toMatchObject({
      canReadApiKeys: true,
      canCreateApiKey: false,
      canRevokeApiKey: false,
    });
    expect(getOrganizationCapabilities("member", "active")).toMatchObject({
      canReadApiKeys: true,
      canCreateApiKey: false,
      canRevokeApiKey: false,
    });
    expect(getOrganizationCapabilities("viewer", "active")).toMatchObject({
      canReadApiKeys: true,
      canCreateApiKey: false,
      canRevokeApiKey: false,
    });
  });
});
