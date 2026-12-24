// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { QueryClient } from "@tanstack/react-query";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../../app/AppProviders.tsx";
import { AppRoutes } from "../../app/router.tsx";
import {
  OneTimeSecretDisclosure,
  useTransientSecret,
} from "../../components/security/OneTimeSecretDisclosure.tsx";
import {
  CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS,
  useAuth,
} from "../../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../../lib/api/auth.ts";
import type { Endpoint } from "../../lib/api/endpoints.ts";
import { createApiClient } from "../../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
} from "../../lib/auth/broadcast.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import { EndpointsListPage } from "./EndpointsListPage.tsx";
import { useCreateEndpointMutation } from "./useEndpoints.ts";

const ORG_ACTIVE_OWNER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a001",
  organization_name: "Acme Active Owner",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
  role: "owner",
};

const ORG_ACTIVE_MEMBER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a002",
  organization_name: "Acme Active Member",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b002",
  role: "member",
};

const ORG_ACTIVE_VIEWER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a003",
  organization_name: "Acme Active Viewer",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b003",
  role: "viewer",
};

const ORG_SUSPENDED_OWNER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a004",
  organization_name: "Acme Suspended Owner",
  organization_status: "suspended",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b004",
  role: "owner",
};

const ORG_ARCHIVED_ADMIN: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a005",
  organization_name: "Acme Archived Admin",
  organization_status: "archived",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b005",
  role: "admin",
};

const EP_1: Endpoint = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e001",
  name: "Billing Events",
  description: "Receives invoice webhooks",
  url: "https://hooks.example.com/billing",
  status: "active",
  signing_scheme: "hmac_sha256",
  http_headers: { "x-tenant-env": "prod" },
};

const EP_2: Endpoint = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e002",
  name: "Orders Events",
  description: null,
  url: "https://hooks.example.com/orders",
  status: "paused",
  signing_scheme: "hmac_sha256",
  http_headers: {},
};

const EP_CREATED_SECRET = "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=";

function jsonResp(
  body: unknown,
  status = 200,
  extraHeaders: Record<string, string> = {},
): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      "Content-Type": "application/json",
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
  return new Response(
    JSON.stringify({
      type: "about:blank",
      ...problem,
    }),
    {
      status: problem.status,
      headers: {
        "Content-Type": "application/problem+json",
        ...extraHeaders,
      },
    },
  );
}

