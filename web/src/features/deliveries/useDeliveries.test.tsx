// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import { StrictMode, useState } from "react";
import { flushSync } from "react-dom";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import type { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../../app/AppProviders.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../../lib/api/auth.ts";
import type {
  AttemptListResponse,
  DeliveryDetail,
  DeliveryListResponse,
  DeliveryState,
  DeliverySummary,
  RetryDeliveryMutationResult,
  RetryDeliveryResponse,
} from "../../lib/api/deliveries.ts";
import { createApiClient, isApiError } from "../../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
} from "../../lib/auth/broadcast.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import {
  isUncertainRetryOutcome,
  useDeliveriesListQuery,
  useDeliveriesPagination,
  useDeliveryAttemptsPagination,
  useDeliveryAttemptsQuery,
  useDeliveryDetailQuery,
  useRetryDeliveryMutation,
  type RetryKeyState,
} from "./useDeliveries.ts";

const ORG_A: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a001",
  organization_name: "Org Alpha",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
  role: "member",
};

const ORG_B: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a002",
  organization_name: "Org Beta",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b002",
  role: "admin",
};

const USER_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3d001";
const EVENT_1 = "0194f474-7f65-7b4d-a9a7-6f59e0d3e001";
const ENDPOINT_1 = "0194f474-7f65-7b4d-a9a7-6f59e0d3c001";
const DELIVERY_1_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f001";
const DELIVERY_2_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f002";
const RETRY_GEN_2_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f102";
const RETRY_GEN_3_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f103";

const DELIVERY_FAILED: DeliverySummary = {
  id: DELIVERY_1_ID,
  event_id: EVENT_1,
  endpoint_id: ENDPOINT_1,
  state: "failed",
  attempt_count: 3,
  in_progress: false,
  generation: 1,
  parent_delivery_id: null,
  created_at: "2026-06-01T10:00:00Z",
  next_attempt_at: null,
  last_attempt_at: "2026-06-01T10:05:00Z",
  completed_at: "2026-06-01T10:05:00Z",
  last_response_status: 500,
  diagnostic: "HTTP endpoint returned a retryable status",
};

const DELIVERY_ORG_B: DeliverySummary = {
  ...DELIVERY_FAILED,
  id: DELIVERY_2_ID,
  state: "succeeded",
  last_response_status: 200,
};

const DELIVERY_DETAIL_FAILED: DeliveryDetail = {
  ...DELIVERY_FAILED,
  event_type: "invoice.paid",
  updated_at: "2026-06-01T10:05:01Z",
};

function makeRetryResponse(
  id: string,
  generation: number,
  parentId: string,
): RetryDeliveryResponse {
  return {
    id,
    event_id: EVENT_1,
    endpoint_id: ENDPOINT_1,
    generation,
    parent_delivery_id: parentId,
    state: "pending",
    attempt_count: 0,
    created_at: "2026-06-01T10:10:00Z",
  };
}

interface DeferredEntry<T> {
  readonly promise: Promise<T>;
  readonly resolve: (value: T) => void;
  readonly reject: (reason?: unknown) => void;
}

function createDeferredRequestQueue<T>() {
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
    enqueue: (): Promise<T> => {
      let resolve!: (value: T) => void;
      let reject!: (reason?: unknown) => void;
      const promise = new Promise<T>((res, rej) => {
        resolve = res;
        reject = rej;
      });
      entries.push({ promise, resolve, reject });
      notifyWaiters();
      return promise;
    },
    waitForCount: (expected: number): Promise<void> => {
      if (entries.length >= expected) {
        return Promise.resolve();
      }
      return new Promise<void>((resolve) => {
        waiters.push({ expected, resolve });
      });
    },
    resolveAt: (index: number, value: T): void => {
      const entry = entries[index];
      if (entry === undefined) {
        throw new Error(`No deferred entry at index ${index}`);
      }
      entry.resolve(value);
    },
    rejectAt: (index: number, reason: unknown): void => {
      const entry = entries[index];
      if (entry === undefined) {
        throw new Error(`No deferred entry at index ${index}`);
      }
      entry.reject(reason);
    },
  };
}

function createMockBroadcast() {
  const listeners = new Set<(message: AuthBroadcastMessage) => void>();
  const coordinator: AuthBroadcastCoordinator = {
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
  };
  return {
    coordinator,
    emitRemote: (message: AuthBroadcastMessage) => {
      for (const listener of listeners) {
        listener(message);
      }
    },
  };
}

