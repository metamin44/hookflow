// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import { useState } from "react";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import {
  CancelledError,
  useQueryClient,
  type QueryClient,
} from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../../app/AppProviders.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../../lib/api/auth.ts";
import {
  EventValidationError,
  type EventDetail,
  type EventListQueryParams,
  type EventListResponse,
  type EventSummary,
} from "../../lib/api/events.ts";
import { ApiError, createApiClient, isApiError } from "../../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
} from "../../lib/auth/broadcast.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import {
  shouldRetryEventQuery,
  useEventDetailQuery,
  useEventsListQuery,
  useEventsPagination,
} from "./useEvents.ts";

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
const EVENT_A_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e001";
const EVENT_B_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e002";
const ENDPOINT_1_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3c001";
const DELIVERY_A_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f001";

const EVENT_A_SUMMARY: EventSummary = {
  id: EVENT_A_ID,
  type: "order.created",
  received_at: "2026-06-01T12:00:00Z",
  created_at: "2026-06-01T12:00:00Z",
  delivery_summary: {
    total: 1,
    initial_total: 1,
    retry_total: 0,
    pending: 0,
    retrying: 0,
    succeeded: 0,
    failed: 1,
    expired: 0,
  },
};

const EVENT_B_SUMMARY: EventSummary = {
  ...EVENT_A_SUMMARY,
  id: EVENT_B_ID,
  type: "invoice.paid",
};

const EVENT_A_DETAIL: EventDetail = {
  ...EVENT_A_SUMMARY,
  payload: { order_id: "ord_alpha_1" },
  destination_count: 1,
  deliveries: [
    {
      id: DELIVERY_A_ID,
      event_id: EVENT_A_ID,
      endpoint_id: ENDPOINT_1_ID,
      state: "failed",
      attempt_count: 2,
      in_progress: false,
      generation: 1,
      parent_delivery_id: null,
      created_at: "2026-06-01T12:00:01Z",
      next_attempt_at: null,
      last_attempt_at: "2026-06-01T12:01:00Z",
      completed_at: "2026-06-01T12:01:00Z",
      last_response_status: 500,
    },
  ],
};

function makeAuthMe(
  activeOrgId: string | undefined,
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
    ...(activeOrgId !== undefined
      ? { active_organization_id: activeOrgId }
      : {}),
    organizations: [...orgs],
  };
}

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      "Content-Type": "application/json",
      "Cache-Control": "no-store",
    },
  });
}

function problemResp(problem: {
  readonly status: number;
  readonly code: string;
  readonly title: string;
  readonly detail: string;
  readonly field?: string;
}): Response {
  return new Response(
    JSON.stringify({
      type: "about:blank",
      ...problem,
    }),
    {
      status: problem.status,
      headers: {
        "Content-Type": "application/problem+json",
      },
    },
  );
}

