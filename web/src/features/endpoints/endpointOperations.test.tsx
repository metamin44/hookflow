// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import {
  useState,
} from "react";
import {
  act,
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { QueryClient } from "@tanstack/react-query";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../../app/AppProviders.tsx";
import { AppRoutes } from "../../app/router.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../../lib/api/auth.ts";
import type {
  Endpoint,
  EndpointTestResponse,
} from "../../lib/api/endpoints.ts";
import { createApiClient } from "../../lib/api/index.ts";
import * as capabilitiesModule from "../../lib/auth/capabilities.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import { EndpointDetailPage } from "./EndpointDetailPage.tsx";
import {
  useRotateEndpointSecretMutation,
  useTestEndpointMutation,
  type EndpointDetailData,
} from "./useEndpoints.ts";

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

const ORG_SUSPENDED_ADMIN: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a004",
  organization_name: "Acme Suspended Admin",
  organization_status: "suspended",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b004",
  role: "admin",
};

const ORG_ARCHIVED_OWNER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a005",
  organization_name: "Acme Archived Owner",
  organization_status: "archived",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b005",
  role: "owner",
};

const EP_A: Endpoint = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e001",
  name: "Orders Webhook",
  description: "Primary orders receiver",
  url: "https://hooks.example.com/orders",
  status: "active",
  signing_scheme: "hmac_sha256",
  http_headers: {},
};

const EP_B: Endpoint = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e002",
  name: "Billing Webhook",
  description: null,
  url: "https://hooks.example.com/billing",
  status: "active",
  signing_scheme: "hmac_sha256",
  http_headers: {},
};

const EP_PAUSED: Endpoint = {
  ...EP_A,
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e003",
  name: "Paused Webhook",
  status: "paused",
};

const TEST_RESP_A: EndpointTestResponse = {
  event_id: "0194f474-7f65-7b4d-a9a7-6f59e0d31001",
  delivery_id: "0194f474-7f65-7b4d-a9a7-6f59e0d32001",
  endpoint_id: EP_A.id,
  event_type: "hookflow.endpoint.test",
  status: "accepted",
  created_at: "2026-12-18T12:00:00Z",
};

const ROTATED_SECRET_1 = "whsec_CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC=";
const ROTATED_SECRET_2 = "whsec_DDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDD=";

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

function assertSecretNeverLeaked(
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
    "rotated secret must never enter QueryCache",
  ).toBe(false);
  expect(
    mutationSerialized.includes(secret),
    "rotated secret must never enter MutationCache",
  ).toBe(false);
  expect(
    JSON.stringify(window.localStorage).includes(secret),
    "rotated secret must never enter localStorage",
  ).toBe(false);
  expect(
    JSON.stringify(window.sessionStorage).includes(secret),
    "rotated secret must never enter sessionStorage",
  ).toBe(false);
  expect(
    window.location.href.includes(secret),
    "rotated secret must never enter URL",
  ).toBe(false);
  expect(
    JSON.stringify(window.history.state).includes(secret),
    "rotated secret must never enter router history state",
  ).toBe(false);
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  window.localStorage.clear();
  window.sessionStorage.clear();
});

