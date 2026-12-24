// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import { StrictMode, useState } from "react";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { QueryClient } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../app/AppProviders.tsx";
import { AppRoutes } from "../app/router.tsx";
import { useApiClient } from "../context/ApiClientContext.tsx";
import { useAuth } from "../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../lib/api/auth.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
} from "../lib/auth/broadcast.ts";
import {
  ApiError,
  createApiClient,
  type ApiClient,
} from "../lib/api/index.ts";
import {
  ApiErrorAlert,
  FieldErrorText,
  PreconditionConflictBanner,
  RateLimitNotice,
  RequestIdBadge,
  getFieldErrorMessage,
} from "./errors/ApiErrorPrimitives.tsx";
import {
  OneTimeSecretDisclosure,
  useTransientSecret,
} from "./security/OneTimeSecretDisclosure.tsx";

afterEach(() => {
  cleanup();
  window.localStorage.clear();
  window.sessionStorage.clear();
});

const ORG_OWNER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a001",
  organization_name: "Acme Owner Org",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
  role: "owner",
};

const ORG_MEMBER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a002",
  organization_name: "Acme Member Org",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b002",
  role: "member",
};

const ORG_VIEWER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a003",
  organization_name: "Acme Viewer Org",
  organization_status: "suspended",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b003",
  role: "viewer",
};

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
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

describe("ApiClientContext and useApiClient() (Phase 16F-3A-1)", () => {
  it("throws a clear developer-facing error when used outside ApiClientProvider", () => {
    const consoleErrorSpy = vi
      .spyOn(console, "error")
      .mockImplementation(() => {});

    function OrphanConsumer() {
      useApiClient();
      return null;
    }

    try {
      expect(() => render(<OrphanConsumer />)).toThrow(
        /useApiClient must be used within an ApiClientProvider/,
      );
    } finally {
      consoleErrorSpy.mockRestore();
    }
  });

  it("shares the exact injected ApiClient instance across auth and feature consumers", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeMe([ORG_OWNER], ORG_OWNER.organization_id)));
      }
      if (url === "/v1/ping") {
        return Promise.resolve(jsonResp({ ok: true }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const injectedClient = createApiClient({ fetchImpl: mockFetch });
    let observedClient: ApiClient | undefined;
    let pingResult: boolean | undefined;

    function FeatureConsumer() {
      const client = useApiClient();
      const { status } = useAuth();
      observedClient = client;
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <button
            type="button"
            onClick={async () => {
              const res = await client.get<{ readonly ok: boolean }>("/ping");
              pingResult = res.data.ok;
            }}
          >
            Ping
          </button>
        </div>
      );
    }

    const user = userEvent.setup();
    render(
      <MemoryRouter>
        <AppProviders client={injectedClient}>
          <FeatureConsumer />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      ),
    );
    expect(observedClient).toBe(injectedClient);

    await user.click(screen.getByRole("button", { name: "Ping" }));
    await waitFor(() => expect(pingResult).toBe(true));
    expect(mockFetch).toHaveBeenCalledWith(
      "/v1/ping",
      expect.objectContaining({ method: "GET", credentials: "include" }),
    );
  });
});