function parseReq(input: RequestInfo | URL, init?: RequestInit) {
  const parsed = new URL(String(input), "http://localhost");
  if (
    parsed.pathname === "/v1/events" ||
    parsed.pathname.startsWith("/v1/events/")
  ) {
    throw new Error(`Forbidden legacy top-level events request: ${parsed.pathname}`);
  }
  return {
    method: (init?.method ?? "GET").toUpperCase(),
    pathname: parsed.pathname,
    searchParams: parsed.searchParams,
    signal: init?.signal,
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

function createDeferredQueue<T>() {
  const entries: Array<{
    readonly promise: Promise<T>;
    readonly resolve: (value: T) => void;
    readonly reject: (reason?: unknown) => void;
  }> = [];
  const waiters: Array<{ expected: number; resolve: () => void }> = [];

  const notify = () => {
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
      notify();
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
    resolveAt: (index: number, value: T) => {
      entries[index]?.resolve(value);
    },
  };
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Events React Query hooks (Phase 16F-3D Batch 1)", () => {
  it("uses org-scoped query keys, distinguishes filters, never prefetches detail, disables polling, and supports manual refetch", async () => {
    const requestedPaths: string[] = [];
    let listCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
      requestedPaths.push(`${method} ${pathname}${searchParams.toString() ? `?${searchParams.toString()}` : ""}`);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_A.organization_id}/events`
      ) {
        listCalls += 1;
        const type = searchParams.get("type");
        return Promise.resolve(
          jsonResp({
            events: [
              type === "invoice.paid" ? EVENT_B_SUMMARY : EVENT_A_SUMMARY,
            ],
            next_cursor: `cur_${listCalls}`,
          } satisfies EventListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    let capturedQc!: QueryClient;
    let triggerRefetch!: () => Promise<unknown>;
    let setFilter!: (next: EventListQueryParams) => void;

    function Probe() {
      const qc = useQueryClient();
      capturedQc = qc;
      const [params, setParams] = useState<EventListQueryParams>({
        type: "order.created",
        pageSize: 25,
      });
      setFilter = setParams;
      const list = useEventsListQuery(ORG_A.organization_id, params);
      triggerRefetch = () => list.refetch();
      return (
        <div data-testid="list-state">
          {list.data?.events[0]?.id ?? "loading"}|{list.data?.next_cursor ?? ""}
        </div>
      );
    }

    const setItemSpy = vi.spyOn(Storage.prototype, "setItem");

    render(
      <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
        <Probe />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("list-state")).toHaveTextContent(
        `${EVENT_A_ID}|cur_1`,
      );
    });

    // Query key matches orgKeys.events with deterministic filter params; no polling configured
    const expectedKey1 = orgKeys.events(ORG_A.organization_id, {
      type: "order.created",
      pageSize: 25,
    });
    const query1 = capturedQc.getQueryCache().find({
      queryKey: expectedKey1,
      exact: true,
    });
    expect(query1).toBeDefined();
    expect(query1?.observers[0]?.options.refetchInterval).toBeUndefined();
    expect(query1?.observers[0]?.options.refetchOnWindowFocus).toBe(false);
    expect(query1?.observers[0]?.options.refetchOnReconnect).toBe(false);

    // Zero detail endpoints were prefetched
    expect(
      requestedPaths.some((p) => p.includes(`/events/${EVENT_A_ID}`)),
    ).toBe(false);

    // Changing filter produces a distinct query key & fetch
    act(() => {
      setFilter({ type: "invoice.paid", pageSize: 25 });
    });
    await waitFor(() => {
      expect(screen.getByTestId("list-state")).toHaveTextContent(
        `${EVENT_B_ID}|cur_2`,
      );
    });
    expect(
      capturedQc.getQueryCache().find({
        queryKey: orgKeys.events(ORG_A.organization_id, {
          type: "invoice.paid",
          pageSize: 25,
        }),
        exact: true,
      }),
    ).toBeDefined();

    // Manual refetch executes cleanly
    await act(async () => {
      await triggerRefetch();
    });
    await waitFor(() => {
      expect(screen.getByTestId("list-state")).toHaveTextContent(
        `${EVENT_B_ID}|cur_3`,
      );
    });

    // Invalid filter supplied while valid cached list exists must NOT alias or expose cached data
    const callsBeforeInvalid = listCalls;
    act(() => {
      setFilter({ type: "" });
    });
    await waitFor(() => {
      expect(screen.getByTestId("list-state")).toHaveTextContent("loading|");
    });
    expect(listCalls).toBe(callsBeforeInvalid);

    // Zero browser storage persistence
    expect(setItemSpy).not.toHaveBeenCalled();
  });

  it("disables list and detail queries when org/event IDs, context, or filters are missing or invalid", async () => {
    let eventRequests = 0;
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (pathname.includes("/events")) {
        eventRequests += 1;
      }
      return Promise.resolve(jsonResp({}));
    });

    function GuardProbe() {
      const missingOrgList = useEventsListQuery(undefined);
      const wrongOrgList = useEventsListQuery(ORG_B.organization_id);
      const invalidOrgList = useEventsListQuery("not-a-uuid");
      const invalidFilterList = useEventsListQuery(ORG_A.organization_id, {
        type: "INVALID_UPPER",
      });
      const invalidWindowList = useEventsListQuery(ORG_A.organization_id, {
        receivedFrom: "2026-06-02T00:00:00Z",
        receivedTo: "2026-06-01T00:00:00Z",
      });
      const missingEventDetail = useEventDetailQuery(
        ORG_A.organization_id,
        undefined,
      );
      const invalidEventDetail = useEventDetailQuery(
        ORG_A.organization_id,
        EVENT_A_ID.toUpperCase(),
      );
      const wrongOrgDetail = useEventDetailQuery(
        ORG_B.organization_id,
        EVENT_A_ID,
      );

      return (
        <div data-testid="guard-status">
          {[
            missingOrgList.fetchStatus,
            wrongOrgList.fetchStatus,
            invalidOrgList.fetchStatus,
            invalidFilterList.fetchStatus,
            invalidWindowList.fetchStatus,
            missingEventDetail.fetchStatus,
            invalidEventDetail.fetchStatus,
            wrongOrgDetail.fetchStatus,
          ].join(",")}
        </div>
      );
    }

    render(
      <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
        <GuardProbe />
      </AppProviders>,
    );

    await waitFor(() => {
      expect(mockFetch).toHaveBeenCalledWith(
        "/v1/auth/me",
        expect.anything(),
      );
    });
    expect(screen.getByTestId("guard-status")).toHaveTextContent(
      "idle,idle,idle,idle,idle,idle,idle,idle",
    );
    expect(eventRequests).toBe(0);
  });

  it("isolates Org A and Org B data, prevents late Org A responses from contaminating Org B, and resets pagination on org/filter change", async () => {
    let activeOrg = ORG_A.organization_id;
    const orgADeferred = createDeferredQueue<Response>();

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(activeOrg)));
      }
      if (
        method === "POST" &&
        pathname === "/v1/auth/sessions/current/organization"
      ) {
        activeOrg = ORG_B.organization_id;
        return Promise.resolve(
          jsonResp({
            session_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e888",
            active_organization_id: ORG_B.organization_id,
            role: ORG_B.role,
          }),
        );
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_A.organization_id}/events`
      ) {
        return orgADeferred.enqueue();
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_B.organization_id}/events`
      ) {
        return Promise.resolve(
          jsonResp({ events: [EVENT_B_SUMMARY] } satisfies EventListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    let capturedQc!: QueryClient;
    let switchToOrgB!: () => Promise<unknown>;
    let advanceCursor!: () => void;

    function OrgSwitchProbe() {
      const qc = useQueryClient();
      capturedQc = qc;
      const { session, switchOrganization } = useAuth();
      const orgId = session?.active_organization_id;
      const pagination = useEventsPagination({ type: undefined });
      const list = useEventsListQuery(orgId, {
        cursor: pagination.cursor,
      });
      switchToOrgB = () => switchOrganization(ORG_B.organization_id);
      advanceCursor = () => pagination.goToNextPage("cur_org_a_page_2");
      return (
        <div data-testid="org-events">
          {orgId ?? "none"}|{list.data?.events[0]?.id ?? "empty"}|
          {pagination.cursor ?? "first"}
        </div>
      );
    }

    render(
      <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
        <OrgSwitchProbe />
      </AppProviders>,
    );

    // Wait for Org A's list request to enter fetch
    await orgADeferred.waitForCount(1);
    act(() => {
      advanceCursor();
    });
    expect(screen.getByTestId("org-events")).toHaveTextContent("cur_org_a_page_2");

    // Switch to Org B while Org A request is still in-flight
    await act(async () => {
      await switchToOrgB();
    });

    await waitFor(() => {
      expect(screen.getByTestId("org-events")).toHaveTextContent(
        `${ORG_B.organization_id}|${EVENT_B_ID}|first`,
      );
    });

    // Late resolution of Org A's stale request MUST NOT contaminate Org B or repopulate Org A cache
    await act(async () => {
      orgADeferred.resolveAt(
        0,
        jsonResp({ events: [EVENT_A_SUMMARY] } satisfies EventListResponse),
      );
      await Promise.resolve();
    });

    expect(screen.getByTestId("org-events")).toHaveTextContent(
      `${ORG_B.organization_id}|${EVENT_B_ID}|first`,
    );
    expect(
      capturedQc.getQueryData(orgKeys.events(ORG_A.organization_id, {})),
    ).toBeUndefined();
    expect(
      capturedQc.getQueryData(orgKeys.events(ORG_B.organization_id, {})),
    ).toEqual({ events: [EVENT_B_SUMMARY] });
  });

  it("cancels in-flight event detail query on cross-tab session transition without error state and does not cancel a newer fetch on late abort settlement", async () => {
    const broadcast = createMockBroadcast();
    const detailQueue = createDeferredQueue<Response>();
    const observedSignals: Array<AbortSignal | null | undefined> = [];
    let serverActiveOrg = ORG_A.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(serverActiveOrg)));
      }
      if (
        method === "GET" &&
        pathname ===
          `/v1/organizations/${ORG_A.organization_id}/events/${EVENT_A_ID}`
      ) {
        observedSignals.push(init?.signal);
        return detailQueue.enqueue();
      }
      return Promise.resolve(jsonResp({}));
    });

    let capturedQc!: QueryClient;
    let capturedEpoch = -1;

    function DetailProbe() {
      const qc = useQueryClient();
      capturedQc = qc;
      const { sessionEpoch } = useAuth();
      capturedEpoch = sessionEpoch;
      const detail = useEventDetailQuery(ORG_A.organization_id, EVENT_A_ID);
      return (
        <div data-testid="detail-probe">
          {detail.status}|{detail.fetchStatus}|{detail.data?.id ?? "none"}
        </div>
      );
    }

    render(
      <AppProviders
        client={createApiClient({ fetchImpl: mockFetch })}
        broadcastCoordinator={broadcast.coordinator}
      >
        <DetailProbe />
      </AppProviders>,
    );

    // 1. Wait for Fetch #1 to start under initial session epoch
    await detailQueue.waitForCount(1);
    const initialEpoch = capturedEpoch;
    const signal1 = observedSignals[0];
    expect(signal1?.aborted).toBe(false);

    // 2. Cross-tab session rotation (auth:password_changed) aborts Fetch #1,
    //    advances sessionEpoch, and starts Fetch #2 on the same org/event key
    act(() => {
      broadcast.emitRemote({
        type: "auth:password_changed",
        sourceTabId: "other-tab",
        timestamp: Date.now(),
      });
    });

    await detailQueue.waitForCount(2);
    expect(capturedEpoch).toBeGreaterThan(initialEpoch);
    expect(signal1?.aborted).toBe(true);
    const signal2 = observedSignals[1];
    expect(signal2?.aborted).toBe(false);

    // 3. Late settlement of already-aborted Fetch #1 must NOT cancel active Fetch #2
    await act(async () => {
      detailQueue.resolveAt(0, jsonResp(EVENT_A_DETAIL));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(signal2?.aborted).toBe(false);

    // 4. Fetch #2 completes cleanly
    await act(async () => {
      detailQueue.resolveAt(1, jsonResp(EVENT_A_DETAIL));
      await Promise.resolve();
    });
    await waitFor(() => {
      expect(screen.getByTestId("detail-probe")).toHaveTextContent(
        `success|idle|${EVENT_A_ID}`,
      );
    });

    // 5. Cross-tab auth:org_switch_started puts org into transitioning state,
    //    and confirmed auth:org_switched to Org B clears cached Org A event detail without error state
    act(() => {
      broadcast.emitRemote({
        type: "auth:org_switch_started",
        sourceTabId: "other-tab",
        timestamp: Date.now(),
      });
    });
    serverActiveOrg = ORG_B.organization_id;
    act(() => {
      broadcast.emitRemote({
        type: "auth:org_switched",
        sourceTabId: "other-tab",
        timestamp: Date.now(),
        activeOrganizationId: ORG_B.organization_id,
      });
    });
    await waitFor(() => {
      expect(screen.getByTestId("detail-probe")).toHaveTextContent(
        "pending|idle|none",
      );
    });
    expect(
      capturedQc.getQueryData(
        orgKeys.eventDetail(ORG_A.organization_id, EVENT_A_ID),
      ),
    ).toBeUndefined();
  });

  it("does not retry 401, 403, 400 invalid_cursor, CancelledError, or validation errors, while retrying transient 500 errors once", async () => {
    const unauthorizedErr = new ApiError({
      kind: "http",
      status: 401,
      code: "invalid_session",
      title: "Unauthorized",
      detail: "session expired",
      type: "about:blank",
      headers: { idempotentReplay: false },
      isProblemDetails: true,
    });
    expect(shouldRetryEventQuery(0, unauthorizedErr)).toBe(false);
    expect(
      shouldRetryEventQuery(0, new CancelledError({ revert: true })),
    ).toBe(false);
    expect(
      shouldRetryEventQuery(
        0,
        new EventValidationError("type", "invalid_event_type", "bad"),
      ),
    ).toBe(false);
    let forbiddenCalls = 0;
    let badCursorCalls = 0;
    let transientCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_A.organization_id}/events`
      ) {
        if (searchParams.get("cursor") === "bad_cur") {
          badCursorCalls += 1;
          return Promise.resolve(
            problemResp({
              status: 400,
              code: "invalid_cursor",
              title: "Bad Request",
              detail: "invalid cursor",
              field: "cursor",
            }),
          );
        }
        if (searchParams.get("type") === "forbidden.type") {
          forbiddenCalls += 1;
          return Promise.resolve(
            problemResp({
              status: 403,
              code: "insufficient_scope",
              title: "Forbidden",
              detail: "insufficient scope",
            }),
          );
        }
        if (searchParams.get("type") === "transient.type") {
          transientCalls += 1;
          if (transientCalls === 1) {
            return Promise.resolve(
              problemResp({
                status: 500,
                code: "internal_error",
                title: "Internal Server Error",
                detail: "temporary failure",
              }),
            );
          }
          return Promise.resolve(
            jsonResp({ events: [EVENT_A_SUMMARY] } satisfies EventListResponse),
          );
        }
      }
      return Promise.resolve(jsonResp({}));
    });

    function RetryProbe() {
      const qBadCursor = useEventsListQuery(ORG_A.organization_id, {
        cursor: "bad_cur",
      });
      const qForbidden = useEventsListQuery(ORG_A.organization_id, {
        type: "forbidden.type",
      });
      const qTransient = useEventsListQuery(ORG_A.organization_id, {
        type: "transient.type",
      });
      return (
        <div>
          <span data-testid="bad-cursor">
            {qBadCursor.isError && isApiError(qBadCursor.error)
              ? qBadCursor.error.code
              : qBadCursor.status}
          </span>
          <span data-testid="forbidden">
            {qForbidden.isError && isApiError(qForbidden.error)
              ? qForbidden.error.code
              : qForbidden.status}
          </span>
          <span data-testid="transient">
            {qTransient.data?.events[0]?.id ?? qTransient.status}
          </span>
        </div>
      );
    }

    render(
      <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
        <RetryProbe />
      </AppProviders>,
    );

    await waitFor(
      () => {
        expect(screen.getByTestId("bad-cursor")).toHaveTextContent(
          "invalid_cursor",
        );
        expect(screen.getByTestId("forbidden")).toHaveTextContent(
          "insufficient_scope",
        );
        expect(screen.getByTestId("transient")).toHaveTextContent(EVENT_A_ID);
      },
      { timeout: 5000 },
    );

    expect(badCursorCalls).toBe(1);
    expect(forbiddenCalls).toBe(1);
    expect(transientCalls).toBe(2);
  });
});