describe("Endpoint Test Ping (Phase 16F-4 Batch 2)", () => {
  it("retains Idempotency-Key across 408/5xx/network failures, replays 202, clears on 202/429/409, builds org-scoped link ignoring Location, and never persists keys", async () => {
    const user = userEvent.setup();
    const sentKeys: string[] = [];
    let attempt = 0;

    const mockFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(
              makeMe([ORG_ACTIVE_MEMBER], ORG_ACTIVE_MEMBER.organization_id),
            ),
          );
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_MEMBER.organization_id}/endpoints/${EP_A.id}` &&
          method === "GET"
        ) {
          return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-v1"' }));
        }
        if (url.endsWith("/subscriptions?page_size=25") && method === "GET") {
          return Promise.resolve(jsonResp({ subscriptions: [] }));
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_MEMBER.organization_id}/endpoints/${EP_A.id}/test` &&
          method === "POST"
        ) {
          const headers = init?.headers as Headers;
          const key = headers.get("Idempotency-Key") ?? "";
          sentKeys.push(key);
          attempt += 1;
          if (attempt === 1) {
            return Promise.reject(new TypeError("Failed to fetch"));
          }
          if (attempt === 2) {
            return Promise.resolve(
              problemResp({
                status: 408,
                code: "request_timeout",
                title: "Timeout",
                detail: "Gateway timed out",
              }),
            );
          }
          if (attempt === 3) {
            return Promise.resolve(
              problemResp({
                status: 500,
                code: "internal_error",
                title: "Internal Error",
                detail: "Transient server failure",
              }),
            );
          }
          if (attempt === 4) {
            // Replay of the retained uncertain key -> 202 with legacy Location
            return Promise.resolve(
              jsonResp(TEST_RESP_A, 202, {
                Location: `/v1/deliveries/${TEST_RESP_A.delivery_id}`,
                "HookFlow-Idempotent-Replay": "true",
              }),
            );
          }
          if (attempt === 5) {
            // Definite 429 clears key and displays Retry-After
            return Promise.resolve(
              problemResp(
                {
                  status: 429,
                  code: "rate_limited",
                  title: "Too Many Requests",
                  detail: "Endpoint test limit exceeded",
                },
                { "Retry-After": "18", "X-Request-Id": "req-ping-429" },
              ),
            );
          }
          // Fresh 202 accepted after 429 cleared the previous key
          return Promise.resolve(
            jsonResp(TEST_RESP_A, 202, {
              Location: `/v1/deliveries/${TEST_RESP_A.delivery_id}`,
            }),
          );
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_MEMBER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    const pingBtn = await screen.findByTestId("send-test-ping-button");

    // 1. Network error -> retains key, switches button to Retry test ping, NO automatic retry
    await user.click(pingBtn);
    await screen.findByTestId("test-ping-uncertain-note");
    expect(sentKeys).toHaveLength(1);
    expect(pingBtn).toHaveTextContent("Retry test ping");

    // Key is strictly in-memory (never persisted to storage or URL)
    expect(JSON.stringify(window.localStorage)).not.toContain(sentKeys[0]);
    expect(JSON.stringify(window.sessionStorage)).not.toContain(sentKeys[0]);
    expect(window.location.href).not.toContain(sentKeys[0]);

    // 2. HTTP 408 -> reuses exact same key
    await user.click(pingBtn);
    await waitFor(() => expect(sentKeys).toHaveLength(2));
    expect(sentKeys[1]).toBe(sentKeys[0]);

    // 3. HTTP 500 -> reuses exact same key
    await user.click(pingBtn);
    await waitFor(() => expect(sentKeys).toHaveLength(3));
    expect(sentKeys[2]).toBe(sentKeys[0]);

    // 4. 202 replay -> reuses exact same key, clears key, shows replay banner & org-scoped link (NOT legacy /v1/deliveries/...)
    await user.click(pingBtn);
    const resultBanner = await screen.findByTestId("endpoint-test-ping-result");
    expect(sentKeys).toHaveLength(4);
    expect(sentKeys[3]).toBe(sentKeys[0]);
    expect(resultBanner).toHaveTextContent(/idempotent replay/i);
    const link = within(resultBanner).getByTestId("test-ping-delivery-link");
    expect(link).toHaveAttribute(
      "href",
      `/orgs/${ORG_ACTIVE_MEMBER.organization_id}/deliveries/${TEST_RESP_A.delivery_id}`,
    );
    expect(pingBtn).toHaveTextContent("Send test ping");

    // 5. Next click generates a BRAND-NEW key -> 429 displays Retry-After AND clears the key
    await user.click(pingBtn);
    const rateLimit = await screen.findByTestId("rate-limit-notice");
    expect(rateLimit).toHaveTextContent("Wait 18 seconds");
    expect(sentKeys).toHaveLength(5);
    expect(sentKeys[4]).not.toBe(sentKeys[0]);
    expect(pingBtn).toHaveTextContent("Send test ping");

    // 6. Next click after 429 generates another brand-new key -> 202 accepted
    await user.click(pingBtn);
    await waitFor(() => expect(sentKeys).toHaveLength(6));
    expect(sentKeys[5]).not.toBe(sentKeys[4]);
    expect(
      await screen.findByTestId("endpoint-test-ping-result"),
    ).toHaveTextContent(/Test ping accepted and queued/i);
  });

  it("omits delivery link when canReadDeliveries is false, gates paused/viewer/suspended/archived, and isolates keys across endpoints, orgs, and epochs", async () => {
    const user = userEvent.setup();

    // 1. When canReadDeliveries is false, accepted 202 shows IDs but NO delivery link
    const realGetCaps = capabilitiesModule.getOrganizationCapabilities;
    const capsSpy = vi
      .spyOn(capabilitiesModule, "getOrganizationCapabilities")
      .mockImplementation((role, status) => ({
        ...realGetCaps(role, status),
        canReadDeliveries: false,
      }));

    const noDelivFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(
              makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id),
            ),
          );
        }
        if (
          url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`
        ) {
          return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-v1"' }));
        }
        if (url.endsWith("/subscriptions?page_size=25")) {
          return Promise.resolve(jsonResp({ subscriptions: [] }));
        }
        if (url.endsWith("/test") && method === "POST") {
          return Promise.resolve(jsonResp(TEST_RESP_A, 202));
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });

    const noDelivView = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: noDelivFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await user.click(await screen.findByTestId("send-test-ping-button"));
    const banner = await screen.findByTestId("endpoint-test-ping-result");
    expect(banner).toHaveTextContent(TEST_RESP_A.delivery_id);
    expect(
      within(banner).queryByTestId("test-ping-delivery-link"),
    ).not.toBeInTheDocument();
    noDelivView.unmount();
    capsSpy.mockRestore();

    // 2. Paused endpoint disables Send test ping; viewer/suspended/archived hide it
    async function checkGating(org: UserOrganization, endpoint: Endpoint) {
      const fetchMock = vi.fn<typeof fetch>().mockImplementation((input) => {
        const url = String(input);
        if (url === "/v1/auth/me") {
          return Promise.resolve(jsonResp(makeMe([org], org.organization_id)));
        }
        if (
          url ===
          `/v1/organizations/${org.organization_id}/endpoints/${endpoint.id}`
        ) {
          return Promise.resolve(jsonResp(endpoint, 200, { ETag: '"hf1-v1"' }));
        }
        if (url.endsWith("/subscriptions?page_size=25")) {
          return Promise.resolve(jsonResp({ subscriptions: [] }));
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });
      const view = render(
        <MemoryRouter
          initialEntries={[
            `/orgs/${org.organization_id}/endpoints/${endpoint.id}`,
          ]}
        >
          <AppProviders client={createApiClient({ fetchImpl: fetchMock })}>
            <AppRoutes />
          </AppProviders>
        </MemoryRouter>,
      );
      await screen.findByTestId("endpoint-canonical-details");
      return view;
    }

    const pausedView = await checkGating(ORG_ACTIVE_OWNER, EP_PAUSED);
    expect(screen.getByTestId("send-test-ping-button")).toBeDisabled();
    pausedView.unmount();

    for (const disallowedOrg of [
      ORG_ACTIVE_VIEWER,
      ORG_SUSPENDED_ADMIN,
      ORG_ARCHIVED_OWNER,
    ]) {
      const gatedView = await checkGating(disallowedOrg, EP_A);
      expect(
        screen.queryByTestId("send-test-ping-button"),
      ).not.toBeInTheDocument();
      gatedView.unmount();
    }

    // 3. Same-QueryClient Test Ping lifecycle (F16F4B2-04):
    //    - retains uncertain key across child unmount/remount within the same QueryClient
    //    - isolates keys across endpoints & rejects concurrent same-endpoint requests
    //    - prunes stale keys on real switchOrganization (and newer sessionEpoch) within the same QueryClient
    //    - fails closed at bounded maxRetainedKeys capacity without evicting unresolved keys
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let orgSwitchCount = 0;
    const keysByEndpoint: Record<string, string[]> = {};
    let resolveDeferredTest!: (resp: Response) => void;
    let deferredCalls = 0;
    let deferEndpointB = true;

    const isoFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe(
              [ORG_ACTIVE_OWNER, ORG_ACTIVE_MEMBER],
              activeOrg,
              `sess-${activeOrg}-${orgSwitchCount}`,
            ),
          ),
        );
      }
      if (url === "/v1/auth/sessions/current/organization" && method === "POST") {
        const body = JSON.parse(String(init?.body)) as {
          organization_id: string;
        };
        activeOrg = body.organization_id;
        orgSwitchCount += 1;
        const targetOrg =
          activeOrg === ORG_ACTIVE_MEMBER.organization_id
            ? ORG_ACTIVE_MEMBER
            : ORG_ACTIVE_OWNER;
        return Promise.resolve(
          jsonResp({
            session_id: `sess-${activeOrg}-${orgSwitchCount}`,
            active_organization_id: activeOrg,
            role: targetOrg.role,
          }),
        );
      }
      if (url.endsWith("/test") && method === "POST") {
        const key = (init?.headers as Headers).get("Idempotency-Key") ?? "";
        keysByEndpoint[url] = [...(keysByEndpoint[url] ?? []), key];
        if (deferEndpointB && url.includes(EP_B.id)) {
          deferredCalls += 1;
          return new Promise<Response>((resolve) => {
            resolveDeferredTest = resolve;
          });
        }
        return Promise.resolve(
          problemResp({
            status: 502,
            code: "bad_gateway",
            title: "Bad Gateway",
            detail: "Upstream failed",
          }),
        );
      }
      return Promise.resolve(jsonResp({ endpoints: [] }));
    });

    const onTestedSpy = vi.fn();
    let runTest!: (epId: string) => Promise<unknown>;
    let getKeyState!: (epId: string) => string;
    let doSwitchOrg!: (targetOrgId: string) => Promise<unknown>;
    let toggleChildMount!: () => void;

    function TestPingChild() {
      const { activeOrganizationId } = useOrganization();
      const testMut = useTestEndpointMutation(activeOrganizationId, {
        onTested: onTestedSpy,
        maxRetainedKeys: 2,
      });
      runTest = (epId: string) =>
        testMut.mutateAsync({
          organizationId: activeOrganizationId,
          endpointId: epId,
          endpointStatus: "active",
        });
      getKeyState = (epId: string) => testMut.getTestPingKeyState(epId);
      return (
        <div data-testid="test-ping-child">
          {activeOrganizationId ?? "loading"}
        </div>
      );
    }

    function SameQueryClientHost() {
      const { activeOrganizationId, switchOrganization } = useOrganization();
      const [mounted, setMounted] = useState(true);
      doSwitchOrg = (targetOrgId: string) => switchOrganization(targetOrgId);
      toggleChildMount = () => setMounted((prev) => !prev);
      return (
        <div data-testid="same-qc-host">
          <span data-testid="host-active-org">
            {activeOrganizationId ?? "loading"}
          </span>
          {mounted ? <TestPingChild /> : <div data-testid="child-unmounted" />}
        </div>
      );
    }

    const sameQcView = render(
      <MemoryRouter>
        <AppProviders client={createApiClient({ fetchImpl: isoFetch })}>
          <SameQueryClientHost />
        </AppProviders>
      </MemoryRouter>,
    );
    await waitFor(() =>
      expect(screen.getByTestId("host-active-org")).toHaveTextContent(
        ORG_ACTIVE_OWNER.organization_id,
      ),
    );

    // 3a. Uncertain 502 on EP_A retains key across child unmount/remount in the SAME QueryClient
    await expect(runTest(EP_A.id)).rejects.toThrow();
    const urlAOrgA = `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}/test`;
    const keyA1 = keysByEndpoint[urlAOrgA]?.[0];
    expect(keyA1).toBeTruthy();
    expect(getKeyState(EP_A.id)).toBe("uncertain");

    act(() => toggleChildMount());
    await screen.findByTestId("child-unmounted");
    act(() => toggleChildMount());
    await screen.findByTestId("test-ping-child");
    expect(getKeyState(EP_A.id)).toBe("uncertain");

    // Retrying EP_A after remount reuses the exact same retained key K1
    await expect(runTest(EP_A.id)).rejects.toThrow();
    expect(keysByEndpoint[urlAOrgA]?.[1]).toBe(keyA1);

    // 3b. Concurrent call on EP_B gets a distinct key, rejects duplicate concurrent call, and suppresses callback on child unmount
    const pendingB = runTest(EP_B.id);
    await waitFor(() => expect(deferredCalls).toBe(1));
    await expect(runTest(EP_B.id)).rejects.toThrow(/already in progress/i);
    expect(deferredCalls).toBe(1);
    const urlBOrgA = `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_B.id}/test`;
    expect(keysByEndpoint[urlBOrgA]?.[0]).not.toBe(keyA1);

    act(() => toggleChildMount());
    await screen.findByTestId("child-unmounted");
    await act(async () => {
      resolveDeferredTest(
        jsonResp({ ...TEST_RESP_A, endpoint_id: EP_B.id }, 202),
      );
    });
    await pendingB;
    expect(onTestedSpy).not.toHaveBeenCalled();

    // Remount child and fill bounded capacity (maxRetainedKeys = 2: EP_A already retained, add EP_B as 2nd)
    act(() => toggleChildMount());
    await screen.findByTestId("test-ping-child");
    deferEndpointB = false;
    await expect(runTest(EP_B.id)).rejects.toThrow();
    const keyBRetained = keysByEndpoint[urlBOrgA]?.[1];
    expect(keyBRetained).toBeTruthy();
    expect(getKeyState(EP_A.id)).toBe("uncertain");
    expect(getKeyState(EP_B.id)).toBe("uncertain");

    // 3rd endpoint exceeds maxRetainedKeys=2 -> fails closed with ZERO POST and does NOT evict EP_A or EP_B
    const urlThird = `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_PAUSED.id}/test`;
    await expect(runTest(EP_PAUSED.id)).rejects.toThrow(
      /Too many unresolved test pings/i,
    );
    expect(keysByEndpoint[urlThird]).toBeUndefined();
    expect(getKeyState(EP_A.id)).toBe("uncertain");
    expect(getKeyState(EP_B.id)).toBe("uncertain");

    // 3c. Real switchOrganization within the SAME QueryClient prunes Org A's retained keys
    await act(async () => {
      await doSwitchOrg(ORG_ACTIVE_MEMBER.organization_id);
    });
    await waitFor(() =>
      expect(screen.getByTestId("host-active-org")).toHaveTextContent(
        ORG_ACTIVE_MEMBER.organization_id,
      ),
    );
    expect(getKeyState(EP_A.id)).toBe("idle");
    expect(getKeyState(EP_B.id)).toBe("idle");

    await expect(runTest(EP_A.id)).rejects.toThrow();
    const urlAOrgB = `/v1/organizations/${ORG_ACTIVE_MEMBER.organization_id}/endpoints/${EP_A.id}/test`;
    const keyAOrgB = keysByEndpoint[urlAOrgB]?.[0];
    expect(keyAOrgB).toBeTruthy();
    expect(keyAOrgB).not.toBe(keyA1);

    // Switching back to Org A (newer sessionEpoch) also gets a fresh key distinct from keyA1
    await act(async () => {
      await doSwitchOrg(ORG_ACTIVE_OWNER.organization_id);
    });
    await waitFor(() =>
      expect(screen.getByTestId("host-active-org")).toHaveTextContent(
        ORG_ACTIVE_OWNER.organization_id,
      ),
    );
    expect(getKeyState(EP_A.id)).toBe("idle");
    await expect(runTest(EP_A.id)).rejects.toThrow();
    const keyANewEpoch = keysByEndpoint[urlAOrgA]?.[2];
    expect(keyANewEpoch).toBeTruthy();
    expect(keyANewEpoch).not.toBe(keyA1);
    sameQcView.unmount();

    // 4. Focused UI banners & key clearing for 409 endpoint_ineligible and 409 idempotency_key_conflict
    const conflictKeys: string[] = [];
    let conflictStep = 0;
    const conflictFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(
              makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id),
            ),
          );
        }
        if (
          url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`
        ) {
          return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-v1"' }));
        }
        if (url.endsWith("/subscriptions?page_size=25")) {
          return Promise.resolve(jsonResp({ subscriptions: [] }));
        }
        if (url.endsWith("/test") && method === "POST") {
          conflictKeys.push((init?.headers as Headers).get("Idempotency-Key") ?? "");
          conflictStep += 1;
          if (conflictStep === 1) {
            return Promise.resolve(
              problemResp(
                {
                  status: 409,
                  code: "endpoint_ineligible",
                  title: "Conflict",
                  detail: "paused endpoints cannot be tested",
                },
                { "X-Request-Id": "req-ineligible-409" },
              ),
            );
          }
          if (conflictStep === 2) {
            return Promise.resolve(
              problemResp(
                {
                  status: 409,
                  code: "idempotency_key_conflict",
                  title: "Conflict",
                  detail: "idempotency key already used for another endpoint",
                },
                { "X-Request-Id": "req-idem-409" },
              ),
            );
          }
          return Promise.resolve(jsonResp(TEST_RESP_A, 202));
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });

    const conflictView = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: conflictFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    const conflictPingBtn = await screen.findByTestId("send-test-ping-button");

    await user.click(conflictPingBtn);
    const ineligibleAlert = await screen.findByTestId(
      "test-ping-ineligible-error",
    );
    expect(ineligibleAlert).toHaveTextContent(/Paused endpoints cannot receive/i);
    expect(ineligibleAlert).toHaveTextContent("req-ineligible-409");
    expect(conflictPingBtn).toHaveTextContent("Send test ping");

    // 409 endpoint_ineligible cleared the key -> next click generates a fresh key
    await user.click(conflictPingBtn);
    const idemAlert = await screen.findByTestId("test-ping-conflict-error");
    expect(idemAlert).toHaveTextContent(/already used for another endpoint/i);
    expect(idemAlert).toHaveTextContent("req-idem-409");
    expect(conflictKeys).toHaveLength(2);
    expect(conflictKeys[1]).not.toBe(conflictKeys[0]);
    expect(conflictPingBtn).toHaveTextContent("Send test ping");

    // 409 idempotency_key_conflict also cleared the key -> next click generates another fresh key
    await user.click(conflictPingBtn);
    await screen.findByTestId("endpoint-test-ping-result");
    expect(conflictKeys).toHaveLength(3);
    expect(conflictKeys[2]).not.toBe(conflictKeys[1]);
    conflictView.unmount();
  });
});