function makeAuthMe(
  activeOrgId: string,
  orgs: readonly UserOrganization[] = [ORG_A, ORG_B],
): AuthMeResponse {
  return {
    user: {
      id: USER_ID,
      email: "dev@example.com",
      name: "Dev User",
      status: "active",
      mfa_enabled: false,
      created_at: "2026-01-01T00:00:00Z",
    },
    session_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e999",
    active_organization_id: activeOrgId,
    organizations: [...orgs],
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

function problemResp(
  problem: {
    readonly status: number;
    readonly code: string;
    readonly title: string;
    readonly detail: string;
  },
  extraHeaders: Record<string, string> = {},
): Response {
  return new Response(JSON.stringify({ type: "about:blank", ...problem }), {
    status: problem.status,
    headers: {
      "Content-Type": "application/problem+json",
      ...extraHeaders,
    },
  });
}

function orgDeliveriesPath(orgId: string): string {
  return `/v1/organizations/${orgId}/deliveries`;
}

function orgDeliveryPath(orgId: string, deliveryId: string): string {
  return `${orgDeliveriesPath(orgId)}/${deliveryId}`;
}

function orgAttemptsPath(orgId: string, deliveryId: string): string {
  return `${orgDeliveryPath(orgId, deliveryId)}/attempts`;
}

function orgRetryPath(orgId: string, deliveryId: string): string {
  return `${orgDeliveryPath(orgId, deliveryId)}/retry`;
}

function parseMethodAndPath(input: RequestInfo | URL, init?: RequestInit) {
  const urlStr = typeof input === "string" ? input : input.toString();
  const parsed = new URL(urlStr, "http://localhost");
  return {
    method: (init?.method ?? "GET").toUpperCase(),
    pathname: parsed.pathname,
    searchParams: parsed.searchParams,
  };
}

async function runAndCaptureError(
  fn: () => Promise<unknown>,
): Promise<unknown> {
  let caught: unknown = undefined;
  await act(async () => {
    try {
      await fn();
    } catch (error: unknown) {
      caught = error;
    }
  });
  return caught;
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Deliveries hooks — organization isolation, pagination, and gating", () => {
  it("uses organization-scoped delivery URLs, scopes query keys by orgId, and prevents stale-org requests or cross-org cache leakage", async () => {
    let serverActiveOrg = ORG_A.organization_id;
    const requestedDeliveryPaths: string[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (pathname.startsWith("/v1/deliveries")) {
        throw new Error(`Unexpected legacy top-level delivery request: ${pathname}`);
      }
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(serverActiveOrg)));
      }
      if (
        method === "POST" &&
        pathname === "/v1/auth/sessions/current/organization"
      ) {
        serverActiveOrg = ORG_B.organization_id;
        return Promise.resolve(
          jsonResp({
            active_organization_id: ORG_B.organization_id,
            role: ORG_B.role,
          }),
        );
      }
      if (
        method === "GET" &&
        pathname === orgDeliveriesPath(ORG_A.organization_id)
      ) {
        requestedDeliveryPaths.push(pathname);
        return Promise.resolve(
          jsonResp({ deliveries: [DELIVERY_FAILED] } satisfies DeliveryListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === orgDeliveriesPath(ORG_B.organization_id)
      ) {
        requestedDeliveryPaths.push(pathname);
        return Promise.resolve(
          jsonResp({ deliveries: [DELIVERY_ORG_B] } satisfies DeliveryListResponse),
        );
      }
      return Promise.resolve(
        problemResp({
          status: 404,
          code: "not_found",
          title: "Not Found",
          detail: "not found",
        }),
      );
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let capturedQueryClient: QueryClient | undefined;
    let switchOrgFn: ((orgId: string) => Promise<unknown>) | undefined;
    let staleOrgARefetchFn!: () => Promise<unknown>;
    let staleOrgARetryFn!: () => Promise<RetryDeliveryMutationResult>;

    function Harness() {
      const { session, switchOrganization } = useAuth();
      const orgId = session?.active_organization_id;
      switchOrgFn = switchOrganization;
      const list = useDeliveriesListQuery(orgId, { pageSize: 50 });
      const staleOrgAList = useDeliveriesListQuery(ORG_A.organization_id, {
        pageSize: 25,
      });
      staleOrgARefetchFn = () => staleOrgAList.refetch();
      const staleOrgAMutation = useRetryDeliveryMutation(ORG_A.organization_id);
      staleOrgARetryFn = () =>
        staleOrgAMutation.mutateAsync({ delivery: DELIVERY_FAILED });

      return (
        <div>
          <span data-testid="active-org">{orgId ?? "none"}</span>
          <span data-testid="delivery-ids">
            {list.data?.deliveries.map((d) => d.id).join(",") ?? "loading"}
          </span>
          <span data-testid="stale-org-a-fetch-status">
            {staleOrgAList.fetchStatus}
          </span>
        </div>
      );
    }

    render(
      <AppProviders
        client={client}
        onQueryClientReady={(qc) => {
          capturedQueryClient = qc;
        }}
      >
        <Harness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("delivery-ids")).toHaveTextContent(
        DELIVERY_1_ID,
      );
    });

    // Verify Org A cache key explicitly contains ORG_A.organization_id
    const cachedOrgA = capturedQueryClient?.getQueryData<DeliveryListResponse>(
      orgKeys.deliveries(ORG_A.organization_id, { pageSize: 50 }),
    );
    expect(cachedOrgA?.deliveries[0]?.id).toBe(DELIVERY_1_ID);

    // Switch to Org B
    await act(async () => {
      await switchOrgFn?.(ORG_B.organization_id);
    });

    await waitFor(() => {
      expect(screen.getByTestId("active-org")).toHaveTextContent(
        ORG_B.organization_id,
      );
      expect(screen.getByTestId("delivery-ids")).toHaveTextContent(
        DELIVERY_2_ID,
      );
    });

    // Org A's cache entry was purged on org switch and never leaked into Org B
    expect(
      capturedQueryClient?.getQueryData(
        orgKeys.deliveries(ORG_A.organization_id, { pageSize: 50 }),
      ),
    ).toBeUndefined();
    const cachedOrgB = capturedQueryClient?.getQueryData<DeliveryListResponse>(
      orgKeys.deliveries(ORG_B.organization_id, { pageSize: 50 }),
    );
    expect(cachedOrgB?.deliveries[0]?.id).toBe(DELIVERY_2_ID);

    // Stale Org A query stays idle and manual refetch cannot issue an HTTP request for Org A
    expect(screen.getByTestId("stale-org-a-fetch-status")).toHaveTextContent(
      "idle",
    );
    const orgACountBeforeRefetch = requestedDeliveryPaths.filter(
      (p) => p === orgDeliveriesPath(ORG_A.organization_id),
    ).length;
    await act(async () => {
      await staleOrgARefetchFn().catch(() => {});
    });
    expect(
      requestedDeliveryPaths.filter(
        (p) => p === orgDeliveriesPath(ORG_A.organization_id),
      ).length,
    ).toBe(orgACountBeforeRefetch);

    // Stale Org A hook cannot issue a retry POST after switching to Org B
    const countBeforeStaleRetry = mockFetch.mock.calls.length;
    const staleRetryErr = await runAndCaptureError(() => staleOrgARetryFn());
    expect(staleRetryErr).toBeInstanceOf(Error);
    expect((staleRetryErr as Error).message).toMatch(/context has changed/i);
    expect(mockFetch.mock.calls.length).toBe(countBeforeStaleRetry);

    // Confirm org-scoped paths were used for Org A then Org B
    expect(requestedDeliveryPaths).toContain(
      orgDeliveriesPath(ORG_A.organization_id),
    );
    expect(requestedDeliveryPaths).toContain(
      orgDeliveriesPath(ORG_B.organization_id),
    );
  });

  it("gates list, detail, and attempts queries during cross-tab organization transitions", async () => {
    const broadcast = createMockBroadcast();
    let listRequests = 0;
    let detailRequests = 0;
    let attemptRequests = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "GET" &&
        pathname === orgDeliveriesPath(ORG_A.organization_id)
      ) {
        listRequests += 1;
        return Promise.resolve(
          jsonResp({ deliveries: [DELIVERY_FAILED] } satisfies DeliveryListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === orgDeliveryPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        detailRequests += 1;
        return Promise.resolve(jsonResp(DELIVERY_DETAIL_FAILED));
      }
      if (
        method === "GET" &&
        pathname === orgAttemptsPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        attemptRequests += 1;
        return Promise.resolve(
          jsonResp({ attempts: [] } satisfies AttemptListResponse),
        );
      }
      return Promise.resolve(
        problemResp({
          status: 404,
          code: "not_found",
          title: "Not Found",
          detail: "not found",
        }),
      );
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let setShowQueries!: (show: boolean) => void;

    function QueriesHarness() {
      const { status } = useAuth();
      const [show, setShow] = useState(false);
      setShowQueries = setShow;
      const list = useDeliveriesListQuery(ORG_A.organization_id, {}, { enabled: show });
      const detail = useDeliveryDetailQuery(
        ORG_A.organization_id,
        DELIVERY_1_ID,
        { enabled: show },
      );
      const attempts = useDeliveryAttemptsQuery(
        ORG_A.organization_id,
        DELIVERY_1_ID,
        {},
        { enabled: show },
      );
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <span data-testid="statuses">
            {list.fetchStatus}:{detail.fetchStatus}:{attempts.fetchStatus}
          </span>
        </div>
      );
    }

    render(
      <AppProviders client={client} broadcastCoordinator={broadcast.coordinator}>
        <QueriesHarness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");
    });

    // Trigger cross-tab org switch transition before enabling queries
    act(() => {
      broadcast.emitRemote({
        type: "auth:org_switch_started",
        sourceTabId: "remote-tab",
        timestamp: Date.now(),
      });
      setShowQueries(true);
    });

    // Queries stay idle and issue zero HTTP requests while transition is active
    expect(screen.getByTestId("statuses")).toHaveTextContent("idle:idle:idle");
    expect(listRequests).toBe(0);
    expect(detailRequests).toBe(0);
    expect(attemptRequests).toBe(0);

    // Completing transition back to Org A enables all three queries
    act(() => {
      broadcast.emitRemote({
        type: "auth:org_switched",
        sourceTabId: "remote-tab",
        timestamp: Date.now(),
        activeOrganizationId: ORG_A.organization_id,
      });
    });

    await waitFor(() => {
      expect(listRequests).toBe(1);
      expect(detailRequests).toBe(1);
      expect(attemptRequests).toBe(1);
    });
  });

  it("resets list and attempts pagination synchronously when filters or deliveryId change", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      return Promise.resolve(jsonResp({}));
    });
    const client = createApiClient({ fetchImpl: mockFetch });

    let setStateFilter!: (s: DeliveryState | undefined) => void;
    let setEndpointFilter!: (id: string | undefined) => void;
    let setDeliveryId!: (id: string) => void;
    let nextListPage!: (c: string) => void;
    let nextAttemptsPage!: (c: string) => void;

    function PaginationHarness() {
      const [state, setState] = useState<DeliveryState | undefined>(undefined);
      const [endpointId, setEndpoint] = useState<string | undefined>(undefined);
      const [deliveryId, setDel] = useState<string>(DELIVERY_1_ID);

      setStateFilter = setState;
      setEndpointFilter = setEndpoint;
      setDeliveryId = setDel;

      const listPage = useDeliveriesPagination({ state, endpointId });
      const attemptsPage = useDeliveryAttemptsPagination(deliveryId, 20);
      nextListPage = listPage.goToNextPage;
      nextAttemptsPage = attemptsPage.goToNextPage;

      return (
        <div>
          <span data-testid="list-cursor">{listPage.cursor ?? "first"}</span>
          <span data-testid="attempts-cursor">
            {attemptsPage.cursor ?? "first"}
          </span>
        </div>
      );
    }

    render(
      <AppProviders client={client}>
        <PaginationHarness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("list-cursor")).toHaveTextContent("first");
    });

    act(() => {
      nextListPage("cursor_list_2");
      nextAttemptsPage("cursor_att_2");
    });
    expect(screen.getByTestId("list-cursor")).toHaveTextContent(
      "cursor_list_2",
    );
    expect(screen.getByTestId("attempts-cursor")).toHaveTextContent(
      "cursor_att_2",
    );

    // Changing state filter resets list pagination immediately
    act(() => {
      setStateFilter("failed");
    });
    expect(screen.getByTestId("list-cursor")).toHaveTextContent("first");

    act(() => {
      nextListPage("cursor_list_3");
    });
    expect(screen.getByTestId("list-cursor")).toHaveTextContent(
      "cursor_list_3",
    );

    // Changing endpointId filter resets list pagination immediately
    act(() => {
      setEndpointFilter(ENDPOINT_1);
    });
    expect(screen.getByTestId("list-cursor")).toHaveTextContent("first");

    // Changing deliveryId resets attempts pagination immediately
    act(() => {
      setDeliveryId(DELIVERY_2_ID);
    });
    expect(screen.getByTestId("attempts-cursor")).toHaveTextContent("first");
  });
});

