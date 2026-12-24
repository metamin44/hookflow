// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import {
  MemoryRouter,
  Route,
  Routes,
  useLocation,
  useNavigate,
  useParams,
} from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../../app/AppProviders.tsx";
import { AppRoutes } from "../../app/router.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../../lib/api/auth.ts";
import type {
  DeliveryListResponse,
  DeliverySummary,
} from "../../lib/api/deliveries.ts";
import { createApiClient } from "../../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
} from "../../lib/auth/broadcast.ts";
import {
  DeliveriesListPage,
  parseDeliveryFilterDateTimeLocal,
} from "./DeliveriesListPage.tsx";

const ORG_A: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a001",
  organization_name: "Org Alpha",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
  role: "viewer",
};

const ORG_B: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a002",
  organization_name: "Org Beta",
  organization_status: "suspended",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b002",
  role: "admin",
};

const USER_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3d001";
const EVENT_1_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e001";
const EVENT_2_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e002";
const ENDPOINT_1_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3c001";
const ENDPOINT_2_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3c002";
const DELIVERY_1_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f001";
const DELIVERY_2_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f002";
const DELIVERY_ORG_B_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f099";

const SAMPLE_DELIVERY_1: DeliverySummary = {
  id: DELIVERY_1_ID,
  event_id: EVENT_1_ID,
  endpoint_id: ENDPOINT_1_ID,
  state: "failed",
  attempt_count: 3,
  in_progress: false,
  generation: 2,
  parent_delivery_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f000",
  created_at: "2026-06-01T12:00:00Z",
  next_attempt_at: null,
  last_attempt_at: "2026-06-01T12:05:00Z",
  completed_at: "2026-06-01T12:05:00Z",
  last_response_status: 500,
  diagnostic: "internal upstream failure diagnostic should not appear in list",
};

const SAMPLE_DELIVERY_2: DeliverySummary = {
  id: DELIVERY_2_ID,
  event_id: EVENT_1_ID,
  endpoint_id: ENDPOINT_1_ID,
  state: "retrying",
  attempt_count: 1,
  in_progress: true,
  generation: 1,
  parent_delivery_id: null,
  created_at: "2026-06-01T11:30:00Z",
  next_attempt_at: "2026-06-01T11:35:00Z",
  last_attempt_at: "2026-06-01T11:31:00Z",
  completed_at: null,
  last_response_status: null,
};

const SAMPLE_DELIVERY_ORG_B: DeliverySummary = {
  ...SAMPLE_DELIVERY_1,
  id: DELIVERY_ORG_B_ID,
  state: "succeeded",
  attempt_count: 1,
  generation: 1,
  parent_delivery_id: null,
  last_response_status: 200,
};