describe("Endpoint Secret Rotation (Phase 16F-4 Batch 2)", () => {
  it("requires confirmation, strips secret from caches/storage/router, discloses once, updates ETag cache, and enforces RBAC/org status", async () => {
    const user = userEvent.setup();
    let capturedQC: QueryClient | undefined;
    let currentETag = '"hf1-v1"';
    const rotateCalls: Array<{
      ifMatch: string | null;
      idemKey: string | null;
      body: BodyInit | null | undefined;
    }> = [];
    const patchIfMatches: Array<string | null> = [];

    const mockFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(
              makeMe(
                [ORG_SUSPENDED_ADMIN],
                ORG_SUSPENDED_ADMIN.organization_id,
              ),
            ),
          );
        }
        if (
          url ===
            `/v1/organizations/${ORG_SUSPENDED_ADMIN.organization_id}/endpoints/${EP_A.id}` &&
          method === "GET"
        ) {
          return Promise.resolve(jsonResp(EP_A, 200, { ETag: currentETag }));
        }
        if (
          url ===
            `/v1/organizations/${ORG_SUSPENDED_ADMIN.organization_id}/endpoints/${EP_A.id}` &&
          method === "PATCH"
        ) {
          patchIfMatches.push((init?.headers as Headers).get("If-Match"));
          const body = JSON.parse(String(init?.body)) as Partial<Endpoint>;
          currentETag = `"hf1-v${patchIfMatches.length + 2}"`;
          return Promise.resolve(
            jsonResp({ ...EP_A, ...body }, 200, { ETag: currentETag }),
          );
        }
        if (url.endsWith("/subscriptions?page_size=25") && method === "GET") {
          return Promise.resolve(jsonResp({ subscriptions: [] }));
        }
        if (
          url ===
            `/v1/organizations/${ORG_SUSPENDED_ADMIN.organization_id}/endpoints/${EP_A.id}/secret/rotate` &&
          method === "POST"
        ) {
          const headers = init?.headers as Headers;
          rotateCalls.push({
            ifMatch: headers.get("If-Match"),
            idemKey: headers.get("Idempotency-Key"),
            body: init?.body,
          });
          currentETag = '"hf1-v2"';
          return Promise.resolve(
            jsonResp({ secret: ROTATED_SECRET_1 }, 200, { ETag: currentETag }),
          );
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });

    // Suspended admin IS allowed to rotate secret
    const view = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_SUSPENDED_ADMIN.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    const rotateBtn = await screen.findByTestId("rotate-secret-button");
    await user.click(rotateBtn);

    // Explicit confirmation dialog opens with zero POST calls yet
    const dialog = await screen.findByTestId("rotate-secret-dialog");
    expect(dialog).toHaveTextContent(/New deliveries will be signed/i);
    expect(dialog).toHaveTextContent(/Already-created deliveries retain/i);
    expect(dialog).toHaveTextContent(/shown only once/i);
    expect(rotateCalls).toHaveLength(0);

    // Cancel closes without dispatching
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByTestId("rotate-secret-dialog")).not.toBeInTheDocument();
    expect(rotateCalls).toHaveLength(0);

    // Reopen and confirm rotation
    await user.click(rotateBtn);
    const dialog2 = await screen.findByTestId("rotate-secret-dialog");
    await user.click(
      within(dialog2).getByRole("button", { name: "Confirm rotation" }),
    );

    // One-time secret disclosure renders plaintext
    const disclosure = await screen.findByTestId("one-time-secret-disclosure");
    expect(
      within(disclosure).getByLabelText("Rotated webhook signing secret"),
    ).toHaveValue(ROTATED_SECRET_1);

    // Verify exact POST contract: strong If-Match, NO body, NO Idempotency-Key
    expect(rotateCalls).toEqual([
      { ifMatch: '"hf1-v1"', idemKey: null, body: undefined },
    ]);

    // CRITICAL SECURITY CHECK: plaintext secret never entered QueryCache, MutationCache, storage, URL, or router state
    assertSecretNeverLeaked(capturedQC, ROTATED_SECRET_1);

    // ETag cache was updated to "hf1-v2"
    const cachedDetail = capturedQC?.getQueryData<EndpointDetailData>(
      orgKeys.endpointDetail(ORG_SUSPENDED_ADMIN.organization_id, EP_A.id),
    );
    expect(cachedDetail?.etag).toBe('"hf1-v2"');

    // Dismiss disclosure wipes secret from DOM
    await user.click(
      within(disclosure).getByRole("button", {
        name: "I have saved this secret",
      }),
    );
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(screen.getByTestId("rotate-secret-status")).toHaveTextContent(
      /Endpoint signing secret rotated/i,
    );

    // Subsequent Edit form submission uses the updated strong ETag ("hf1-v2"), not stale "hf1-v1" (F16F4B2-01)
    const nameInput = screen.getByLabelText(/^Name/i);
    await user.clear(nameInput);
    await user.type(nameInput, "Orders Webhook Renamed");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(patchIfMatches).toEqual(['"hf1-v2"']));

    // Subsequent header PATCH action chains the next strong ETag ("hf1-v3")
    await user.click(screen.getByRole("button", { name: "Pause endpoint" }));
    await waitFor(() =>
      expect(patchIfMatches).toEqual(['"hf1-v2"', '"hf1-v3"']),
    );
    view.unmount();

    // Member, viewer, and archived owner must NOT see Rotate secret button
    for (const disallowedOrg of [
      ORG_ACTIVE_MEMBER,
      ORG_ACTIVE_VIEWER,
      ORG_ARCHIVED_OWNER,
    ]) {
      const gateFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
        const url = String(input);
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(makeMe([disallowedOrg], disallowedOrg.organization_id)),
          );
        }
        if (
          url ===
          `/v1/organizations/${disallowedOrg.organization_id}/endpoints/${EP_A.id}`
        ) {
          return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-v1"' }));
        }
        if (url.endsWith("/subscriptions?page_size=25")) {
          return Promise.resolve(jsonResp({ subscriptions: [] }));
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });
      const gateView = render(
        <MemoryRouter
          initialEntries={[
            `/orgs/${disallowedOrg.organization_id}/endpoints/${EP_A.id}`,
          ]}
        >
          <AppProviders client={createApiClient({ fetchImpl: gateFetch })}>
            <AppRoutes />
          </AppProviders>
        </MemoryRouter>,
      );
      await screen.findByTestId("endpoint-canonical-details");
      expect(
        screen.queryByTestId("rotate-secret-button"),
      ).not.toBeInTheDocument();
      gateView.unmount();
    }
  });

  it("handles 412 conflict refetch, exact 503 secret_provider_unavailable vs generic 503/500/502/504/network/timeout ambiguous errors without auto-retry, and missing/weak ETag", async () => {
    const user = userEvent.setup();
    let detailGets = 0;
    let rotatePosts = 0;
    let nextRotateBehavior:
      | "412"
      | "503_provider"
      | "503_gateway_html"
      | "503_generic_problem"
      | "500"
      | "502"
      | "504"
      | "network"
      | "abort"
      | "428" = "412";
    let currentETag: string | undefined = '"hf1-stale"';

    const mockFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(
              makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id),
            ),
          );
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}` &&
          method === "GET"
        ) {
          detailGets += 1;
          const headers: Record<string, string> =
            currentETag !== undefined ? { ETag: currentETag } : {};
          return Promise.resolve(jsonResp(EP_A, 200, headers));
        }
        if (url.endsWith("/subscriptions?page_size=25") && method === "GET") {
          return Promise.resolve(jsonResp({ subscriptions: [] }));
        }
        if (url.endsWith("/secret/rotate") && method === "POST") {
          rotatePosts += 1;
          switch (nextRotateBehavior) {
            case "412":
              currentETag = '"hf1-fresh"';
              return Promise.resolve(
                problemResp(
                  {
                    status: 412,
                    code: "precondition_failed",
                    title: "Precondition Failed",
                    detail: "ETag mismatch",
                  },
                  { ETag: '"hf1-fresh"', "X-Request-Id": "req-rot-412" },
                ),
              );
            case "503_provider":
              return Promise.resolve(
                problemResp(
                  {
                    status: 503,
                    code: "secret_provider_unavailable",
                    title: "Service Unavailable",
                    detail: "KMS unavailable",
                  },
                  { "X-Request-Id": "req-rot-503" },
                ),
              );
            case "503_gateway_html":
              return Promise.resolve(
                new Response("<html>503 Service Unavailable</html>", {
                  status: 503,
                  headers: { "Content-Type": "text/html" },
                }),
              );
            case "503_generic_problem":
              return Promise.resolve(
                problemResp({
                  status: 503,
                  code: "service_unavailable",
                  title: "Service Unavailable",
                  detail: "Upstream proxy unavailable",
                }),
              );
            case "428":
              return Promise.resolve(
                problemResp({
                  status: 428,
                  code: "precondition_required",
                  title: "Precondition Required",
                  detail: "If-Match required",
                }),
              );
            case "500":
            case "502":
            case "504":
              return Promise.resolve(
                problemResp({
                  status: Number(nextRotateBehavior),
                  code: "server_error",
                  title: "Server Error",
                  detail: "Failure after send",
                }),
              );
            case "network":
              return Promise.reject(new TypeError("Network dropped"));
            case "abort": {
              const abortErr = new Error("Request aborted");
              abortErr.name = "AbortError";
              return Promise.reject(abortErr);
            }
          }
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });

    const view = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    async function triggerRotate() {
      await user.click(await screen.findByTestId("rotate-secret-button"));
      const dialog = await screen.findByTestId("rotate-secret-dialog");
      await user.click(
        within(dialog).getByRole("button", { name: "Confirm rotation" }),
      );
    }

    await screen.findByTestId("endpoint-canonical-details");
    expect(detailGets).toBe(1);

    // 1. 412 -> refetches detail for fresh ETag, shows conflict banner, zero auto-retry
    nextRotateBehavior = "412";
    await triggerRotate();
    await screen.findByTestId("rotate-secret-conflict-error");
    await waitFor(() => expect(detailGets).toBe(2));
    expect(rotatePosts).toBe(1);

    // 2. Exact 503 secret_provider_unavailable -> pre-commit failure message, NO ambiguous warning, NO refetch
    nextRotateBehavior = "503_provider";
    await triggerRotate();
    await screen.findByTestId("rotate-secret-provider-unavailable");
    expect(
      screen.queryByTestId("rotate-secret-ambiguous-error"),
    ).not.toBeInTheDocument();
    expect(detailGets).toBe(2);
    expect(rotatePosts).toBe(2);

    // 3. 428 -> unexpected precondition error banner
    nextRotateBehavior = "428";
    await triggerRotate();
    await screen.findByTestId("rotate-secret-precondition-error");
    expect(rotatePosts).toBe(3);

    // 4. Ambiguous outcomes (generic HTML 503, non-provider ProblemDetails 503, 500, 502, 504, network, AbortError/timeout)
    //    -> unknown outcome warning, refetches detail, NEVER claims secret unchanged or auto-retries (F16F4B2-02)
    let expectedPosts = 3;
    let expectedDetailGets = 2;
    for (const mode of [
      "503_gateway_html",
      "503_generic_problem",
      "500",
      "502",
      "504",
      "network",
      "abort",
    ] as const) {
      nextRotateBehavior = mode;
      expectedPosts += 1;
      expectedDetailGets += 1;
      await triggerRotate();
      const warn = await screen.findByTestId("rotate-secret-ambiguous-error");
      expect(warn).toHaveTextContent(/outcome is unknown/i);
      expect(
        screen.queryByTestId("rotate-secret-provider-unavailable"),
      ).not.toBeInTheDocument();
      expect(
        screen.queryByTestId("rotate-secret-status"),
      ).not.toBeInTheDocument();
      expect(
        screen.queryByTestId("one-time-secret-disclosure"),
      ).not.toBeInTheDocument();
      await waitFor(() => expect(detailGets).toBe(expectedDetailGets));
      expect(rotatePosts).toBe(expectedPosts);
    }

    // 5. Missing/weak ETag disables Rotate secret button
    currentETag = 'W/"hf1-weak"';
    await user.click(screen.getByRole("button", { name: "Refresh" }));
    await screen.findByTestId("endpoint-missing-etag");
    expect(screen.getByTestId("rotate-secret-button")).toBeDisabled();
    view.unmount();
  });

  it("suppresses in-flight rotation after navigation, org switch, and unmount, and prevents concurrent rotations", async () => {
    const user = userEvent.setup();
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let resolveRotate!: (resp: Response) => void;
    let rotatePosts = 0;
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
                [ORG_ACTIVE_OWNER, ORG_SUSPENDED_ADMIN],
                activeOrg,
                `sess-${activeOrg}`,
              ),
            ),
          );
        }
        if (url === "/v1/auth/sessions/current/organization") {
          activeOrg = ORG_SUSPENDED_ADMIN.organization_id;
          return Promise.resolve(
            jsonResp({
              session_id: `sess-${ORG_SUSPENDED_ADMIN.organization_id}`,
              active_organization_id: ORG_SUSPENDED_ADMIN.organization_id,
              role: "admin",
            }),
          );
        }
        if (
          url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`
        ) {
          return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-a1"' }));
        }
        if (
          url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_B.id}`
        ) {
          return Promise.resolve(jsonResp(EP_B, 200, { ETag: '"hf1-b1"' }));
        }
        if (url.endsWith("/subscriptions?page_size=25")) {
          return Promise.resolve(jsonResp({ subscriptions: [] }));
        }
        if (url.endsWith("/secret/rotate") && method === "POST") {
          rotatePosts += 1;
          return new Promise<Response>((resolve) => {
            resolveRotate = resolve;
          });
        }
        return Promise.resolve(jsonResp({ endpoints: [] }));
      });

    // 1. Endpoint A -> Endpoint B navigation clears open disclosure AND suppresses in-flight rotation disclosure
    const navView = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <div>
            <Link
              to={`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_B.id}`}
            >
              Go to Endpoint B
            </Link>
            <Routes>
              <Route
                path="/orgs/:orgId/endpoints/:endpointId"
                element={<EndpointDetailPage />}
              />
            </Routes>
          </div>
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");
    await user.click(screen.getByTestId("rotate-secret-button"));
    const dialog = await screen.findByTestId("rotate-secret-dialog");
    const confirmBtn = within(dialog).getByRole("button", {
      name: "Confirm rotation",
    });

    // Rapid double-click fires strictly ONE rotation POST
    await user.click(confirmBtn);
    await user.click(confirmBtn);
    expect(rotatePosts).toBe(1);
    expect(
      within(dialog).getByRole("button", { name: "Rotating…" }),
    ).toBeDisabled();

    // Navigate to Endpoint B while Endpoint A rotation is in flight
    await user.click(screen.getByRole("link", { name: "Go to Endpoint B" }));
    await waitFor(() =>
      expect(
        screen.getByTestId("endpoint-canonical-details"),
      ).toHaveTextContent(EP_B.id),
    );

    // Resolve Endpoint A's rotation -> must NOT disclose secret on Endpoint B, must update ONLY Endpoint A's ETag
    await act(async () => {
      resolveRotate(
        jsonResp({ secret: ROTATED_SECRET_2 }, 200, { ETag: '"hf1-a2"' }),
      );
    });
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    assertSecretNeverLeaked(capturedQC, ROTATED_SECRET_2);
    expect(
      capturedQC?.getQueryData<EndpointDetailData>(
        orgKeys.endpointDetail(ORG_ACTIVE_OWNER.organization_id, EP_B.id),
      )?.etag,
    ).toBe('"hf1-b1"');
    navView.unmount();

    // 2. Org switch during in-flight rotation suppresses disclosure and cache update
    const orgSwitchView = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");
    await user.click(screen.getByTestId("rotate-secret-button"));
    const dialogOrg = await screen.findByTestId("rotate-secret-dialog");
    await user.click(
      within(dialogOrg).getByRole("button", { name: "Confirm rotation" }),
    );
    await waitFor(() => expect(rotatePosts).toBe(2));

    // Switch active org while rotation is in flight
    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_SUSPENDED_ADMIN.organization_id,
    );
    await waitFor(() =>
      expect(screen.getByTestId("active-role-badge")).toHaveTextContent(
        "admin",
      ),
    );

    // Resolve stale Org A rotation -> secret never disclosed, never cached
    await act(async () => {
      resolveRotate(
        jsonResp({ secret: ROTATED_SECRET_2 }, 200, { ETag: '"hf1-stale-orgA"' }),
      );
    });
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    assertSecretNeverLeaked(capturedQC, ROTATED_SECRET_2);
    orgSwitchView.unmount();

    // 3. Unmount during in-flight rotation suppresses onSecretRotated & onRotated, and concurrent hook call is rejected
    activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let resolveHookRotate!: (resp: Response) => void;
    let hookRotatePosts = 0;
    const onSecretSpy = vi.fn();
    const onRotatedSpy = vi.fn();

    const hookFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id),
          ),
        );
      }
      if (url.endsWith("/secret/rotate") && method === "POST") {
        hookRotatePosts += 1;
        return new Promise<Response>((resolve) => {
          resolveHookRotate = resolve;
        });
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    let triggerRotateHook!: () => Promise<unknown>;
    function RotateHarness() {
      const mut = useRotateEndpointSecretMutation(
        ORG_ACTIVE_OWNER.organization_id,
        {
          onSecretRotated: onSecretSpy,
          onRotated: onRotatedSpy,
        },
      );
      triggerRotateHook = () =>
        mut.mutateAsync({
          organizationId: ORG_ACTIVE_OWNER.organization_id,
          endpointId: EP_A.id,
          ifMatch: '"hf1-v1"',
        });
      return <div data-testid="rotate-harness">ready</div>;
    }

    const hookView = render(
      <MemoryRouter>
        <AppProviders client={createApiClient({ fetchImpl: hookFetch })}>
          <RotateHarness />
        </AppProviders>
      </MemoryRouter>,
    );
    await screen.findByTestId("rotate-harness");
    await waitFor(() =>
      expect(hookFetch).toHaveBeenCalledWith("/v1/auth/me", expect.anything()),
    );

    const firstPromise = triggerRotateHook();
    await waitFor(() => expect(hookRotatePosts).toBe(1));
    // Concurrent invocation rejected before a second POST
    await expect(triggerRotateHook()).rejects.toThrow(/already in progress/i);
    expect(hookRotatePosts).toBe(1);

    // Unmount before server responds -> both callbacks suppressed
    hookView.unmount();
    await act(async () => {
      resolveHookRotate(
        jsonResp({ secret: ROTATED_SECRET_1 }, 200, { ETag: '"hf1-v9"' }),
      );
    });
    const sanitized = await firstPromise;
    expect(JSON.stringify(sanitized)).not.toContain(ROTATED_SECRET_1);
    expect(onSecretSpy).not.toHaveBeenCalled();
    expect(onRotatedSpy).not.toHaveBeenCalled();
  });

  it("clears an already-open rotated-secret disclosure on cached EP_A -> EP_B navigation, organization switch, and sign out (F16F4B2-03)", async () => {
    const user = userEvent.setup();
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let isLoggedOut = false;
    let rotationCounter = 0;

    const mockFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/v1/auth/me") {
          if (isLoggedOut) {
            return Promise.resolve(
              problemResp({
                status: 401,
                code: "unauthorized",
                title: "Unauthorized",
                detail: "Session expired",
              }),
            );
          }
          return Promise.resolve(
            jsonResp(
              makeMe(
                [ORG_ACTIVE_OWNER, ORG_SUSPENDED_ADMIN],
                activeOrg,
                `sess-${activeOrg}`,
              ),
            ),
          );
        }
        if (url === "/v1/auth/sessions/current/organization" && method === "POST") {
          const body = JSON.parse(String(init?.body)) as {
            organization_id: string;
          };
          activeOrg = body.organization_id;
          const target =
            activeOrg === ORG_SUSPENDED_ADMIN.organization_id
              ? ORG_SUSPENDED_ADMIN
              : ORG_ACTIVE_OWNER;
          return Promise.resolve(
            jsonResp({
              session_id: `sess-${activeOrg}`,
              active_organization_id: activeOrg,
              role: target.role,
            }),
          );
        }
        if (url === "/v1/auth/logout" && method === "POST") {
          isLoggedOut = true;
          return Promise.resolve(new Response(null, { status: 204 }));
        }
        if (
          url.endsWith(`/endpoints/${EP_A.id}`) &&
          method === "GET"
        ) {
          return Promise.resolve(
            jsonResp(EP_A, 200, { ETag: `"hf1-a-${rotationCounter + 1}"` }),
          );
        }
        if (
          url.endsWith(`/endpoints/${EP_B.id}`) &&
          method === "GET"
        ) {
          return Promise.resolve(jsonResp(EP_B, 200, { ETag: '"hf1-b-1"' }));
        }
        if (url.endsWith("/subscriptions?page_size=25") && method === "GET") {
          return Promise.resolve(jsonResp({ subscriptions: [] }));
        }
        if (url.endsWith("/secret/rotate") && method === "POST") {
          rotationCounter += 1;
          const nextSecret =
            rotationCounter % 2 === 1 ? ROTATED_SECRET_1 : ROTATED_SECRET_2;
          return Promise.resolve(
            jsonResp({ secret: nextSecret }, 200, {
              ETag: `"hf1-a-${rotationCounter + 1}"`,
            }),
          );
        }
        return Promise.resolve(jsonResp({ endpoints: [] }));
      });

    // 1. Cached EP_A -> EP_B navigation clears already-open disclosure and never resurrects on EP_B -> EP_A
    const navView = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_B.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <div>
            <Link
              to={`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`}
            >
              Link to EP_A
            </Link>
            <Link
              to={`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_B.id}`}
            >
              Link to EP_B
            </Link>
            <Routes>
              <Route
                path="/orgs/:orgId/endpoints/:endpointId"
                element={<EndpointDetailPage />}
              />
            </Routes>
          </div>
        </AppProviders>
      </MemoryRouter>,
    );

    // Pre-cache EP_B first, then navigate to EP_A
    await waitFor(() =>
      expect(
        screen.getByTestId("endpoint-canonical-details"),
      ).toHaveTextContent(EP_B.id),
    );
    await user.click(screen.getByRole("link", { name: "Link to EP_A" }));
    await waitFor(() =>
      expect(
        screen.getByTestId("endpoint-canonical-details"),
      ).toHaveTextContent(EP_A.id),
    );

    // Rotate secret on EP_A so OneTimeSecretDisclosure is visibly open
    await user.click(screen.getByTestId("rotate-secret-button"));
    const confirmNav = await screen.findByTestId("rotate-secret-dialog");
    await user.click(
      within(confirmNav).getByRole("button", { name: "Confirm rotation" }),
    );
    const openDisclosure1 = await screen.findByTestId(
      "one-time-secret-disclosure",
    );
    expect(
      within(openDisclosure1).getByLabelText("Rotated webhook signing secret"),
    ).toHaveValue(ROTATED_SECRET_1);

    // Navigate to cached EP_B -> disclosure and plaintext immediately absent
    await user.click(screen.getByRole("link", { name: "Link to EP_B" }));
    await waitFor(() =>
      expect(
        screen.getByTestId("endpoint-canonical-details"),
      ).toHaveTextContent(EP_B.id),
    );
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.textContent ?? "").not.toContain(ROTATED_SECRET_1);

    // Navigating back to EP_A must NOT resurrect the previously cleared secret
    await user.click(screen.getByRole("link", { name: "Link to EP_A" }));
    await waitFor(() =>
      expect(
        screen.getByTestId("endpoint-canonical-details"),
      ).toHaveTextContent(EP_A.id),
    );
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.textContent ?? "").not.toContain(ROTATED_SECRET_1);
    navView.unmount();

    // 2. Organization switch clears an already-open disclosure
    const shellView = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");
    await user.click(screen.getByTestId("rotate-secret-button"));
    const confirmOrg = await screen.findByTestId("rotate-secret-dialog");
    await user.click(
      within(confirmOrg).getByRole("button", { name: "Confirm rotation" }),
    );
    const openDisclosure2 = await screen.findByTestId(
      "one-time-secret-disclosure",
    );
    expect(
      within(openDisclosure2).getByLabelText("Rotated webhook signing secret"),
    ).toHaveValue(ROTATED_SECRET_2);

    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_SUSPENDED_ADMIN.organization_id,
    );
    await waitFor(() =>
      expect(screen.getByTestId("active-role-badge")).toHaveTextContent(
        "admin",
      ),
    );
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.textContent ?? "").not.toContain(ROTATED_SECRET_2);
    shellView.unmount();

    // 3. Sign out clears an already-open disclosure
    activeOrg = ORG_ACTIVE_OWNER.organization_id;
    isLoggedOut = false;
    const logoutView = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");
    await user.click(screen.getByTestId("rotate-secret-button"));
    const confirmLogout = await screen.findByTestId("rotate-secret-dialog");
    await user.click(
      within(confirmLogout).getByRole("button", { name: "Confirm rotation" }),
    );
    const openDisclosure3 = await screen.findByTestId(
      "one-time-secret-disclosure",
    );
    expect(
      within(openDisclosure3).getByLabelText("Rotated webhook signing secret"),
    ).toHaveValue(ROTATED_SECRET_1);

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() =>
      expect(
        screen.queryByTestId("one-time-secret-disclosure"),
      ).not.toBeInTheDocument(),
    );
    expect(document.body.textContent ?? "").not.toContain(ROTATED_SECRET_1);
    logoutView.unmount();
  });
});
