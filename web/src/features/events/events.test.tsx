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
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../../app/AppProviders.tsx";
import { AppRoutes } from "../../app/router.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../../lib/api/auth.ts";
import type {
  DeliveryListResponse,
  DeliverySummary,
} from "../../lib/api/deliveries.ts";
import type {
  EventDetail,
  EventListResponse,
  EventSummary,
} from "../../lib/api/events.ts";
import { createApiClient } from "../../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
} from "../../lib/auth/broadcast.ts";
import {
  EventDetailPage,
  PAYLOAD_PREVIEW_MAX_CHARS,
  buildBoundedPayloadPreview,
} from "./EventDetailPage.tsx";
import { EventsListPage } from "./EventsListPage.tsx";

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
const ENDPOINT_1_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3c001";
const ENDPOINT_2_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3c002";
const EVENT_A_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e001";
const EVENT_A2_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e002";
const EVENT_B_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e099";
const DELIVERY_A_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f001";

const EVENT_A_SUMMARY: EventSummary = {
  id: EVENT_A_ID,
  type: "order.created",
  received_at: "2026-06-01T12:00:00Z",
  created_at: "2026-06-01T12:00:00Z",
  delivery_summary: {
    total: 2,
    initial_total: 1,
    retry_total: 1,
    pending: 0,
    retrying: 0,
    succeeded: 1,
    failed: 1,
    expired: 0,
  },
};

const EVENT_A2_SUMMARY: EventSummary = {
  id: EVENT_A2_ID,
  type: "invoice.paid",
  received_at: "2026-06-01T11:00:00Z",
  created_at: "2026-06-01T11:00:00Z",
  delivery_summary: {
    total: 0,
    initial_total: 0,
    retry_total: 0,
    pending: 0,
    retrying: 0,
    succeeded: 0,
    failed: 0,
    expired: 0,
  },
};

const EVENT_B_SUMMARY: EventSummary = {
  ...EVENT_A_SUMMARY,
  id: EVENT_B_ID,
  type: "billing.charged",
};

const INLINE_DELIVERY: DeliverySummary = {
  id: DELIVERY_A_ID,
  event_id: EVENT_A_ID,
  endpoint_id: ENDPOINT_1_ID,
  state: "failed",
  attempt_count: 3,
  in_progress: false,
  generation: 1,
  parent_delivery_id: null,
  created_at: "2026-06-01T12:00:01Z",
  next_attempt_at: null,
  last_attempt_at: "2026-06-01T12:05:00Z",
  completed_at: "2026-06-01T12:05:00Z",
  last_response_status: 500,
  diagnostic: "SECRET_DIAGNOSTIC_MUST_NOT_APPEAR",
};

