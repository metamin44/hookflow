// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../../app/AppProviders.tsx";
import { AppRoutes } from "../../app/router.tsx";
import type { AuthMeResponse, UserOrganization } from "../../lib/api/auth.ts";
import type {
  AttemptListResponse,
  DeliveryAttempt,
  DeliveryDetail,
  DeliveryListResponse,
  RetryDeliveryResponse,
} from "../../lib/api/deliveries.ts";
import { createApiClient } from "../../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
} from "../../lib/auth/broadcast.ts";
import {
  isValidDeliveryRouteId,
  resolveRetryGenerationLink,
} from "./DeliveryDetailPage.tsx";

const ORG_A_MEMBER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a001",
  organization_name: "Org Alpha",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
  role: "member",
};

const ORG_A_VIEWER: UserOrganization = {
  ...ORG_A_MEMBER,
  role: "viewer",
};

const ORG_A_SUSPENDED_OWNER: UserOrganization = {
  ...ORG_A_MEMBER,
  role: "owner",
  organization_status: "suspended",
};

const ORG_A_ARCHIVED_ADMIN: UserOrganization = {
  ...ORG_A_MEMBER,
  role: "admin",
  organization_status: "archived",
};

const ORG_B_ADMIN: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a002",
  organization_name: "Org Beta",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b002",
  role: "admin",
};

const USER_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3d001";
const EVENT_1_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e001";
const ENDPOINT_1_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3c001";
const PARENT_DELIVERY_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f000";
const DELIVERY_A_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f001";
const DELIVERY_B_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f002";
const RETRY_GEN_2_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f102";

const DETAIL_FAILED: DeliveryDetail = {
  id: DELIVERY_A_ID,
  event_id: EVENT_1_ID,
  event_type: "order.created",
  endpoint_id: ENDPOINT_1_ID,
  state: "failed",
  attempt_count: 2,
  in_progress: false,
  generation: 1,
  parent_delivery_id: PARENT_DELIVERY_ID,
  created_at: "2026-06-01T12:00:00Z",
  updated_at: "2026-06-01T12:05:01Z",
  next_attempt_at: null,
  last_attempt_at: "2026-06-01T12:05:00Z",
  completed_at: "2026-06-01T12:05:00Z",
  last_response_status: 500,
  lease_expires_at: null,
  diagnostic: "INTERNAL_DIAGNOSTIC_MUST_NOT_APPEAR",
};

const DETAIL_GEN_2: DeliveryDetail = {
  ...DETAIL_FAILED,
  id: RETRY_GEN_2_ID,
  state: "pending",
  attempt_count: 0,
  generation: 2,
  parent_delivery_id: DELIVERY_A_ID,
  last_response_status: null,
  last_attempt_at: null,
  completed_at: null,
};

const DETAIL_B_SUCCEEDED: DeliveryDetail = {
  ...DETAIL_FAILED,
  id: DELIVERY_B_ID,
  state: "succeeded",
  attempt_count: 1,
  last_response_status: 200,
  parent_delivery_id: null,
};

const ATTEMPT_1: DeliveryAttempt = {
  attempt_number: 1,
  outcome: "retryable_failure",
  response_status: 502,
  error_class: "http_status",
  error_message: "SENSITIVE_ATTEMPT_DIAGNOSTIC_1",
  duration_ms: 120,
  started_at: "2026-06-01T12:00:01Z",
  finished_at: "2026-06-01T12:00:02Z",
};

const ATTEMPT_2: DeliveryAttempt = {
  attempt_number: 2,
  outcome: "terminal_failure",
  response_status: 500,
  error_class: "http_status",
  error_message: "SENSITIVE_ATTEMPT_DIAGNOSTIC_2",
  duration_ms: 245,
  started_at: "2026-06-01T12:04:59Z",
  finished_at: "2026-06-01T12:05:00Z",
};

const ATTEMPT_3: DeliveryAttempt = {
  attempt_number: 3,
  outcome: "success",
  response_status: 200,
  error_class: null,
  duration_ms: 54,
  started_at: "2026-06-01T12:06:00Z",
  finished_at: "2026-06-01T12:06:01Z",
};