function makeMe(
  orgs: readonly UserOrganization[],
  activeOrgId: string,
  sessionId = "0194f474-7f65-7b4d-a9a7-6f59e0d3c001",
): AuthMeResponse {
  return {
    user: {
      id: "0194f474-7f65-7b4d-a9a7-6f59e0d3d001",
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

function assertSecretNotLeaked(
  queryClient: QueryClient | undefined,
  secret: string,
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
    querySerialized.includes(secret),
    "secret must never enter TanStack QueryCache",
  ).toBe(false);
  expect(
    mutationSerialized.includes(secret),
    "secret must never enter TanStack MutationCache",
  ).toBe(false);
  expect(
    JSON.stringify(window.localStorage).includes(secret),
    "secret must never enter localStorage",
  ).toBe(false);
  expect(
    JSON.stringify(window.sessionStorage).includes(secret),
    "secret must never enter sessionStorage",
  ).toBe(false);
  expect(
    window.location.href.includes(secret),
    "secret must never enter URL",
  ).toBe(false);
}

let originalClipboardDescriptor: PropertyDescriptor | undefined;

beforeEach(() => {
  originalClipboardDescriptor = Object.getOwnPropertyDescriptor(
    globalThis.navigator,
    "clipboard",
  );
});

afterEach(() => {
  cleanup();
  window.localStorage.clear();
  window.sessionStorage.clear();
  if (originalClipboardDescriptor !== undefined) {
    Object.defineProperty(
      globalThis.navigator,
      "clipboard",
      originalClipboardDescriptor,
    );
  } else {
    Reflect.deleteProperty(globalThis.navigator, "clipboard");
  }
});

describe("Endpoints List, Pagination & Creation (Phase 16F-3A-2)", () => {
  it("renders loading, error with manual retry, empty, populated, keyset First/Previous/Next, and resets pagination on org switch", async () => {
    const user = userEvent.setup();
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let failFirstList = true;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe(
              [ORG_ACTIVE_OWNER, ORG_ACTIVE_MEMBER],
              activeOrg,
              `sess-${activeOrg}`,
            ),
          ),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        activeOrg = ORG_ACTIVE_MEMBER.organization_id;
        return Promise.resolve(
          jsonResp({
            session_id: `sess-${ORG_ACTIVE_MEMBER.organization_id}`,
            active_organization_id: ORG_ACTIVE_MEMBER.organization_id,
            role: "member",
          }),
        );
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints?page_size=25`
      ) {
        if (failFirstList) {
          failFirstList = false;
          return Promise.resolve(
            problemResp(
              {
                status: 400,
                code: "invalid_cursor",
                title: "Bad Request",
                detail: "Temporary cursor error.",
              },
              { "X-Request-Id": "req-list-err" },
            ),
          );
        }
        return Promise.resolve(
          jsonResp({ endpoints: [EP_1], next_cursor: "cur_page_2" }),
        );
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints?cursor=cur_page_2&page_size=25`
      ) {
        return Promise.resolve(jsonResp({ endpoints: [EP_2] }));
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_MEMBER.organization_id}/endpoints?page_size=25`
      ) {
        return Promise.resolve(jsonResp({ endpoints: [] }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints`]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    // First attempt fails -> error alert with Request ID and manual Try again
    await screen.findByTestId("api-error-alert");
    expect(screen.getByTestId("api-request-id")).toHaveTextContent(
      "req-list-err",
    );
    await user.click(screen.getByRole("button", { name: "Try again" }));

    await screen.findByTestId("endpoints-table");
    expect(screen.getByText("Billing Events")).toBeInTheDocument();
    expect(screen.getByText("https://hooks.example.com/billing")).toBeInTheDocument();
    expect(screen.getByText("Receives invoice webhooks")).toBeInTheDocument();

    const firstBtn = screen.getByRole("button", { name: "First" });
    const prevBtn = screen.getByRole("button", { name: "Previous" });
    const nextBtn = screen.getByRole("button", { name: "Next" });
    expect(firstBtn).toBeDisabled();
    expect(prevBtn).toBeDisabled();
    expect(nextBtn).toBeEnabled();

    // Advance to page 2
    await user.click(nextBtn);
    await screen.findByText("Orders Events");
    expect(screen.getByRole("button", { name: "Previous" })).toBeEnabled();
    expect(screen.getByRole("button", { name: "First" })).toBeEnabled();
    expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();

    // Go back to page 1 via Previous
    await user.click(screen.getByRole("button", { name: "Previous" }));
    await screen.findByText("Billing Events");

    // Advance to page 2 again, then switch organization -> cursor resets and empty state renders
    await user.click(screen.getByRole("button", { name: "Next" }));
    await screen.findByText("Orders Events");

    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_ACTIVE_MEMBER.organization_id,
    );

    await screen.findByRole("heading", { name: "Acme Active Member" });
    await user.click(screen.getByRole("link", { name: "Endpoints" }));

    await screen.findByTestId("endpoints-empty");
    expect(
      screen.getByText(/No webhook endpoints found in this organization/i),
    ).toBeInTheDocument();
    // Ensure org B was never queried with org A's cursor
    expect(
      mockFetch.mock.calls.some(([url]) =>
        String(url).includes(
          `${ORG_ACTIVE_MEMBER.organization_id}/endpoints?cursor=cur_page_2`,
        ),
      ),
    ).toBe(false);
  });

  it("creates endpoint, discloses one-time secret without caching it, provides detail link after dismiss, and clears open secret on org switch and logout (F16F3A2-06)", async () => {
    const user = userEvent.setup();
    let capturedQC: QueryClient | undefined;
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let endpointsList: Endpoint[] = [];
    let createSeq = 0;
    let authApi!: ReturnType<typeof useAuth>;

    function AuthCapture() {
      authApi = useAuth();
      return null;
    }

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe(
              [ORG_ACTIVE_OWNER, ORG_ACTIVE_MEMBER],
              activeOrg,
              `sess-${activeOrg}`,
            ),
          ),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        activeOrg = ORG_ACTIVE_MEMBER.organization_id;
        return Promise.resolve(
          jsonResp({
            session_id: `sess-${ORG_ACTIVE_MEMBER.organization_id}`,
            active_organization_id: ORG_ACTIVE_MEMBER.organization_id,
            role: "member",
          }),
        );
      }
      if (url === "/v1/auth/logout") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      if (url.includes("/endpoints?page_size=25") && method === "GET") {
        return Promise.resolve(jsonResp({ endpoints: endpointsList }));
      }
      if (url.endsWith("/endpoints") && method === "POST") {
        createSeq += 1;
        const body = JSON.parse(String(init?.body)) as {
          name: string;
          url: string;
          description?: string;
          http_headers?: Record<string, string>;
        };
        const created: Endpoint = {
          id: createSeq === 1 ? EP_1.id : EP_2.id,
          name: body.name,
          description: body.description ?? null,
          url: body.url,
          status: "active",
          signing_scheme: "hmac_sha256",
          http_headers: body.http_headers ?? {},
        };
        endpointsList = [created];
        const secret =
          createSeq === 1
            ? EP_CREATED_SECRET
            : `whsec_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB${createSeq}=`;
        return Promise.resolve(
          jsonResp({ ...created, secret }, 201, {
            ETag: `"hf1-created-etag-${createSeq}"`,
            Location: `/v1/organizations/${activeOrg}/endpoints/${created.id}`,
          }),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints`]}
      >
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <AuthCapture />
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoints-empty");
    await user.click(screen.getByRole("button", { name: "New endpoint" }));

    await user.type(screen.getByLabelText("Name"), "Billing Events");
    await user.type(
      screen.getByLabelText("Description (optional)"),
      "Receives invoice webhooks",
    );
    await user.type(
      screen.getByLabelText("Destination URL (HTTPS)"),
      "https://hooks.example.com/billing",
    );
    await user.click(screen.getByRole("button", { name: "Add header" }));
    await user.type(screen.getByLabelText("Header 1 name"), "X-Tenant-Env");
    await user.type(screen.getByLabelText("Header 1 value"), "prod");

    await user.click(screen.getByRole("button", { name: "Create endpoint" }));

    // One-time secret disclosure appears on list page without navigating away
    const dialog = await screen.findByRole("dialog", {
      name: "Endpoint signing secret created",
    });
    expect(dialog).toBeInTheDocument();
    const secretInput = screen.getByTestId(
      "one-time-secret-value",
    ) as HTMLInputElement;
    expect(secretInput.value === EP_CREATED_SECRET).toBe(true);

    // Secret must never enter QueryCache, MutationCache, storage, or URL
    assertSecretNotLeaked(capturedQC, EP_CREATED_SECRET);

    // Detail cache must be seeded with metadata + ETag ONLY (no secret)
    const cachedDetail = capturedQC?.getQueryData<{
      endpoint: Endpoint;
      etag?: string;
    }>(orgKeys.endpointDetail(ORG_ACTIVE_OWNER.organization_id, EP_1.id));
    expect(cachedDetail).toEqual({
      endpoint: EP_1,
      etag: '"hf1-created-etag-1"',
    });

    // Dismiss disclosure -> secret wiped from DOM and detail link shown
    await user.click(
      screen.getByRole("button", { name: "I have saved this secret" }),
    );
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.innerHTML.includes(EP_CREATED_SECRET)).toBe(false);

    const createdBanner = screen.getByTestId("endpoint-created-banner");
    expect(
      within(createdBanner).getByRole("link", { name: "View endpoint details" }),
    ).toHaveAttribute(
      "href",
      `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
    );

    // Create a second endpoint and verify org switch immediately clears the open secret disclosure
    await user.click(screen.getByRole("button", { name: "New endpoint" }));
    await user.type(screen.getByLabelText("Name"), "Org Switch Hook");
    await user.type(
      screen.getByLabelText("Destination URL (HTTPS)"),
      "https://hooks.example.com/switch",
    );
    await user.click(screen.getByRole("button", { name: "Create endpoint" }));
    await screen.findByTestId("one-time-secret-disclosure");
    expect(
      document.body.innerHTML.includes(
        "whsec_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB2=",
      ),
    ).toBe(true);

    await act(async () => {
      await authApi.switchOrganization(ORG_ACTIVE_MEMBER.organization_id);
    });
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(
      document.body.innerHTML.includes(
        "whsec_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB2=",
      ),
    ).toBe(false);

    // Navigate to Org B endpoints via "Stay in Acme Active Member" -> Endpoints link, create an endpoint, and verify logout clears open disclosure
    await user.click(
      screen.getByRole("button", { name: /Stay in Acme Active Member/i }),
    );
    await user.click(screen.getByRole("link", { name: "Endpoints" }));
    await screen.findByRole("button", { name: "New endpoint" });
    await user.click(screen.getByRole("button", { name: "New endpoint" }));
    await user.type(screen.getByLabelText("Name"), "Logout Hook");
    await user.type(
      screen.getByLabelText("Destination URL (HTTPS)"),
      "https://hooks.example.com/logout",
    );
    await user.click(screen.getByRole("button", { name: "Create endpoint" }));
    await screen.findByTestId("one-time-secret-disclosure");

    await act(async () => {
      await authApi.logout();
    });
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(
      document.body.innerHTML.includes(
        "whsec_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB3=",
      ),
    ).toBe(false);
  });

  it("maps backend validation, conflict, rate-limit, and secret-provider errors on create", async () => {
    const user = userEvent.setup();
    const responses: Response[] = [
      problemResp(
        {
          status: 400,
          code: "invalid_url",
          title: "Bad Request",
          detail: "url resolves to a prohibited address",
          field: "url",
        },
        { "X-Request-Id": "req-ssrf" },
      ),
      problemResp(
        {
          status: 400,
          code: "invalid_headers",
          title: "Bad Request",
          detail: "header name is not allowed",
          field: "http_headers",
        },
        { "X-Request-Id": "req-hdr" },
      ),
      problemResp(
        {
          status: 409,
          code: "endpoint_name_conflict",
          title: "Conflict",
          detail: "a live endpoint with this name already exists",
        },
        { "X-Request-Id": "req-dup" },
      ),
      problemResp(
        {
          status: 409,
          code: "active_endpoint_cap",
          title: "Conflict",
          detail: "the organization has reached its active endpoint limit",
        },
        { "X-Request-Id": "req-cap" },
      ),
      problemResp(
        {
          status: 429,
          code: "rate_limit_exceeded",
          title: "Too Many Requests",
          detail: "rate limit exceeded",
        },
        { "Retry-After": "30", "X-Request-Id": "req-429" },
      ),
      problemResp(
        {
          status: 503,
          code: "secret_provider_unavailable",
          title: "Service Unavailable",
          detail: "the secret provider is temporarily unavailable",
        },
        { "X-Request-Id": "req-503" },
      ),
    ];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (url.includes("/endpoints") && method === "GET") {
        return Promise.resolve(jsonResp({ endpoints: [] }));
      }
      if (url.endsWith("/endpoints") && method === "POST") {
        return Promise.resolve(
          responses.shift() ?? new Response(null, { status: 500 }),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints`]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoints-empty");
    await user.click(screen.getByRole("button", { name: "New endpoint" }));
    await user.type(screen.getByLabelText("Name"), "Test Hook");
    await user.type(
      screen.getByLabelText("Destination URL (HTTPS)"),
      "https://internal.example.com/hook",
    );

    const submit = screen.getByRole("button", { name: "Create endpoint" });

    // 1. SSRF / invalid_url
    await user.click(submit);
    await waitFor(() =>
      expect(screen.getByTestId("api-request-id")).toHaveTextContent("req-ssrf"),
    );
    expect(screen.getByLabelText("Destination URL (HTTPS)")).toHaveAttribute(
      "aria-invalid",
      "true",
    );

    // 2. invalid_headers
    await user.click(submit);
    await waitFor(() =>
      expect(screen.getByTestId("api-request-id")).toHaveTextContent("req-hdr"),
    );
    expect(screen.getByTestId("api-error-field")).toHaveTextContent("http_headers");

    // 3. endpoint_name_conflict
    await user.click(submit);
    await waitFor(() =>
      expect(screen.getByTestId("api-request-id")).toHaveTextContent("req-dup"),
    );
    expect(
      screen.getByText(/live endpoint with this name already exists/i),
    ).toBeInTheDocument();

    // 4. active_endpoint_cap
    await user.click(submit);
    await waitFor(() =>
      expect(screen.getByTestId("api-request-id")).toHaveTextContent("req-cap"),
    );

    // 5. 429 rate limit
    await user.click(submit);
    await waitFor(() =>
      expect(screen.getByTestId("rate-limit-notice")).toHaveTextContent(
        "Wait 30 seconds before trying again.",
      ),
    );

    // 6. 503 secret provider unavailable
    await user.click(submit);
    await waitFor(() =>
      expect(screen.getByTestId("api-request-id")).toHaveTextContent("req-503"),
    );
    expect(
      screen.getByText(/secret provider is temporarily unavailable/i),
    ).toBeInTheDocument();
  });

  it("blocks closing/reopening create form while POST is pending and never flashes empty state during org transition (F16F3A2-02, F16F3A2-05)", async () => {
    const user = userEvent.setup();
    let resolveCreate!: (resp: Response) => void;
    let resolveSwitch!: (resp: Response) => void;
    let postCount = 0;
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe(
              [ORG_ACTIVE_OWNER, ORG_ACTIVE_MEMBER],
              activeOrg,
              `sess-${activeOrg}`,
            ),
          ),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return new Promise<Response>((resolve) => {
          resolveSwitch = resolve;
        });
      }
      if (url.includes("/endpoints?page_size=25") && method === "GET") {
        return Promise.resolve(jsonResp({ endpoints: [] }));
      }
      if (url.endsWith("/endpoints") && method === "POST") {
        postCount += 1;
        return new Promise<Response>((resolve) => {
          resolveCreate = resolve;
        });
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints`]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoints-empty");
    await user.click(screen.getByRole("button", { name: "New endpoint" }));
    await user.type(screen.getByLabelText("Name"), "Pending Hook");
    await user.type(
      screen.getByLabelText("Destination URL (HTTPS)"),
      "https://hooks.example.com/pending",
    );
    await user.click(screen.getByRole("button", { name: "Create endpoint" }));

    // While POST is pending, Close toggle, Cancel, and Submit are all disabled
    const closeToggle = screen.getByRole("button", {
      name: "Close create form",
    });
    const cancelBtn = screen.getByRole("button", { name: "Cancel" });
    const submitBtn = screen.getByRole("button", { name: "Creating…" });
    expect(closeToggle).toBeDisabled();
    expect(cancelBtn).toBeDisabled();
    expect(submitBtn).toBeDisabled();

    // Attempting to click disabled controls keeps panel mounted and submits no second POST
    await user.click(closeToggle);
    await user.click(cancelBtn);
    expect(screen.getByTestId("create-endpoint-panel")).toBeInTheDocument();
    expect(postCount).toBe(1);

    await act(async () => {
      resolveCreate(
        jsonResp(
          { ...EP_1, name: "Pending Hook", secret: EP_CREATED_SECRET },
          201,
          { ETag: '"hf1-pending"' },
        ),
      );
      await Promise.resolve();
    });
    await screen.findByTestId("one-time-secret-disclosure");
    await user.click(
      screen.getByRole("button", { name: "I have saved this secret" }),
    );

    // During org switch transition (canQueryOrganization is false), empty state is never rendered
    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_ACTIVE_MEMBER.organization_id,
    );
    expect(screen.queryByTestId("endpoints-empty")).not.toBeInTheDocument();

    activeOrg = ORG_ACTIVE_MEMBER.organization_id;
    await act(async () => {
      resolveSwitch(
        jsonResp({
          session_id: `sess-${ORG_ACTIVE_MEMBER.organization_id}`,
          active_organization_id: ORG_ACTIVE_MEMBER.organization_id,
          role: "member",
        }),
      );
    });
  });

  it("renders loading instead of empty state when EndpointsListPage is in a disabled/pending org transition (F16F3A2-05)", async () => {
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let resolveSwitch: ((resp: Response) => void) | undefined;
    let listAuthApi!: ReturnType<typeof useAuth>;

    function ListAuthCapture() {
      listAuthApi = useAuth();
      return null;
    }

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe(
              [ORG_ACTIVE_OWNER, ORG_ACTIVE_MEMBER],
              activeOrg,
              `sess-${activeOrg}`,
            ),
          ),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return new Promise<Response>((resolve) => {
          resolveSwitch = resolve;
        });
      }
      if (url.includes("/endpoints?page_size=25") && method === "GET") {
        return Promise.resolve(jsonResp({ endpoints: [] }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter>
        <AppProviders client={client}>
          <ListAuthCapture />
          <EndpointsListPage />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoints-empty");

    let pendingSwitch!: Promise<unknown>;
    act(() => {
      pendingSwitch = listAuthApi.switchOrganization(
        ORG_ACTIVE_MEMBER.organization_id,
      );
    });

    // While canQueryOrganization is false during org transition, empty state must NOT render
    await waitFor(() => {
      expect(screen.getByTestId("endpoints-loading")).toBeInTheDocument();
      expect(screen.queryByTestId("endpoints-empty")).not.toBeInTheDocument();
    });

    await waitFor(() => expect(resolveSwitch).toBeDefined());
    activeOrg = ORG_ACTIVE_MEMBER.organization_id;
    await act(async () => {
      resolveSwitch?.(
        jsonResp({
          session_id: `sess-${ORG_ACTIVE_MEMBER.organization_id}`,
          active_organization_id: ORG_ACTIVE_MEMBER.organization_id,
          role: "member",
        }),
      );
      await pendingSwitch;
    });
  });

  it("prevents out-of-order create responses from overwriting a newer secret disclosure or entering caches (F16F3A2-02)", async () => {
    const user = userEvent.setup();
    const pendingResolvers: Array<(resp: Response) => void> = [];
    let capturedQC: QueryClient | undefined;
    const secret1 = "whsec_1111111111111111111111111111111111111111111=";
    const secret2 = "whsec_2222222222222222222222222222222222222222222=";

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (url.endsWith("/endpoints") && method === "POST") {
        return new Promise<Response>((resolve) => {
          pendingResolvers.push(resolve);
        });
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    function OutOfOrderCreateHarness() {
      const { status } = useAuth();
      const { secret, revealSecret, clearSecret } = useTransientSecret();
      const createMutation = useCreateEndpointMutation(
        ORG_ACTIVE_OWNER.organization_id,
        {
          onSecretCreated: revealSecret,
        },
      );
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <button
            type="button"
            onClick={() =>
              createMutation.mutate({
                name: "First",
                url: "https://hooks.example.com/1",
              })
            }
          >
            Fire create 1
          </button>
          <button
            type="button"
            onClick={() =>
              createMutation.mutate({
                name: "Second",
                url: "https://hooks.example.com/2",
              })
            }
          >
            Fire create 2
          </button>
          <OneTimeSecretDisclosure secret={secret} onDismiss={clearSecret} />
        </div>
      );
    }

    render(
      <MemoryRouter>
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <OutOfOrderCreateHarness />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      ),
    );

    // Fire create #1, then create #2 while #1 is still in flight
    await user.click(screen.getByRole("button", { name: "Fire create 1" }));
    await user.click(screen.getByRole("button", { name: "Fire create 2" }));
    expect(pendingResolvers).toHaveLength(2);

    // Resolve create #2 first -> discloses secret2
    await act(async () => {
      pendingResolvers[1]?.(
        jsonResp({ ...EP_2, secret: secret2 }, 201, { ETag: '"hf1-2"' }),
      );
      await Promise.resolve();
    });
    const input = (await screen.findByTestId(
      "one-time-secret-value",
    )) as HTMLInputElement;
    expect(input.value === secret2).toBe(true);

    // Now resolve older create #1 -> must NOT overwrite secret2
    await act(async () => {
      pendingResolvers[0]?.(
        jsonResp({ ...EP_1, secret: secret1 }, 201, { ETag: '"hf1-1"' }),
      );
      await Promise.resolve();
    });
    expect(
      (screen.getByTestId("one-time-secret-value") as HTMLInputElement).value ===
        secret2,
    ).toBe(true);
    assertSecretNotLeaked(capturedQC, secret1);
    assertSecretNotLeaked(capturedQC, secret2);
  });
});