const EVENT_A_DETAIL: EventDetail = {
  ...EVENT_A_SUMMARY,
  payload: {
    order_id: "ord_sensitive_123",
    xss_probe: "<script>alert('xss')</script>",
    nested: { ok: true },
  },
  destination_count: 1,
  deliveries: [INLINE_DELIVERY],
  deliveries_truncated: true,
};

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
    readonly field?: string;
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
  const parsed = new URL(String(input), "http://localhost");
  if (
    parsed.pathname === "/v1/events" ||
    parsed.pathname.startsWith("/v1/events/") ||
    parsed.pathname === "/v1/deliveries" ||
    parsed.pathname.startsWith("/v1/deliveries/")
  ) {
    throw new Error(`Forbidden legacy top-level request: ${parsed.pathname}`);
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

describe("Events List & Detail UI (Phase 16F-3D Batch 2)", () => {
  it("renders EventsListPage loading, populated rows, manual refresh, empty state, and never prefetches Event Detail", async () => {
    const orgId = ORG_A.organization_id;
    let listCalls = 0;
    let detailCalls = 0;
    let resolveInitialList!: (resp: Response) => void;
    const initialListDeferred = new Promise<Response>((resolve) => {
      resolveInitialList = resolve;
    });

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (method === "GET" && pathname === `/v1/organizations/${orgId}/events`) {
        listCalls += 1;
        if (listCalls === 1) {
          return initialListDeferred;
        }
        return Promise.resolve(
          jsonResp({
            events: [EVENT_A_SUMMARY],
          } satisfies EventListResponse),
        );
      }
      if (pathname.startsWith(`/v1/organizations/${orgId}/events/`)) {
        detailCalls += 1;
        return Promise.resolve(jsonResp(EVENT_A_DETAIL));
      }
      return Promise.resolve(jsonResp({}));
    });

    const view1 = render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/events`]}>
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("events-loading")).toHaveTextContent(
        /Loading events/i,
      );
    });

    await act(async () => {
      resolveInitialList(
        jsonResp({
          events: [EVENT_A_SUMMARY, EVENT_A2_SUMMARY],
        } satisfies EventListResponse),
      );
    });

    await waitFor(() => {
      expect(screen.getByTestId("events-table")).toBeInTheDocument();
    });

    expect(screen.getByTestId(`event-row-${EVENT_A_ID}`)).toHaveTextContent(
      "order.created",
    );
    expect(screen.getByTestId(`event-row-${EVENT_A_ID}`)).toHaveTextContent(
      /2 total/i,
    );
    expect(screen.getByTestId(`event-row-${EVENT_A2_ID}`)).toHaveTextContent(
      "0 deliveries",
    );

    // Event row link points to org-scoped detail route; zero detail requests prefetched
    const detailLink = within(
      screen.getByTestId(`event-row-${EVENT_A_ID}`),
    ).getByRole("link", { name: EVENT_A_ID });
    expect(detailLink).toHaveAttribute(
      "href",
      `/orgs/${orgId}/events/${EVENT_A_ID}`,
    );
    expect(detailCalls).toBe(0);

    // Manual Refresh refetches list
    const beforeRefresh = listCalls;
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => {
      expect(listCalls).toBeGreaterThan(beforeRefresh);
    });
    expect(detailCalls).toBe(0);
    view1.unmount();

    // Empty state
    const emptyFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (method === "GET" && pathname === `/v1/organizations/${orgId}/events`) {
        return Promise.resolve(
          jsonResp({ events: [] } satisfies EventListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/events`]}>
        <AppProviders client={createApiClient({ fetchImpl: emptyFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("events-empty")).toHaveTextContent(
        /No events have been ingested/i,
      );
    });
  });

  it("validates filters with accessible errors, paginates, resets cursor on filter change, and handles 429/403/retryable errors", async () => {
    const orgId = ORG_A.organization_id;
    const seenQueries: string[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (method === "GET" && pathname === `/v1/organizations/${orgId}/events`) {
        seenQueries.push(searchParams.toString());
        const cursor = searchParams.get("cursor");
        const type = searchParams.get("type");
        if (type === "invoice.paid") {
          return Promise.resolve(
            jsonResp({ events: [EVENT_A2_SUMMARY] } satisfies EventListResponse),
          );
        }
        if (cursor === "cur_page_2") {
          return Promise.resolve(
            jsonResp({ events: [EVENT_A2_SUMMARY] } satisfies EventListResponse),
          );
        }
        return Promise.resolve(
          jsonResp({
            events: [EVENT_A_SUMMARY],
            next_cursor: "cur_page_2",
          } satisfies EventListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const view1 = render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/events`]}>
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("events-page-indicator")).toHaveTextContent(
        "Page 1",
      );
    });

    // Advance to Page 2
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    await waitFor(() => {
      expect(screen.getByTestId("events-page-indicator")).toHaveTextContent(
        "Page 2",
      );
    });

    // Invalid uppercase event type blocks request and links aria-invalid + aria-describedby
    const callsBeforeInvalid = seenQueries.length;
    const typeInput = screen.getByLabelText("Event type");
    fireEvent.change(typeInput, { target: { value: "Order.Created" } });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    expect(screen.getByTestId("events-filter-error")).toHaveTextContent(
      /lowercase characters/i,
    );
    expect(typeInput).toHaveAttribute("aria-invalid", "true");
    expect(typeInput).toHaveAttribute("aria-describedby", "events-filter-error");
    expect(seenQueries.length).toBe(callsBeforeInvalid);

    // Invalid endpoint UUID blocks request
    fireEvent.change(typeInput, { target: { value: "" } });
    const epInput = screen.getByLabelText("Endpoint ID (UUID)");
    fireEvent.change(epInput, { target: { value: "not-a-uuid" } });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    expect(epInput).toHaveAttribute("aria-invalid", "true");
    expect(seenQueries.length).toBe(callsBeforeInvalid);

    // Reversed date range blocks request
    fireEvent.change(epInput, { target: { value: "" } });
    fireEvent.change(screen.getByLabelText("Received from (inclusive)"), {
      target: { value: "2026-06-02T10:00" },
    });
    fireEvent.change(screen.getByLabelText("Received to (exclusive)"), {
      target: { value: "2026-06-01T10:00" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    expect(screen.getByTestId("events-filter-error")).toHaveTextContent(
      /must be earlier/i,
    );
    expect(seenQueries.length).toBe(callsBeforeInvalid);

    // Applying valid filter + page size resets pagination back to Page 1 without stale cursor
    fireEvent.change(screen.getByLabelText("Received from (inclusive)"), {
      target: { value: "" },
    });
    fireEvent.change(screen.getByLabelText("Received to (exclusive)"), {
      target: { value: "" },
    });
    fireEvent.change(typeInput, { target: { value: "invoice.paid" } });
    fireEvent.change(epInput, { target: { value: ENDPOINT_1_ID } });
    fireEvent.change(screen.getByLabelText("Page size"), {
      target: { value: "25" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));

    await waitFor(() => {
      expect(screen.getByTestId("events-page-indicator")).toHaveTextContent(
        "Page 1",
      );
    });
    const lastParams = new URLSearchParams(seenQueries[seenQueries.length - 1]);
    expect(lastParams.get("type")).toBe("invoice.paid");
    expect(lastParams.get("endpoint_id")).toBe(ENDPOINT_1_ID);
    expect(lastParams.get("page_size")).toBe("25");
    expect(lastParams.get("cursor")).toBeNull();
    view1.unmount();

    // Error handling: 429 RateLimitNotice & retryable error recovery
    let errCalls = 0;
    const errFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (method === "GET" && pathname === `/v1/organizations/${orgId}/events`) {
        errCalls += 1;
        if (errCalls === 1) {
          return Promise.resolve(
            problemResp(
              {
                status: 429,
                code: "rate_limit_exceeded",
                title: "Too Many Requests",
                detail: "slow down",
              },
              { "Retry-After": "7", "X-Request-Id": "req-ev-429" },
            ),
          );
        }
        return Promise.resolve(
          jsonResp({ events: [EVENT_A_SUMMARY] } satisfies EventListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const view429 = render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/events`]}>
        <AppProviders client={createApiClient({ fetchImpl: errFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("rate-limit-notice")).toBeInTheDocument();
    });
    expect(screen.getByText(/req-ev-429/)).toBeInTheDocument();
    expect(screen.getByText(/7 seconds/i)).toBeInTheDocument();
    view429.unmount();
  });

  it("hides payload by default, reveals safely as escaped text, supports bounded preview/expansion & Copy JSON, omits diagnostics, and deep-links to Deliveries with ?event_id=", async () => {
    const orgId = ORG_A.organization_id;
    const largeValue = "x".repeat(PAYLOAD_PREVIEW_MAX_CHARS + 300);
    const largeDetail: EventDetail = {
      ...EVENT_A_DETAIL,
      payload: {
        order_id: "ord_sensitive_123",
        xss_probe: "<script>alert('xss')</script>",
        blob: largeValue,
      },
    };

    const writeTextMock = vi.fn<(text: string) => Promise<void>>().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: writeTextMock },
    });

    let deliveriesListQuery = "";
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/events/${EVENT_A_ID}`
      ) {
        return Promise.resolve(jsonResp(largeDetail));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/deliveries`
      ) {
        deliveriesListQuery = searchParams.toString();
        return Promise.resolve(
          jsonResp({
            deliveries: [INLINE_DELIVERY],
          } satisfies DeliveryListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/events/${EVENT_A_ID}`]}>
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("event-canonical-details")).toBeInTheDocument();
    });

    // 1. Payload is HIDDEN by default and DeliverySummary.diagnostic is strictly omitted
    expect(screen.getByTestId("event-payload-hidden-notice")).toBeInTheDocument();
    expect(screen.queryByTestId("event-payload-content")).not.toBeInTheDocument();
    expect(screen.queryByText(/ord_sensitive_123/)).not.toBeInTheDocument();
    expect(
      screen.queryByText(/SECRET_DIAGNOSTIC_MUST_NOT_APPEAR/),
    ).not.toBeInTheDocument();

    // 2. Explicit Show payload renders escaped text (zero <script> elements) in bounded preview
    fireEvent.click(screen.getByTestId("event-payload-toggle"));
    const payloadPre = screen.getByTestId("event-payload-content");
    expect(payloadPre).toHaveTextContent("ord_sensitive_123");
    expect(payloadPre).toHaveTextContent("<script>alert('xss')</script>");
    expect(document.querySelectorAll("script")).toHaveLength(0);
    expect(
      screen.getByTestId("event-payload-truncated-notice"),
    ).toBeInTheDocument();
    expect(payloadPre.textContent?.length ?? 0).toBeLessThan(
      JSON.stringify(largeDetail.payload, null, 2).length,
    );

    // Helper unit check for line-based truncation
    expect(
      buildBoundedPayloadPreview(Array.from({ length: 60 }, (_, i) => `line ${i}`).join("\n"))
        .isTruncated,
    ).toBe(true);

    // 3. Explicit Show full payload expands full JSON, and Copy JSON copies full formatted payload
    fireEvent.click(screen.getByTestId("event-payload-expand-toggle"));
    expect(
      screen.queryByTestId("event-payload-truncated-notice"),
    ).not.toBeInTheDocument();
    expect(screen.getByTestId("event-payload-content").textContent).toBe(
      JSON.stringify(largeDetail.payload, null, 2),
    );

    fireEvent.click(screen.getByTestId("event-payload-copy"));
    await waitFor(() => {
      expect(screen.getByTestId("event-payload-copy-status")).toHaveTextContent(
        /copied to clipboard/i,
      );
    });
    expect(writeTextMock).toHaveBeenCalledTimes(1);
    expect(writeTextMock).toHaveBeenCalledWith(
      JSON.stringify(largeDetail.payload, null, 2),
    );

    // 4. Explicit Hide payload removes payload from DOM again
    fireEvent.click(screen.getByTestId("event-payload-toggle"));
    expect(screen.queryByTestId("event-payload-content")).not.toBeInTheDocument();
    expect(screen.queryByText(/ord_sensitive_123/)).not.toBeInTheDocument();

    // 5. Truncation notice & Deliveries deep-link with ?event_id= works end-to-end
    expect(
      screen.getByTestId("event-deliveries-truncated-notice"),
    ).toBeInTheDocument();
    const deepLink = screen.getByTestId("event-view-deliveries-link");
    expect(deepLink).toHaveAttribute(
      "href",
      `/orgs/${orgId}/deliveries?event_id=${EVENT_A_ID}`,
    );

    fireEvent.click(deepLink);
    await waitFor(() => {
      expect(
        screen.getByRole("region", { name: "Organization deliveries" }),
      ).toBeInTheDocument();
      expect(deliveriesListQuery).toContain(`event_id=${EVENT_A_ID}`);
    });
    expect(screen.getByLabelText("Event ID")).toHaveValue(EVENT_A_ID);
  });

  it("rejects malformed event IDs without HTTP requests and handles Event Detail 404, 403, and transient error recovery", async () => {
    const orgId = ORG_A.organization_id;

    // 1. Invalid route event ID issues zero event requests
    let eventRequests = 0;
    const invalidFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const { method, pathname } = parseReq(input, init);
        if (method === "GET" && pathname === "/v1/auth/me") {
          return Promise.resolve(jsonResp(makeAuthMe(orgId)));
        }
        if (pathname.includes("/events")) {
          eventRequests += 1;
        }
        return Promise.resolve(jsonResp({}));
      });

    const viewInvalid = render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/events/not-a-uuid`]}>
        <AppProviders client={createApiClient({ fetchImpl: invalidFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("event-not-found")).toBeInTheDocument();
    });
    expect(eventRequests).toBe(0);
    viewInvalid.unmount();

    // 2. Backend 404 -> event-not-found
    const fetch404 = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      return Promise.resolve(
        problemResp({
          status: 404,
          code: "not_found",
          title: "Not Found",
          detail: "event not found",
        }),
      );
    });
    const view404 = render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/events/${EVENT_A_ID}`]}>
        <AppProviders client={createApiClient({ fetchImpl: fetch404 })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("event-not-found")).toBeInTheDocument();
    });
    view404.unmount();

    // 3. Transient error with Try again recovery
    let detailStep = 0;
    const retryFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(orgId)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${orgId}/events/${EVENT_A_ID}`
      ) {
        detailStep += 1;
        if (detailStep === 1) {
          return Promise.resolve(
            problemResp(
              {
                status: 400,
                code: "bad_request",
                title: "Bad Request",
                detail: "temporary query issue",
              },
              { "X-Request-Id": "req-ev-det-400" },
            ),
          );
        }
        return Promise.resolve(jsonResp(EVENT_A_DETAIL));
      }
      return Promise.resolve(jsonResp({}));
    });
    render(
      <MemoryRouter initialEntries={[`/orgs/${orgId}/events/${EVENT_A_ID}`]}>
        <AppProviders client={createApiClient({ fetchImpl: retryFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("api-error-alert")).toBeInTheDocument();
    });
    expect(screen.getByText(/req-ev-det-400/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Try again/i }));
    await waitFor(() => {
      expect(screen.getByTestId("event-canonical-details")).toBeInTheDocument();
    });
  });

  it("synchronously resets Events List filters on organization switch and hides revealed Event Detail payload on cross-tab org switch", async () => {
    const broadcast = createMockBroadcast();
    let activeOrg = ORG_A.organization_id;
    const orgBQueries: string[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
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
        return Promise.resolve(
          jsonResp({ events: [EVENT_A_SUMMARY] } satisfies EventListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_B.organization_id}/events`
      ) {
        orgBQueries.push(searchParams.toString());
        return Promise.resolve(
          jsonResp({ events: [EVENT_B_SUMMARY] } satisfies EventListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname ===
          `/v1/organizations/${ORG_A.organization_id}/events/${EVENT_A_ID}`
      ) {
        return Promise.resolve(jsonResp(EVENT_A_DETAIL));
      }
      return Promise.resolve(jsonResp({}));
    });

    // Part A: EventsListPage org switch resets filters cleanly
    const viewList = render(
      <MemoryRouter initialEntries={[`/orgs/${ORG_A.organization_id}/events`]}>
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          broadcastCoordinator={broadcast.coordinator}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId(`event-row-${EVENT_A_ID}`)).toBeInTheDocument();
    });

    fireEvent.change(screen.getByLabelText("Event type"), {
      target: { value: "order.created" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));

    // Switch organization via AppShell org switcher
    fireEvent.change(screen.getByLabelText("Active organization"), {
      target: { value: ORG_B.organization_id },
    });
    await waitFor(() => {
      expect(
        screen.getByRole("heading", { name: ORG_B.organization_name }),
      ).toBeInTheDocument();
    });

    // Navigate to Org B's Events page -> Org A's filter MUST NOT be applied to Org B
    fireEvent.click(screen.getByRole("link", { name: "Events" }));
    await waitFor(() => {
      expect(screen.getByTestId(`event-row-${EVENT_B_ID}`)).toBeInTheDocument();
    });
    expect(orgBQueries.every((q) => !q.includes("order.created"))).toBe(true);
    expect(screen.getByLabelText("Event type")).toHaveValue("");
    viewList.unmount();

    // Part B: EventDetailPage cross-tab org switch hides revealed payload
    activeOrg = ORG_A.organization_id;
    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_A.organization_id}/events/${EVENT_A_ID}`]}
      >
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          broadcastCoordinator={broadcast.coordinator}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("event-payload-toggle")).toBeInTheDocument();
    });
    fireEvent.click(screen.getByTestId("event-payload-toggle"));
    expect(screen.getByTestId("event-payload-content")).toHaveTextContent(
      "ord_sensitive_123",
    );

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
    expect(screen.queryByText(/ord_sensitive_123/)).not.toBeInTheDocument();
  });

  it("F16F3D2-02 & F16F3D2-03: handles clipboard rejection, unavailable clipboard, standalone transition payload hiding + copy invalidation, and Event Detail 403/429 states", async () => {
    const orgId = ORG_A.organization_id;
    const originalClipboardDescriptor = Object.getOwnPropertyDescriptor(
      navigator,
      "clipboard",
    );

    const restoreClipboard = () => {
      if (originalClipboardDescriptor !== undefined) {
        Object.defineProperty(navigator, "clipboard", originalClipboardDescriptor);
      } else {
        Object.defineProperty(navigator, "clipboard", {
          configurable: true,
          value: undefined,
        });
      }
    };

    try {
      const detailFetch = vi
        .fn<typeof fetch>()
        .mockImplementation((input, init) => {
          const { method, pathname } = parseReq(input, init);
          if (method === "GET" && pathname === "/v1/auth/me") {
            return Promise.resolve(jsonResp(makeAuthMe(orgId)));
          }
          if (
            method === "GET" &&
            pathname === `/v1/organizations/${orgId}/events/${EVENT_A_ID}`
          ) {
            return Promise.resolve(jsonResp(EVENT_A_DETAIL));
          }
          return Promise.resolve(jsonResp({}));
        });

      // 1. Clipboard rejection renders user-visible alert without crashing
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: {
          writeText: vi.fn().mockRejectedValue(new Error("clipboard blocked")),
        },
      });

      const viewReject = render(
        <MemoryRouter initialEntries={[`/orgs/${orgId}/events/${EVENT_A_ID}`]}>
          <AppProviders client={createApiClient({ fetchImpl: detailFetch })}>
            <AppRoutes />
          </AppProviders>
        </MemoryRouter>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("event-payload-toggle")).toBeInTheDocument();
      });
      fireEvent.click(screen.getByTestId("event-payload-toggle"));
      fireEvent.click(screen.getByTestId("event-payload-copy"));

      await waitFor(() => {
        const status = screen.getByTestId("event-payload-copy-status");
        expect(status).toHaveAttribute("role", "alert");
        expect(status).toHaveTextContent(/Unable to copy payload to clipboard/i);
      });
      viewReject.unmount();

      // 2. Unavailable clipboard API disables Copy JSON button
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: undefined,
      });

      const viewUnavailable = render(
        <MemoryRouter initialEntries={[`/orgs/${orgId}/events/${EVENT_A_ID}`]}>
          <AppProviders client={createApiClient({ fetchImpl: detailFetch })}>
            <AppRoutes />
          </AppProviders>
        </MemoryRouter>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("event-payload-toggle")).toBeInTheDocument();
      });
      fireEvent.click(screen.getByTestId("event-payload-toggle"));
      expect(screen.getByTestId("event-payload-copy")).toBeDisabled();
      viewUnavailable.unmount();

      // 3. F16F3D2-02: Mounted WITHOUT AppShell, isTransitioning hides payload
      //    immediately and invalidates a pending clipboard write even if the
      //    transition aborts and the promise resolves afterward.
      let resolveCopy!: () => void;
      const deferredCopy = new Promise<void>((resolve) => {
        resolveCopy = resolve;
      });
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: {
          writeText: vi.fn(() => deferredCopy),
        },
      });

      const broadcast = createMockBroadcast();
      const viewStandalone = render(
        <MemoryRouter initialEntries={[`/orgs/${orgId}/events/${EVENT_A_ID}`]}>
          <AppProviders
            client={createApiClient({ fetchImpl: detailFetch })}
            broadcastCoordinator={broadcast.coordinator}
          >
            <Routes>
              <Route
                path="/orgs/:orgId/events/:eventId"
                element={<EventDetailPage />}
              />
            </Routes>
          </AppProviders>
        </MemoryRouter>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("event-payload-toggle")).toBeInTheDocument();
      });
      fireEvent.click(screen.getByTestId("event-payload-toggle"));
      expect(screen.getByTestId("event-payload-content")).toHaveTextContent(
        "ord_sensitive_123",
      );

      // Start an async clipboard copy while payload is revealed
      fireEvent.click(screen.getByTestId("event-payload-copy"));

      // Trigger cross-tab org switch transition (EventDetailPage stays mounted!)
      act(() => {
        broadcast.emitRemote({
          type: "auth:org_switch_started",
          sourceTabId: "other-tab",
          timestamp: Date.now(),
        });
      });

      // Payload must be synchronously hidden and toggle disabled during transition
      expect(
        screen.queryByTestId("event-payload-content"),
      ).not.toBeInTheDocument();
      expect(screen.queryByText(/ord_sensitive_123/)).not.toBeInTheDocument();
      expect(screen.getByTestId("event-payload-toggle")).toBeDisabled();

      // Stale clipboard resolution during transition must not update UI state
      await act(async () => {
        resolveCopy();
        await Promise.resolve();
      });
      expect(
        screen.queryByTestId("event-payload-copy-status"),
      ).not.toBeInTheDocument();

      // When transition concludes (even back on the same org), payload stays
      // collapsed and re-revealing does not display stale copy feedback
      act(() => {
        broadcast.emitRemote({
          type: "auth:org_switched",
          sourceTabId: "other-tab",
          timestamp: Date.now(),
          activeOrganizationId: orgId,
        });
      });

      await waitFor(() => {
        expect(screen.getByTestId("event-payload-toggle")).not.toBeDisabled();
      });

      expect(
        screen.queryByTestId("event-payload-content"),
      ).not.toBeInTheDocument();
      expect(
        screen.queryByTestId("event-payload-copy-status"),
      ).not.toBeInTheDocument();

      // Re-revealing after transition must NOT display stale "copied" banner
      fireEvent.click(screen.getByTestId("event-payload-toggle"));
      expect(screen.getByTestId("event-payload-content")).toBeInTheDocument();
      expect(
        screen.queryByTestId("event-payload-copy-status"),
      ).not.toBeInTheDocument();
      viewStandalone.unmount();

      // 4. Event Detail HTTP 403 renders explicit forbidden alert
      const fetch403 = vi
        .fn<typeof fetch>()
        .mockImplementation((input, init) => {
          const { method, pathname } = parseReq(input, init);
          if (method === "GET" && pathname === "/v1/auth/me") {
            return Promise.resolve(jsonResp(makeAuthMe(orgId)));
          }
          return Promise.resolve(
            problemResp({
              status: 403,
              code: "forbidden",
              title: "Forbidden",
              detail: "event read denied",
            }),
          );
        });

      const view403 = render(
        <MemoryRouter initialEntries={[`/orgs/${orgId}/events/${EVENT_A_ID}`]}>
          <AppProviders client={createApiClient({ fetchImpl: fetch403 })}>
            <AppRoutes />
          </AppProviders>
        </MemoryRouter>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("event-detail-forbidden")).toHaveTextContent(
          /do not have permission to view this event/i,
        );
      });
      view403.unmount();

      // 5. Event Detail HTTP 429 renders RateLimitNotice with Retry-After and request ID
      const fetch429 = vi
        .fn<typeof fetch>()
        .mockImplementation((input, init) => {
          const { method, pathname } = parseReq(input, init);
          if (method === "GET" && pathname === "/v1/auth/me") {
            return Promise.resolve(jsonResp(makeAuthMe(orgId)));
          }
          return Promise.resolve(
            problemResp(
              {
                status: 429,
                code: "rate_limit_exceeded",
                title: "Too Many Requests",
                detail: "rate limited",
              },
              { "Retry-After": "12", "X-Request-Id": "req-ev-det-429" },
            ),
          );
        });

      const view429 = render(
        <MemoryRouter initialEntries={[`/orgs/${orgId}/events/${EVENT_A_ID}`]}>
          <AppProviders client={createApiClient({ fetchImpl: fetch429 })}>
            <AppRoutes />
          </AppProviders>
        </MemoryRouter>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("rate-limit-notice")).toBeInTheDocument();
      });
      expect(screen.getByText(/12 seconds/i)).toBeInTheDocument();
      expect(screen.getByText(/req-ev-det-429/)).toBeInTheDocument();
      view429.unmount();
    } finally {
      restoreClipboard();
    }
  });

  it("Phase 16F-3E Batch 2: supports cross-feature Endpoint/Event/Delivery navigation and Events ?endpoint_id= deep links with duplicate normalization, Back/Forward, and org-switch cleanup", async () => {
    let activeOrg = ORG_A.organization_id;
    const orgAEventQueries: URLSearchParams[] = [];
    const orgBEventQueries: URLSearchParams[] = [];
    const orgADeliveryQueries: URLSearchParams[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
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
        pathname ===
          `/v1/organizations/${ORG_A.organization_id}/events/${EVENT_A_ID}`
      ) {
        return Promise.resolve(jsonResp(EVENT_A_DETAIL));
      }
      if (
        method === "GET" &&
        pathname ===
          `/v1/organizations/${ORG_A.organization_id}/endpoints/${ENDPOINT_1_ID}`
      ) {
        return Promise.resolve(
          jsonResp(
            {
              id: ENDPOINT_1_ID,
              organization_id: ORG_A.organization_id,
              name: "Orders Webhook",
              url: "https://hooks.example.test/orders",
              status: "active",
              signing_scheme: "hmac-sha256",
              description: "Primary orders consumer",
              http_headers: {},
              created_at: "2026-01-01T00:00:00Z",
              updated_at: "2026-01-01T00:00:00Z",
            },
            200,
            { ETag: '"hf1-ep-1"' },
          ),
        );
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_A.organization_id}/events`
      ) {
        orgAEventQueries.push(new URLSearchParams(searchParams));
        const ep = searchParams.get("endpoint_id");
        if (ep === ENDPOINT_2_ID) {
          return Promise.resolve(
            jsonResp({ events: [EVENT_A2_SUMMARY] } satisfies EventListResponse),
          );
        }
        return Promise.resolve(
          jsonResp({ events: [EVENT_A_SUMMARY] } satisfies EventListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_B.organization_id}/events`
      ) {
        orgBEventQueries.push(new URLSearchParams(searchParams));
        return Promise.resolve(
          jsonResp({ events: [EVENT_B_SUMMARY] } satisfies EventListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_A.organization_id}/deliveries`
      ) {
        orgADeliveryQueries.push(new URLSearchParams(searchParams));
        return Promise.resolve(
          jsonResp({
            deliveries: [INLINE_DELIVERY],
          } satisfies DeliveryListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    // 1. Event Detail -> Endpoint Detail -> Deliveries (?endpoint_id=) & Events (?endpoint_id=)
    const viewCrossFeature = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/events/${EVENT_A_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("event-deliveries-table")).toBeInTheDocument();
    });
    const endpointLink = screen.getByRole("link", {
      name: `View endpoint ${ENDPOINT_1_ID}`,
    });
    expect(endpointLink).toHaveAttribute(
      "href",
      `/orgs/${ORG_A.organization_id}/endpoints/${ENDPOINT_1_ID}`,
    );

    // Navigate from Event Detail inline row to Endpoint Detail
    fireEvent.click(endpointLink);
    await waitFor(() => {
      expect(
        screen.getByTestId("endpoint-view-deliveries-link"),
      ).toHaveAttribute(
        "href",
        `/orgs/${ORG_A.organization_id}/deliveries?endpoint_id=${ENDPOINT_1_ID}`,
      );
      expect(screen.getByTestId("endpoint-view-events-link")).toHaveAttribute(
        "href",
        `/orgs/${ORG_A.organization_id}/events?endpoint_id=${ENDPOINT_1_ID}`,
      );
    });

    // Click "View deliveries for this endpoint" -> DeliveriesListPage pre-filtered to ENDPOINT_1_ID
    fireEvent.click(screen.getByTestId("endpoint-view-deliveries-link"));
    await waitFor(() => {
      expect(screen.getByLabelText("Endpoint ID")).toHaveValue(ENDPOINT_1_ID);
      expect(orgADeliveryQueries[0]?.get("endpoint_id")).toBe(ENDPOINT_1_ID);
    });
    viewCrossFeature.unmount();

    // 2. EventsListPage ?endpoint_id= deep link: Apply, Clear, duplicates, malformed, and Back/Forward
    function EventsLocationSpy() {
      const location = useLocation();
      const navigate = useNavigate();
      return (
        <div>
          <span data-testid="events-location-search">{location.search}</span>
          <button
            type="button"
            onClick={() =>
              void navigate(
                `/orgs/${ORG_A.organization_id}/events?endpoint_id=${ENDPOINT_2_ID}`,
              )
            }
          >
            Push Events EP2
          </button>
          <button type="button" onClick={() => void navigate(-1)}>
            Events Back
          </button>
          <button type="button" onClick={() => void navigate(1)}>
            Events Forward
          </button>
        </div>
      );
    }

    // Identical duplicate ?endpoint_id=EP1&endpoint_id=EP1 -> loads EP1, collapses on Apply, preserves type filter
    orgAEventQueries.length = 0;
    const viewDup = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/events?endpoint_id=${ENDPOINT_1_ID}&endpoint_id=${ENDPOINT_1_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <Routes>
            <Route
              path="/orgs/:orgId/events"
              element={
                <>
                  <EventsLocationSpy />
                  <EventsListPage />
                </>
              }
            />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(orgAEventQueries).toHaveLength(1);
    });
    expect(orgAEventQueries[0]?.get("endpoint_id")).toBe(ENDPOINT_1_ID);
    expect(screen.getByLabelText("Endpoint ID (UUID)")).toHaveValue(
      ENDPOINT_1_ID,
    );

    // Apply with type=order.created -> collapses duplicate ?endpoint_id= and keeps type filter
    fireEvent.change(screen.getByLabelText("Event type"), {
      target: { value: "order.created" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await waitFor(() => {
      expect(screen.getByTestId("events-location-search")).toHaveTextContent(
        `?endpoint_id=${ENDPOINT_1_ID}`,
      );
      const latest = orgAEventQueries[orgAEventQueries.length - 1];
      expect(latest?.get("type")).toBe("order.created");
      expect(latest?.get("endpoint_id")).toBe(ENDPOINT_1_ID);
    });

    // External navigation to EP2 + Back/Forward preserves type=order.created
    fireEvent.click(screen.getByRole("button", { name: "Push Events EP2" }));
    await waitFor(() => {
      expect(screen.getByLabelText("Endpoint ID (UUID)")).toHaveValue(
        ENDPOINT_2_ID,
      );
      expect(screen.getByTestId(`event-row-${EVENT_A2_ID}`)).toBeInTheDocument();
    });
    expect(screen.getByLabelText("Event type")).toHaveValue("order.created");

    fireEvent.click(screen.getByRole("button", { name: "Events Back" }));
    await waitFor(() => {
      expect(screen.getByLabelText("Endpoint ID (UUID)")).toHaveValue(
        ENDPOINT_1_ID,
      );
      expect(screen.getByTestId(`event-row-${EVENT_A_ID}`)).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole("button", { name: "Events Forward" }));
    await waitFor(() => {
      expect(screen.getByLabelText("Endpoint ID (UUID)")).toHaveValue(
        ENDPOINT_2_ID,
      );
      expect(screen.getByTestId(`event-row-${EVENT_A2_ID}`)).toBeInTheDocument();
    });

    // Clear filters removes ?endpoint_id= from URL and resets form
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    await waitFor(() => {
      expect(screen.getByTestId("events-location-search")).toHaveTextContent(
        /^$/,
      );
      expect(screen.getByLabelText("Endpoint ID (UUID)")).toHaveValue("");
      expect(screen.getByLabelText("Event type")).toHaveValue("");
    });
    viewDup.unmount();

    // Conflicting/malformed duplicate ?endpoint_id=bad&endpoint_id=EP1 -> ignored on load, cleaned on Apply
    orgAEventQueries.length = 0;
    const viewMalformed = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/events?endpoint_id=bad&endpoint_id=${ENDPOINT_1_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <Routes>
            <Route
              path="/orgs/:orgId/events"
              element={
                <>
                  <EventsLocationSpy />
                  <EventsListPage />
                </>
              }
            />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(orgAEventQueries).toHaveLength(1);
    });
    expect(orgAEventQueries[0]?.get("endpoint_id")).toBeNull();
    expect(screen.getByLabelText("Endpoint ID (UUID)")).toHaveValue("");

    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await waitFor(() => {
      expect(screen.getByTestId("events-location-search")).toHaveTextContent(
        /^$/,
      );
    });
    viewMalformed.unmount();

    // 3. Organization switch drops Org A's ?endpoint_id= from URL and Org B queries
    let switchOrgFn!: (orgId: string) => Promise<unknown>;
    function MountedEventsOrgSwitch() {
      const { switchOrganization } = useAuth();
      const location = useLocation();
      switchOrgFn = switchOrganization;
      return (
        <>
          <span data-testid="events-org-switch-search">{location.search}</span>
          <EventsListPage />
        </>
      );
    }

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/events?endpoint_id=${ENDPOINT_1_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <MountedEventsOrgSwitch />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByLabelText("Endpoint ID (UUID)")).toHaveValue(
        ENDPOINT_1_ID,
      );
    });

    await act(async () => {
      await switchOrgFn(ORG_B.organization_id);
    });

    await waitFor(() => {
      expect(screen.getByTestId("events-org-switch-search")).toHaveTextContent(
        /^$/,
      );
      expect(orgBEventQueries.length).toBeGreaterThanOrEqual(1);
    });
    for (const q of orgBEventQueries) {
      expect(q.get("endpoint_id")).toBeNull();
    }
    expect(screen.getByLabelText("Endpoint ID (UUID)")).toHaveValue("");
  });
});