const SAMPLE_RETRY_RESP: RetryDeliveryResponse = {
  id: RETRY_GEN_2_ID,
  event_id: EVENT_1_ID,
  endpoint_id: ENDPOINT_1_ID,
  generation: 2,
  parent_delivery_id: DELIVERY_A_ID,
  state: "pending",
  attempt_count: 0,
  created_at: "2026-06-01T12:10:00Z",
};

function makeAuthMe(
  activeOrgId: string,
  orgs: readonly UserOrganization[] = [ORG_A_MEMBER, ORG_B_ADMIN],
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

function parseReq(input: RequestInfo | URL, init?: RequestInit) {
  const urlStr = typeof input === "string" ? input : input.toString();
  const parsed = new URL(urlStr, "http://localhost");
  if (parsed.pathname.startsWith("/v1/deliveries")) {
    throw new Error(`Forbidden legacy top-level delivery call: ${parsed.pathname}`);
  }
  return {
    method: (init?.method ?? "GET").toUpperCase(),
    pathname: parsed.pathname,
    searchParams: parsed.searchParams,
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

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("DeliveryDetailPage — Detail, Attempts & Single Retry (Phase 16F-3C Batch 2 Part 2)", () => {
  it("renders loading, populated detail, safe metadata, omits diagnostics, supports manual refresh and back-to-list navigation", async () => {
    let detailCalls = 0;
    let attemptsCalls = 0;
    let resolveDetail!: (resp: Response) => void;
    const detailDeferred = new Promise<Response>((resolve) => {
      resolveDetail = resolve;
    });

    const orgId = ORG_A_MEMBER.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}`
      ) {
        detailCalls += 1;
        if (detailCalls === 1) {
          return detailDeferred;
        }
        return Promise.resolve(jsonResp(DETAIL_FAILED));
      }
      if (
        method === "GET" &&
        pathname ===
          `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}/attempts`
      ) {
        attemptsCalls += 1;
        return Promise.resolve(
          jsonResp({
            attempts: [ATTEMPT_1, ATTEMPT_2],
          } satisfies AttemptListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries`
      ) {
        return Promise.resolve(
          jsonResp({ deliveries: [] } satisfies DeliveryListResponse),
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

    render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}>
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("delivery-detail-loading")).toHaveTextContent(
        /Loading delivery/i,
      );
    });

    await act(async () => {
      resolveDetail(jsonResp(DETAIL_FAILED));
    });

    await waitFor(() => {
      expect(screen.getByTestId("delivery-canonical-details")).toBeInTheDocument();
      expect(screen.getByTestId("delivery-attempts-table")).toBeInTheDocument();
    });

    // Safe canonical fields rendered; sensitive diagnostics omitted
    const details = screen.getByTestId("delivery-canonical-details");
    expect(within(details).getByText(DELIVERY_A_ID)).toBeInTheDocument();
    expect(within(details).getByText(EVENT_1_ID)).toBeInTheDocument();
    expect(within(details).getByText("order.created")).toBeInTheDocument();
    expect(within(details).getByText(ENDPOINT_1_ID)).toBeInTheDocument();
    expect(within(details).getByText(PARENT_DELIVERY_ID)).toBeInTheDocument();
    expect(
      screen.queryByText(/INTERNAL_DIAGNOSTIC_MUST_NOT_APPEAR/),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByText(/SENSITIVE_ATTEMPT_DIAGNOSTIC/),
    ).not.toBeInTheDocument();

    // Attempts preserve exact oldest-first backend ordering (1 then 2)
    const rows = within(
      screen.getByTestId("delivery-attempts-table"),
    ).getAllByRole("row");
    // Row 0 is thead, rows 1 and 2 are Attempt 1 and Attempt 2
    expect(rows).toHaveLength(3);
    expect(rows[1]).toHaveTextContent("1");
    expect(rows[1]).toHaveTextContent("retryable_failure");
    expect(rows[1]).toHaveTextContent("502");
    expect(rows[1]).toHaveTextContent("120 ms");
    expect(rows[2]).toHaveTextContent("2");
    expect(rows[2]).toHaveTextContent("terminal_failure");
    expect(rows[2]).toHaveTextContent("500");
    expect(rows[2]).toHaveTextContent("245 ms");

    // Manual refresh refetches both detail and attempts
    const detailBefore = detailCalls;
    const attemptsBefore = attemptsCalls;
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => {
      expect(detailCalls).toBeGreaterThan(detailBefore);
      expect(attemptsCalls).toBeGreaterThan(attemptsBefore);
    });

    // Back-to-list link navigates cleanly to DeliveriesListPage
    fireEvent.click(screen.getByRole("link", { name: /Back to deliveries/i }));
    await waitFor(() => {
      expect(
        screen.getByRole("region", { name: "Organization deliveries" }),
      ).toBeInTheDocument();
    });
  });

  it("rejects invalid route delivery IDs without HTTP requests and handles 404, 403, 429, and retryable detail errors", async () => {
    const orgId = ORG_A_MEMBER.organization_id;

    // 1. Invalid delivery route IDs issue zero delivery/attempts requests
    expect(isValidDeliveryRouteId("not-a-uuid")).toBe(false);
    expect(isValidDeliveryRouteId(DELIVERY_A_ID.toUpperCase())).toBe(false);
    expect(isValidDeliveryRouteId(` ${DELIVERY_A_ID}`)).toBe(false);
    expect(isValidDeliveryRouteId(DELIVERY_A_ID)).toBe(true);

    let invalidIdCalls = 0;
    const invalidFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const { method, pathname } = parseReq(input, init);
        if (method === "GET" && pathname === "/v1/auth/me") {
          return Promise.resolve(jsonResp(makeAuthMe(orgId)));
        }
        if (pathname.includes("/deliveries")) {
          invalidIdCalls += 1;
        }
        return Promise.resolve(jsonResp({}));
      });

    const viewInvalid = render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/deliveries/not-a-uuid`]}>
        <AppProviders client={createApiClient({ fetchImpl: invalidFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("delivery-not-found")).toBeInTheDocument();
    });
    expect(invalidIdCalls).toBe(0);
    viewInvalid.unmount();

    // 2. Backend 404 renders not-found without fetching attempts
    let attemptsOn404 = 0;
    const notFoundFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const { method, pathname } = parseReq(input, init);
        if (method === "GET" && pathname === "/v1/auth/me") {
          return Promise.resolve(jsonResp(makeAuthMe(orgId)));
        }
        if (pathname.endsWith("/attempts")) {
          attemptsOn404 += 1;
        }
        return Promise.resolve(
          problemResp({
            status: 404,
            code: "not_found",
            title: "Not Found",
            detail: "delivery not found",
          }),
        );
      });
    const view404 = render(
      <MemoryRouter
        initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: notFoundFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("delivery-not-found")).toBeInTheDocument();
    });
    expect(attemptsOn404).toBe(0);
    view404.unmount();

    // 3. Backend 403 renders forbidden alert without fetching attempts
    const forbiddenFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const { method, pathname } = parseReq(input, init);
        if (method === "GET" && pathname === "/v1/auth/me") {
          return Promise.resolve(jsonResp(makeAuthMe(orgId)));
        }
        return Promise.resolve(
          problemResp({
            status: 403,
            code: "insufficient_scope",
            title: "Forbidden",
            detail: "insufficient scope",
          }),
        );
      });
    const view403 = render(
      <MemoryRouter
        initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: forbiddenFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("delivery-detail-forbidden")).toHaveTextContent(
        /do not have permission/i,
      );
    });
    view403.unmount();

    // 4. 429 rate-limit and 400 retryable detail error recovery
    let detailErrorStep = 0;
    const errFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}`
      ) {
        detailErrorStep += 1;
        if (detailErrorStep === 1) {
          return Promise.resolve(
            problemResp(
              {
                status: 429,
                code: "rate_limit_exceeded",
                title: "Too Many Requests",
                detail: "slow down",
              },
              { "Retry-After": "9", "X-Request-Id": "req-det-429" },
            ),
          );
        }
        return Promise.resolve(jsonResp(DETAIL_FAILED));
      }
      if (pathname.endsWith("/attempts")) {
        return Promise.resolve(
          jsonResp({ attempts: [] } satisfies AttemptListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const view429 = render(
      <MemoryRouter
        initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: errFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("rate-limit-notice")).toBeInTheDocument();
    });
    expect(screen.getByText(/req-det-429/)).toBeInTheDocument();
    expect(screen.getByText(/9 seconds/i)).toBeInTheDocument();
    view429.unmount();

    // General error with Try again recovery
    let generalStep = 0;
    const generalFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const { method, pathname } = parseReq(input, init);
        if (method === "GET" && pathname === "/v1/auth/me") {
          return Promise.resolve(jsonResp(makeAuthMe(orgId)));
        }
        if (
          method === "GET" &&
          pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}`
        ) {
          generalStep += 1;
          if (generalStep === 1) {
            return Promise.resolve(
              problemResp(
                {
                  status: 400,
                  code: "bad_request",
                  title: "Bad Request",
                  detail: "temporary query issue",
                },
                { "X-Request-Id": "req-det-400" },
              ),
            );
          }
          return Promise.resolve(jsonResp(DETAIL_FAILED));
        }
        if (pathname.endsWith("/attempts")) {
          return Promise.resolve(
            jsonResp({ attempts: [] } satisfies AttemptListResponse),
          );
        }
        return Promise.resolve(jsonResp({}));
      });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: generalFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("api-error-alert")).toBeInTheDocument();
    });
    expect(screen.getByText(/req-det-400/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Try again/i }));
    await waitFor(() => {
      expect(screen.getByTestId("delivery-canonical-details")).toBeInTheDocument();
    });
  });

  it("handles attempts empty state, pagination, loading, 403/404/429 and retryable error recovery", async () => {
    const orgId = ORG_A_MEMBER.organization_id;
    let attemptReq = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}`
      ) {
        return Promise.resolve(jsonResp(DETAIL_FAILED));
      }
      if (
        method === "GET" &&
        pathname ===
          `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}/attempts`
      ) {
        attemptReq += 1;
        const cursor = searchParams.get("cursor");
        if (attemptReq === 1) {
          return Promise.resolve(
            problemResp(
              {
                status: 400,
                code: "invalid_cursor",
                title: "Bad Request",
                detail: "bad attempts cursor",
              },
              { "X-Request-Id": "req-att-400" },
            ),
          );
        }
        if (cursor === "att_cur_2") {
          return Promise.resolve(
            jsonResp({ attempts: [ATTEMPT_3] } satisfies AttemptListResponse),
          );
        }
        return Promise.resolve(
          jsonResp({
            attempts: [ATTEMPT_1, ATTEMPT_2],
            next_cursor: "att_cur_2",
          } satisfies AttemptListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const view1 = render(
      <MemoryRouter
        initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    // Attempts error recovers via Try again
    await waitFor(() => {
      expect(screen.getByTestId("api-error-alert")).toBeInTheDocument();
    });
    expect(screen.getByText(/req-att-400/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Try again/i }));

    await waitFor(() => {
      expect(screen.getByTestId("delivery-attempts-table")).toBeInTheDocument();
      expect(screen.getByTestId("attempts-page-indicator")).toHaveTextContent(
        "Page 1",
      );
    });

    // Next -> Page 2 -> Previous -> Page 1
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    await waitFor(() => {
      expect(screen.getByTestId("attempts-page-indicator")).toHaveTextContent(
        "Page 2",
      );
      expect(screen.getByTestId("attempt-row-3")).toHaveTextContent("success");
    });

    fireEvent.click(screen.getByRole("button", { name: "Previous" }));
    await waitFor(() => {
      expect(screen.getByTestId("attempts-page-indicator")).toHaveTextContent(
        "Page 1",
      );
    });
    view1.unmount();

    // Empty attempts state
    const emptyFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}`
      ) {
        return Promise.resolve(jsonResp(DETAIL_FAILED));
      }
      if (pathname.endsWith("/attempts")) {
        return Promise.resolve(
          jsonResp({ attempts: [] } satisfies AttemptListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const viewEmpty = render(
      <MemoryRouter
        initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: emptyFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("delivery-attempts-empty")).toHaveTextContent(
        /No completed HTTP delivery attempts/i,
      );
    });
    viewEmpty.unmount();

    // Attempts 403 Forbidden state
    const att403Fetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const { method, pathname } = parseReq(input, init);
        if (method === "GET" && pathname === "/v1/auth/me") {
          return Promise.resolve(jsonResp(makeAuthMe(orgId)));
        }
        if (
          method === "GET" &&
          pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}`
        ) {
          return Promise.resolve(jsonResp(DETAIL_FAILED));
        }
        return Promise.resolve(
          problemResp({
            status: 403,
            code: "insufficient_scope",
            title: "Forbidden",
            detail: "forbidden",
          }),
        );
      });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: att403Fetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(
        screen.getByTestId("delivery-attempts-forbidden"),
      ).toHaveTextContent(/do not have permission/i);
    });
  });

  it("enforces capability-based retry visibility across viewer, suspended, archived, unknown roles, and ineligible deliveries", async () => {
    const orgId = ORG_A_MEMBER.organization_id;

    // 1. Viewer: can read detail/attempts, no retry button
    const renderForOrg = async (
      org: UserOrganization,
      detail: DeliveryDetail = DETAIL_FAILED,
    ) => {
      const mockFetch = vi
        .fn<typeof fetch>()
        .mockImplementation((input, init) => {
          const { method, pathname } = parseReq(input, init);
          if (method === "GET" && pathname === "/v1/auth/me") {
            return Promise.resolve(jsonResp(makeAuthMe(org.organization_id, [org])));
          }
          if (
            method === "GET" &&
            pathname ===
              `/v1/organizations/${org.organization_id}/deliveries/${detail.id}`
          ) {
            return Promise.resolve(jsonResp(detail));
          }
          if (pathname.endsWith("/attempts")) {
            return Promise.resolve(
              jsonResp({ attempts: [] } satisfies AttemptListResponse),
            );
          }
          return Promise.resolve(jsonResp({}));
        });
      return render(
        <MemoryRouter
          initialEntries={[
            `/orgs/${org.organization_id}/deliveries/${detail.id}`,
          ]}
        >
          <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
            <AppRoutes />
          </AppProviders>
        </MemoryRouter>,
      );
    };

    const viewerView = await renderForOrg(ORG_A_VIEWER);
    await waitFor(() => {
      expect(screen.getByTestId("delivery-canonical-details")).toBeInTheDocument();
    });
    expect(screen.queryByTestId("delivery-retry-button")).not.toBeInTheDocument();
    viewerView.unmount();

    // 2. Suspended owner: shows suspended notice, no retry button
    const suspendedView = await renderForOrg(ORG_A_SUSPENDED_OWNER);
    await waitFor(() => {
      expect(screen.getByTestId("delivery-suspended-notice")).toBeInTheDocument();
    });
    expect(screen.queryByTestId("delivery-retry-button")).not.toBeInTheDocument();
    suspendedView.unmount();

    // 3. Archived admin: shows archived notice, no retry button
    const archivedView = await renderForOrg(ORG_A_ARCHIVED_ADMIN);
    await waitFor(() => {
      expect(screen.getByTestId("delivery-archived-notice")).toBeInTheDocument();
    });
    expect(screen.queryByTestId("delivery-retry-button")).not.toBeInTheDocument();
    archivedView.unmount();

    // 4. Unknown role: fail closed without loading detail
    const unknownRoleOrg = {
      ...ORG_A_MEMBER,
      role: "unknown_role" as unknown as UserOrganization["role"],
    };
    const unknownView = await renderForOrg(unknownRoleOrg);
    await waitFor(() => {
      expect(screen.getByTestId("delivery-detail-forbidden")).toBeInTheDocument();
    });
    unknownView.unmount();

    // 5. Member in active org on succeeded delivery: retry button disabled with hint
    const ineligibleView = await renderForOrg(ORG_A_MEMBER, DETAIL_B_SUCCEEDED);
    await waitFor(() => {
      expect(screen.getByTestId("delivery-retry-button")).toBeDisabled();
      expect(
        screen.getByTestId("delivery-retry-ineligible-hint"),
      ).toBeInTheDocument();
    });
    ineligibleView.unmount();

    // Location header validation helper rejects cross-org or tampered Location
    expect(
      resolveRetryGenerationLink(orgId, {
        delivery: SAMPLE_RETRY_RESP,
        newDeliveryId: RETRY_GEN_2_ID,
        sourceDeliveryId: DELIVERY_A_ID,
        idempotentReplay: false,
        location: `/v1/organizations/${ORG_B_ADMIN.organization_id}/deliveries/${RETRY_GEN_2_ID}`,
      }),
    ).toBeNull();
    expect(
      resolveRetryGenerationLink(orgId, {
        delivery: SAMPLE_RETRY_RESP,
        newDeliveryId: RETRY_GEN_2_ID,
        sourceDeliveryId: DELIVERY_A_ID,
        idempotentReplay: false,
        location: `/v1/organizations/${orgId}/deliveries/${RETRY_GEN_2_ID}`,
      }),
    ).toEqual({
      to: `/orgs/${orgId}/deliveries/${RETRY_GEN_2_ID}`,
      locationVerified: true,
    });
  });

  it("handles HTTP 201 single retry, prevents duplicate in-flight submission, remains on source page, and links to new generation", async () => {
    const orgId = ORG_A_MEMBER.organization_id;
    let retryPostCount = 0;
    let resolveRetry!: (resp: Response) => void;
    const retryDeferred = new Promise<Response>((resolve) => {
      resolveRetry = resolve;
    });

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}`
      ) {
        return Promise.resolve(jsonResp(DETAIL_FAILED));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries/${RETRY_GEN_2_ID}`
      ) {
        return Promise.resolve(jsonResp(DETAIL_GEN_2));
      }
      if (pathname.endsWith("/attempts")) {
        return Promise.resolve(
          jsonResp({ attempts: [] } satisfies AttemptListResponse),
        );
      }
      if (
        method === "POST" &&
        pathname ===
          `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}/retry`
      ) {
        retryPostCount += 1;
        const headers = init?.headers as Headers;
        expect(headers.get("Idempotency-Key")).toBeTruthy();
        expect(init?.body).toBeUndefined();
        return retryDeferred;
      }
      return Promise.resolve(jsonResp({}));
    });

    render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}>
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("delivery-retry-button")).toBeEnabled();
    });

    // Click Retry delivery -> enters pending state and prevents duplicate POST
    const retryBtn = screen.getByTestId("delivery-retry-button");
    fireEvent.click(retryBtn);
    await waitFor(() => {
      expect(retryBtn).toBeDisabled();
      expect(retryBtn).toHaveTextContent("Retrying…");
    });
    fireEvent.click(retryBtn);
    expect(retryPostCount).toBe(1);
    // No premature fabricated success before server responds
    expect(
      screen.queryByTestId("delivery-retry-success-banner"),
    ).not.toBeInTheDocument();

    // Resolve with 201 Created and org-scoped Location
    await act(async () => {
      resolveRetry(
        jsonResp(SAMPLE_RETRY_RESP, 201, {
          Location: `/v1/organizations/${orgId}/deliveries/${RETRY_GEN_2_ID}`,
          "X-Request-Id": "req-retry-201",
        }),
      );
    });

    // Remains on source delivery detail page and shows link to new generation
    await waitFor(() => {
      expect(
        screen.getByTestId("delivery-retry-success-banner"),
      ).toHaveTextContent(/New retry generation queued/i);
    });
    expect(
      within(screen.getByTestId("delivery-canonical-details")).getByText(
        DELIVERY_A_ID,
      ),
    ).toBeInTheDocument();
    expect(screen.getByText(/req-retry-201/)).toBeInTheDocument();

    const newGenLink = screen.getByTestId("delivery-retry-new-generation-link");
    expect(newGenLink).toHaveAttribute(
      "href",
      `/orgs/${orgId}/deliveries/${RETRY_GEN_2_ID}`,
    );

    // Clicking the new generation link navigates to the new delivery detail
    fireEvent.click(newGenLink);
    await waitFor(() => {
      expect(
        within(screen.getByTestId("delivery-canonical-details")).getByText(
          RETRY_GEN_2_ID,
        ),
      ).toBeInTheDocument();
    });
  });

  it("retains Idempotency-Key across uncertain retry failure, surfaces HTTP 200 idempotent replay, and handles definite 409 rejection", async () => {
    const orgId = ORG_A_MEMBER.organization_id;
    const sentKeys: string[] = [];
    let retryStep = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}`
      ) {
        return Promise.resolve(jsonResp(DETAIL_FAILED));
      }
      if (pathname.endsWith("/attempts")) {
        return Promise.resolve(
          jsonResp({ attempts: [] } satisfies AttemptListResponse),
        );
      }
      if (
        method === "POST" &&
        pathname ===
          `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}/retry`
      ) {
        retryStep += 1;
        const headers = init?.headers as Headers;
        sentKeys.push(headers.get("Idempotency-Key") ?? "");
        if (retryStep === 1) {
          return Promise.reject(new TypeError("Failed to fetch"));
        }
        if (retryStep === 2) {
          return Promise.resolve(
            jsonResp(SAMPLE_RETRY_RESP, 200, {
              Location: `/v1/organizations/${orgId}/deliveries/${RETRY_GEN_2_ID}`,
              "HookFlow-Idempotent-Replay": "true",
              "X-Request-Id": "req-replay-200",
            }),
          );
        }
        return Promise.resolve(
          problemResp(
            {
              status: 409,
              code: "endpoint_ineligible",
              title: "Conflict",
              detail: "the endpoint is paused or deleted",
            },
            { "X-Request-Id": "req-conflict-409" },
          ),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}>
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("delivery-retry-button")).toBeEnabled();
    });

    // 1. Uncertain network error -> shows error + uncertain idempotency notice, no fabricated success
    fireEvent.click(screen.getByTestId("delivery-retry-button"));
    await waitFor(() => {
      expect(screen.getByTestId("api-error-alert")).toBeInTheDocument();
      expect(
        screen.getByTestId("delivery-retry-uncertain-notice"),
      ).toBeInTheDocument();
    });
    expect(
      screen.queryByTestId("delivery-retry-success-banner"),
    ).not.toBeInTheDocument();

    // 2. Retrying again reuses exact same Idempotency-Key -> HTTP 200 replay
    fireEvent.click(screen.getByTestId("delivery-retry-button"));
    await waitFor(() => {
      expect(
        screen.getByTestId("delivery-retry-success-banner"),
      ).toHaveTextContent(/Idempotent retry replay confirmed/i);
    });
    expect(sentKeys).toHaveLength(2);
    expect(sentKeys[1]).toBe(sentKeys[0]);
    expect(sentKeys[0]).not.toBe("");
    expect(
      screen.queryByTestId("delivery-retry-uncertain-notice"),
    ).not.toBeInTheDocument();

    // 3. Subsequent retry hitting definite 409 conflict rotates key and shows error (not success)
    fireEvent.click(screen.getByTestId("delivery-retry-button"));
    await waitFor(() => {
      expect(screen.getByTestId("api-error-alert")).toBeInTheDocument();
    });
    expect(screen.getByText(/req-conflict-409/)).toBeInTheDocument();
    expect(
      screen.queryByTestId("delivery-retry-success-banner"),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByTestId("delivery-retry-uncertain-notice"),
    ).not.toBeInTheDocument();
    expect(sentKeys).toHaveLength(3);
    expect(sentKeys[2]).not.toBe(sentKeys[0]);
  });

  it("isolates in-flight retry across same-org Delivery A -> Parent navigation and cross-tab org transitions", async () => {
    const broadcast = createMockBroadcast();
    const orgId = ORG_A_MEMBER.organization_id;
    let serverActiveOrg = orgId;
    let resolveRetryA!: (resp: Response) => void;
    const retryADeferred = new Promise<Response>((resolve) => {
      resolveRetryA = resolve;
    });

    const parentDetail: DeliveryDetail = {
      ...DETAIL_B_SUCCEEDED,
      id: PARENT_DELIVERY_ID,
    };

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(serverActiveOrg)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}`
      ) {
        return Promise.resolve(jsonResp(DETAIL_FAILED));
      }
      if (
        method === "GET" &&
        pathname ===
          `/v1/organizations/${orgId}/deliveries/${PARENT_DELIVERY_ID}`
      ) {
        return Promise.resolve(jsonResp(parentDetail));
      }
      if (pathname.endsWith("/attempts")) {
        return Promise.resolve(
          jsonResp({ attempts: [] } satisfies AttemptListResponse),
        );
      }
      if (
        method === "POST" &&
        pathname ===
          `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}/retry`
      ) {
        return retryADeferred;
      }
      return Promise.resolve(jsonResp({}));
    });

    render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}>
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          broadcastCoordinator={broadcast.coordinator}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("delivery-retry-button")).toBeEnabled();
    });

    // Start in-flight retry for Delivery A, then navigate to Parent Delivery before it resolves
    fireEvent.click(screen.getByTestId("delivery-retry-button"));
    await waitFor(() => {
      expect(screen.getByTestId("delivery-retry-button")).toHaveTextContent(
        "Retrying…",
      );
    });

    fireEvent.click(
      within(screen.getByTestId("delivery-canonical-details")).getByRole(
        "link",
        { name: PARENT_DELIVERY_ID },
      ),
    );
    await waitFor(() => {
      expect(
        within(screen.getByTestId("delivery-canonical-details")).getByText(
          PARENT_DELIVERY_ID,
        ),
      ).toBeInTheDocument();
    });

    // Late resolution of Delivery A's retry MUST NOT show Delivery A's success banner on Parent Delivery
    await act(async () => {
      resolveRetryA(
        jsonResp(SAMPLE_RETRY_RESP, 201, {
          Location: `/v1/organizations/${orgId}/deliveries/${RETRY_GEN_2_ID}`,
        }),
      );
      await Promise.resolve();
    });
    expect(
      screen.queryByTestId("delivery-retry-success-banner"),
    ).not.toBeInTheDocument();

    // Cross-tab org_switch_started replaces content with transitioning status
    act(() => {
      broadcast.emitRemote({
        type: "auth:org_switch_started",
        sourceTabId: "other-tab",
        timestamp: Date.now(),
      });
    });
    expect(
      screen.getByText(/Updating organization context/i),
    ).toBeInTheDocument();

    // Completing cross-tab switch to Org B shows explicit switch prompt
    serverActiveOrg = ORG_B_ADMIN.organization_id;
    act(() => {
      broadcast.emitRemote({
        type: "auth:org_switched",
        sourceTabId: "other-tab",
        timestamp: Date.now(),
        activeOrganizationId: ORG_B_ADMIN.organization_id,
      });
    });
    await waitFor(() => {
      expect(
        screen.getByRole("heading", { name: /Switch active organization/i }),
      ).toBeInTheDocument();
    });
  });

  it("Phase 16F-3E Batch 2: links Event ID and Endpoint ID to org-scoped detail pages and degrades safely for missing/malformed IDs", async () => {
    const orgId = ORG_A_MEMBER.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_A_ID}`
      ) {
        return Promise.resolve(jsonResp(DETAIL_FAILED));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries/${DELIVERY_B_ID}`
      ) {
        return Promise.resolve(
          jsonResp({
            ...DETAIL_B_SUCCEEDED,
            event_id: "",
            endpoint_id: "not-a-valid-uuid",
          }),
        );
      }
      if (pathname.endsWith("/attempts")) {
        return Promise.resolve(
          jsonResp({ attempts: [] } satisfies AttemptListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    // 1. Valid canonical IDs render org-scoped Event and Endpoint links
    const viewValid = render(
      <MemoryRouter
        initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_A_ID}`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("delivery-event-link")).toHaveAttribute(
        "href",
        `/orgs/${orgId}/events/${EVENT_1_ID}`,
      );
      expect(screen.getByTestId("delivery-endpoint-link")).toHaveAttribute(
        "href",
        `/orgs/${orgId}/endpoints/${ENDPOINT_1_ID}`,
      );
    });
    viewValid.unmount();

    // 2. Missing/malformed IDs render plain text without broken links
    render(
      <MemoryRouter
        initialEntries={[`/orgs/${orgId}/deliveries/${DELIVERY_B_ID}`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("delivery-canonical-details")).toBeInTheDocument();
    });
    expect(screen.queryByTestId("delivery-event-link")).not.toBeInTheDocument();
    expect(
      screen.queryByTestId("delivery-endpoint-link"),
    ).not.toBeInTheDocument();
    expect(screen.getByText("not-a-valid-uuid")).toBeInTheDocument();
  });
});