describe("Endpoint Detail, PATCH/ETag Conflicts, Pause/Activate & Delete (Phase 16F-3A-2)", () => {
  it("renders canonical fields, sends minimal PATCH with strong If-Match, chains fresh ETags across edit/pause/activate", async () => {
    const user = userEvent.setup();
    let currentEndpoint: Endpoint = { ...EP_1 };
    let currentETag = '"hf1-v1"';
    const patchCalls: Array<{ ifMatch: string | null; body: unknown }> = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "GET"
      ) {
        return Promise.resolve(
          jsonResp(currentEndpoint, 200, { ETag: currentETag }),
        );
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "PATCH"
      ) {
        const headers = init?.headers as Headers;
        const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
        patchCalls.push({ ifMatch: headers.get("If-Match"), body });
        currentEndpoint = {
          ...currentEndpoint,
          ...(body["name"] !== undefined ? { name: String(body["name"]) } : {}),
          ...("description" in body
            ? { description: body["description"] as string | null }
            : {}),
          ...(body["url"] !== undefined ? { url: String(body["url"]) } : {}),
          ...(body["http_headers"] !== undefined
            ? { http_headers: body["http_headers"] as Record<string, string> }
            : {}),
          ...(body["status"] !== undefined
            ? { status: body["status"] as "active" | "paused" }
            : {}),
        };
        currentETag = `"hf1-v${patchCalls.length + 1}"`;
        return Promise.resolve(
          jsonResp(currentEndpoint, 200, { ETag: currentETag }),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    const details = await screen.findByTestId("endpoint-canonical-details");
    expect(details).toHaveTextContent(EP_1.id);
    expect(details).toHaveTextContent("hmac_sha256");
    expect(details).toHaveTextContent("x-tenant-env: prod");

    // Save button disabled when no changes exist (prevents empty PATCH)
    expect(screen.getByRole("button", { name: "Save changes" })).toBeDisabled();

    // Clear description and clear all headers -> minimal PATCH sends description: null and http_headers: {}
    await user.clear(screen.getByLabelText("Description (optional)"));
    await user.click(screen.getByRole("button", { name: "Clear all headers" }));
    await user.click(screen.getByRole("button", { name: "Save changes" }));

    await waitFor(() =>
      expect(screen.getByTestId("endpoint-save-status")).toHaveTextContent(
        "Saved changes",
      ),
    );
    expect(patchCalls[0]).toEqual({
      ifMatch: '"hf1-v1"',
      body: { description: null, http_headers: {} },
    });

    // Pause endpoint -> uses fresh ETag '"hf1-v2"'
    await user.click(screen.getByRole("button", { name: "Pause endpoint" }));
    await waitFor(() =>
      expect(screen.getByTestId("endpoint-detail-status")).toHaveTextContent(
        "paused",
      ),
    );
    expect(patchCalls[1]).toEqual({
      ifMatch: '"hf1-v2"',
      body: { status: "paused" },
    });

    // Activate endpoint -> uses fresh ETag '"hf1-v3"'
    await user.click(screen.getByRole("button", { name: "Activate endpoint" }));
    await waitFor(() =>
      expect(screen.getByTestId("endpoint-detail-status")).toHaveTextContent(
        "active",
      ),
    );
    expect(patchCalls[2]).toEqual({
      ifMatch: '"hf1-v3"',
      body: { status: "active" },
    });
  });

  it("handles 412 conflict without auto-retry, supports manual reload to fresh ETag, and recovers from 428 / invalid_if_match", async () => {
    const user = userEvent.setup();
    let getCount = 0;
    let patchCount = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "GET"
      ) {
        getCount += 1;
        if (getCount === 1) {
          return Promise.resolve(jsonResp(EP_1, 200, { ETag: '"hf1-stale"' }));
        }
        return Promise.resolve(
          jsonResp(
            { ...EP_1, name: "Server Updated Name" },
            200,
            { ETag: '"hf1-fresh"' },
          ),
        );
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "PATCH"
      ) {
        patchCount += 1;
        const headers = init?.headers as Headers;
        if (patchCount === 1) {
          return Promise.resolve(
            problemResp(
              {
                status: 412,
                code: "precondition_failed",
                title: "Precondition Failed",
                detail: "the If-Match validator does not match the current representation",
              },
              { ETag: '"hf1-fresh"', "X-Request-Id": "req-412-ep" },
            ),
          );
        }
        if (patchCount === 2) {
          return Promise.resolve(
            problemResp(
              {
                status: 428,
                code: "precondition_required",
                title: "Precondition Required",
                detail: "this request requires an If-Match header",
              },
              { "X-Request-Id": "req-428-ep" },
            ),
          );
        }
        if (patchCount === 3) {
          return Promise.resolve(
            problemResp(
              {
                status: 400,
                code: "invalid_if_match",
                title: "Bad Request",
                detail: "If-Match must be a strong entity-tag list or *",
              },
              { "X-Request-Id": "req-invalid-ifmatch" },
            ),
          );
        }
        expect(headers.get("If-Match")).toBe('"hf1-fresh"');
        return Promise.resolve(
          jsonResp(
            { ...EP_1, name: "Final Merged Name" },
            200,
            { ETag: '"hf1-final"' },
          ),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");

    // 1. Trigger 412 conflict -> shows PreconditionConflictBanner, zero auto-retries
    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Local Edit");
    await user.click(screen.getByRole("button", { name: "Save changes" }));

    const conflictBanner = await screen.findByTestId(
      "precondition-conflict-banner",
    );
    expect(conflictBanner).toHaveTextContent("Resource was modified");
    expect(within(conflictBanner).getByTestId("api-request-id")).toHaveTextContent(
      "req-412-ep",
    );
    expect(patchCount).toBe(1);

    // Click manual Reload -> refetches latest endpoint + ETag and resets form
    await user.click(
      within(conflictBanner).getByRole("button", {
        name: "Reload latest version",
      }),
    );
    await waitFor(() =>
      expect(screen.getByLabelText("Name")).toHaveValue("Server Updated Name"),
    );

    // 2. Trigger 428 recovery -> shows reload action + Request ID
    await user.clear(screen.getByLabelText("Name"));
    await user.type(screen.getByLabelText("Name"), "Final Merged Name");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(screen.getByTestId("api-request-id")).toHaveTextContent(
        "req-428-ep",
      ),
    );
    await user.click(
      screen.getByRole("button", { name: "Reload latest version" }),
    );
    await waitFor(() =>
      expect(screen.getByLabelText("Name")).toHaveValue("Server Updated Name"),
    );

    // 3. Trigger 400 invalid_if_match recovery -> shows reload action + Request ID
    await user.clear(screen.getByLabelText("Name"));
    await user.type(screen.getByLabelText("Name"), "Final Merged Name");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(screen.getByTestId("api-request-id")).toHaveTextContent(
        "req-invalid-ifmatch",
      ),
    );
    await user.click(
      screen.getByRole("button", { name: "Reload latest version" }),
    );
    await waitFor(() =>
      expect(screen.getByLabelText("Name")).toHaveValue("Server Updated Name"),
    );

    // 4. Final save succeeds with fresh ETag
    await user.clear(screen.getByLabelText("Name"));
    await user.type(screen.getByLabelText("Name"), "Final Merged Name");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(screen.getByTestId("endpoint-save-status")).toHaveTextContent(
        "Final Merged Name",
      ),
    );
  });

  it("preserves unsaved form edits and snapshotted working ETag across background detail refetches (F16F3A2-03)", async () => {
    const user = userEvent.setup();
    let capturedQC: QueryClient | undefined;
    let detailGetCount = 0;
    const sentIfMatches: Array<string | null> = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "GET"
      ) {
        detailGetCount += 1;
        if (detailGetCount === 1) {
          return Promise.resolve(jsonResp(EP_1, 200, { ETag: '"hf1-v1"' }));
        }
        return Promise.resolve(
          jsonResp(
            { ...EP_1, name: "Concurrent Server Edit" },
            200,
            { ETag: '"hf1-v2"' },
          ),
        );
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "PATCH"
      ) {
        const headers = init?.headers as Headers;
        sentIfMatches.push(headers.get("If-Match"));
        if (headers.get("If-Match") === '"hf1-v1"') {
          return Promise.resolve(
            problemResp(
              {
                status: 412,
                code: "precondition_failed",
                title: "Precondition Failed",
                detail: "the If-Match validator does not match the current representation",
              },
              { ETag: '"hf1-v2"', "X-Request-Id": "req-bg-412" },
            ),
          );
        }
        return Promise.resolve(
          jsonResp(
            { ...EP_1, name: "Reapplied Edit" },
            200,
            { ETag: '"hf1-v3"' },
          ),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");

    // 1. Enter unsaved edits
    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "My Unsaved Draft");

    // 2. Simulate background detail refetch returning a newer server version and ETag
    await act(async () => {
      await capturedQC?.refetchQueries({
        queryKey: orgKeys.endpointDetail(
          ORG_ACTIVE_OWNER.organization_id,
          EP_1.id,
        ),
      });
    });

    // 3. Unsaved form values must remain untouched
    expect(screen.getByLabelText("Name")).toHaveValue("My Unsaved Draft");

    // 4. Submit uses original snapshotted working ETag ('"hf1-v1"'), producing expected 412 conflict
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    const conflictBanner = await screen.findByTestId(
      "precondition-conflict-banner",
    );
    expect(sentIfMatches).toEqual(['"hf1-v1"']);

    // 5. Explicit manual reload resets form to fresh server state and ETag '"hf1-v2"'
    await user.click(
      within(conflictBanner).getByRole("button", {
        name: "Reload latest version",
      }),
    );
    await waitFor(() =>
      expect(screen.getByLabelText("Name")).toHaveValue(
        "Concurrent Server Edit",
      ),
    );
    await user.clear(screen.getByLabelText("Name"));
    await user.type(screen.getByLabelText("Name"), "Reapplied Edit");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(screen.getByTestId("endpoint-save-status")).toHaveTextContent(
        "Reapplied Edit",
      ),
    );
    expect(sentIfMatches).toEqual(['"hf1-v1"', '"hf1-v2"']);
  });

  it("handles initial 404, missing ETag prevention/recovery, and DeleteEndpointDialog keyboard focus management (F16F3A2-06)", async () => {
    const user = userEvent.setup();
    let mode: "404" | "no-etag" | "with-etag" = "404";

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "GET"
      ) {
        if (mode === "404") {
          return Promise.resolve(
            problemResp({
              status: 404,
              code: "not_found",
              title: "Not Found",
              detail: "resource not found",
            }),
          );
        }
        if (mode === "no-etag") {
          return Promise.resolve(jsonResp(EP_1, 200));
        }
        return Promise.resolve(jsonResp(EP_1, 200, { ETag: '"hf1-recovered"' }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    // 1. Initial GET 404 renders Endpoint not found
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await screen.findByTestId("endpoint-not-found");
    cleanup();

    // 2. Missing ETag disables PATCH actions and allows explicit reload recovery
    mode = "no-etag";
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    const missingBanner = await screen.findByTestId("endpoint-missing-etag");
    expect(screen.getByRole("button", { name: "Pause endpoint" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Save changes" })).toBeDisabled();

    mode = "with-etag";
    await user.click(
      within(missingBanner).getByRole("button", {
        name: "Reload latest version",
      }),
    );
    await waitFor(() =>
      expect(
        screen.queryByTestId("endpoint-missing-etag"),
      ).not.toBeInTheDocument(),
    );
    expect(screen.getByRole("button", { name: "Pause endpoint" })).toBeEnabled();

    // 3. DeleteEndpointDialog Escape, Tab/Shift+Tab containment, and focus restoration
    const deleteTrigger = screen.getByRole("button", {
      name: "Delete endpoint",
    });
    await user.click(deleteTrigger);

    const dialog = screen.getByTestId("delete-endpoint-dialog");
    expect(dialog).toHaveFocus();

    const cancelBtn = within(dialog).getByRole("button", { name: "Cancel" });
    const confirmBtn = within(dialog).getByRole("button", {
      name: "Confirm delete",
    });

    // Shift+Tab from dialog wraps to last focusable control (Confirm delete)
    await user.tab({ shift: true });
    expect(confirmBtn).toHaveFocus();

    // Tab from last wraps to first (Cancel)
    await user.tab();
    expect(cancelBtn).toHaveFocus();

    // Shift+Tab from first wraps back to last
    await user.tab({ shift: true });
    expect(confirmBtn).toHaveFocus();

    // Focus escaping outside is recaptured on Tab
    act(() => {
      deleteTrigger.focus();
    });
    await user.tab();
    expect(cancelBtn).toHaveFocus();

    // Escape closes dialog and restores focus to Delete endpoint trigger button
    await user.keyboard("{Escape}");
    expect(
      screen.queryByTestId("delete-endpoint-dialog"),
    ).not.toBeInTheDocument();
    expect(deleteTrigger).toHaveFocus();
  });

  it("handles delete confirmation, cancellation, success navigation without refetching deleted detail, and concurrent 404", async () => {
    const user = userEvent.setup();
    let deleteCount = 0;
    let detailGetCount = 0;
    let deleteMode: "success" | "404" = "success";
    let capturedQC: QueryClient | undefined;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "GET"
      ) {
        detailGetCount += 1;
        return Promise.resolve(jsonResp(EP_1, 200, { ETag: '"hf1-v1"' }));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints?page_size=25` &&
        method === "GET"
      ) {
        return Promise.resolve(jsonResp({ endpoints: [] }));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "DELETE"
      ) {
        deleteCount += 1;
        const headers = init?.headers as Headers;
        expect(headers.get("If-Match")).toBeNull();
        if (deleteMode === "404") {
          return Promise.resolve(
            problemResp({
              status: 404,
              code: "not_found",
              title: "Not Found",
              detail: "resource not found",
            }),
          );
        }
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    // 1. Cancel performs no API request; Confirm deletes and navigates to list
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");
    await user.click(screen.getByRole("button", { name: "Delete endpoint" }));
    expect(screen.getByTestId("delete-endpoint-dialog")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(
      screen.queryByTestId("delete-endpoint-dialog"),
    ).not.toBeInTheDocument();
    expect(deleteCount).toBe(0);

    await user.click(screen.getByRole("button", { name: "Delete endpoint" }));
    await user.click(screen.getByRole("button", { name: "Confirm delete" }));

    await screen.findByTestId("endpoints-empty");
    expect(deleteCount).toBe(1);
    // Detail query must NOT be refetched after successful delete
    expect(detailGetCount).toBe(1);
    expect(
      capturedQC?.getQueryData(
        orgKeys.endpointDetail(ORG_ACTIVE_OWNER.organization_id, EP_1.id),
      ),
    ).toBeUndefined();

    // 2. Concurrent 404 renders already-deleted notice cleanly
    cleanup();
    deleteMode = "404";
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");
    await user.click(screen.getByRole("button", { name: "Delete endpoint" }));
    await user.click(screen.getByRole("button", { name: "Confirm delete" }));

    await screen.findByTestId("endpoint-already-deleted");
  });
});

describe("RBAC, Suspended & Archived Organization Restrictions (Phase 16F-3A-2)", () => {
  it("enforces read-only UI for viewer and archived admin, and restricts suspended owner PATCH payloads to metadata only", async () => {
    const user = userEvent.setup();
    const suspendedPatchBodies: Array<Record<string, unknown>> = [];

    const makeMockClient = (org: UserOrganization, endpoint: Endpoint) =>
      createApiClient({
        fetchImpl: vi.fn<typeof fetch>().mockImplementation((input, init) => {
          const url = String(input);
          const method = init?.method ?? "GET";
          if (url === "/v1/auth/me") {
            return Promise.resolve(jsonResp(makeMe([org], org.organization_id)));
          }
          if (url.endsWith(`/endpoints?page_size=25`) && method === "GET") {
            return Promise.resolve(jsonResp({ endpoints: [endpoint] }));
          }
          if (url.endsWith(`/endpoints/${endpoint.id}`) && method === "GET") {
            return Promise.resolve(
              jsonResp(endpoint, 200, { ETag: '"hf1-v1"' }),
            );
          }
          if (url.endsWith(`/endpoints/${endpoint.id}`) && method === "PATCH") {
            const body = JSON.parse(String(init?.body)) as Record<
              string,
              unknown
            >;
            suspendedPatchBodies.push(body);
            return Promise.resolve(
              jsonResp(
                { ...endpoint, ...body },
                200,
                { ETag: '"hf1-v2"' },
              ),
            );
          }
          return Promise.resolve(new Response(null, { status: 404 }));
        }),
      });

    // 1. Viewer in active org: no Create on list, read-only on detail
    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_VIEWER.organization_id}/endpoints`]}
      >
        <AppProviders client={makeMockClient(ORG_ACTIVE_VIEWER, EP_1)}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await screen.findByTestId("endpoints-table");
    expect(
      screen.queryByRole("button", { name: "New endpoint" }),
    ).not.toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "Billing Events" }));
    await screen.findByTestId("endpoint-readonly-notice");
    expect(
      screen.queryByRole("button", { name: "Pause endpoint" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Delete endpoint" }),
    ).not.toBeInTheDocument();
    cleanup();

    // 2. Archived admin: strictly read-only
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ARCHIVED_ADMIN.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={makeMockClient(ORG_ARCHIVED_ADMIN, EP_1)}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await screen.findByTestId("endpoint-readonly-notice");
    expect(
      screen.queryByRole("button", { name: "Pause endpoint" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Delete endpoint" }),
    ).not.toBeInTheDocument();
    cleanup();

    // 3. Suspended owner on paused endpoint: no Create, Activate disabled, URL/headers disabled,
    // metadata PATCH NEVER includes url or http_headers
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_SUSPENDED_OWNER.organization_id}/endpoints`,
        ]}
      >
        <AppProviders client={makeMockClient(ORG_SUSPENDED_OWNER, EP_2)}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await screen.findByTestId("endpoints-table");
    expect(
      screen.queryByRole("button", { name: "New endpoint" }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("link", { name: "Orders Events" }));
    await screen.findByTestId("endpoint-canonical-details");

    expect(
      screen.getByRole("button", { name: "Activate endpoint" }),
    ).toBeDisabled();
    expect(
      screen.getByRole("button", { name: "Delete endpoint" }),
    ).toBeEnabled();
    expect(screen.getByLabelText("Destination URL (HTTPS)")).toBeDisabled();
    expect(screen.getByRole("button", { name: "Add header" })).toBeDisabled();

    const nameInput = screen.getByLabelText("Name");
    await user.clear(nameInput);
    await user.type(nameInput, "Orders Events Renamed");
    await user.click(screen.getByRole("button", { name: "Save changes" }));

    await waitFor(() => expect(suspendedPatchBodies).toHaveLength(1));
    expect(suspendedPatchBodies[0]).toEqual({
      name: "Orders Events Renamed",
    });
    expect("url" in (suspendedPatchBodies[0] ?? {})).toBe(false);
    expect("http_headers" in (suspendedPatchBodies[0] ?? {})).toBe(false);
    cleanup();

    // 4. Suspended owner on ACTIVE endpoint can Pause (PATCH { status: "paused" })
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_SUSPENDED_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={makeMockClient(ORG_SUSPENDED_OWNER, EP_1)}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await screen.findByTestId("endpoint-canonical-details");
    await user.click(screen.getByRole("button", { name: "Pause endpoint" }));
    await waitFor(() => expect(suspendedPatchBodies).toHaveLength(2));
    expect(suspendedPatchBodies[1]).toEqual({ status: "paused" });
    cleanup();

    // 5. Active member has full create, edit, pause, and delete permissions
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_MEMBER.organization_id}/endpoints`,
        ]}
      >
        <AppProviders client={makeMockClient(ORG_ACTIVE_MEMBER, EP_1)}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    await screen.findByTestId("endpoints-table");
    expect(
      screen.getByRole("button", { name: "New endpoint" }),
    ).toBeEnabled();
    await user.click(screen.getByRole("link", { name: "Billing Events" }));
    await screen.findByTestId("endpoint-canonical-details");
    expect(screen.getByLabelText("Destination URL (HTTPS)")).toBeEnabled();
    expect(screen.getByRole("button", { name: "Pause endpoint" })).toBeEnabled();
    expect(screen.getByRole("button", { name: "Delete endpoint" })).toBeEnabled();
  });
});