describe("AppShell dashboard navigation, Overview, Not Found, and switch-error lifecycle (Phase 16F-3A-1 & 16F-3E Batch 1)", () => {
  it("renders Overview + 4 feature links without Audit Logs, highlights nested detail routes accurately, and navigates via HookFlow brand", async () => {
    const endpointId = "0194f474-7f65-7b4d-a9a7-6f59e0d3e999";
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_OWNER, ORG_MEMBER], ORG_OWNER.organization_id)),
        );
      }
      if (
        url ===
        `/v1/organizations/${ORG_OWNER.organization_id}/endpoints/${endpointId}`
      ) {
        return Promise.resolve(
          jsonResp({
            id: endpointId,
            organization_id: ORG_OWNER.organization_id,
            name: "Billing Hook",
            url: "https://hooks.example.test/billing",
            status: "active",
            signing_scheme: "hmac-sha256",
            description: null,
            http_headers: {},
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-01T00:00:00Z",
          }),
        );
      }
      if (url.startsWith(`/v1/organizations/${ORG_OWNER.organization_id}/deliveries`)) {
        return Promise.resolve(jsonResp({ deliveries: [] }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_OWNER.organization_id}/endpoints/${endpointId}`,
        ]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    const nav = await screen.findByRole("navigation", {
      name: "Dashboard navigation",
    });
    expect(nav).toBeInTheDocument();

    const overviewLink = screen.getByRole("link", { name: "Overview" });
    const endpointsLink = screen.getByRole("link", { name: "Endpoints" });
    const apiKeysLink = screen.getByRole("link", { name: "API Keys" });
    const eventsLink = screen.getByRole("link", { name: "Events" });
    const deliveriesLink = screen.getByRole("link", { name: "Deliveries" });

    expect(
      screen.queryByRole("link", { name: "Audit Logs" }),
    ).not.toBeInTheDocument();
    expect(overviewLink).not.toHaveAttribute("aria-current");
    expect(endpointsLink).toHaveAttribute("aria-current", "page");
    expect(apiKeysLink).not.toHaveAttribute("aria-current");
    expect(eventsLink).not.toHaveAttribute("aria-current");
    expect(deliveriesLink).not.toHaveAttribute("aria-current");

    // Clicking Deliveries activates Deliveries and renders the Deliveries list page
    const user = userEvent.setup();
    await user.click(deliveriesLink);
    expect(deliveriesLink).toHaveAttribute("aria-current", "page");
    expect(endpointsLink).not.toHaveAttribute("aria-current");
    expect(overviewLink).not.toHaveAttribute("aria-current");
    expect(
      screen.getByRole("region", { name: "Organization deliveries" }),
    ).toBeInTheDocument();

    // Clicking HookFlow brand returns to Organization Overview and marks Overview active (end)
    await user.click(screen.getByRole("link", { name: "HookFlow" }));
    expect(await screen.findByTestId("org-overview-page")).toBeInTheDocument();
    expect(overviewLink).toHaveAttribute("aria-current", "page");
    expect(deliveriesLink).not.toHaveAttribute("aria-current");
  });

  it("renders Organization Overview with role/status, capability-gated cards, zero extra API calls, and explicit OrgNotFoundPage on unknown paths", async () => {
    const user = userEvent.setup();
    const observedUrls: string[] = [];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      observedUrls.push(url);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_VIEWER], ORG_VIEWER.organization_id)),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const view1 = render(
      <MemoryRouter initialEntries={[`/orgs/${ORG_VIEWER.organization_id}`]}>
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    expect(await screen.findByTestId("org-overview-page")).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { name: ORG_VIEWER.organization_name }),
    ).toBeInTheDocument();
    expect(screen.getByTestId("org-overview-role")).toHaveTextContent("viewer");
    expect(screen.getByTestId("org-overview-status")).toHaveTextContent(
      "suspended",
    );
    expect(screen.getByTestId("org-overview-status-note")).toHaveTextContent(
      /suspended/i,
    );
    expect(screen.getByTestId("overview-card-endpoints")).toBeInTheDocument();
    expect(screen.getByTestId("overview-card-api-keys")).toBeInTheDocument();
    expect(screen.getByTestId("overview-card-events")).toBeInTheDocument();
    expect(screen.getByTestId("overview-card-deliveries")).toBeInTheDocument();
    expect(screen.queryByText(/Phase 16F-2/i)).not.toBeInTheDocument();
    // Zero extra API calls beyond /v1/auth/me
    expect(observedUrls).toEqual(["/v1/auth/me"]);
    view1.unmount();

    // Unknown role hides all feature cards fail-closed
    const unknownRoleOrg = {
      ...ORG_OWNER,
      role: "unknown_role" as unknown as UserOrganization["role"],
    };
    const unknownFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      if (String(input) === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([unknownRoleOrg], unknownRoleOrg.organization_id)),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });
    const viewUnknown = render(
      <MemoryRouter
        initialEntries={[`/orgs/${unknownRoleOrg.organization_id}`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: unknownFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    expect(
      await screen.findByTestId("org-overview-no-features"),
    ).toBeInTheDocument();
    expect(
      screen.queryByTestId("overview-card-endpoints"),
    ).not.toBeInTheDocument();
    viewUnknown.unmount();

    // Unknown nested organization route renders OrgNotFoundPage and links back to Overview
    const notFoundFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      if (String(input) === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_OWNER], ORG_OWNER.organization_id)),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_OWNER.organization_id}/does-not-exist/nested`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: notFoundFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    expect(await screen.findByTestId("org-not-found")).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { name: "Page not found" }),
    ).toBeInTheDocument();
    await user.click(
      screen.getByRole("link", { name: /Return to organization overview/i }),
    );
    expect(await screen.findByTestId("org-overview-page")).toBeInTheDocument();
  });

  it("supports dismissing AppShell switch errors and clears them on organization change or sessionEpoch rotation", async () => {
    const user = userEvent.setup();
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

    let activeOrg = ORG_OWNER.organization_id;
    let switchBehavior: "fail" | "succeed" = "fail";

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_OWNER, ORG_MEMBER], activeOrg)),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        if (switchBehavior === "fail") {
          return Promise.resolve(
            new Response(
              JSON.stringify({
                type: "about:blank",
                status: 500,
                code: "internal_error",
                title: "Internal Server Error",
                detail: "Temporary org switch error",
              }),
              {
                status: 500,
                headers: {
                  "Content-Type": "application/problem+json",
                  "X-Request-Id": "req-switch-500",
                },
              },
            ),
          );
        }
        const nextOrg =
          activeOrg === ORG_OWNER.organization_id
            ? ORG_MEMBER.organization_id
            : ORG_OWNER.organization_id;
        activeOrg = nextOrg;
        return Promise.resolve(
          jsonResp({
            session_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3c099",
            active_organization_id: nextOrg,
            role: nextOrg === ORG_MEMBER.organization_id ? "member" : "owner",
          }),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    render(
      <MemoryRouter initialEntries={[`/orgs/${ORG_OWNER.organization_id}`]}>
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          broadcastCoordinator={broadcastCoordinator}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("org-overview-page");

    // 1. Trigger failed switch -> alert appears with Request ID and Dismiss button
    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_MEMBER.organization_id,
    );
    const alert1 = await screen.findByTestId("org-switch-error");
    expect(alert1).toHaveTextContent(/Temporary org switch error/i);
    expect(alert1).toHaveTextContent("req-switch-500");

    // Clicking Dismiss clears the alert
    await user.click(
      screen.getByRole("button", {
        name: "Dismiss organization switch error",
      }),
    );
    expect(screen.queryByTestId("org-switch-error")).not.toBeInTheDocument();

    // 2. Trigger failed switch again, then rotate sessionEpoch via cross-tab password change -> error clears
    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_MEMBER.organization_id,
    );
    await screen.findByTestId("org-switch-error");

    act(() => {
      for (const listener of listeners) {
        listener({
          type: "auth:password_changed",
          sourceTabId: "other-tab",
          timestamp: Date.now(),
        });
      }
    });
    await waitFor(() => {
      expect(screen.queryByTestId("org-switch-error")).not.toBeInTheDocument();
    });

    // 3. Trigger failed switch again, then succeed switching to ORG_MEMBER and back -> old error never reappears
    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_MEMBER.organization_id,
    );
    await screen.findByTestId("org-switch-error");

    switchBehavior = "succeed";
    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_MEMBER.organization_id,
    );
    await waitFor(() => {
      expect(
        screen.getByRole("heading", { name: ORG_MEMBER.organization_name }),
      ).toBeInTheDocument();
      expect(screen.queryByTestId("org-switch-error")).not.toBeInTheDocument();
    });

    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_OWNER.organization_id,
    );
    await waitFor(() => {
      expect(
        screen.getByRole("heading", { name: ORG_OWNER.organization_name }),
      ).toBeInTheDocument();
    });
    expect(screen.queryByTestId("org-switch-error")).not.toBeInTheDocument();
  });

  it("omits Audit Logs for member and viewer roles while preserving accessible read links", async () => {
    for (const org of [ORG_MEMBER, ORG_VIEWER]) {
      const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
        const url = String(input);
        if (url === "/v1/auth/me") {
          return Promise.resolve(jsonResp(makeMe([org], org.organization_id)));
        }
        if (url.startsWith(`/v1/organizations/${org.organization_id}/events`)) {
          return Promise.resolve(jsonResp({ events: [] }));
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });
      const client = createApiClient({ fetchImpl: mockFetch });

      render(
        <MemoryRouter initialEntries={[`/orgs/${org.organization_id}/events`]}>
          <AppProviders client={client}>
            <AppRoutes />
          </AppProviders>
        </MemoryRouter>,
      );

      await screen.findByRole("navigation", { name: "Dashboard navigation" });
      expect(screen.getByRole("link", { name: "Endpoints" })).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "API Keys" })).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Events" })).toHaveAttribute(
        "aria-current",
        "page",
      );
      expect(
        screen.getByRole("link", { name: "Deliveries" }),
      ).toBeInTheDocument();
      expect(
        screen.queryByRole("link", { name: "Audit Logs" }),
      ).not.toBeInTheDocument();

      cleanup();
    }
  });

  it("removes dashboard navigation links from keyboard tab order and blocks clicks during org transition and logout (F16F3A1-06)", async () => {
    const user = userEvent.setup();
    let resolveSwitch!: (resp: Response) => void;
    let resolveLogout!: (resp: Response) => void;
    let activeOrg = ORG_OWNER.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_OWNER, ORG_MEMBER], activeOrg)),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return new Promise<Response>((resolve) => {
          resolveSwitch = resolve;
        });
      }
      if (url === "/v1/auth/logout") {
        return new Promise<Response>((resolve) => {
          resolveLogout = resolve;
        });
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_OWNER.organization_id}/endpoints`]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByRole("navigation", { name: "Dashboard navigation" });
    const endpointsLink = screen.getByRole("link", { name: "Endpoints" });
    expect(endpointsLink).not.toHaveAttribute("tabindex", "-1");
    expect(endpointsLink).not.toHaveAttribute("aria-disabled");

    // 1. Trigger org switch and verify nav links become non-focusable during transition
    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_MEMBER.organization_id,
    );

    await waitFor(() => {
      const navLinks = screen
        .getByRole("navigation", { name: "Dashboard navigation" })
        .querySelectorAll("a");
      expect(navLinks.length).toBeGreaterThan(0);
      for (const link of navLinks) {
        expect(link).toHaveAttribute("tabindex", "-1");
        expect(link).toHaveAttribute("aria-disabled", "true");
      }
    });

    activeOrg = ORG_MEMBER.organization_id;
    await act(async () => {
      resolveSwitch(
        jsonResp({
          session_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3c002",
          active_organization_id: ORG_MEMBER.organization_id,
          role: "member",
        }),
      );
    });

    // After switching to member org, Audit Logs is hidden and remaining links are focusable again
    await waitFor(() => {
      expect(
        screen.queryByRole("link", { name: "Audit Logs" }),
      ).not.toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Endpoints" })).not.toHaveAttribute(
        "tabindex",
        "-1",
      );
    });

    // 2. Trigger logout and verify nav links remain rendered and become non-focusable while logout is in flight
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => {
      const nav = screen.getByRole("navigation", {
        name: "Dashboard navigation",
      });
      const navLinks = nav.querySelectorAll("a");
      expect(navLinks.length).toBeGreaterThan(0);
      for (const link of navLinks) {
        expect(link).toHaveAttribute("tabindex", "-1");
        expect(link).toHaveAttribute("aria-disabled", "true");
      }
    });

    await act(async () => {
      resolveLogout(new Response(null, { status: 204 }));
    });
  });
});

describe("OneTimeSecretDisclosure security lifecycle (Phase 16F-3A-1)", () => {
  let originalClipboardDescriptor: PropertyDescriptor | undefined;

  beforeEach(() => {
    originalClipboardDescriptor = Object.getOwnPropertyDescriptor(
      globalThis.navigator,
      "clipboard",
    );
  });

  afterEach(() => {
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

  function assertSecretNotPersisted(
    queryClient: QueryClient | undefined,
    needle: string,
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
    const localSerialized = JSON.stringify(window.localStorage);
    const sessionSerialized = JSON.stringify(window.sessionStorage);

    expect(
      querySerialized.includes(needle),
      "secret must never enter TanStack Query cache",
    ).toBe(false);
    expect(
      mutationSerialized.includes(needle),
      "secret must never enter TanStack Mutation cache",
    ).toBe(false);
    expect(
      localSerialized.includes(needle),
      "secret must never enter localStorage",
    ).toBe(false);
    expect(
      sessionSerialized.includes(needle),
      "secret must never enter sessionStorage",
    ).toBe(false);
    expect(
      window.location.href.includes(needle),
      "secret must never enter URL",
    ).toBe(false);
  }

  it("displays warning, supports copy/mask/dismiss/Escape, clears on unmount, and never writes secret to caches or storage", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn<(text: string) => Promise<void>>().mockResolvedValue(undefined);
    Object.defineProperty(globalThis.navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      if (String(input) === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_OWNER], ORG_OWNER.organization_id)),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });
    const client = createApiClient({ fetchImpl: mockFetch });
    let capturedQC: QueryClient | undefined;
    const testSecret = "whsec_unit_test_ephemeral_token_001";

    function SecretHarness() {
      const { status } = useAuth();
      const { secret, revealSecret, clearSecret } = useTransientSecret();
      const [mounted, setMounted] = useState(true);
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <button type="button" onClick={() => revealSecret(testSecret)}>
            Trigger secret
          </button>
          <button type="button" onClick={() => setMounted(false)}>
            Unmount dialog
          </button>
          {mounted ? (
            <OneTimeSecretDisclosure
              secret={secret}
              onDismiss={clearSecret}
              title="Signing secret generated"
              label="Webhook signing secret"
            />
          ) : null}
        </div>
      );
    }

    render(
      <StrictMode>
        <MemoryRouter>
          <AppProviders
            client={client}
            onQueryClientReady={(qc) => {
              capturedQC = qc;
            }}
          >
            <SecretHarness />
          </AppProviders>
        </MemoryRouter>
      </StrictMode>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      ),
    );
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();

    // Reveal transient secret
    await user.click(screen.getByRole("button", { name: "Trigger secret" }));
    const dialog = screen.getByRole("dialog", {
      name: "Signing secret generated",
    });
    expect(dialog).toBeInTheDocument();
    expect(dialog).toHaveTextContent(/only once/i);

    const input = screen.getByTestId(
      "one-time-secret-value",
    ) as HTMLInputElement;
    expect(input.type).toBe("text");
    expect(input.value === testSecret, "input should contain active secret").toBe(
      true,
    );

    // Mask and unmask toggle
    await user.click(screen.getByRole("button", { name: "Hide secret" }));
    expect(input.type).toBe("password");
    await user.click(screen.getByRole("button", { name: "Show secret" }));
    expect(input.type).toBe("text");

    // Copy action
    await user.click(screen.getByRole("button", { name: "Copy secret" }));
    expect(writeText).toHaveBeenCalledTimes(1);
    expect(
      writeText.mock.calls[0]?.[0] === testSecret,
      "clipboard should receive active secret",
    ).toBe(true);
    expect(screen.getByRole("status")).toHaveTextContent(
      "Secret copied to clipboard.",
    );

    assertSecretNotPersisted(capturedQC, testSecret);

    // Dismiss clears secret from DOM and state
    await user.click(
      screen.getByRole("button", { name: "I have saved this secret" }),
    );
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(
      document.body.innerHTML.includes(testSecret),
      "dismissed secret must not remain in DOM",
    ).toBe(false);

    // Re-reveal and verify Escape key dismisses
    await user.click(screen.getByRole("button", { name: "Trigger secret" }));
    expect(screen.getByTestId("one-time-secret-disclosure")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();

    // Re-reveal and verify unmount removes secret cleanly
    await user.click(screen.getByRole("button", { name: "Trigger secret" }));
    expect(screen.getByTestId("one-time-secret-disclosure")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Unmount dialog" }));
    expect(
      document.body.innerHTML.includes(testSecret),
      "unmounted secret must not remain in DOM",
    ).toBe(false);

    assertSecretNotPersisted(capturedQC, testSecret);
  });

  it("clears the secret immediately on organization switch and on logout", async () => {
    const user = userEvent.setup();
    let activeOrg = ORG_OWNER.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_OWNER, ORG_MEMBER], activeOrg, `sess-${activeOrg}`)),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        activeOrg = ORG_MEMBER.organization_id;
        return Promise.resolve(
          jsonResp({
            session_id: `sess-${ORG_MEMBER.organization_id}`,
            active_organization_id: ORG_MEMBER.organization_id,
            role: "member",
          }),
        );
      }
      if (url === "/v1/auth/logout") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let capturedQC: QueryClient | undefined;
    let authApi!: ReturnType<typeof useAuth>;
    const dismissSpy = vi.fn();
    const secretA = "hf_live_ephemeral_secret_org_a";
    const secretB = "hf_live_ephemeral_secret_org_b";

    function LifecycleHarness() {
      authApi = useAuth();
      // Plain useState tests that OneTimeSecretDisclosure independently wipes
      // state and notifies onDismiss on org transition and logout.
      const [plainSecret, setPlainSecret] = useState<string | null>(null);
      const transient = useTransientSecret();
      return (
        <div>
          <span data-testid="auth-status">{authApi.status}</span>
          <span data-testid="transient-present">
            {transient.secret !== null ? "yes" : "no"}
          </span>
          <button
            type="button"
            onClick={() => {
              setPlainSecret(secretA);
              transient.revealSecret(secretA);
            }}
          >
            Reveal A
          </button>
          <button
            type="button"
            onClick={() => {
              setPlainSecret(secretB);
              transient.revealSecret(secretB);
            }}
          >
            Reveal B
          </button>
          <OneTimeSecretDisclosure
            secret={plainSecret}
            onDismiss={() => {
              dismissSpy();
              setPlainSecret(null);
            }}
          />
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
          <Routes>
            <Route path="/" element={<LifecycleHarness />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      ),
    );

    // 1. Reveal in Org A, then switch to Org B -> both disclosure and useTransientSecret clear automatically
    await user.click(screen.getByRole("button", { name: "Reveal A" }));
    expect(screen.getByTestId("one-time-secret-disclosure")).toBeInTheDocument();
    expect(screen.getByTestId("transient-present")).toHaveTextContent("yes");

    await act(async () => {
      await authApi.switchOrganization(ORG_MEMBER.organization_id);
    });

    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(screen.getByTestId("transient-present")).toHaveTextContent("no");
    expect(
      document.body.innerHTML.includes(secretA),
      "secret A must be cleared on org switch",
    ).toBe(false);
    expect(dismissSpy).toHaveBeenCalledTimes(1);
    assertSecretNotPersisted(capturedQC, secretA);

    // 2. Reveal in Org B, then logout -> both disclosure and useTransientSecret clear automatically
    await user.click(screen.getByRole("button", { name: "Reveal B" }));
    expect(screen.getByTestId("one-time-secret-disclosure")).toBeInTheDocument();
    expect(screen.getByTestId("transient-present")).toHaveTextContent("yes");

    await act(async () => {
      await authApi.logout();
    });

    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(screen.getByTestId("transient-present")).toHaveTextContent("no");
    expect(
      document.body.innerHTML.includes(secretB),
      "secret B must be cleared on logout",
    ).toBe(false);
    expect(dismissSpy).toHaveBeenCalledTimes(2);
    assertSecretNotPersisted(capturedQC, secretB);
  });

  it("clears secret on sessionEpoch rotation (changePassword), handles clipboard failure, and ignores async copy completion after dismiss/unmount (F16F3A1-01)", async () => {
    const user = userEvent.setup();
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_OWNER], ORG_OWNER.organization_id)),
        );
      }
      if (url === "/v1/auth/password") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let authApi!: ReturnType<typeof useAuth>;
    const dismissSpy = vi.fn();
    const secretVal = "whsec_async_copy_race_ephemeral_token";

    let resolveCopy!: () => void;
    let rejectCopy!: (err: Error) => void;
    let copyMode: "pending-resolve" | "pending-reject" | "unavailable" =
      "pending-resolve";

    const writeText = vi.fn<(text: string) => Promise<void>>().mockImplementation(
      () =>
        new Promise<void>((resolve, reject) => {
          resolveCopy = resolve;
          rejectCopy = reject;
        }),
    );

    Object.defineProperty(globalThis.navigator, "clipboard", {
      get: () =>
        copyMode === "unavailable" ? undefined : { writeText },
      configurable: true,
    });

    function AsyncCopyHarness() {
      authApi = useAuth();
      const [plainSecret, setPlainSecret] = useState<string | null>(null);
      const [mounted, setMounted] = useState(true);
      return (
        <div>
          <span data-testid="auth-status">{authApi.status}</span>
          <button type="button" onClick={() => setPlainSecret(secretVal)}>
            Open secret
          </button>
          <button type="button" onClick={() => setMounted(false)}>
            Unmount
          </button>
          {mounted ? (
            <OneTimeSecretDisclosure
              secret={plainSecret}
              onDismiss={() => {
                dismissSpy();
                setPlainSecret(null);
              }}
            />
          ) : null}
        </div>
      );
    }

    render(
      <MemoryRouter>
        <AppProviders client={client}>
          <AsyncCopyHarness />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      ),
    );

    // 1. Unavailable clipboard fails gracefully without exposing secret
    copyMode = "unavailable";
    await user.click(screen.getByRole("button", { name: "Open secret" }));
    await user.click(screen.getByRole("button", { name: "Copy secret" }));
    expect(screen.getByText(/Unable to copy automatically/i)).toBeInTheDocument();
    expect(
      screen.getByText(/Unable to copy automatically/i).textContent?.includes(secretVal),
    ).toBe(false);

    // 2. Pending clipboard promise resolved AFTER dismiss must not update state or schedule timer
    copyMode = "pending-resolve";
    const setTimeoutSpy = vi.spyOn(globalThis, "setTimeout");

    await user.click(screen.getByRole("button", { name: "Copy secret" }));
    await user.click(
      screen.getByRole("button", { name: "I have saved this secret" }),
    );
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();

    setTimeoutSpy.mockClear();
    await act(async () => {
      resolveCopy();
      await Promise.resolve();
    });
    expect(screen.queryByText(/Secret copied/i)).not.toBeInTheDocument();
    expect(setTimeoutSpy).not.toHaveBeenCalled();
    setTimeoutSpy.mockRestore();

    // 3. Pending clipboard promise rejected AFTER sessionEpoch rotation (changePassword) is ignored
    copyMode = "pending-reject";
    await user.click(screen.getByRole("button", { name: "Open secret" }));
    expect(screen.getByTestId("one-time-secret-disclosure")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Copy secret" }));

    await act(async () => {
      await authApi.changePassword({
        current_password: "old-password-123",
        new_password: "new-password-456",
      });
    });

    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    await act(async () => {
      rejectCopy(new Error("clipboard denied"));
      await Promise.resolve();
    });
    expect(
      screen.queryByText(/Unable to copy automatically/i),
    ).not.toBeInTheDocument();

    // 4. Pending clipboard promise resolved AFTER unmount schedules no timer
    copyMode = "pending-resolve";
    await user.click(screen.getByRole("button", { name: "Open secret" }));
    const setTimeoutUnmountSpy = vi.spyOn(globalThis, "setTimeout");

    await user.click(screen.getByRole("button", { name: "Copy secret" }));
    await user.click(screen.getByRole("button", { name: "Unmount" }));

    setTimeoutUnmountSpy.mockClear();
    await act(async () => {
      resolveCopy();
      await Promise.resolve();
    });
    expect(setTimeoutUnmountSpy).not.toHaveBeenCalled();
    setTimeoutUnmountSpy.mockRestore();
  });

  it("refuses secrets and calls onDismiss when logged out, during isTransitioning, and during isLoggingOut (F16F3A1R-03)", async () => {
    const user = userEvent.setup();
    let authenticated = false;
    let activeOrg = ORG_OWNER.organization_id;
    let resolveSwitch!: (resp: Response) => void;
    let resolveLogout!: (resp: Response) => void;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        if (!authenticated) {
          return Promise.resolve(
            jsonResp(
              {
                type: "about:blank",
                title: "Unauthorized",
                status: 401,
                code: "session_required",
                detail: "Authentication required.",
              },
              401,
            ),
          );
        }
        return Promise.resolve(
          jsonResp(makeMe([ORG_OWNER, ORG_MEMBER], activeOrg, `sess-${activeOrg}`)),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return new Promise<Response>((resolve) => {
          resolveSwitch = resolve;
        });
      }
      if (url === "/v1/auth/logout") {
        return new Promise<Response>((resolve) => {
          resolveLogout = resolve;
        });
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let authApi!: ReturnType<typeof useAuth>;
    const dismissSpy = vi.fn();
    const rejectedSecret = "whsec_inactive_context_must_never_render";

    function InactiveContextHarness() {
      authApi = useAuth();
      const [plainSecret, setPlainSecret] = useState<string | null>(null);
      const transient = useTransientSecret();
      return (
        <div>
          <span data-testid="auth-status">{authApi.status}</span>
          <span data-testid="transient-present">
            {transient.secret !== null ? "yes" : "no"}
          </span>
          <button
            type="button"
            onClick={() => {
              setPlainSecret(rejectedSecret);
              transient.revealSecret(rejectedSecret);
            }}
          >
            Inject secret
          </button>
          <OneTimeSecretDisclosure
            secret={plainSecret}
            onDismiss={() => {
              dismissSpy();
              setPlainSecret(null);
            }}
          />
        </div>
      );
    }

    render(
      <MemoryRouter>
        <AppProviders client={client}>
          <InactiveContextHarness />
        </AppProviders>
      </MemoryRouter>,
    );

    // 1. Logged out (unauthenticated): dialog never renders, onDismiss is called, useTransientSecret refuses
    await waitFor(() =>
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "unauthenticated",
      ),
    );
    await user.click(screen.getByRole("button", { name: "Inject secret" }));
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.innerHTML.includes(rejectedSecret)).toBe(false);
    expect(screen.getByTestId("transient-present")).toHaveTextContent("no");
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(1));

    // Authenticate session so we can test isTransitioning and isLoggingOut
    authenticated = true;
    await act(async () => {
      await authApi.revalidateSession();
    });
    await waitFor(() =>
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      ),
    );

    // 2. During isTransitioning (org switch in flight): dialog never renders, onDismiss is called
    let switchPromise!: Promise<unknown>;
    act(() => {
      switchPromise = authApi.switchOrganization(ORG_MEMBER.organization_id);
    });
    await user.click(screen.getByRole("button", { name: "Inject secret" }));
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.innerHTML.includes(rejectedSecret)).toBe(false);
    expect(screen.getByTestId("transient-present")).toHaveTextContent("no");
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(2));

    activeOrg = ORG_MEMBER.organization_id;
    await act(async () => {
      resolveSwitch(
        jsonResp({
          session_id: `sess-${ORG_MEMBER.organization_id}`,
          active_organization_id: ORG_MEMBER.organization_id,
          role: "member",
        }),
      );
      await switchPromise;
    });

    // 3. During isLoggingOut (logout in flight): dialog never renders, onDismiss is called
    let logoutPromise!: Promise<unknown>;
    act(() => {
      logoutPromise = authApi.logout();
    });
    await user.click(screen.getByRole("button", { name: "Inject secret" }));
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.innerHTML.includes(rejectedSecret)).toBe(false);
    expect(screen.getByTestId("transient-present")).toHaveTextContent("no");
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(3));

    await act(async () => {
      resolveLogout(new Response(null, { status: 204 }));
      await logoutPromise;
    });
  });

  it("manages modal focus entry, Tab/Shift+Tab containment (including from outside), and focus restoration on dismiss and context invalidation (F16F3A1-03, F16F3A1R-02)", async () => {
    const user = userEvent.setup();
    let activeOrg = ORG_OWNER.organization_id;
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_OWNER, ORG_MEMBER], activeOrg, `sess-${activeOrg}`)),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        activeOrg = ORG_MEMBER.organization_id;
        return Promise.resolve(
          jsonResp({
            session_id: `sess-${ORG_MEMBER.organization_id}`,
            active_organization_id: ORG_MEMBER.organization_id,
            role: "member",
          }),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });
    const client = createApiClient({ fetchImpl: mockFetch });
    const modalSecret = "whsec_modal_focus_test_token";
    let authApi!: ReturnType<typeof useAuth>;

    function FocusHarness() {
      authApi = useAuth();
      const { status } = authApi;
      const { secret, revealSecret, clearSecret } = useTransientSecret();
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <button type="button" onClick={() => revealSecret(modalSecret)}>
            Create secret
          </button>
          <OneTimeSecretDisclosure
            secret={secret}
            onDismiss={clearSecret}
            title="New secret"
          />
        </div>
      );
    }

    render(
      <MemoryRouter>
        <AppProviders client={client}>
          <FocusHarness />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      ),
    );

    const triggerButton = screen.getByRole("button", { name: "Create secret" });
    await user.click(triggerButton);

    const dialog = screen.getByRole("dialog", { name: "New secret" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    // Focus enters the dialog on open
    expect(dialog).toHaveFocus();

    const secretInput = screen.getByTestId("one-time-secret-value");
    const dismissButton = screen.getByRole("button", {
      name: "I have saved this secret",
    });

    // Shift+Tab from dialog wraps to last focusable element (dismiss button)
    await user.tab({ shift: true });
    expect(dismissButton).toHaveFocus();

    // Tab from last focusable element wraps back to first focusable element (secret input)
    await user.tab();
    expect(secretInput).toHaveFocus();

    // Shift+Tab from first focusable element wraps back to last focusable element (dismiss button)
    await user.tab({ shift: true });
    expect(dismissButton).toHaveFocus();

    // If focus escapes outside the dialog, Tab pulls focus to first control and Shift+Tab pulls to last control
    act(() => {
      triggerButton.focus();
    });
    expect(triggerButton).toHaveFocus();
    await user.tab();
    expect(secretInput).toHaveFocus();

    act(() => {
      triggerButton.focus();
    });
    expect(triggerButton).toHaveFocus();
    await user.tab({ shift: true });
    expect(dismissButton).toHaveFocus();

    // Escape closes dialog and restores focus back to the trigger button
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(triggerButton).toHaveFocus();

    // Re-open and verify context invalidation (org switch) closes dialog and restores focus to trigger button
    await user.click(triggerButton);
    expect(screen.getByRole("dialog", { name: "New secret" })).toHaveFocus();
    await act(async () => {
      await authApi.switchOrganization(ORG_MEMBER.organization_id);
    });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(triggerButton).toHaveFocus();
  });
});

describe("Shared API error presentation primitives (Phase 16F-3A-1)", () => {
  function makeApiError(overrides: {
    readonly status: number;
    readonly code: string;
    readonly title: string;
    readonly detail: string;
    readonly field?: string;
    readonly requestId?: string;
    readonly retryAfter?: string;
    readonly retryAfterSeconds?: number;
    readonly etag?: string;
    readonly isProblemDetails?: boolean;
  }): ApiError {
    return new ApiError({
      kind: "http",
      status: overrides.status,
      code: overrides.code,
      title: overrides.title,
      detail: overrides.detail,
      type: "about:blank",
      ...(overrides.field !== undefined ? { field: overrides.field } : {}),
      headers: {
        idempotentReplay: false,
        ...(overrides.requestId !== undefined
          ? { requestId: overrides.requestId }
          : {}),
        ...(overrides.retryAfter !== undefined
          ? { retryAfter: overrides.retryAfter }
          : {}),
        ...(overrides.retryAfterSeconds !== undefined
          ? { retryAfterSeconds: overrides.retryAfterSeconds }
          : {}),
        ...(overrides.etag !== undefined ? { etag: overrides.etag } : {}),
      },
      isProblemDetails: overrides.isProblemDetails ?? true,
    });
  }

  it("renders RFC 9457 Problem Details, field context, Request ID, and manual retry/dismiss", async () => {
    const user = userEvent.setup();
    const retrySpy = vi.fn();
    const dismissSpy = vi.fn();
    const err = makeApiError({
      status: 400,
      code: "invalid_url",
      title: "Bad Request",
      detail: "url must be an absolute https URL",
      field: "url",
      requestId: "req-12345",
    });

    render(
      <div>
        <ApiErrorAlert
          error={err}
          onRetry={retrySpy}
          onDismiss={dismissSpy}
        />
        <FieldErrorText id="url-err" error={err} field="url" />
        <FieldErrorText id="name-err" error={err} field="name" />
      </div>,
    );

    expect(getFieldErrorMessage(err, "url")).toBe(
      "url must be an absolute https URL",
    );
    expect(getFieldErrorMessage(err, "name")).toBeUndefined();

    const alert = screen.getByTestId("api-error-alert");
    expect(alert).toHaveTextContent("Bad Request");
    expect(alert).toHaveTextContent("url must be an absolute https URL");
    expect(screen.getByTestId("api-error-field")).toHaveTextContent("url");
    expect(screen.getByTestId("api-request-id")).toHaveTextContent("req-12345");
    expect(document.getElementById("url-err")).toHaveTextContent(
      "url must be an absolute https URL",
    );
    expect(document.getElementById("name-err")).toBeNull();

    // No automatic retry occurs until user explicitly clicks
    expect(retrySpy).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(retrySpy).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("button", { name: "Dismiss error" }));
    expect(dismissSpy).toHaveBeenCalledTimes(1);
  });

  it("routes HTTP 429 to RateLimitNotice using Retry-After without auto-retrying", () => {
    const err = makeApiError({
      status: 429,
      code: "rate_limit_exceeded",
      title: "Too Many Requests",
      detail: "Rate limit exceeded.",
      requestId: "req-429",
      retryAfter: "45",
      retryAfterSeconds: 45,
    });

    render(<ApiErrorAlert error={err} />);

    const notice = screen.getByTestId("rate-limit-notice");
    expect(notice).toHaveTextContent("Too many requests");
    expect(notice).toHaveTextContent("Wait 45 seconds before trying again.");
    expect(screen.getByTestId("api-request-id")).toHaveTextContent("req-429");
  });

  it("routes HTTP 412 to PreconditionConflictBanner with explicit manual reload action", async () => {
    const user = userEvent.setup();
    const reloadSpy = vi.fn();
    const err = makeApiError({
      status: 412,
      code: "precondition_failed",
      title: "Precondition Failed",
      detail: "the If-Match validator does not match the current representation",
      requestId: "req-412",
      etag: '"fresh-etag-2"',
    });

    render(<ApiErrorAlert error={err} onReloadConflict={reloadSpy} />);

    const banner = screen.getByTestId("precondition-conflict-banner");
    expect(banner).toHaveTextContent("Resource was modified");
    expect(banner).toHaveTextContent(
      "the If-Match validator does not match the current representation",
    );
    expect(screen.getByTestId("api-request-id")).toHaveTextContent("req-412");

    expect(reloadSpy).not.toHaveBeenCalled();
    await user.click(
      screen.getByRole("button", { name: "Reload latest version" }),
    );
    expect(reloadSpy).toHaveBeenCalledTimes(1);
  });

  it("renders safe fallback for non-ApiError exceptions without leaking internal messages", () => {
    const internalErr = new Error("sensitive-internal-stack-token");
    render(<ApiErrorAlert error={internalErr} />);

    const alert = screen.getByTestId("api-error-alert");
    expect(alert).toHaveTextContent("Unexpected error");
    expect(alert).not.toHaveTextContent("sensitive-internal-stack-token");

    // Direct primitive smoke checks
    cleanup();
    render(
      <div>
        <RequestIdBadge requestId={undefined} />
        <RateLimitNotice retryAfterSeconds={1} />
        <PreconditionConflictBanner />
      </div>,
    );
    expect(screen.queryByTestId("api-request-id")).not.toBeInTheDocument();
    expect(screen.getByTestId("rate-limit-notice")).toHaveTextContent(
      "Wait 1 second before trying again.",
    );
    expect(
      screen.getByTestId("precondition-conflict-banner"),
    ).toBeInTheDocument();
  });

  it("formats Retry-After accurately for zero, raw numeric strings, past/future HTTP dates, and missing values (F16F3A1-05)", () => {
    // 1. retryAfterSeconds = 0 with raw "0" must never say "Wait until 0"
    const { rerender } = render(
      <RateLimitNotice retryAfterSeconds={0} retryAfter="0" />,
    );
    expect(screen.getByTestId("rate-limit-notice")).toHaveTextContent(
      "Wait briefly before trying again.",
    );
    expect(screen.getByTestId("rate-limit-notice")).not.toHaveTextContent(
      /Wait until 0/i,
    );

    // 2. Raw numeric string without retryAfterSeconds is parsed as seconds, never HTTP date
    rerender(<RateLimitNotice retryAfter="60" />);
    expect(screen.getByTestId("rate-limit-notice")).toHaveTextContent(
      "Wait 60 seconds before trying again.",
    );
    expect(screen.getByTestId("rate-limit-notice")).not.toHaveTextContent(
      /Wait until 60/i,
    );

    // 3. Raw numeric "0"
    rerender(<RateLimitNotice retryAfter="0" />);
    expect(screen.getByTestId("rate-limit-notice")).toHaveTextContent(
      "Wait briefly before trying again.",
    );

    // 4. Past HTTP date
    rerender(<RateLimitNotice retryAfter="Mon, 01 Jan 2024 00:00:00 GMT" />);
    expect(screen.getByTestId("rate-limit-notice")).toHaveTextContent(
      "Wait briefly before trying again.",
    );

    // 5. Future HTTP date
    rerender(<RateLimitNotice retryAfter="Wed, 21 Oct 2099 07:28:00 GMT" />);
    expect(screen.getByTestId("rate-limit-notice")).toHaveTextContent(
      "Wait until Wed, 21 Oct 2099 07:28:00 GMT before trying again.",
    );

    // 6. Missing Retry-After
    rerender(<RateLimitNotice />);
    expect(screen.getByTestId("rate-limit-notice")).toHaveTextContent(
      "Wait briefly before trying again.",
    );

    // 7. Malformed non-numeric/non-date Retry-After string
    rerender(<RateLimitNotice retryAfter="not-a-valid-retry-after" />);
    expect(screen.getByTestId("rate-limit-notice")).toHaveTextContent(
      "Wait briefly before trying again.",
    );
    expect(screen.getByTestId("rate-limit-notice")).not.toHaveTextContent(
      /not-a-valid-retry-after/i,
    );
  });
});