function makeAuthMe(
  activeOrgId: string,
  orgs: readonly UserOrganization[] = [ORG_A, ORG_B],
): AuthMeResponse {
  return {
    user: {
      id: USER_ID,
      email: "ops@example.com",
      name: "Ops User",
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

function DeliveryDetailProbe() {
  const { orgId, deliveryId } = useParams<{
    orgId: string;
    deliveryId: string;
  }>();
  return (
    <div data-testid="delivery-detail-probe">
      {orgId}:{deliveryId}
    </div>
  );
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("DeliveriesListPage (Phase 16F-3C Batch 2 Part 1)", () => {
  it("renders loading, populated rows, safe metadata, detail link navigation, cursor pagination, and manual refresh", async () => {
    let listRequestCount = 0;
    let resolveFirstPage!: (resp: Response) => void;
    const firstPageDeferred = new Promise<Response>((resolve) => {
      resolveFirstPage = resolve;
    });

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
      if (pathname.startsWith("/v1/deliveries")) {
        throw new Error(`Unexpected legacy delivery request: ${pathname}`);
      }
      if (pathname.includes("/endpoints")) {
        throw new Error(`Unexpected endpoint dropdown query: ${pathname}`);
      }
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_A.organization_id}/deliveries`
      ) {
        listRequestCount += 1;
        const cursor = searchParams.get("cursor");
        if (listRequestCount === 1) {
          return firstPageDeferred;
        }
        if (cursor === "cur_page_2") {
          return Promise.resolve(
            jsonResp({
              deliveries: [SAMPLE_DELIVERY_2],
            } satisfies DeliveryListResponse),
          );
        }
        return Promise.resolve(
          jsonResp({
            deliveries: [SAMPLE_DELIVERY_1],
            next_cursor: "cur_page_2",
          } satisfies DeliveryListResponse),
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
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_A.organization_id}/deliveries`]}
      >
        <AppProviders client={client}>
          <Routes>
            <Route
              path="/orgs/:orgId/deliveries"
              element={<DeliveriesListPage />}
            />
            <Route
              path="/orgs/:orgId/deliveries/:deliveryId"
              element={<DeliveryDetailProbe />}
            />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    // Loading state visible while first request is in flight
    await waitFor(() => {
      expect(screen.getByTestId("deliveries-loading")).toHaveTextContent(
        /Loading deliveries/i,
      );
    });

    await act(async () => {
      resolveFirstPage(
        jsonResp({
          deliveries: [SAMPLE_DELIVERY_1],
          next_cursor: "cur_page_2",
        } satisfies DeliveryListResponse),
      );
    });

    // Populated table displays safe fields, omits diagnostic/payload, and has no retry actions
    await waitFor(() => {
      expect(screen.getByTestId("deliveries-table")).toBeInTheDocument();
    });
    expect(screen.getByTestId(`delivery-state-${DELIVERY_1_ID}`)).toHaveTextContent(
      "failed",
    );
    expect(screen.getByText(EVENT_1_ID)).toBeInTheDocument();
    expect(screen.getByText(ENDPOINT_1_ID)).toBeInTheDocument();
    expect(screen.getByText("500")).toBeInTheDocument();
    expect(screen.getByText(/gen 2/i)).toBeInTheDocument();
    expect(screen.getByText("2026-06-01T12:00:00Z")).toBeInTheDocument();
    expect(
      screen.queryByText(/internal upstream failure diagnostic/i),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /retry/i }),
    ).not.toBeInTheDocument();

    // Cursor pagination: Next -> Page 2 -> Previous -> Page 1
    expect(screen.getByTestId("deliveries-page-indicator")).toHaveTextContent(
      "Page 1",
    );
    fireEvent.click(screen.getByRole("button", { name: "Next" }));

    await waitFor(() => {
      expect(screen.getByTestId("deliveries-page-indicator")).toHaveTextContent(
        "Page 2",
      );
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_2_ID}`),
      ).toHaveTextContent("retrying");
      expect(
        screen.getByTestId(`delivery-in-progress-${DELIVERY_2_ID}`),
      ).toHaveTextContent("(in progress)");
    });

    fireEvent.click(screen.getByRole("button", { name: "Previous" }));
    await waitFor(() => {
      expect(screen.getByTestId("deliveries-page-indicator")).toHaveTextContent(
        "Page 1",
      );
    });

    // Manual refresh triggers a new fetch
    const countBeforeRefresh = listRequestCount;
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => {
      expect(listRequestCount).toBeGreaterThan(countBeforeRefresh);
    });

    // Clicking a delivery ID navigates to its detail route
    fireEvent.click(
      screen.getByRole("link", { name: `View delivery ${DELIVERY_1_ID}` }),
    );
    await waitFor(() => {
      expect(screen.getByTestId("delivery-detail-probe")).toHaveTextContent(
        `${ORG_A.organization_id}:${DELIVERY_1_ID}`,
      );
    });
  });

  it("applies state, event ID, endpoint ID, and created_from/created_to filters, validates inputs, and handles empty and clear states", async () => {
    const observedQueries: URLSearchParams[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_A.organization_id}/deliveries`
      ) {
        observedQueries.push(new URLSearchParams(searchParams));
        if (searchParams.get("state") === "expired") {
          return Promise.resolve(
            jsonResp({ deliveries: [] } satisfies DeliveryListResponse),
          );
        }
        return Promise.resolve(
          jsonResp({
            deliveries: [SAMPLE_DELIVERY_1],
          } satisfies DeliveryListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_A.organization_id}/deliveries`]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("deliveries-table")).toBeInTheDocument();
    });
    expect(observedQueries).toHaveLength(1);

    // Invalid UUID blocks request with inline error and associates ARIA attributes
    const eventIdInput = screen.getByLabelText("Event ID");
    const endpointIdInput = screen.getByLabelText("Endpoint ID");
    const createdFromInput = screen.getByLabelText("Created from (inclusive)");
    const createdToInput = screen.getByLabelText("Created to (exclusive)");

    fireEvent.change(eventIdInput, {
      target: { value: "not-a-uuid" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    expect(screen.getByTestId("deliveries-filter-error")).toHaveTextContent(
      /Event ID must be a valid lowercase canonical UUID/i,
    );
    expect(eventIdInput).toHaveAttribute("aria-invalid", "true");
    expect(eventIdInput).toHaveAttribute(
      "aria-describedby",
      "deliveries-filter-error",
    );
    expect(endpointIdInput).not.toHaveAttribute("aria-invalid");
    expect(observedQueries).toHaveLength(1);

    // Invalid date range (created_from >= created_to) blocks request and flags both date inputs
    fireEvent.change(eventIdInput, {
      target: { value: EVENT_1_ID },
    });
    fireEvent.change(endpointIdInput, {
      target: { value: ENDPOINT_1_ID },
    });
    fireEvent.change(createdFromInput, {
      target: { value: "2026-06-02T10:00" },
    });
    fireEvent.change(createdToInput, {
      target: { value: "2026-06-02T10:00" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    expect(screen.getByTestId("deliveries-filter-error")).toHaveTextContent(
      /must be earlier than Created to/i,
    );
    expect(eventIdInput).not.toHaveAttribute("aria-invalid");
    expect(createdFromInput).toHaveAttribute("aria-invalid", "true");
    expect(createdFromInput).toHaveAttribute(
      "aria-describedby",
      "deliveries-filter-error",
    );
    expect(createdToInput).toHaveAttribute("aria-invalid", "true");
    expect(createdToInput).toHaveAttribute(
      "aria-describedby",
      "deliveries-filter-error",
    );
    expect(observedQueries).toHaveLength(1);

    // Valid filters submit exact query params, clear ARIA invalid state, and show filtered empty state
    fireEvent.change(screen.getByLabelText("State"), {
      target: { value: "expired" },
    });
    fireEvent.change(createdFromInput, {
      target: { value: "2026-06-01T08:00" },
    });
    fireEvent.change(createdToInput, {
      target: { value: "2026-06-02T08:00" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));

    await waitFor(() => {
      expect(screen.getByTestId("deliveries-empty")).toHaveTextContent(
        /No deliveries match the current filters/i,
      );
    });
    expect(createdFromInput).not.toHaveAttribute("aria-invalid");
    expect(createdFromInput).not.toHaveAttribute("aria-describedby");
    expect(createdToInput).not.toHaveAttribute("aria-invalid");
    expect(createdToInput).not.toHaveAttribute("aria-describedby");

    const filteredParams = observedQueries[observedQueries.length - 1];
    expect(filteredParams?.get("state")).toBe("expired");
    expect(filteredParams?.get("event_id")).toBe(EVENT_1_ID);
    expect(filteredParams?.get("endpoint_id")).toBe(ENDPOINT_1_ID);
    expect(filteredParams?.get("created_from")).toBe(
      parseDeliveryFilterDateTimeLocal("2026-06-01T08:00").iso,
    );
    expect(filteredParams?.get("created_to")).toBe(
      parseDeliveryFilterDateTimeLocal("2026-06-02T08:00").iso,
    );

    // Reset filters returns to unfiltered populated list
    fireEvent.click(screen.getByRole("button", { name: "Reset filters" }));
    await waitFor(() => {
      expect(screen.getByTestId("deliveries-table")).toBeInTheDocument();
    });

    // Direct strict datetime-local parser checks
    expect(parseDeliveryFilterDateTimeLocal("2026-02-31T10:00").error).toMatch(
      /valid date/i,
    );
    expect(parseDeliveryFilterDateTimeLocal("2026-06-01").error).toMatch(
      /valid date/i,
    );
  });

  it("renders 429 Retry-After notice and HTTP 400 error alert with request ID and recovers on manual retry", async () => {
    let attempts = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_A.organization_id}/deliveries`
      ) {
        attempts += 1;
        if (attempts === 1) {
          return Promise.resolve(
            problemResp(
              {
                status: 429,
                code: "rate_limit_exceeded",
                title: "Too Many Requests",
                detail: "rate limit exceeded",
              },
              {
                "Retry-After": "15",
                "X-Request-Id": "req-del-429",
              },
            ),
          );
        }
        if (attempts === 2) {
          return Promise.resolve(
            problemResp(
              {
                status: 400,
                code: "invalid_cursor",
                title: "Bad Request",
                detail: "cursor is invalid",
              },
              {
                "X-Request-Id": "req-del-400",
              },
            ),
          );
        }
        return Promise.resolve(
          jsonResp({
            deliveries: [SAMPLE_DELIVERY_1],
          } satisfies DeliveryListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_A.organization_id}/deliveries`]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    // 429 displays dedicated rate-limit notice with Retry-After and request ID
    await waitFor(() => {
      expect(screen.getByTestId("rate-limit-notice")).toBeInTheDocument();
    });
    expect(screen.getByText(/req-del-429/)).toBeInTheDocument();
    expect(screen.getByText(/15 seconds/i)).toBeInTheDocument();

    // Manual Refresh transitions to next response (400 error with Try again button)
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => {
      expect(screen.getByTestId("api-error-alert")).toBeInTheDocument();
    });
    expect(screen.getByText(/req-del-400/)).toBeInTheDocument();

    // Clicking Try again inside ApiErrorAlert recovers to populated table
    fireEvent.click(screen.getByRole("button", { name: /Try again/i }));
    await waitFor(() => {
      expect(screen.getByTestId("deliveries-table")).toBeInTheDocument();
    });
  });

  it("gates unauthorized roles fail-closed without issuing delivery requests", async () => {
    let deliveryCalls = 0;
    const unknownRoleOrg = {
      ...ORG_A,
      role: "unknown_role" as unknown as UserOrganization["role"],
    };

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeAuthMe(ORG_A.organization_id, [unknownRoleOrg])),
        );
      }
      if (pathname.includes("/deliveries")) {
        deliveryCalls += 1;
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_A.organization_id}/deliveries`]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(
        screen.getByTestId("deliveries-forbidden-notice"),
      ).toHaveTextContent(/do not have permission to view deliveries/i);
    });
    expect(deliveryCalls).toBe(0);
  });

  it("resets filters on organization switch and sessionEpoch change, isolates Org A vs Org B data, and never flashes empty during cross-tab transitions", async () => {
    const broadcast = createMockBroadcast();
    let serverActiveOrg = ORG_A.organization_id;
    const orgAQueries: URLSearchParams[] = [];
    const orgBQueries: URLSearchParams[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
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
        pathname === `/v1/organizations/${ORG_A.organization_id}/deliveries`
      ) {
        orgAQueries.push(new URLSearchParams(searchParams));
        return Promise.resolve(
          jsonResp({
            deliveries: [SAMPLE_DELIVERY_1],
          } satisfies DeliveryListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_B.organization_id}/deliveries`
      ) {
        orgBQueries.push(new URLSearchParams(searchParams));
        return Promise.resolve(
          jsonResp({
            deliveries: [SAMPLE_DELIVERY_ORG_B],
          } satisfies DeliveryListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_A.organization_id}/deliveries`]}
      >
        <AppProviders client={client} broadcastCoordinator={broadcast.coordinator}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_1_ID}`),
      ).toBeInTheDocument();
    });

    // 1. Apply Org A-specific event_id, endpoint_id, and state filters
    fireEvent.change(screen.getByLabelText("State"), {
      target: { value: "failed" },
    });
    fireEvent.change(screen.getByLabelText("Event ID"), {
      target: { value: EVENT_1_ID },
    });
    fireEvent.change(screen.getByLabelText("Endpoint ID"), {
      target: { value: ENDPOINT_1_ID },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));

    await waitFor(() => {
      expect(orgAQueries.length).toBeGreaterThanOrEqual(2);
    });
    const filteredOrgA = orgAQueries[orgAQueries.length - 1];
    expect(filteredOrgA?.get("event_id")).toBe(EVENT_1_ID);
    expect(filteredOrgA?.get("endpoint_id")).toBe(ENDPOINT_1_ID);
    expect(filteredOrgA?.get("state")).toBe("failed");

    // 2. Same-org sessionEpoch rotation while DeliveriesListPage remains mounted
    //    must synchronously reset filters so the very next Org A query has none
    const orgACountBeforeEpoch = orgAQueries.length;
    act(() => {
      broadcast.emitRemote({
        type: "auth:password_changed",
        sourceTabId: "other-tab",
        timestamp: Date.now(),
      });
    });

    await waitFor(() => {
      expect(orgAQueries.length).toBeGreaterThan(orgACountBeforeEpoch);
    });
    const postEpochQuery = orgAQueries[orgACountBeforeEpoch];
    expect(postEpochQuery?.get("event_id")).toBeNull();
    expect(postEpochQuery?.get("endpoint_id")).toBeNull();
    expect(postEpochQuery?.get("state")).toBeNull();
    expect(screen.getByLabelText("Event ID")).toHaveValue("");
    expect(screen.getByLabelText("Endpoint ID")).toHaveValue("");
    expect(screen.getByLabelText("State")).toHaveValue("all");

    // 3. Re-apply Org A filters, then switch to Org B via AppShell switcher
    fireEvent.change(screen.getByLabelText("State"), {
      target: { value: "failed" },
    });
    fireEvent.change(screen.getByLabelText("Event ID"), {
      target: { value: EVENT_1_ID },
    });
    fireEvent.change(screen.getByLabelText("Endpoint ID"), {
      target: { value: ENDPOINT_1_ID },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await waitFor(() => {
      expect(orgAQueries[orgAQueries.length - 1]?.get("event_id")).toBe(
        EVENT_1_ID,
      );
    });

    fireEvent.change(screen.getByLabelText("Active organization"), {
      target: { value: ORG_B.organization_id },
    });

    // Navigate to Org B's Deliveries page via dashboard navigation
    await waitFor(() => {
      expect(
        screen.getByRole("link", { name: "Deliveries" }),
      ).toHaveAttribute(
        "href",
        `/orgs/${ORG_B.organization_id}/deliveries`,
      );
    });
    fireEvent.click(screen.getByRole("link", { name: "Deliveries" }));

    // 4. Verify Org B loads SAMPLE_DELIVERY_ORG_B with zero Org A filters or rows
    await waitFor(() => {
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_ORG_B_ID}`),
      ).toHaveTextContent("succeeded");
    });
    expect(
      screen.queryByTestId(`delivery-state-${DELIVERY_1_ID}`),
    ).not.toBeInTheDocument();
    expect(orgBQueries.length).toBeGreaterThanOrEqual(1);
    expect(orgBQueries[0]?.get("event_id")).toBeNull();
    expect(orgBQueries[0]?.get("endpoint_id")).toBeNull();
    expect(orgBQueries[0]?.get("state")).toBeNull();
    for (const q of orgBQueries) {
      expect(q.get("event_id")).not.toBe(EVENT_1_ID);
      expect(q.get("endpoint_id")).not.toBe(ENDPOINT_1_ID);
    }

    // 5. Cross-tab org switch transition must show transitioning status, never flash empty state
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
    expect(screen.queryByTestId("deliveries-empty")).not.toBeInTheDocument();

    // 6. Completing cross-tab switch back to Org A shows explicit switch prompt on Org B URL
    serverActiveOrg = ORG_A.organization_id;
    act(() => {
      broadcast.emitRemote({
        type: "auth:org_switched",
        sourceTabId: "other-tab",
        timestamp: Date.now(),
        activeOrganizationId: ORG_A.organization_id,
      });
    });
    await waitFor(() => {
      expect(
        screen.getByRole("heading", { name: /Switch active organization/i }),
      ).toBeInTheDocument();
    });
  });

  it("F16F3C-LIST-01: synchronously drops Org A filters on the very first Org B query when DeliveriesListPage remains mounted across org switch", async () => {
    let serverActiveOrg = ORG_A.organization_id;
    const orgAQueries: URLSearchParams[] = [];
    const orgBQueries: URLSearchParams[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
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
        pathname === `/v1/organizations/${ORG_A.organization_id}/deliveries`
      ) {
        orgAQueries.push(new URLSearchParams(searchParams));
        return Promise.resolve(
          jsonResp({
            deliveries: [SAMPLE_DELIVERY_1],
          } satisfies DeliveryListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_B.organization_id}/deliveries`
      ) {
        orgBQueries.push(new URLSearchParams(searchParams));
        return Promise.resolve(
          jsonResp({
            deliveries: [SAMPLE_DELIVERY_ORG_B],
          } satisfies DeliveryListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let switchOrgFn!: (orgId: string) => Promise<unknown>;

    function MountedPageHarness() {
      const { switchOrganization } = useAuth();
      switchOrgFn = switchOrganization;
      return <DeliveriesListPage />;
    }

    render(
      <MemoryRouter>
        <AppProviders client={client}>
          <MountedPageHarness />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_1_ID}`),
      ).toBeInTheDocument();
    });

    // Apply Org A-specific filters while DeliveriesListPage is mounted
    fireEvent.change(screen.getByLabelText("Event ID"), {
      target: { value: EVENT_1_ID },
    });
    fireEvent.change(screen.getByLabelText("Endpoint ID"), {
      target: { value: ENDPOINT_1_ID },
    });
    fireEvent.change(screen.getByLabelText("State"), {
      target: { value: "failed" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));

    await waitFor(() => {
      expect(orgAQueries[orgAQueries.length - 1]?.get("event_id")).toBe(
        EVENT_1_ID,
      );
    });

    // Switch organization without unmounting DeliveriesListPage
    await act(async () => {
      await switchOrgFn(ORG_B.organization_id);
    });

    await waitFor(() => {
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_ORG_B_ID}`),
      ).toHaveTextContent("succeeded");
    });

    // The very first Org B query (and every Org B query) must carry zero Org A filters
    expect(orgBQueries.length).toBeGreaterThanOrEqual(1);
    for (const q of orgBQueries) {
      expect(q.get("event_id")).toBeNull();
      expect(q.get("endpoint_id")).toBeNull();
      expect(q.get("state")).toBeNull();
    }
    expect(
      screen.queryByTestId(`delivery-state-${DELIVERY_1_ID}`),
    ).not.toBeInTheDocument();
    expect(screen.getByLabelText("Event ID")).toHaveValue("");
    expect(screen.getByLabelText("Endpoint ID")).toHaveValue("");
    expect(screen.getByLabelText("State")).toHaveValue("all");
  });

  it("F16F3D2-01: preserves simultaneously applied filters when clearing or changing ?event_id=, cleans malformed URL params, and syncs Browser Back/Forward", async () => {
    const observedQueries: URLSearchParams[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
      if (method === "GET" && pathname === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeAuthMe(ORG_A.organization_id)));
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_A.organization_id}/deliveries`
      ) {
        observedQueries.push(new URLSearchParams(searchParams));
        const ev = searchParams.get("event_id");
        const st = searchParams.get("state");
        if (ev === EVENT_2_ID) {
          return Promise.resolve(
            jsonResp({
              deliveries: [
                {
                  ...SAMPLE_DELIVERY_2,
                  event_id: EVENT_2_ID,
                  state: (st as DeliverySummary["state"] | null) ?? "retrying",
                },
              ],
            } satisfies DeliveryListResponse),
          );
        }
        if (ev === null) {
          return Promise.resolve(
            jsonResp({
              deliveries: [
                {
                  ...SAMPLE_DELIVERY_ORG_B,
                  state: (st as DeliverySummary["state"] | null) ?? "succeeded",
                },
              ],
            } satisfies DeliveryListResponse),
          );
        }
        return Promise.resolve(
          jsonResp({
            deliveries: [
              {
                ...SAMPLE_DELIVERY_1,
                state: (st as DeliverySummary["state"] | null) ?? "failed",
              },
            ],
          } satisfies DeliveryListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    function LocationSpy() {
      const location = useLocation();
      const navigate = useNavigate();
      return (
        <div>
          <span data-testid="location-search">{location.search}</span>
          <button
            type="button"
            onClick={() =>
              void navigate(
                `/orgs/${ORG_A.organization_id}/deliveries?event_id=${EVENT_1_ID}`,
              )
            }
          >
            Push EV1
          </button>
          <button
            type="button"
            onClick={() =>
              void navigate(
                `/orgs/${ORG_A.organization_id}/deliveries?event_id=${EVENT_2_ID}`,
              )
            }
          >
            Push EV2
          </button>
          <button
            type="button"
            onClick={() =>
              void navigate(`/orgs/${ORG_A.organization_id}/deliveries`)
            }
          >
            Push No Event
          </button>
          <button type="button" onClick={() => void navigate(-1)}>
            Browser Back
          </button>
          <button type="button" onClick={() => void navigate(1)}>
            Browser Forward
          </button>
        </div>
      );
    }

    // Part A: Start from valid ?event_id=EV1 -> clear Event ID + set state=failed -> Apply
    const viewA = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/deliveries?event_id=${EVENT_1_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <Routes>
            <Route
              path="/orgs/:orgId/deliveries"
              element={
                <>
                  <LocationSpy />
                  <DeliveriesListPage />
                </>
              }
            />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    // 1. Valid ?event_id=EV1 initializes input and applied query filter
    await waitFor(() => {
      expect(observedQueries).toHaveLength(1);
    });
    expect(observedQueries[0]?.get("event_id")).toBe(EVENT_1_ID);
    expect(screen.getByLabelText("Event ID")).toHaveValue(EVENT_1_ID);
    expect(screen.getByTestId("location-search")).toHaveTextContent(
      `?event_id=${EVENT_1_ID}`,
    );

    // 2. Set state=failed, clear Event ID, and Apply -> state=failed preserved and event_id removed from URL
    fireEvent.change(screen.getByLabelText("State"), {
      target: { value: "failed" },
    });
    fireEvent.change(screen.getByLabelText("Event ID"), {
      target: { value: "" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));

    await waitFor(() => {
      expect(screen.getByTestId("location-search")).toHaveTextContent(/^$/);
      expect(observedQueries.length).toBeGreaterThanOrEqual(2);
    });
    const afterClearEventQuery = observedQueries[observedQueries.length - 1];
    expect(afterClearEventQuery?.get("state")).toBe("failed");
    expect(afterClearEventQuery?.get("event_id")).toBeNull();
    expect(screen.getByLabelText("State")).toHaveValue("failed");
    expect(screen.getByLabelText("Event ID")).toHaveValue("");

    // 3. Re-enter via ?event_id=EV1 deep-link, then change Event ID to EV2 while applying endpoint + state filters
    fireEvent.click(screen.getByRole("button", { name: "Push EV1" }));
    await waitFor(() => {
      expect(screen.getByTestId("location-search")).toHaveTextContent(
        `?event_id=${EVENT_1_ID}`,
      );
      expect(screen.getByLabelText("Event ID")).toHaveValue(EVENT_1_ID);
    });

    fireEvent.change(screen.getByLabelText("Event ID"), {
      target: { value: EVENT_2_ID },
    });
    fireEvent.change(screen.getByLabelText("Endpoint ID"), {
      target: { value: ENDPOINT_1_ID },
    });
    fireEvent.change(screen.getByLabelText("State"), {
      target: { value: "retrying" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));

    await waitFor(() => {
      expect(screen.getByTestId("location-search")).toHaveTextContent(
        `?event_id=${EVENT_2_ID}`,
      );
      const latest = observedQueries[observedQueries.length - 1];
      expect(latest?.get("event_id")).toBe(EVENT_2_ID);
      expect(latest?.get("endpoint_id")).toBe(ENDPOINT_1_ID);
      expect(latest?.get("state")).toBe("retrying");
    });
    expect(screen.getByLabelText("Event ID")).toHaveValue(EVENT_2_ID);
    expect(screen.getByLabelText("Endpoint ID")).toHaveValue(ENDPOINT_1_ID);
    expect(screen.getByLabelText("State")).toHaveValue("retrying");

    // 4. Clear filters removes event_id from URL and resets all filters
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    await waitFor(() => {
      expect(screen.getByTestId("location-search")).toHaveTextContent(/^$/);
      const latest = observedQueries[observedQueries.length - 1];
      expect(latest?.get("event_id")).toBeNull();
      expect(latest?.get("endpoint_id")).toBeNull();
      expect(latest?.get("state")).toBeNull();
    });
    expect(screen.getByLabelText("Event ID")).toHaveValue("");
    expect(screen.getByLabelText("Endpoint ID")).toHaveValue("");
    expect(screen.getByLabelText("State")).toHaveValue("all");
    viewA.unmount();

    // Part B: Malformed ?event_id=bad ignored on load and removed on Apply
    observedQueries.length = 0;
    const viewB = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/deliveries?event_id=bad`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <Routes>
            <Route
              path="/orgs/:orgId/deliveries"
              element={
                <>
                  <LocationSpy />
                  <DeliveriesListPage />
                </>
              }
            />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(observedQueries).toHaveLength(1);
    });
    expect(observedQueries[0]?.get("event_id")).toBeNull();
    expect(screen.getByLabelText("Event ID")).toHaveValue("");

    // Applying state=failed without an Event ID removes the malformed ?event_id=bad param
    fireEvent.change(screen.getByLabelText("State"), {
      target: { value: "failed" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await waitFor(() => {
      expect(screen.getByTestId("location-search")).toHaveTextContent(/^$/);
      const latest = observedQueries[observedQueries.length - 1];
      expect(latest?.get("state")).toBe("failed");
      expect(latest?.get("event_id")).toBeNull();
    });
    viewB.unmount();

    // Part C: Browser Back/Forward changes external event_id deep-link without corrupting unrelated filters
    observedQueries.length = 0;
    const viewC = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/deliveries?event_id=${EVENT_1_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <Routes>
            <Route
              path="/orgs/:orgId/deliveries"
              element={
                <>
                  <LocationSpy />
                  <DeliveriesListPage />
                </>
              }
            />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(observedQueries[0]?.get("event_id")).toBe(EVENT_1_ID);
    });

    // Apply an unrelated filter (state=failed) while on ?event_id=EV1
    fireEvent.change(screen.getByLabelText("State"), {
      target: { value: "failed" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await waitFor(() => {
      const latest = observedQueries[observedQueries.length - 1];
      expect(latest?.get("state")).toBe("failed");
      expect(latest?.get("event_id")).toBe(EVENT_1_ID);
    });

    // Push external navigation to EV2 -> event_id updates while state=failed stays intact
    fireEvent.click(screen.getByRole("button", { name: "Push EV2" }));
    await waitFor(() => {
      const latest = observedQueries[observedQueries.length - 1];
      expect(latest?.get("event_id")).toBe(EVENT_2_ID);
      expect(latest?.get("state")).toBe("failed");
    });
    expect(screen.getByLabelText("Event ID")).toHaveValue(EVENT_2_ID);
    expect(screen.getByLabelText("State")).toHaveValue("failed");

    // Push external navigation removing event_id -> event_id cleared while state=failed stays intact
    fireEvent.click(screen.getByRole("button", { name: "Push No Event" }));
    await waitFor(() => {
      const latest = observedQueries[observedQueries.length - 1];
      expect(latest?.get("event_id")).toBeNull();
      expect(latest?.get("state")).toBe("failed");
    });
    expect(screen.getByLabelText("Event ID")).toHaveValue("");
    expect(screen.getByLabelText("State")).toHaveValue("failed");

    // Browser Back -> EV2 restored while state=failed remains intact
    fireEvent.click(screen.getByRole("button", { name: "Browser Back" }));
    await waitFor(() => {
      expect(screen.getByTestId("location-search")).toHaveTextContent(
        `?event_id=${EVENT_2_ID}`,
      );
      expect(screen.getByLabelText("Event ID")).toHaveValue(EVENT_2_ID);
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_2_ID}`),
      ).toHaveTextContent("failed");
    });
    expect(screen.getByLabelText("State")).toHaveValue("failed");

    // Browser Back again -> EV1 restored while state=failed remains intact
    fireEvent.click(screen.getByRole("button", { name: "Browser Back" }));
    await waitFor(() => {
      expect(screen.getByTestId("location-search")).toHaveTextContent(
        `?event_id=${EVENT_1_ID}`,
      );
      expect(screen.getByLabelText("Event ID")).toHaveValue(EVENT_1_ID);
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_1_ID}`),
      ).toHaveTextContent("failed");
    });
    expect(screen.getByLabelText("State")).toHaveValue("failed");

    // Browser Forward -> EV2 restored while state=failed remains intact
    fireEvent.click(screen.getByRole("button", { name: "Browser Forward" }));
    await waitFor(() => {
      expect(screen.getByTestId("location-search")).toHaveTextContent(
        `?event_id=${EVENT_2_ID}`,
      );
      expect(screen.getByLabelText("Event ID")).toHaveValue(EVENT_2_ID);
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_2_ID}`),
      ).toHaveTextContent("failed");
    });
    expect(screen.getByLabelText("State")).toHaveValue("failed");
    viewC.unmount();
  });

  it("F16F3D2-01: does not carry Org A's URL ?event_id= deep-link into Org B on organization switch", async () => {
    let serverActiveOrg = ORG_A.organization_id;
    const orgBQueries: URLSearchParams[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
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
        pathname === `/v1/organizations/${ORG_A.organization_id}/deliveries`
      ) {
        return Promise.resolve(
          jsonResp({
            deliveries: [SAMPLE_DELIVERY_1],
          } satisfies DeliveryListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_B.organization_id}/deliveries`
      ) {
        orgBQueries.push(new URLSearchParams(searchParams));
        return Promise.resolve(
          jsonResp({
            deliveries: [SAMPLE_DELIVERY_ORG_B],
          } satisfies DeliveryListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    let switchOrgFn!: (orgId: string) => Promise<unknown>;

    function MountedDeepLinkHarness() {
      const { switchOrganization } = useAuth();
      const location = useLocation();
      switchOrgFn = switchOrganization;
      return (
        <>
          <span data-testid="org-switch-search">{location.search}</span>
          <DeliveriesListPage />
        </>
      );
    }

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/deliveries?event_id=${EVENT_1_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <MountedDeepLinkHarness />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByLabelText("Event ID")).toHaveValue(EVENT_1_ID);
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_1_ID}`),
      ).toBeInTheDocument();
    });

    await act(async () => {
      await switchOrgFn(ORG_B.organization_id);
    });

    await waitFor(() => {
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_ORG_B_ID}`),
      ).toHaveTextContent("succeeded");
      expect(screen.getByTestId("org-switch-search")).toHaveTextContent(/^$/);
    });

    expect(orgBQueries.length).toBeGreaterThanOrEqual(1);
    for (const q of orgBQueries) {
      expect(q.get("event_id")).toBeNull();
    }
    expect(screen.getByLabelText("Event ID")).toHaveValue("");
  });

  it("Phase 16F-3E Batch 2: supports ?endpoint_id= deep links, combined event_id/endpoint_id Apply & Clear, duplicate param normalization (F16F3D2R-01), Back/Forward, cross-feature row links, and org-switch cleanup", async () => {
    let serverActiveOrg = ORG_A.organization_id;
    const observedQueries: URLSearchParams[] = [];
    const orgBQueries: URLSearchParams[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const { method, pathname, searchParams } = parseReq(input, init);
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
        pathname === `/v1/organizations/${ORG_A.organization_id}/deliveries`
      ) {
        observedQueries.push(new URLSearchParams(searchParams));
        const ep = searchParams.get("endpoint_id");
        const st = searchParams.get("state");
        if (ep === ENDPOINT_2_ID) {
          return Promise.resolve(
            jsonResp({
              deliveries: [
                {
                  ...SAMPLE_DELIVERY_2,
                  endpoint_id: ENDPOINT_2_ID,
                  state: (st as DeliverySummary["state"] | null) ?? "retrying",
                },
              ],
            } satisfies DeliveryListResponse),
          );
        }
        return Promise.resolve(
          jsonResp({
            deliveries: [
              {
                ...SAMPLE_DELIVERY_1,
                state: (st as DeliverySummary["state"] | null) ?? "failed",
              },
            ],
          } satisfies DeliveryListResponse),
        );
      }
      if (
        method === "GET" &&
        pathname === `/v1/organizations/${ORG_B.organization_id}/deliveries`
      ) {
        orgBQueries.push(new URLSearchParams(searchParams));
        return Promise.resolve(
          jsonResp({
            deliveries: [SAMPLE_DELIVERY_ORG_B],
          } satisfies DeliveryListResponse),
        );
      }
      return Promise.resolve(jsonResp({}));
    });

    function EndpointNavSpy() {
      const location = useLocation();
      const navigate = useNavigate();
      return (
        <div>
          <span data-testid="ep-location-search">{location.search}</span>
          <button
            type="button"
            onClick={() =>
              void navigate(
                `/orgs/${ORG_A.organization_id}/deliveries?endpoint_id=${ENDPOINT_2_ID}`,
              )
            }
          >
            Push EP2
          </button>
          <button type="button" onClick={() => void navigate(-1)}>
            Back
          </button>
          <button type="button" onClick={() => void navigate(1)}>
            Forward
          </button>
        </div>
      );
    }

    // 1. Combined ?event_id=EV1&endpoint_id=EP1 deep link + row cross-feature links + partial Apply + Clear
    const viewCombined = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/deliveries?event_id=${EVENT_1_ID}&endpoint_id=${ENDPOINT_1_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <Routes>
            <Route
              path="/orgs/:orgId/deliveries"
              element={
                <>
                  <EndpointNavSpy />
                  <DeliveriesListPage />
                </>
              }
            />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(observedQueries).toHaveLength(1);
    });
    expect(observedQueries[0]?.get("event_id")).toBe(EVENT_1_ID);
    expect(observedQueries[0]?.get("endpoint_id")).toBe(ENDPOINT_1_ID);
    expect(screen.getByLabelText("Event ID")).toHaveValue(EVENT_1_ID);
    expect(screen.getByLabelText("Endpoint ID")).toHaveValue(ENDPOINT_1_ID);

    // Cross-feature table links point to org-scoped Event Detail and Endpoint Detail
    expect(
      screen.getByRole("link", { name: `View event ${EVENT_1_ID}` }),
    ).toHaveAttribute(
      "href",
      `/orgs/${ORG_A.organization_id}/events/${EVENT_1_ID}`,
    );
    expect(
      screen.getByRole("link", { name: `View endpoint ${ENDPOINT_1_ID}` }),
    ).toHaveAttribute(
      "href",
      `/orgs/${ORG_A.organization_id}/endpoints/${ENDPOINT_1_ID}`,
    );

    // Clear endpoint_id while setting state=failed -> preserves event_id + state, removes endpoint_id from URL
    fireEvent.change(screen.getByLabelText("State"), {
      target: { value: "failed" },
    });
    fireEvent.change(screen.getByLabelText("Endpoint ID"), {
      target: { value: "" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await waitFor(() => {
      expect(screen.getByTestId("ep-location-search")).toHaveTextContent(
        `?event_id=${EVENT_1_ID}`,
      );
      const latest = observedQueries[observedQueries.length - 1];
      expect(latest?.get("event_id")).toBe(EVENT_1_ID);
      expect(latest?.get("endpoint_id")).toBeNull();
      expect(latest?.get("state")).toBe("failed");
    });

    // Clear filters removes remaining URL params
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    await waitFor(() => {
      expect(screen.getByTestId("ep-location-search")).toHaveTextContent(/^$/);
    });
    viewCombined.unmount();

    // 2. Duplicate identical event_id & endpoint_id (F16F3D2R-01) load validly and normalize on unchanged Apply
    observedQueries.length = 0;
    const viewDupValid = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/deliveries?event_id=${EVENT_1_ID}&event_id=${EVENT_1_ID}&endpoint_id=${ENDPOINT_1_ID}&endpoint_id=${ENDPOINT_1_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <Routes>
            <Route
              path="/orgs/:orgId/deliveries"
              element={
                <>
                  <EndpointNavSpy />
                  <DeliveriesListPage />
                </>
              }
            />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(observedQueries).toHaveLength(1);
    });
    expect(observedQueries[0]?.get("event_id")).toBe(EVENT_1_ID);
    expect(observedQueries[0]?.get("endpoint_id")).toBe(ENDPOINT_1_ID);

    // Unchanged Apply collapses duplicate parameters to single canonical entries
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await waitFor(() => {
      expect(screen.getByTestId("ep-location-search")).toHaveTextContent(
        `?event_id=${EVENT_1_ID}&endpoint_id=${ENDPOINT_1_ID}`,
      );
    });
    viewDupValid.unmount();

    // 3. Conflicting/malformed duplicate params fail closed on load (zero malformed API queries) and clean up on Apply
    observedQueries.length = 0;
    const viewDupBad = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/deliveries?event_id=${EVENT_1_ID}&event_id=bad&endpoint_id=${ENDPOINT_1_ID}&endpoint_id=${ENDPOINT_2_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <Routes>
            <Route
              path="/orgs/:orgId/deliveries"
              element={
                <>
                  <EndpointNavSpy />
                  <DeliveriesListPage />
                </>
              }
            />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(observedQueries).toHaveLength(1);
    });
    expect(observedQueries[0]?.get("event_id")).toBeNull();
    expect(observedQueries[0]?.get("endpoint_id")).toBeNull();
    expect(screen.getByLabelText("Event ID")).toHaveValue("");
    expect(screen.getByLabelText("Endpoint ID")).toHaveValue("");

    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await waitFor(() => {
      expect(screen.getByTestId("ep-location-search")).toHaveTextContent(/^$/);
    });
    viewDupBad.unmount();

    // 4. Browser Back/Forward on ?endpoint_id= preserves unrelated state filter
    observedQueries.length = 0;
    const viewBackForward = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/deliveries?endpoint_id=${ENDPOINT_1_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <Routes>
            <Route
              path="/orgs/:orgId/deliveries"
              element={
                <>
                  <EndpointNavSpy />
                  <DeliveriesListPage />
                </>
              }
            />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(observedQueries[0]?.get("endpoint_id")).toBe(ENDPOINT_1_ID);
    });
    fireEvent.change(screen.getByLabelText("State"), {
      target: { value: "failed" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Apply filters" }));
    await waitFor(() => {
      const latest = observedQueries[observedQueries.length - 1];
      expect(latest?.get("state")).toBe("failed");
      expect(latest?.get("endpoint_id")).toBe(ENDPOINT_1_ID);
    });

    fireEvent.click(screen.getByRole("button", { name: "Push EP2" }));
    await waitFor(() => {
      expect(screen.getByLabelText("Endpoint ID")).toHaveValue(ENDPOINT_2_ID);
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_2_ID}`),
      ).toHaveTextContent("failed");
    });

    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    await waitFor(() => {
      expect(screen.getByLabelText("Endpoint ID")).toHaveValue(ENDPOINT_1_ID);
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_1_ID}`),
      ).toHaveTextContent("failed");
    });

    fireEvent.click(screen.getByRole("button", { name: "Forward" }));
    await waitFor(() => {
      expect(screen.getByLabelText("Endpoint ID")).toHaveValue(ENDPOINT_2_ID);
      expect(
        screen.getByTestId(`delivery-state-${DELIVERY_2_ID}`),
      ).toHaveTextContent("failed");
    });
    expect(screen.getByLabelText("State")).toHaveValue("failed");
    viewBackForward.unmount();

    // 5. Organization switch drops Org A's ?endpoint_id= from URL and Org B queries
    let switchOrgFn!: (orgId: string) => Promise<unknown>;
    function MountedEndpointOrgSwitch() {
      const { switchOrganization } = useAuth();
      const location = useLocation();
      switchOrgFn = switchOrganization;
      return (
        <>
          <span data-testid="ep-org-switch-search">{location.search}</span>
          <DeliveriesListPage />
        </>
      );
    }

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_A.organization_id}/deliveries?endpoint_id=${ENDPOINT_1_ID}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <MountedEndpointOrgSwitch />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByLabelText("Endpoint ID")).toHaveValue(ENDPOINT_1_ID);
    });

    await act(async () => {
      await switchOrgFn(ORG_B.organization_id);
    });

    await waitFor(() => {
      expect(screen.getByTestId("ep-org-switch-search")).toHaveTextContent(
        /^$/,
      );
      expect(orgBQueries.length).toBeGreaterThanOrEqual(1);
    });
    for (const q of orgBQueries) {
      expect(q.get("endpoint_id")).toBeNull();
    }
    expect(screen.getByLabelText("Endpoint ID")).toHaveValue("");
  });
});