describe("Stale Session & Organization Mutation Races (Phase 16F-3A-2)", () => {
  it("ignores in-flight create completion after organization switch so secret is never revealed and caches stay isolated", async () => {
    const user = userEvent.setup();
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let resolveCreate!: (resp: Response) => void;
    let capturedQC: QueryClient | undefined;
    let authApi!: ReturnType<typeof useAuth>;

    function AuthCapture() {
      authApi = useAuth();
      return null;
    }

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe(
              [ORG_ACTIVE_OWNER, ORG_ACTIVE_MEMBER],
              activeOrg,
              `sess-${activeOrg}`,
            ),
          ),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        activeOrg = ORG_ACTIVE_MEMBER.organization_id;
        return Promise.resolve(
          jsonResp({
            session_id: `sess-${ORG_ACTIVE_MEMBER.organization_id}`,
            active_organization_id: ORG_ACTIVE_MEMBER.organization_id,
            role: "member",
          }),
        );
      }
      if (url.includes("/endpoints?page_size=25") && method === "GET") {
        return Promise.resolve(jsonResp({ endpoints: [] }));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints` &&
        method === "POST"
      ) {
        return new Promise<Response>((resolve) => {
          resolveCreate = resolve;
        });
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints`]}
      >
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <AuthCapture />
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoints-empty");
    await user.click(screen.getByRole("button", { name: "New endpoint" }));
    await user.type(screen.getByLabelText("Name"), "Stale Hook");
    await user.type(
      screen.getByLabelText("Destination URL (HTTPS)"),
      "https://hooks.example.com/stale",
    );
    await user.click(screen.getByRole("button", { name: "Create endpoint" }));

    // Switch org while POST is still in flight
    await act(async () => {
      await authApi.switchOrganization(ORG_ACTIVE_MEMBER.organization_id);
    });

    // Resolve stale POST from Org A
    await act(async () => {
      resolveCreate(
        jsonResp(
          { ...EP_1, name: "Stale Hook", secret: EP_CREATED_SECRET },
          201,
          { ETag: '"hf1-stale-create"' },
        ),
      );
      await Promise.resolve();
    });

    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByTestId("endpoint-created-banner"),
    ).not.toBeInTheDocument();
    expect(document.body.innerHTML.includes(EP_CREATED_SECRET)).toBe(false);
    assertSecretNotLeaked(capturedQC, EP_CREATED_SECRET);
  });

  it("ignores in-flight PATCH and DELETE completions after organization switch or logout", async () => {
    const user = userEvent.setup();
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let resolvePatch!: (resp: Response) => void;
    let resolveDelete!: (resp: Response) => void;
    let capturedQC: QueryClient | undefined;
    let authApi!: ReturnType<typeof useAuth>;

    function AuthCapture() {
      authApi = useAuth();
      return null;
    }

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe(
              [ORG_ACTIVE_OWNER, ORG_ACTIVE_MEMBER],
              activeOrg,
              `sess-${activeOrg}`,
            ),
          ),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        activeOrg = ORG_ACTIVE_MEMBER.organization_id;
        return Promise.resolve(
          jsonResp({
            session_id: `sess-${ORG_ACTIVE_MEMBER.organization_id}`,
            active_organization_id: ORG_ACTIVE_MEMBER.organization_id,
            role: "member",
          }),
        );
      }
      if (url === "/v1/auth/logout") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "GET"
      ) {
        return Promise.resolve(jsonResp(EP_1, 200, { ETag: '"hf1-v1"' }));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "PATCH"
      ) {
        return new Promise<Response>((resolve) => {
          resolvePatch = resolve;
        });
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "DELETE"
      ) {
        return new Promise<Response>((resolve) => {
          resolveDelete = resolve;
        });
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    // 1. Stale PATCH after org switch must not populate Org A detail cache or show saved banner
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <AuthCapture />
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");
    await user.click(screen.getByRole("button", { name: "Pause endpoint" }));

    await act(async () => {
      await authApi.switchOrganization(ORG_ACTIVE_MEMBER.organization_id);
    });

    await act(async () => {
      resolvePatch(
        jsonResp({ ...EP_1, status: "paused" }, 200, { ETag: '"hf1-v2"' }),
      );
      await Promise.resolve();
    });

    expect(screen.queryByTestId("endpoint-save-status")).not.toBeInTheDocument();
    expect(
      capturedQC?.getQueryData(
        orgKeys.endpointDetail(ORG_ACTIVE_OWNER.organization_id, EP_1.id),
      ),
    ).toBeUndefined();

    // 2. Stale DELETE after logout must not navigate to old org endpoints page
    cleanup();
    activeOrg = ORG_ACTIVE_OWNER.organization_id;
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={client}>
          <AuthCapture />
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");
    await user.click(screen.getByRole("button", { name: "Delete endpoint" }));
    await user.click(screen.getByRole("button", { name: "Confirm delete" }));

    await act(async () => {
      await authApi.logout();
    });

    await act(async () => {
      resolveDelete(new Response(null, { status: 204 }));
      await Promise.resolve();
    });

    // User remains on /login rather than being navigated to /orgs/<oldOrg>/endpoints
    await screen.findByRole("heading", { name: /sign in/i });
  });

  it("ignores in-flight create completion after logout so secret is never disclosed or cached (F16F3A2-02, F16F3A2-06)", async () => {
    const user = userEvent.setup();
    let resolveCreate!: (resp: Response) => void;
    let capturedQC: QueryClient | undefined;
    let authApi!: ReturnType<typeof useAuth>;

    function AuthCapture() {
      authApi = useAuth();
      return null;
    }

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (url === "/v1/auth/logout") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      if (url.includes("/endpoints?page_size=25") && method === "GET") {
        return Promise.resolve(jsonResp({ endpoints: [] }));
      }
      if (url.endsWith("/endpoints") && method === "POST") {
        return new Promise<Response>((resolve) => {
          resolveCreate = resolve;
        });
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints`]}
      >
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <AuthCapture />
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoints-empty");
    await user.click(screen.getByRole("button", { name: "New endpoint" }));
    await user.type(screen.getByLabelText("Name"), "Post-Logout Hook");
    await user.type(
      screen.getByLabelText("Destination URL (HTTPS)"),
      "https://hooks.example.com/post-logout",
    );
    await user.click(screen.getByRole("button", { name: "Create endpoint" }));

    await act(async () => {
      await authApi.logout();
    });

    await act(async () => {
      resolveCreate(
        jsonResp(
          { ...EP_1, name: "Post-Logout Hook", secret: EP_CREATED_SECRET },
          201,
          { ETag: '"hf1-post-logout"' },
        ),
      );
      await Promise.resolve();
    });

    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.innerHTML.includes(EP_CREATED_SECRET)).toBe(false);
    assertSecretNotLeaked(capturedQC, EP_CREATED_SECRET);
  });

  it("prevents same-organization endpoint A -> B navigation races for in-flight PATCH, DELETE success, and DELETE 404 (F16F3A2-01)", async () => {
    const user = userEvent.setup();
    let resolvePatchA!: (resp: Response) => void;
    let resolveDeleteA!: (resp: Response) => void;
    let capturedQC: QueryClient | undefined;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "GET"
      ) {
        return Promise.resolve(jsonResp(EP_1, 200, { ETag: '"hf1-ep1-v1"' }));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_2.id}` &&
        method === "GET"
      ) {
        return Promise.resolve(jsonResp(EP_2, 200, { ETag: '"hf1-ep2-v1"' }));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "PATCH"
      ) {
        return new Promise<Response>((resolve) => {
          resolvePatchA = resolve;
        });
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}` &&
        method === "DELETE"
      ) {
        return new Promise<Response>((resolve) => {
          resolveDeleteA = resolve;
        });
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    function NavShortcut() {
      return (
        <Link
          to={`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_2.id}`}
        >
          Jump to EP2
        </Link>
      );
    }

    // 1. In-flight PATCH on EP_1 resolving after navigating to EP_2 must not overwrite EP_2 cache or UI
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <NavShortcut />
          <Routes>
            <Route path="*" element={<AppRoutes />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByRole("heading", { name: EP_1.name });
    await user.click(screen.getByRole("button", { name: "Pause endpoint" }));

    // Navigate to EP_2 while EP_1 PATCH is still in flight
    await user.click(screen.getByRole("link", { name: "Jump to EP2" }));
    await screen.findByRole("heading", { name: EP_2.name });

    await act(async () => {
      resolvePatchA(
        jsonResp(
          { ...EP_1, status: "paused" },
          200,
          { ETag: '"hf1-ep1-v2"' },
        ),
      );
      await Promise.resolve();
    });

    // EP_2 UI and cache must remain completely intact (not overwritten with EP_1)
    expect(screen.getByRole("heading", { name: EP_2.name })).toBeInTheDocument();
    expect(screen.queryByTestId("endpoint-save-status")).not.toBeInTheDocument();
    expect(
      capturedQC?.getQueryData(
        orgKeys.endpointDetail(ORG_ACTIVE_OWNER.organization_id, EP_2.id),
      ),
    ).toEqual({ endpoint: EP_2, etag: '"hf1-ep2-v1"' });
    expect(
      capturedQC?.getQueryData(
        orgKeys.endpointDetail(ORG_ACTIVE_OWNER.organization_id, EP_1.id),
      ),
    ).toEqual({
      endpoint: { ...EP_1, status: "paused" },
      etag: '"hf1-ep1-v2"',
    });

    // 2. In-flight DELETE (204) on EP_1 resolving after navigating to EP_2 must not evict EP_2 or navigate away
    cleanup();
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <NavShortcut />
          <Routes>
            <Route path="*" element={<AppRoutes />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByRole("heading", { name: EP_1.name });
    await user.click(screen.getByRole("button", { name: "Delete endpoint" }));
    await user.click(screen.getByRole("button", { name: "Confirm delete" }));

    await user.click(screen.getByRole("link", { name: "Jump to EP2" }));
    await screen.findByRole("heading", { name: EP_2.name });

    await act(async () => {
      resolveDeleteA(new Response(null, { status: 204 }));
      await Promise.resolve();
    });

    // User stays on EP_2 and EP_2's cache is preserved while EP_1's cache is removed
    expect(screen.getByRole("heading", { name: EP_2.name })).toBeInTheDocument();
    expect(
      capturedQC?.getQueryData(
        orgKeys.endpointDetail(ORG_ACTIVE_OWNER.organization_id, EP_2.id),
      ),
    ).toEqual({ endpoint: EP_2, etag: '"hf1-ep2-v1"' });
    expect(
      capturedQC?.getQueryData(
        orgKeys.endpointDetail(ORG_ACTIVE_OWNER.organization_id, EP_1.id),
      ),
    ).toBeUndefined();

    // 3. In-flight DELETE (404) on EP_1 resolving after navigating to EP_2 must not mark EP_2 as deleted
    cleanup();
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <NavShortcut />
          <Routes>
            <Route path="*" element={<AppRoutes />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByRole("heading", { name: EP_1.name });
    await user.click(screen.getByRole("button", { name: "Delete endpoint" }));
    await user.click(screen.getByRole("button", { name: "Confirm delete" }));

    await user.click(screen.getByRole("link", { name: "Jump to EP2" }));
    await screen.findByRole("heading", { name: EP_2.name });

    await act(async () => {
      resolveDeleteA(
        problemResp({
          status: 404,
          code: "not_found",
          title: "Not Found",
          detail: "resource not found",
        }),
      );
      await Promise.resolve();
    });

    expect(
      screen.queryByTestId("endpoint-already-deleted"),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("heading", { name: EP_2.name })).toBeInTheDocument();
    expect(
      capturedQC?.getQueryData(
        orgKeys.endpointDetail(ORG_ACTIVE_OWNER.organization_id, EP_2.id),
      ),
    ).toEqual({ endpoint: EP_2, etag: '"hf1-ep2-v1"' });
  });

  it("does not stick disclosure state when a create POST resolves during a cross-tab org_switch_started that aborts in the same org (F16F3A2R-01)", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const user = userEvent.setup({
        advanceTimers: vi.advanceTimersByTime,
      });

      const listeners = new Set<(message: AuthBroadcastMessage) => void>();
      const coordinator: AuthBroadcastCoordinator & {
        emit: (message: AuthBroadcastMessage) => void;
      } = {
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

      const secret1 = "whsec_CROSS_TAB_RACE_FIRST_SECRET_1111111111111111";
      const secret2 = "whsec_CROSS_TAB_RACE_SECOND_SECRET_222222222222222";
      const createdEp1: Endpoint = {
        id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e701",
        name: "Cross-Tab Race Endpoint 1",
        description: null,
        url: "https://hooks.example.com/race-1",
        status: "active",
        signing_scheme: "hmac_sha256",
        http_headers: {},
      };
      const createdEp2: Endpoint = {
        id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e702",
        name: "Post-Recovery Endpoint 2",
        description: null,
        url: "https://hooks.example.com/race-2",
        status: "active",
        signing_scheme: "hmac_sha256",
        http_headers: {},
      };

      const endpointsList: Endpoint[] = [EP_1];
      let postCount = 0;
      let resolveFirstPost!: (resp: Response) => void;
      let capturedQC: QueryClient | undefined;

      const mockFetch = vi
        .fn<typeof fetch>()
        .mockImplementation((input, init) => {
          const url = String(input);
          const method = init?.method ?? "GET";
          if (url === "/v1/auth/me") {
            return Promise.resolve(
              jsonResp(
                makeMe(
                  [ORG_ACTIVE_OWNER, ORG_ACTIVE_MEMBER],
                  ORG_ACTIVE_OWNER.organization_id,
                ),
              ),
            );
          }
          if (
            url.startsWith(
              `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints`,
            ) &&
            method === "GET"
          ) {
            return Promise.resolve(jsonResp({ endpoints: [...endpointsList] }));
          }
          if (
            url ===
              `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints` &&
            method === "POST"
          ) {
            postCount += 1;
            if (postCount === 1) {
              return new Promise<Response>((resolve) => {
                resolveFirstPost = resolve;
              });
            }
            endpointsList.unshift(createdEp2);
            return Promise.resolve(
              jsonResp(
                { ...createdEp2, secret: secret2 },
                201,
                { ETag: '"hf1-ep-702"' },
              ),
            );
          }
          return Promise.resolve(new Response(null, { status: 404 }));
        });

      const client = createApiClient({ fetchImpl: mockFetch });

      render(
        <MemoryRouter
          initialEntries={[
            `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints`,
          ]}
        >
          <AppProviders
            client={client}
            broadcastCoordinator={coordinator}
            onQueryClientReady={(qc) => {
              capturedQC = qc;
            }}
          >
            <EndpointsListPage />
          </AppProviders>
        </MemoryRouter>,
      );

      await screen.findByText(EP_1.name);

      // 1. Start endpoint creation #1 (POST remains in flight)
      await user.click(screen.getByRole("button", { name: "New endpoint" }));
      await user.type(screen.getByLabelText("Name"), createdEp1.name);
      await user.type(
        screen.getByLabelText("Destination URL (HTTPS)"),
        createdEp1.url,
      );
      await user.click(
        screen.getByRole("button", { name: "Create endpoint" }),
      );
      await waitFor(() => expect(postCount).toBe(1));

      // 2. Peer tab broadcasts auth:org_switch_started -> enters transition without advancing sessionEpoch
      await act(async () => {
        coordinator.emit({
          type: "auth:org_switch_started",
          sourceTabId: "peer-tab",
          timestamp: Date.now(),
        });
        await Promise.resolve();
      });

      // Transition is active: list view switches to loading while canQueryOrganization is false
      await screen.findByTestId("endpoints-loading");

      // 3. POST #1 resolves while the cross-tab transition is active
      endpointsList.unshift(createdEp1);
      await act(async () => {
        resolveFirstPost(
          jsonResp(
            { ...createdEp1, secret: secret1 },
            201,
            { ETag: '"hf1-ep-701"' },
          ),
        );
        await Promise.resolve();
      });

      // Secret #1 must NOT be disclosed during the transition or leaked to caches/storage
      expect(
        screen.queryByTestId("one-time-secret-disclosure"),
      ).not.toBeInTheDocument();
      expect(document.body.textContent ?? "").not.toContain(secret1);
      assertSecretNotLeaked(capturedQC, secret1);

      // 4. Peer tab org switch aborts (safety timeout expires -> endOrgTransition + revalidate in same org)
      await act(async () => {
        await vi.advanceTimersByTimeAsync(
          CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS + 50,
        );
      });

      // Same mounted EndpointsListPage recovers in ORG_ACTIVE_OWNER
      await screen.findByTestId("endpoints-table");
      expect(
        screen.queryByTestId("one-time-secret-disclosure"),
      ).not.toBeInTheDocument();

      // 5. Subsequent endpoint creation #2 MUST disclose secret2 cleanly
      const newEndpointButton = screen.getByRole("button", {
        name: "New endpoint",
      });
      expect(newEndpointButton).toBeEnabled();
      await user.click(newEndpointButton);

      await user.type(screen.getByLabelText("Name"), createdEp2.name);
      await user.type(
        screen.getByLabelText("Destination URL (HTTPS)"),
        createdEp2.url,
      );
      await user.click(
        screen.getByRole("button", { name: "Create endpoint" }),
      );

      const disclosure = await screen.findByTestId(
        "one-time-secret-disclosure",
      );
      expect(
        within(disclosure).getByTestId("one-time-secret-value"),
      ).toHaveValue(secret2);

      // Secret #2 must not leak to caches/storage and secret #1 must remain absent
      assertSecretNotLeaked(capturedQC, secret2);
      expect(document.body.textContent ?? "").not.toContain(secret1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("Phase 16F-3E Batch 1: gates Endpoints list/detail reads fail-closed, handles HTTP 403/429 explicitly, and supports manual Refresh", async () => {
    const user = userEvent.setup();
    const unknownRoleOrg = {
      ...ORG_ACTIVE_OWNER,
      role: "unknown_role" as unknown as UserOrganization["role"],
    };

    // 1. Unavailable read capability issues ZERO endpoint requests on list and detail
    let endpointCalls = 0;
    const unknownFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([unknownRoleOrg], unknownRoleOrg.organization_id)),
        );
      }
      if (url.includes("/endpoints")) {
        endpointCalls += 1;
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const viewUnknownList = render(
      <MemoryRouter
        initialEntries={[`/orgs/${unknownRoleOrg.organization_id}/endpoints`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: unknownFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    expect(
      await screen.findByTestId("endpoints-forbidden-notice"),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Refresh" }),
    ).not.toBeInTheDocument();
    expect(endpointCalls).toBe(0);
    viewUnknownList.unmount();

    const viewUnknownDetail = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${unknownRoleOrg.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: unknownFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    expect(
      await screen.findByTestId("endpoint-detail-forbidden"),
    ).toBeInTheDocument();
    expect(endpointCalls).toBe(0);
    viewUnknownDetail.unmount();

    // 2. Backend HTTP 403 renders dedicated permission-denied notice (no Try again),
    //    while HTTP 429 renders RateLimitNotice on list and detail
    const fetch403 = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id),
          ),
        );
      }
      if (url.includes("/endpoints")) {
        return Promise.resolve(
          problemResp(
            {
              status: 403,
              code: "insufficient_scope",
              title: "Forbidden",
              detail: "denied",
            },
            { "X-Request-Id": "req-ep-403" },
          ),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const view403List = render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: fetch403 })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    const listForbidden = await screen.findByTestId("endpoints-forbidden-notice");
    expect(listForbidden).toHaveTextContent("req-ep-403");
    expect(
      screen.queryByRole("button", { name: "Try again" }),
    ).not.toBeInTheDocument();
    view403List.unmount();

    const view403Detail = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: fetch403 })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    const detailForbidden = await screen.findByTestId(
      "endpoint-detail-forbidden",
    );
    expect(detailForbidden).toHaveTextContent("req-ep-403");
    expect(
      screen.queryByRole("button", { name: "Try again" }),
    ).not.toBeInTheDocument();
    view403Detail.unmount();

    const fetch429 = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id),
          ),
        );
      }
      if (url.includes("/endpoints")) {
        return Promise.resolve(
          problemResp(
            {
              status: 429,
              code: "rate_limit_exceeded",
              title: "Too Many Requests",
              detail: "slow down",
            },
            { "Retry-After": "9", "X-Request-Id": "req-ep-429" },
          ),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const view429 = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: fetch429 })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    expect(await screen.findByTestId("rate-limit-notice")).toBeInTheDocument();
    expect(screen.getByText(/9 seconds/i)).toBeInTheDocument();
    expect(screen.getByText(/req-ep-429/)).toBeInTheDocument();
    view429.unmount();

    // 3. Manual Refresh triggers refetch and disables while fetching on list and detail
    let listFetches = 0;
    let resolveListRefresh!: (resp: Response) => void;
    let detailFetches = 0;
    let resolveDetailRefresh!: (resp: Response) => void;

    const refreshFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id),
          ),
        );
      }
      if (
        url.startsWith(
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints?`,
        )
      ) {
        listFetches += 1;
        if (listFetches === 2) {
          return new Promise<Response>((resolve) => {
            resolveListRefresh = resolve;
          });
        }
        return Promise.resolve(jsonResp({ endpoints: [EP_1] }));
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_1.id}`
      ) {
        detailFetches += 1;
        if (detailFetches === 2) {
          return new Promise<Response>((resolve) => {
            resolveDetailRefresh = resolve;
          });
        }
        return Promise.resolve(
          jsonResp(EP_1, 200, { ETag: '"hf1-ep-refresh"' }),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const viewRefresh = render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: refreshFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoints-table");
    expect(listFetches).toBe(1);

    await user.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Refreshing…" })).toBeDisabled();
    });
    expect(listFetches).toBe(2);

    await act(async () => {
      resolveListRefresh(jsonResp({ endpoints: [EP_1, EP_2] }));
    });
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Refresh" })).toBeEnabled();
      expect(screen.getByText(EP_2.name)).toBeInTheDocument();
    });

    // Navigate to detail and verify manual Refresh disables while fetching
    await user.click(screen.getByRole("link", { name: EP_1.name }));
    await screen.findByTestId("endpoint-canonical-details");
    expect(detailFetches).toBe(1);

    await user.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Refreshing…" })).toBeDisabled();
    });
    expect(detailFetches).toBe(2);

    await act(async () => {
      resolveDetailRefresh(
        jsonResp(
          { ...EP_1, description: "Refreshed description" },
          200,
          { ETag: '"hf1-ep-refresh-2"' },
        ),
      );
    });
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Refresh" })).toBeEnabled();
      expect(screen.getByText("Refreshed description")).toBeInTheDocument();
    });
    viewRefresh.unmount();

    // 4. Refresh is disabled while an organization transition is in progress
    const listeners = new Set<(message: AuthBroadcastMessage) => void>();
    const broadcastCoordinator: AuthBroadcastCoordinator = {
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
    render(
      <MemoryRouter>
        <AppProviders
          client={createApiClient({ fetchImpl: refreshFetch })}
          broadcastCoordinator={broadcastCoordinator}
        >
          <EndpointsListPage />
        </AppProviders>
      </MemoryRouter>,
    );
    await screen.findByTestId("endpoints-table");
    expect(screen.getByRole("button", { name: "Refresh" })).toBeEnabled();
    act(() => {
      for (const listener of listeners) {
        listener({
          type: "auth:org_switch_started",
          sourceTabId: "other-tab",
          timestamp: Date.now(),
        });
      }
    });
    expect(screen.getByRole("button", { name: "Refresh" })).toBeDisabled();
  });
});