describe("useRetryDeliveryMutation — idempotency, guards, and race safety", () => {
  it("retains Idempotency-Key across uncertain failures, surfaces replay, and rotates key for a new logical retry", async () => {
    const sentKeys: string[] = [];
    let retryCallCount = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "POST" &&
        pathname === orgRetryPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        retryCallCount += 1;
        const headers = init?.headers as Headers;
        sentKeys.push(headers.get("Idempotency-Key") ?? "");
        expect(init?.body).toBeUndefined();

        if (retryCallCount === 1) {
          return Promise.reject(new TypeError("Failed to fetch"));
        }
        if (retryCallCount === 2) {
          return Promise.resolve(
            problemResp({
              status: 500,
              code: "internal_error",
              title: "Internal Server Error",
              detail: "internal server error",
            }),
          );
        }
        if (retryCallCount === 3) {
          return Promise.resolve(
            jsonResp(makeRetryResponse(RETRY_GEN_2_ID, 2, DELIVERY_1_ID), 200, {
              Location: orgDeliveryPath(ORG_A.organization_id, RETRY_GEN_2_ID),
              "HookFlow-Idempotent-Replay": "true",
              "X-Request-Id": "req-replay-gen2",
            }),
          );
        }
        return Promise.resolve(
          jsonResp(makeRetryResponse(RETRY_GEN_3_ID, 3, DELIVERY_1_ID), 201, {
            Location: orgDeliveryPath(ORG_A.organization_id, RETRY_GEN_3_ID),
            "X-Request-Id": "req-fresh-gen3",
          }),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    const onRetried = vi.fn<(result: RetryDeliveryMutationResult) => void>();
    let capturedQueryClient: QueryClient | undefined;
    let triggerRetry!: () => Promise<RetryDeliveryMutationResult>;

    function RetryHarness() {
      const { status } = useAuth();
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id, {
        onRetried,
      });
      triggerRetry = () => mutation.mutateAsync({ delivery: DELIVERY_FAILED });
      return <span data-testid="auth-status">{status}</span>;
    }

    render(
      <AppProviders
        client={client}
        onQueryClientReady={(qc) => {
          capturedQueryClient = qc;
        }}
      >
        <RetryHarness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");
    });

    // Seed source detail cache to prove manual retry does NOT mutate it
    capturedQueryClient?.setQueryData(
      orgKeys.deliveryDetail(ORG_A.organization_id, DELIVERY_1_ID),
      DELIVERY_DETAIL_FAILED,
    );

    // 1. Network error (uncertain) -> no automatic retry (exactly 1 POST)
    const err1 = await runAndCaptureError(() => triggerRetry());
    expect(err1).toBeInstanceOf(Error);
    expect(retryCallCount).toBe(1);

    // 2. User retries after network error -> same Idempotency-Key; 500 error (still uncertain)
    const err2 = await runAndCaptureError(() => triggerRetry());
    expect(err2).toBeInstanceOf(Error);
    expect(retryCallCount).toBe(2);
    expect(sentKeys[1]).toBe(sentKeys[0]);
    expect(sentKeys[0]).not.toBe("");

    // 3. User retries again -> same Idempotency-Key; backend returns 200 idempotent replay
    const replayResult = await act(() => triggerRetry());
    expect(retryCallCount).toBe(3);
    expect(sentKeys[2]).toBe(sentKeys[0]);
    expect(replayResult.idempotentReplay).toBe(true);
    expect(replayResult.newDeliveryId).toBe(RETRY_GEN_2_ID);
    expect(replayResult.sourceDeliveryId).toBe(DELIVERY_1_ID);
    expect(replayResult.requestId).toBe("req-replay-gen2");
    expect(onRetried).toHaveBeenCalledTimes(1);

    // Source delivery detail cache remains untouched (immutable failed source)
    expect(
      capturedQueryClient?.getQueryData<DeliveryDetail>(
        orgKeys.deliveryDetail(ORG_A.organization_id, DELIVERY_1_ID),
      )?.state,
    ).toBe("failed");

    // 4. Subsequent genuinely new retry action receives a brand-new Idempotency-Key
    const freshResult = await act(() => triggerRetry());
    expect(retryCallCount).toBe(4);
    expect(sentKeys[3]).not.toBe(sentKeys[0]);
    expect(freshResult.idempotentReplay).toBe(false);
    expect(freshResult.newDeliveryId).toBe(RETRY_GEN_3_ID);
    expect(onRetried).toHaveBeenCalledTimes(2);
  });

  it("rotates Idempotency-Key after a definite 409 conflict rejection", async () => {
    const sentKeys: string[] = [];
    let callNum = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "POST" &&
        pathname === orgRetryPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        callNum += 1;
        const headers = init?.headers as Headers;
        sentKeys.push(headers.get("Idempotency-Key") ?? "");
        if (callNum === 1) {
          return Promise.resolve(
            problemResp({
              status: 409,
              code: "endpoint_ineligible",
              title: "Conflict",
              detail: "the endpoint is deleted, paused or otherwise ineligible",
            }),
          );
        }
        return Promise.resolve(
          jsonResp(makeRetryResponse(RETRY_GEN_2_ID, 2, DELIVERY_1_ID), 201),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let triggerRetry!: () => Promise<RetryDeliveryMutationResult>;

    function Harness() {
      const { status } = useAuth();
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id);
      triggerRetry = () => mutation.mutateAsync({ delivery: DELIVERY_FAILED });
      return <span data-testid="auth-status">{status}</span>;
    }

    render(
      <AppProviders client={client}>
        <Harness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");
    });

    const conflictErr = await runAndCaptureError(() => triggerRetry());
    expect(isApiError(conflictErr)).toBe(true);
    await act(async () => {
      await triggerRetry();
    });

    expect(sentKeys).toHaveLength(2);
    expect(sentKeys[1]).not.toBe(sentKeys[0]);
  });

  it("rejects malformed retry responses without fabricating a new delivery reference", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "POST" &&
        pathname === orgRetryPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        return Promise.resolve(
          jsonResp(
            {
              // Missing id and invalid generation
              event_id: EVENT_1,
              endpoint_id: ENDPOINT_1,
              generation: 1,
            },
            201,
            { Location: orgDeliveryPath(ORG_A.organization_id, RETRY_GEN_2_ID) },
          ),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    const onRetried = vi.fn();
    let triggerRetry!: () => Promise<RetryDeliveryMutationResult>;

    function Harness() {
      const { status } = useAuth();
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id, {
        onRetried,
      });
      triggerRetry = () => mutation.mutateAsync({ delivery: DELIVERY_FAILED });
      return <span data-testid="auth-status">{status}</span>;
    }

    render(
      <AppProviders client={client}>
        <Harness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");
    });

    const caught = await runAndCaptureError(() => triggerRetry());

    expect(isApiError(caught)).toBe(true);
    if (isApiError(caught)) {
      expect(caught.kind).toBe("invalid_response");
    }
    expect(onRetried).not.toHaveBeenCalled();
  });

  it("fails closed before sending POST for ineligible roles, org statuses, delivery states, and active transitions", async () => {
    const broadcast = createMockBroadcast();
    let postCount = 0;

    const viewerOrg: UserOrganization = { ...ORG_A, role: "viewer" };
    const suspendedOrg: UserOrganization = {
      ...ORG_A,
      role: "owner",
      organization_status: "suspended",
    };

    let currentOrgs: readonly UserOrganization[] = [ORG_A];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeAuthMe(ORG_A.organization_id, currentOrgs)),
        );
      }
      if (method === "POST" && pathname.endsWith("/retry")) {
        postCount += 1;
        return Promise.resolve(
          jsonResp(makeRetryResponse(RETRY_GEN_2_ID, 2, DELIVERY_1_ID), 201),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let triggerWith!: (
      delivery: Pick<DeliverySummary, "id" | "state" | "in_progress">,
    ) => Promise<RetryDeliveryMutationResult>;

    function Harness() {
      const { status } = useAuth();
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id);
      triggerWith = (delivery) => mutation.mutateAsync({ delivery });
      return <span data-testid="auth-status">{status}</span>;
    }

    // 1. Ineligible delivery states & in_progress lease in an active org with member role
    const view1 = render(
      <AppProviders client={client} broadcastCoordinator={broadcast.coordinator}>
        <Harness />
      </AppProviders>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");
    });

    for (const ineligible of [
      { id: DELIVERY_1_ID, state: "pending" as const, in_progress: false },
      { id: DELIVERY_1_ID, state: "retrying" as const, in_progress: false },
      { id: DELIVERY_1_ID, state: "succeeded" as const, in_progress: false },
      { id: DELIVERY_1_ID, state: "expired" as const, in_progress: false },
      { id: DELIVERY_1_ID, state: "failed" as const, in_progress: true },
    ]) {
      const err = await runAndCaptureError(() => triggerWith(ineligible));
      expect(err).toBeInstanceOf(Error);
      expect((err as Error).message).toMatch(/Only terminal failed deliveries/i);
    }

    // 2. Active cross-tab org transition fails closed before POST
    act(() => {
      broadcast.emitRemote({
        type: "auth:org_switch_started",
        sourceTabId: "other-tab",
        timestamp: Date.now(),
      });
    });
    const transitionErr = await runAndCaptureError(() =>
      triggerWith(DELIVERY_FAILED),
    );
    expect(transitionErr).toBeInstanceOf(Error);
    expect((transitionErr as Error).message).toMatch(
      /transition is in progress/i,
    );
    view1.unmount();

    // 3. Viewer role fails closed before POST
    currentOrgs = [viewerOrg];
    const view2 = render(
      <AppProviders client={client}>
        <Harness />
      </AppProviders>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");
    });
    const viewerErr = await runAndCaptureError(() =>
      triggerWith(DELIVERY_FAILED),
    );
    expect(viewerErr).toBeInstanceOf(Error);
    expect((viewerErr as Error).message).toMatch(/do not have permission/i);
    view2.unmount();

    // 4. Suspended org fails closed before POST
    currentOrgs = [suspendedOrg];
    render(
      <AppProviders client={client}>
        <Harness />
      </AppProviders>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");
    });
    const suspendedErr = await runAndCaptureError(() =>
      triggerWith(DELIVERY_FAILED),
    );
    expect(suspendedErr).toBeInstanceOf(Error);
    expect((suspendedErr as Error).message).toMatch(/do not have permission/i);

    expect(postCount).toBe(0);
  });

  it("suppresses stale retry completions after org switch and suppresses callbacks after synchronous unmount (StrictMode compatible)", async () => {
    const queue = createDeferredRequestQueue<Response>();
    let serverActiveOrg = ORG_A.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(serverActiveOrg)));
      }
      if (
        method === "POST" &&
        pathname === "/v1/auth/sessions/current/organization"
      ) {
        serverActiveOrg = ORG_B.organization_id;
        return Promise.resolve(
          jsonResp({
            active_organization_id: ORG_B.organization_id,
            role: ORG_B.role,
          }),
        );
      }
      if (
        method === "POST" &&
        pathname === orgRetryPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        return queue.enqueue();
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    const onRetried = vi.fn();
    let capturedQueryClient: QueryClient | undefined;
    let switchOrgFn: ((orgId: string) => Promise<unknown>) | undefined;
    let triggerRetry!: () => void;

    function RetryHarness() {
      const { status, switchOrganization } = useAuth();
      switchOrgFn = switchOrganization;
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id, {
        onRetried,
      });
      triggerRetry = () => {
        mutation.mutate({ delivery: DELIVERY_FAILED });
      };
      return <span data-testid="auth-status">{status}</span>;
    }

    const view = render(
      <StrictMode>
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQueryClient = qc;
          }}
        >
          <RetryHarness />
        </AppProviders>
      </StrictMode>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");
    });

    // Start retry under Org A, then switch to Org B before it resolves
    act(() => {
      triggerRetry();
    });
    await queue.waitForCount(1);

    await act(async () => {
      await switchOrgFn?.(ORG_B.organization_id);
    });

    const invalidateSpy = vi.spyOn(capturedQueryClient!, "invalidateQueries");
    invalidateSpy.mockClear();

    await act(async () => {
      queue.resolveAt(
        0,
        jsonResp(makeRetryResponse(RETRY_GEN_2_ID, 2, DELIVERY_1_ID), 201),
      );
      await Promise.resolve();
    });

    // Stale completion from Org A must NOT invoke callback or invalidate Org B
    expect(onRetried).not.toHaveBeenCalled();
    expect(invalidateSpy).not.toHaveBeenCalled();

    // Unmount test under StrictMode: synchronous unmount prevents onRetried
    view.unmount();

    const unmountQueue = createDeferredRequestQueue<Response>();
    const onRetriedUnmount = vi.fn();
    const mockFetch2 = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const { method, pathname } = parseMethodAndPath(input, init);
        if (method === "GET" && pathname === "/v1/auth/me") {
          return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
        }
        if (
          method === "POST" &&
          pathname === orgRetryPath(ORG_A.organization_id, DELIVERY_1_ID)
        ) {
          return unmountQueue.enqueue();
        }
        return Promise.resolve(jsonResp({}));
      });

    let triggerUnmountRetry!: () => void;
    function UnmountChild() {
      const { status } = useAuth();
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id, {
        onRetried: onRetriedUnmount,
      });
      triggerUnmountRetry = () => {
        mutation.mutate({ delivery: DELIVERY_FAILED });
      };
      return <span data-testid="unmount-auth-status">{status}</span>;
    }

    let setShowChild!: (v: boolean) => void;
    function UnmountParent() {
      const [show, setShow] = useState(true);
      setShowChild = setShow;
      return show ? <UnmountChild /> : null;
    }

    render(
      <StrictMode>
        <AppProviders client={createApiClient({ fetchImpl: mockFetch2 })}>
          <UnmountParent />
        </AppProviders>
      </StrictMode>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("unmount-auth-status")).toHaveTextContent(
        "authenticated",
      );
    });

    act(() => {
      triggerUnmountRetry();
    });
    await unmountQueue.waitForCount(1);

    // Synchronously unmount child and immediately resolve before passive effects
    await act(async () => {
      flushSync(() => {
        setShowChild(false);
      });
      unmountQueue.resolveAt(
        0,
        jsonResp(makeRetryResponse(RETRY_GEN_2_ID, 2, DELIVERY_1_ID), 201),
      );
      await Promise.resolve();
    });

    expect(onRetriedUnmount).not.toHaveBeenCalled();
  });

  it("F16F3C1-01: preserves uncertain Idempotency-Key across route unmount/remount and isolates keys across deliveries", async () => {
    const sentKeysByPath: Array<{ readonly path: string; readonly key: string }> =
      [];
    let d1Calls = 0;

    const DELIVERY_1B: DeliverySummary = {
      ...DELIVERY_FAILED,
      id: DELIVERY_2_ID,
    };

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "POST" &&
        pathname === orgRetryPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        d1Calls += 1;
        const headers = init?.headers as Headers;
        sentKeysByPath.push({
          path: pathname,
          key: headers.get("Idempotency-Key") ?? "",
        });
        if (d1Calls === 1) {
          return Promise.reject(new TypeError("Connection reset"));
        }
        return Promise.resolve(
          jsonResp(makeRetryResponse(RETRY_GEN_2_ID, 2, DELIVERY_1_ID), 200, {
            "HookFlow-Idempotent-Replay": "true",
          }),
        );
      }
      if (
        method === "POST" &&
        pathname === orgRetryPath(ORG_A.organization_id, DELIVERY_2_ID)
      ) {
        const headers = init?.headers as Headers;
        sentKeysByPath.push({
          path: pathname,
          key: headers.get("Idempotency-Key") ?? "",
        });
        return Promise.resolve(
          jsonResp(makeRetryResponse(RETRY_GEN_3_ID, 2, DELIVERY_2_ID), 201),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let setShowRoute!: (v: boolean) => void;
    let retryDeliveryFn!: (
      delivery: Pick<DeliverySummary, "id" | "state" | "in_progress">,
    ) => Promise<RetryDeliveryMutationResult>;
    let keyStateFn!: (deliveryId: string) => RetryKeyState;
    let hasUnresolvedFn!: (deliveryId: string) => boolean;
    let resetKeyFn!: (deliveryId?: string) => boolean;

    function RouteChild() {
      const { status } = useAuth();
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id);
      retryDeliveryFn = (delivery) => mutation.mutateAsync({ delivery });
      keyStateFn = mutation.getRetryKeyState;
      hasUnresolvedFn = mutation.hasUnresolvedRetryKey;
      resetKeyFn = mutation.resetIdempotencyKey;
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <span data-testid="d1-key-state">
            {mutation.getRetryKeyState(DELIVERY_1_ID)}
          </span>
        </div>
      );
    }

    function AppShellHost() {
      const [showRoute, setShow] = useState(true);
      setShowRoute = setShow;
      return showRoute ? <RouteChild /> : <span data-testid="away">away</span>;
    }

    render(
      <StrictMode>
        <AppProviders client={client}>
          <AppShellHost />
        </AppProviders>
      </StrictMode>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      );
    });

    // 1. D1 fails with an uncertain network error
    const err = await runAndCaptureError(() => retryDeliveryFn(DELIVERY_FAILED));
    expect(err).toBeInstanceOf(Error);
    expect(screen.getByTestId("d1-key-state")).toHaveTextContent("uncertain");
    expect(hasUnresolvedFn(DELIVERY_1_ID)).toBe(true);

    // 2. resetIdempotencyKey refuses to discard an unresolved uncertain key
    expect(resetKeyFn(DELIVERY_1_ID)).toBe(false);
    expect(keyStateFn(DELIVERY_1_ID)).toBe("uncertain");

    // 3. Retrying a different delivery (D2) uses its own key and does NOT overwrite D1's key
    const d2Res = await act(() => retryDeliveryFn(DELIVERY_1B));
    expect(d2Res.newDeliveryId).toBe(RETRY_GEN_3_ID);
    expect(keyStateFn(DELIVERY_1_ID)).toBe("uncertain");
    expect(keyStateFn(DELIVERY_2_ID)).toBe("idle");

    // 4. Unmount route component completely, then remount
    act(() => {
      setShowRoute(false);
    });
    expect(screen.getByTestId("away")).toBeInTheDocument();

    act(() => {
      setShowRoute(true);
    });
    expect(screen.getByTestId("d1-key-state")).toHaveTextContent("uncertain");

    // 5. Retrying D1 after remount reuses exact same Idempotency-Key K1
    const replayRes = await act(() => retryDeliveryFn(DELIVERY_FAILED));
    expect(replayRes.idempotentReplay).toBe(true);
    expect(replayRes.newDeliveryId).toBe(RETRY_GEN_2_ID);
    expect(screen.getByTestId("d1-key-state")).toHaveTextContent("idle");

    const d1Sent = sentKeysByPath.filter(
      (entry) =>
        entry.path === orgRetryPath(ORG_A.organization_id, DELIVERY_1_ID),
    );
    const d2Sent = sentKeysByPath.filter(
      (entry) =>
        entry.path === orgRetryPath(ORG_A.organization_id, DELIVERY_2_ID),
    );
    expect(d1Sent).toHaveLength(2);
    expect(d1Sent[1]?.key).toBe(d1Sent[0]?.key);
    expect(d2Sent[0]?.key).not.toBe(d1Sent[0]?.key);
  });

  it("F16F3C1-01: blocks concurrent retries for the same delivery, fails closed at store capacity without evicting uncertain keys, and clears on logout", async () => {
    const queue = createDeferredRequestQueue<Response>();
    const DELIVERY_1B: DeliverySummary = {
      ...DELIVERY_FAILED,
      id: DELIVERY_2_ID,
    };
    let postCount = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (method === "POST" && pathname === "/v1/auth/logout") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      if (method === "POST" && pathname.endsWith("/retry")) {
        postCount += 1;
        return queue.enqueue();
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let retryDeliveryFn!: (
      delivery: Pick<DeliverySummary, "id" | "state" | "in_progress">,
    ) => Promise<RetryDeliveryMutationResult>;
    let resetKeyFn!: (deliveryId?: string) => boolean;
    let keyStateFn!: (deliveryId: string) => RetryKeyState;
    let logoutFn!: () => Promise<unknown>;

    function CapacityHarness() {
      const { status, logout } = useAuth();
      logoutFn = logout;
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id, {
        maxRetainedKeys: 1,
      });
      retryDeliveryFn = (delivery) => mutation.mutateAsync({ delivery });
      resetKeyFn = mutation.resetIdempotencyKey;
      keyStateFn = mutation.getRetryKeyState;
      return <span data-testid="auth-status">{status}</span>;
    }

    render(
      <AppProviders client={client}>
        <CapacityHarness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      );
    });

    // Start first retry for D1 (pending)
    let firstPromise!: Promise<RetryDeliveryMutationResult>;
    act(() => {
      firstPromise = retryDeliveryFn(DELIVERY_FAILED);
    });
    await queue.waitForCount(1);
    expect(keyStateFn(DELIVERY_1_ID)).toBe("pending");

    // Concurrent retry for D1 is blocked before sending a second POST
    const concurrentErr = await runAndCaptureError(() =>
      retryDeliveryFn(DELIVERY_FAILED),
    );
    expect((concurrentErr as Error).message).toMatch(/already in progress/i);
    expect(postCount).toBe(1);

    // resetIdempotencyKey refuses while pending
    expect(resetKeyFn(DELIVERY_1_ID)).toBe(false);

    // Resolve first request with 500 -> transitions to uncertain
    await act(async () => {
      queue.resolveAt(
        0,
        problemResp({
          status: 500,
          code: "internal_error",
          title: "Internal Server Error",
          detail: "internal server error",
        }),
      );
      await firstPromise.catch(() => {});
    });
    expect(keyStateFn(DELIVERY_1_ID)).toBe("uncertain");

    // Capacity is 1: retrying D2 fails closed without evicting D1's uncertain key
    const capErr = await runAndCaptureError(() => retryDeliveryFn(DELIVERY_1B));
    expect((capErr as Error).message).toMatch(/Too many unresolved delivery retries/i);
    expect(postCount).toBe(1);
    expect(keyStateFn(DELIVERY_1_ID)).toBe("uncertain");

    // Logout clears retained keys for the ended session
    await act(async () => {
      await logoutFn();
    });
    expect(keyStateFn(DELIVERY_1_ID)).toBe("idle");
  });

  it("F16F3C1-03: preserves Idempotency-Key across AbortError and HTTP 408 Request Timeout", async () => {
    const sentKeys: string[] = [];
    let attempt = 0;

    const abortErr = new DOMException("The operation was aborted", "AbortError");
    expect(isUncertainRetryOutcome(abortErr)).toBe(true);

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "POST" &&
        pathname === orgRetryPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        attempt += 1;
        const headers = init?.headers as Headers;
        sentKeys.push(headers.get("Idempotency-Key") ?? "");
        if (attempt === 1) {
          return Promise.reject(abortErr);
        }
        if (attempt === 2) {
          return Promise.resolve(
            problemResp({
              status: 408,
              code: "request_timeout",
              title: "Request Timeout",
              detail: "upstream timeout",
            }),
          );
        }
        return Promise.resolve(
          jsonResp(makeRetryResponse(RETRY_GEN_2_ID, 2, DELIVERY_1_ID), 200, {
            "HookFlow-Idempotent-Replay": "true",
          }),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let retryFn!: () => Promise<RetryDeliveryMutationResult>;
    let keyStateFn!: (deliveryId: string) => RetryKeyState;

    function Harness() {
      const { status } = useAuth();
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id);
      retryFn = () => mutation.mutateAsync({ delivery: DELIVERY_FAILED });
      keyStateFn = mutation.getRetryKeyState;
      return <span data-testid="auth-status">{status}</span>;
    }

    render(
      <AppProviders client={client}>
        <Harness />
      </AppProviders>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      );
    });

    // 1. AbortError preserves key
    await runAndCaptureError(() => retryFn());
    expect(keyStateFn(DELIVERY_1_ID)).toBe("uncertain");

    // 2. HTTP 408 preserves the same key
    const err408 = await runAndCaptureError(() => retryFn());
    expect(isApiError(err408)).toBe(true);
    expect(keyStateFn(DELIVERY_1_ID)).toBe("uncertain");

    // 3. Final retry sends the exact same key and succeeds
    const res = await act(() => retryFn());
    expect(res.idempotentReplay).toBe(true);
    expect(sentKeys).toHaveLength(3);
    expect(sentKeys[1]).toBe(sentKeys[0]);
    expect(sentKeys[2]).toBe(sentKeys[0]);
  });

  it("F16F3C1-04 & F16F3C1-02: suppresses retry callbacks/invalidation and rejects query results settling during auth:org_switch_started, and disables refetchOnWindowFocus", async () => {
    const broadcast = createMockBroadcast();
    const retryQueue = createDeferredRequestQueue<Response>();
    const listQueue = createDeferredRequestQueue<Response>();
    let listRequestCount = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "GET" &&
        pathname === orgDeliveriesPath(ORG_A.organization_id)
      ) {
        listRequestCount += 1;
        return listQueue.enqueue();
      }
      if (
        method === "POST" &&
        pathname === orgRetryPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        return retryQueue.enqueue();
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    const onRetried = vi.fn();
    let capturedQueryClient: QueryClient | undefined;
    let triggerRetry!: () => void;

    function TransitionHarness() {
      const { status } = useAuth();
      const list = useDeliveriesListQuery(ORG_A.organization_id);
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id, {
        onRetried,
      });
      triggerRetry = () => {
        mutation.mutate({ delivery: DELIVERY_FAILED });
      };
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <span data-testid="list-count">
            {list.data?.deliveries.length ?? "none"}
          </span>
        </div>
      );
    }

    render(
      <AppProviders
        client={client}
        broadcastCoordinator={broadcast.coordinator}
        onQueryClientReady={(qc) => {
          capturedQueryClient = qc;
        }}
      >
        <TransitionHarness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      );
    });
    await listQueue.waitForCount(1);

    // Start retry while list query is also in flight
    act(() => {
      triggerRetry();
    });
    await retryQueue.waitForCount(1);

    // Remote tab begins org switch BEFORE either request resolves
    act(() => {
      broadcast.emitRemote({
        type: "auth:org_switch_started",
        sourceTabId: "remote-tab",
        timestamp: Date.now(),
      });
    });

    const invalidateSpy = vi.spyOn(capturedQueryClient!, "invalidateQueries");
    invalidateSpy.mockClear();

    // Resolve both the in-flight list query and retry mutation during transition
    await act(async () => {
      listQueue.resolveAt(
        0,
        jsonResp({ deliveries: [DELIVERY_ORG_B] } satisfies DeliveryListResponse),
      );
      retryQueue.resolveAt(
        0,
        jsonResp(makeRetryResponse(RETRY_GEN_2_ID, 2, DELIVERY_1_ID), 201),
      );
      await Promise.resolve();
    });

    // Neither stale/transition-window list data nor retry callbacks/invalidation commit
    expect(screen.getByTestId("list-count")).toHaveTextContent("none");
    expect(
      capturedQueryClient?.getQueryData(orgKeys.deliveries(ORG_A.organization_id, {})),
    ).toBeUndefined();
    expect(onRetried).not.toHaveBeenCalled();
    expect(invalidateSpy).not.toHaveBeenCalled();

    // Window focus event does NOT trigger an automatic deliveries refetch
    const countBeforeFocus = listRequestCount;
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    expect(listRequestCount).toBe(countBeforeFocus);
  });

  it("F16F3C1-05: rejects whitespace-only and padded delivery IDs in queries and retry preflight", async () => {
    let deliveryRequests = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (pathname.includes("/deliveries")) {
        deliveryRequests += 1;
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let retryWith!: (id: string) => Promise<RetryDeliveryMutationResult>;

    function WhitespaceHarness() {
      const { status } = useAuth();
      useDeliveryDetailQuery(ORG_A.organization_id, "   ");
      useDeliveryDetailQuery(ORG_A.organization_id, ` ${DELIVERY_1_ID}`);
      useDeliveryAttemptsQuery(ORG_A.organization_id, `${DELIVERY_1_ID} `);
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id);
      retryWith = (id) =>
        mutation.mutateAsync({
          delivery: { id, state: "failed", in_progress: false },
        });
      return <span data-testid="auth-status">{status}</span>;
    }

    render(
      <AppProviders client={client}>
        <WhitespaceHarness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      );
    });

    for (const badId of ["", "   ", ` ${DELIVERY_1_ID}`, `${DELIVERY_1_ID} `]) {
      const err = await runAndCaptureError(() => retryWith(badId));
      expect(err).toBeInstanceOf(Error);
      expect((err as Error).message).toMatch(/valid delivery ID/i);
    }

    expect(deliveryRequests).toBe(0);
  });

  it("F16F3C1R-01: queryFn self-cancellation without external cancelQueries schedules no retry and avoids spurious error state", async () => {
    const broadcast = createMockBroadcast();
    let listRequests = 0;
    let detailRequests = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "GET" &&
        pathname === orgDeliveriesPath(ORG_A.organization_id)
      ) {
        listRequests += 1;
        return Promise.resolve(
          jsonResp({ deliveries: [DELIVERY_FAILED] } satisfies DeliveryListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === orgDeliveryPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        detailRequests += 1;
        return Promise.resolve(jsonResp(DELIVERY_DETAIL_FAILED));
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let refetchList!: () => Promise<unknown>;
    let refetchDetail!: () => Promise<unknown>;

    function SelfCancelHarness() {
      const { status } = useAuth();
      const list = useDeliveriesListQuery(ORG_A.organization_id);
      const detail = useDeliveryDetailQuery(
        ORG_A.organization_id,
        DELIVERY_1_ID,
        { enabled: false },
      );
      refetchList = () => list.refetch();
      refetchDetail = () => detail.refetch();

      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <span data-testid="list-state">
            {`${list.status}:${list.fetchStatus}:${list.error === null ? "no-err" : "err"}:${list.data?.deliveries[0]?.id ?? "none"}`}
          </span>
          <span data-testid="detail-state">
            {`${detail.status}:${detail.fetchStatus}:${detail.error === null ? "no-err" : "err"}`}
          </span>
        </div>
      );
    }

    render(
      <AppProviders client={client} broadcastCoordinator={broadcast.coordinator}>
        <SelfCancelHarness />
      </AppProviders>,
    );

    // Initial list fetch succeeds and caches DELIVERY_1_ID
    await waitFor(() => {
      expect(screen.getByTestId("list-state")).toHaveTextContent(
        `success:idle:no-err:${DELIVERY_1_ID}`,
      );
    });
    expect(listRequests).toBe(1);
    expect(detailRequests).toBe(0);

    // Enter transition state (after which NO further external cancelQueries runs)
    act(() => {
      broadcast.emitRemote({
        type: "auth:org_switch_started",
        sourceTabId: "remote-tab",
        timestamp: Date.now(),
      });
    });

    // Manually invoke refetch() on both cached list and uncached detail queries:
    // queryFn itself hits cancelStaleDeliveryQuery without any external cancelQueries()
    await act(async () => {
      await refetchList().catch(() => {});
      await refetchDetail().catch(() => {});
    });

    // Neither query enters "error", neither stays "fetching", cached data is preserved,
    // and zero additional HTTP requests or retries occur
    expect(screen.getByTestId("list-state")).toHaveTextContent(
      `success:idle:no-err:${DELIVERY_1_ID}`,
    );
    expect(screen.getByTestId("detail-state")).toHaveTextContent(
      "pending:idle:no-err",
    );
    expect(listRequests).toBe(1);
    expect(detailRequests).toBe(0);
  });

  it("F16F3C1R-02: resetIdempotencyKey with a stale organizationId prop never prunes entries belonging to the active organization", async () => {
    let serverActiveOrg = ORG_A.organization_id;
    const sentOrgBKeys: string[] = [];
    let orgBRetryCalls = 0;

    const DELIVERY_B_FAILED: DeliverySummary = {
      ...DELIVERY_FAILED,
      id: DELIVERY_2_ID,
    };

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(serverActiveOrg)));
      }
      if (
        method === "POST" &&
        pathname === "/v1/auth/sessions/current/organization"
      ) {
        serverActiveOrg = ORG_B.organization_id;
        return Promise.resolve(
          jsonResp({
            active_organization_id: ORG_B.organization_id,
            role: ORG_B.role,
          }),
        );
      }
      if (
        method === "POST" &&
        pathname === orgRetryPath(ORG_B.organization_id, DELIVERY_2_ID)
      ) {
        orgBRetryCalls += 1;
        const headers = init?.headers as Headers;
        sentOrgBKeys.push(headers.get("Idempotency-Key") ?? "");
        if (orgBRetryCalls === 1) {
          return Promise.reject(new TypeError("Network drop in Org B"));
        }
        return Promise.resolve(
          jsonResp(makeRetryResponse(RETRY_GEN_2_ID, 2, DELIVERY_2_ID), 200, {
            "HookFlow-Idempotent-Replay": "true",
          }),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let switchOrgFn!: (orgId: string) => Promise<unknown>;
    let staleOrgAResetFn!: (deliveryId?: string) => boolean;
    let retryOrgBFn!: () => Promise<RetryDeliveryMutationResult>;
    let orgBKeyStateFn!: (deliveryId: string) => RetryKeyState;

    function StalePropHarness() {
      const { status, session, switchOrganization } = useAuth();
      switchOrgFn = switchOrganization;
      const staleOrgAMutation = useRetryDeliveryMutation(ORG_A.organization_id);
      const activeOrgBMutation = useRetryDeliveryMutation(
        session?.active_organization_id,
      );
      staleOrgAResetFn = staleOrgAMutation.resetIdempotencyKey;
      retryOrgBFn = () =>
        activeOrgBMutation.mutateAsync({ delivery: DELIVERY_B_FAILED });
      orgBKeyStateFn = activeOrgBMutation.getRetryKeyState;
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <span data-testid="active-org">
            {session?.active_organization_id ?? "none"}
          </span>
        </div>
      );
    }

    render(
      <AppProviders client={client}>
        <StalePropHarness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      );
    });

    // Switch active org to Org B
    await act(async () => {
      await switchOrgFn(ORG_B.organization_id);
    });
    await waitFor(() => {
      expect(screen.getByTestId("active-org")).toHaveTextContent(
        ORG_B.organization_id,
      );
    });

    // Trigger uncertain failure in Org B -> stores uncertain key K_B under Org B
    await runAndCaptureError(() => retryOrgBFn());
    expect(orgBKeyStateFn(DELIVERY_2_ID)).toBe("uncertain");

    // Stale Org A hook calls resetIdempotencyKey(): must return false and NOT prune Org B's key
    expect(staleOrgAResetFn()).toBe(false);
    expect(staleOrgAResetFn(DELIVERY_2_ID)).toBe(false);
    expect(orgBKeyStateFn(DELIVERY_2_ID)).toBe("uncertain");

    // Retrying in Org B still reuses the exact same K_B
    const res = await act(() => retryOrgBFn());
    expect(res.idempotentReplay).toBe(true);
    expect(sentOrgBKeys).toHaveLength(2);
    expect(sentOrgBKeys[1]).toBe(sentOrgBKeys[0]);
  });

  it("F16F3C1R-03: retains and reuses the same Idempotency-Key when component unmounts while POST is pending and POST rejects with a network error", async () => {
    const queue = createDeferredRequestQueue<Response>();
    const sentKeys: string[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "POST" &&
        pathname === orgRetryPath(ORG_A.organization_id, DELIVERY_1_ID)
      ) {
        const headers = init?.headers as Headers;
        sentKeys.push(headers.get("Idempotency-Key") ?? "");
        if (sentKeys.length === 1) {
          return queue.enqueue();
        }
        return Promise.resolve(
          jsonResp(makeRetryResponse(RETRY_GEN_2_ID, 2, DELIVERY_1_ID), 200, {
            "HookFlow-Idempotent-Replay": "true",
          }),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let setMounted!: (v: boolean) => void;
    let triggerRetry!: () => Promise<RetryDeliveryMutationResult>;
    let hasUnresolvedFn!: (deliveryId: string) => boolean;
    let keyStateFn!: (deliveryId: string) => RetryKeyState;

    function PendingUnmountChild() {
      const { status } = useAuth();
      const mutation = useRetryDeliveryMutation(ORG_A.organization_id);
      triggerRetry = () => mutation.mutateAsync({ delivery: DELIVERY_FAILED });
      hasUnresolvedFn = mutation.hasUnresolvedRetryKey;
      keyStateFn = mutation.getRetryKeyState;
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <span data-testid="pending-key-state">
            {mutation.getRetryKeyState(DELIVERY_1_ID)}
          </span>
        </div>
      );
    }

    function PendingUnmountHost() {
      const [mounted, setM] = useState(true);
      setMounted = setM;
      return mounted ? (
        <PendingUnmountChild />
      ) : (
        <span data-testid="unmounted">unmounted</span>
      );
    }

    render(
      <StrictMode>
        <AppProviders client={client}>
          <PendingUnmountHost />
        </AppProviders>
      </StrictMode>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      );
    });

    // 1. Start retry POST with managed key K
    let firstAttempt!: Promise<RetryDeliveryMutationResult>;
    act(() => {
      firstAttempt = triggerRetry();
    });
    await queue.waitForCount(1);
    expect(sentKeys).toHaveLength(1);
    expect(sentKeys[0]).not.toBe("");
    expect(screen.getByTestId("pending-key-state")).toHaveTextContent("pending");

    // 2. Unmount component while POST is still pending
    act(() => {
      setMounted(false);
    });
    expect(screen.getByTestId("unmounted")).toBeInTheDocument();

    // 3. Reject the in-flight POST with a network error after unmount
    await act(async () => {
      queue.rejectAt(0, new TypeError("Failed to fetch"));
      await firstAttempt.catch(() => {});
    });

    // 4. Remount component in the same QueryClient/session context
    act(() => {
      setMounted(true);
    });
    expect(screen.getByTestId("pending-key-state")).toHaveTextContent(
      "uncertain",
    );
    expect(hasUnresolvedFn(DELIVERY_1_ID)).toBe(true);
    expect(keyStateFn(DELIVERY_1_ID)).toBe("uncertain");

    // 5. Retrying after remount reuses exact same key K in the actual HTTP POST
    const replayResult = await act(() => triggerRetry());
    expect(replayResult.idempotentReplay).toBe(true);
    expect(replayResult.newDeliveryId).toBe(RETRY_GEN_2_ID);
    expect(sentKeys).toHaveLength(2);
    expect(sentKeys[1]).toBe(sentKeys[0]);
    expect(screen.getByTestId("pending-key-state")).toHaveTextContent("idle");
  });

  it("F16F3C1R2-01: late settlement of an already-aborted fetch does not cancel a newer active fetch on the same queryKey", async () => {
    const broadcast = createMockBroadcast();
    const listQueue = createDeferredRequestQueue<Response>();
    const observedSignals: Array<AbortSignal | null | undefined> = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseMethodAndPath(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "GET" &&
        pathname === orgDeliveriesPath(ORG_A.organization_id)
      ) {
        observedSignals.push(init?.signal);
        return listQueue.enqueue();
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let capturedSessionEpoch = -1;

    function LateSettlementHarness() {
      const { status, sessionEpoch } = useAuth();
      capturedSessionEpoch = sessionEpoch;
      const list = useDeliveriesListQuery(ORG_A.organization_id);
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <span data-testid="epoch">{sessionEpoch}</span>
          <span data-testid="list-state">
            {`${list.status}:${list.fetchStatus}:${list.error === null ? "no-err" : "err"}:${list.data?.deliveries[0]?.id ?? "none"}`}
          </span>
        </div>
      );
    }

    render(
      <AppProviders client={client} broadcastCoordinator={broadcast.coordinator}>
        <LateSettlementHarness />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      );
    });

    // 1. Fetch #1 starts under old session epoch for ORG_A's exact deliveries queryKey
    await listQueue.waitForCount(1);
    const initialEpoch = capturedSessionEpoch;
    const signal1 = observedSignals[0];
    expect(signal1).toBeDefined();
    expect(signal1?.aborted).toBe(false);

    // 2 & 3. Externally abort Fetch #1 and advance sessionEpoch while keeping
    // the exact same organization (ORG_A) and queryKey via auth:password_changed
    act(() => {
      broadcast.emitRemote({
        type: "auth:password_changed",
        sourceTabId: "remote-tab",
        timestamp: Date.now(),
      });
    });

    // 4. Wait for epoch rotation to complete and Fetch #2 to start on the same queryKey
    await listQueue.waitForCount(2);
    expect(capturedSessionEpoch).toBeGreaterThan(initialEpoch);
    expect(signal1?.aborted).toBe(true);
    const signal2 = observedSignals[1];
    expect(signal2).toBeDefined();
    expect(signal2?.aborted).toBe(false);

    // 5. Resolve Fetch #1's late HTTP response AFTER Fetch #2 is already active
    await act(async () => {
      listQueue.resolveAt(
        0,
        jsonResp({
          deliveries: [DELIVERY_FAILED],
        } satisfies DeliveryListResponse),
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    // 6. Verify Fetch #1's late settlement did NOT cancel Fetch #2
    expect(signal2?.aborted).toBe(false);
    expect(screen.getByTestId("list-state")).not.toHaveTextContent(
      DELIVERY_1_ID,
    );

    // 7. Resolve Fetch #2 successfully
    await act(async () => {
      listQueue.resolveAt(
        1,
        jsonResp({
          deliveries: [DELIVERY_ORG_B],
        } satisfies DeliveryListResponse),
      );
      await Promise.resolve();
    });

    // 8. Query ends successfully with Fetch #2's data and fetchStatus === "idle"
    await waitFor(() => {
      expect(screen.getByTestId("list-state")).toHaveTextContent(
        `success:idle:no-err:${DELIVERY_2_ID}`,
      );
    });
  });
});
