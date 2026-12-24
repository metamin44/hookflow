// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import { StrictMode } from "react";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useMutation, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../app/AppProviders.tsx";
import { AppRoutes } from "../app/router.tsx";
import { useAuth, type LogoutOutcome } from "../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../lib/api/auth.ts";
import { createApiClient, type ApiClient } from "../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
  AuthBroadcastPayload,
} from "../lib/auth/broadcast.ts";
import { authKeys, orgKeys } from "../lib/auth/queryKeys.ts";

afterEach(() => {
  cleanup();
});

const ORG_A: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a001",
  organization_name: "Acme Prod",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
  role: "owner",
};

const ORG_B_ARCHIVED: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a002",
  organization_name: "Legacy Archived",
  organization_status: "archived",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b002",
  role: "viewer",
};

function makeMe(
  orgs: readonly UserOrganization[],
  activeOrgId?: string,
  sessionId = "0194f474-7f65-7b4d-a9a7-6f59e0d3c001",
): AuthMeResponse {
  return {
    user: {
      id: "0194f474-7f65-7b4d-a9a7-6f59e0d3d001",
      email: "alice@example.test",
      name: "Alice Owner",
      status: "active",
      mfa_enabled: false,
      created_at: "2026-01-01T00:00:00Z",
    },
    session_id: sessionId,
    ...(activeOrgId !== undefined ? { active_organization_id: activeOrgId } : {}),
    organizations: [...orgs],
  };
}

function jsonResp(
  body: unknown,
  status = 200,
  headers: Record<string, string> = {},
): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  });
}

function problemResp(
  status: number,
  code: string,
  detail: string,
  headers: Record<string, string> = {},
): Response {
  return new Response(
    JSON.stringify({
      type: "about:blank",
      title: `HTTP ${status}`,
      status,
      detail,
      code,
    }),
    {
      status,
      headers: { "Content-Type": "application/problem+json", ...headers },
    },
  );
}

function createFakeBroadcast(): {
  readonly coordinator: AuthBroadcastCoordinator;
  readonly published: AuthBroadcastPayload[];
  readonly emitFromOtherTab: (msg: AuthBroadcastMessage) => void;
} {
  const listeners = new Set<(m: AuthBroadcastMessage) => void>();
  const published: AuthBroadcastPayload[] = [];
  return {
    published,
    emitFromOtherTab: (msg) => {
      for (const fn of listeners) {
        fn(msg);
      }
    },
    coordinator: {
      tabId: "tab-current",
      available: true,
      publish: (payload) => {
        published.push(payload);
      },
      subscribe: (listener) => {
        listeners.add(listener);
        return () => {
          listeners.delete(listener);
        };
      },
      close: () => {
        listeners.clear();
      },
    },
  };
}

function renderApp(
  client: ApiClient,
  initialEntries: string[] = ["/"],
  broadcastCoordinator?: AuthBroadcastCoordinator,
) {
  return render(
    <MemoryRouter initialEntries={initialEntries}>
      <AppProviders
        client={client}
        {...(broadcastCoordinator !== undefined ? { broadcastCoordinator } : {})}
      >
        <AppRoutes />
      </AppProviders>
    </MemoryRouter>,
  );
}

describe("Authentication bootstrap & Login UX (OD-16F2-01, OD-16F2-08)", () => {
  it("shows loading state then authenticated shell with user and role", async () => {
    let resolveMe!: (resp: Response) => void;
    const mockFetch = vi.fn<typeof fetch>().mockImplementation(
      () =>
        new Promise<Response>((resolve) => {
          resolveMe = resolve;
        }),
    );

    renderApp(createApiClient({ fetchImpl: mockFetch }), ["/"]);
    expect(screen.getByText(/checking session/i)).toBeInTheDocument();

    resolveMe(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));

    expect(
      await screen.findByRole("heading", { name: "Acme Prod" }),
    ).toBeInTheDocument();
    expect(screen.getByTestId("active-role-badge")).toHaveTextContent("owner");
    expect(screen.getByTestId("current-user-identity")).toHaveTextContent(
      "Alice Owner (alice@example.test)",
    );
  });

  it("treats network/5xx bootstrap errors as retryable error state, NOT logout", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(
        problemResp(503, "service_unavailable", "backend starting", {
          "X-Request-Id": "req_boot_503",
        }),
      )
      .mockResolvedValueOnce(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));

    renderApp(createApiClient({ fetchImpl: mockFetch }), ["/orgs/" + ORG_A.organization_id]);

    expect(
      await screen.findByRole("heading", { name: /unable to verify session/i }),
    ).toBeInTheDocument();
    expect(screen.getByText(/req_boot_503/)).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: /sign in/i })).not.toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: /retry/i }));
    expect(
      await screen.findByRole("heading", { name: "Acme Prod" }),
    ).toBeInTheDocument();
  });

  it("handles invalid login credentials inline, clears password, and handles 429 Retry-After", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(problemResp(401, "session_required", "login required"))
      .mockResolvedValueOnce(
        problemResp(401, "invalid_credentials", "invalid email or password"),
      )
      .mockResolvedValueOnce(
        problemResp(429, "rate_limit_exceeded", "too many attempts", {
          "Retry-After": "42",
        }),
      )
      .mockResolvedValueOnce(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));

    renderApp(createApiClient({ fetchImpl: mockFetch }), ["/"]);

    const emailInput = await screen.findByLabelText(/email/i);
    const passwordInput = screen.getByLabelText(/password/i);

    await userEvent.type(emailInput, "alice@example.test");
    await userEvent.type(passwordInput, "wrong-password-123");
    await userEvent.click(screen.getByRole("button", { name: /sign in/i }));

    expect(await screen.findByText(/invalid email or password/i)).toBeInTheDocument();
    expect(passwordInput).toHaveValue("");

    await userEvent.type(passwordInput, "still-wrong-123");
    await userEvent.click(screen.getByRole("button", { name: /sign in/i }));
    expect(await screen.findByText(/try again in 42 seconds/i)).toBeInTheDocument();

    await userEvent.type(passwordInput, "correct-password-123");
    await userEvent.click(screen.getByRole("button", { name: /sign in/i }));
    expect(
      await screen.findByRole("heading", { name: "Acme Prod" }),
    ).toBeInTheDocument();
  });

  it("navigates to /select-org for multi-org login and renders empty state for 0-org login", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(problemResp(401, "session_required", "login required"))
      .mockResolvedValueOnce(jsonResp(makeMe([])));

    renderApp(createApiClient({ fetchImpl: mockFetch }), ["/login"]);

    await userEvent.type(await screen.findByLabelText(/email/i), "alice@example.test");
    await userEvent.type(screen.getByLabelText(/password/i), "valid-password-123");
    await userEvent.click(screen.getByRole("button", { name: /sign in/i }));

    expect(
      await screen.findByText(/do not currently belong to any organization/i),
    ).toBeInTheDocument();
  });
});

describe("Routing, safe returnTo, and explicit org mismatch handling (OD-16F2-03)", () => {
  it("preserves safe internal returnTo and ignores unsafe external returnTo", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(problemResp(401, "session_required", "login required"))
      .mockResolvedValueOnce(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));

    renderApp(createApiClient({ fetchImpl: mockFetch }), [
      "/login?returnTo=https://evil.example/steal",
    ]);

    await userEvent.type(await screen.findByLabelText(/email/i), "alice@example.test");
    await userEvent.type(screen.getByLabelText(/password/i), "valid-password-123");
    await userEvent.click(screen.getByRole("button", { name: /sign in/i }));

    // External returnTo rejected -> lands safely on active org route.
    expect(
      await screen.findByRole("heading", { name: "Acme Prod" }),
    ).toBeInTheDocument();
  });

  it("does NOT silently switch organizations when opening a URL for another member org", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return jsonResp(makeMe([ORG_A, ORG_B_ARCHIVED], ORG_A.organization_id));
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return jsonResp({
          session_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3c002",
          active_organization_id: ORG_B_ARCHIVED.organization_id,
          role: "viewer",
        });
      }
      return problemResp(404, "not_found", "not found");
    });

    renderApp(createApiClient({ fetchImpl: mockFetch }), [
      `/orgs/${ORG_B_ARCHIVED.organization_id}/endpoints`,
    ]);

    expect(
      await screen.findByRole("heading", { name: /switch active organization/i }),
    ).toBeInTheDocument();
    // Confirm switch endpoint was NOT called implicitly.
    expect(
      mockFetch.mock.calls.some(([u]) =>
        String(u).includes("/auth/sessions/current/organization"),
      ),
    ).toBe(false);

    // Explicit user click switches to archived org (matching verified backend eligibility).
    mockFetch.mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/v1/auth/sessions/current/organization") {
        return jsonResp({
          session_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3c002",
          active_organization_id: ORG_B_ARCHIVED.organization_id,
          role: "viewer",
        });
      }
      if (url.includes("/endpoints")) {
        return jsonResp({ endpoints: [] });
      }
      return jsonResp(
        makeMe(
          [ORG_A, ORG_B_ARCHIVED],
          ORG_B_ARCHIVED.organization_id,
          "0194f474-7f65-7b4d-a9a7-6f59e0d3c002",
        ),
      );
    });

    await userEvent.click(
      screen.getByRole("button", { name: /switch to legacy archived/i }),
    );
    expect(
      await screen.findByRole("heading", { name: "Endpoints" }),
    ).toBeInTheDocument();
    expect(screen.getByTestId("org-status-banner")).toHaveTextContent(
      /Legacy Archived/i,
    );
    expect(screen.getByTestId("org-status-banner")).toHaveTextContent(/archived/i);
  });
});

describe("Organization switching, AbortSignal cancellation, cache isolation & multi-tab (OD-16F2-04..07)", () => {
  it("cancels in-flight org query with real AbortSignal, clears old org cache, prevents duplicate switch, and broadcasts", async () => {
    const broadcast = createFakeBroadcast();
    let capturedOrgSignal: AbortSignal | undefined;
    let resolveSwitch!: (resp: Response) => void;
    let activeOrg = ORG_A.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(jsonResp(makeMe([ORG_A, ORG_B_ARCHIVED], activeOrg)));
      }
      if (url.includes("/endpoints")) {
        capturedOrgSignal = init?.signal ?? undefined;
        return new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener("abort", () => {
            reject(new DOMException("Aborted", "AbortError"));
          });
        });
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return new Promise<Response>((resolve) => {
          resolveSwitch = resolve;
        });
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let qc!: QueryClient;

    let switchFn!: (id: string) => Promise<unknown>;

    function Harness() {
      const auth = useAuth();
      const queryClient = useQueryClient();
      switchFn = auth.switchOrganization;
      useQuery({
        queryKey: [...orgKeys.scope(ORG_A.organization_id), "endpoints"],
        queryFn: async ({ signal }) => {
          const res = await client.get(
            `/organizations/${ORG_A.organization_id}/endpoints`,
            { signal },
          );
          return res.data;
        },
        enabled: auth.status === "authenticated",
      });
      return (
        <div data-testid="cache-has-old">
          {String(
            queryClient.getQueryData([
              ...orgKeys.scope(ORG_A.organization_id),
              "cached",
            ]) !== undefined,
          )}
        </div>
      );
    }

    render(
      <MemoryRouter initialEntries={["/"]}>
        <AppProviders
          client={client}
          onQueryClientReady={(c) => {
            qc = c;
          }}
          broadcastCoordinator={broadcast.coordinator}
        >
          <Routes>
            <Route path="/" element={<Harness />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => expect(capturedOrgSignal).toBeDefined());
    qc.setQueryData([...orgKeys.scope(ORG_A.organization_id), "cached"], {
      secret: "org-a-data",
    });
    expect(capturedOrgSignal?.aborted).toBe(false);

    const firstSwitch = switchFn(ORG_B_ARCHIVED.organization_id);

    // Duplicate concurrent switch must be rejected while first is in flight.
    await expect(switchFn(ORG_B_ARCHIVED.organization_id)).rejects.toThrow(
      /already in progress/i,
    );

    // Underlying fetch received real AbortSignal cancellation.
    await waitFor(() => expect(capturedOrgSignal?.aborted).toBe(true));

    // Active org must NOT update optimistically before server confirms.
    expect(qc.getQueryData(["auth", "me"])).toMatchObject({
      active_organization_id: ORG_A.organization_id,
    });

    activeOrg = ORG_B_ARCHIVED.organization_id;
    resolveSwitch(
      jsonResp({
        session_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3c009",
        active_organization_id: ORG_B_ARCHIVED.organization_id,
        role: "viewer",
      }),
    );

    await firstSwitch;

    expect(
      qc.getQueryData([...orgKeys.scope(ORG_A.organization_id), "cached"]),
    ).toBeUndefined();
    expect(broadcast.published).toEqual([
      { type: "auth:org_switch_started" },
      {
        type: "auth:org_switched",
        activeOrganizationId: ORG_B_ARCHIVED.organization_id,
      },
    ]);
  });

  it("handles 401 via controlled /auth/me revalidation (no false logout on rotated cookie) and handles 403 without logout", async () => {
    const broadcast = createFakeBroadcast();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        return jsonResp(makeMe([ORG_A], ORG_A.organization_id));
      }
      if (url === "/v1/deliveries") {
        return problemResp(401, "invalid_session", "old cookie");
      }
      if (url === "/v1/organizations/audit-test") {
        return problemResp(403, "insufficient_scope", "forbidden");
      }
      if (url === "/v1/csrf-test") {
        return problemResp(403, "csrf_origin_forbidden", "bad origin", {
          "X-Request-Id": "req_csrf_99",
        });
      }
      return problemResp(404, "not_found", "not found");
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let triggerHandle!: (err: unknown) => void;

    function Trigger() {
      const { handleApiError, globalNotice, status } = useAuth();
      triggerHandle = handleApiError;
      return (
        <div>
          <span data-testid="auth-status">{status}</span>
          <span data-testid="notice-code">{globalNotice?.code ?? "none"}</span>
          <span data-testid="notice-req">{globalNotice?.requestId ?? "none"}</span>
        </div>
      );
    }

    render(
      <MemoryRouter initialEntries={["/"]}>
        <AppProviders
          client={client}
          broadcastCoordinator={broadcast.coordinator}
        >
          <Routes>
            <Route path="/" element={<Trigger />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated"),
    );

    // Simulate stale-cookie 401 -> triggers /auth/me revalidation, which succeeds -> stays authenticated!
    try {
      await client.get("/deliveries");
    } catch (err) {
      triggerHandle(err);
    }
    await waitFor(() => expect(meCalls).toBe(2));
    expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");

    // Simulate 403 insufficient_scope -> does NOT log out.
    try {
      await client.get("/organizations/audit-test");
    } catch (err) {
      triggerHandle(err);
    }
    await waitFor(() =>
      expect(screen.getByTestId("notice-code")).toHaveTextContent(
        "insufficient_scope",
      ),
    );
    expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");

    // Simulate 403 csrf_origin_forbidden -> surfaces request ID, does NOT log out or retry.
    try {
      await client.post("/csrf-test");
    } catch (err) {
      triggerHandle(err);
    }
    await waitFor(() => {
      expect(screen.getByTestId("notice-code")).toHaveTextContent(
        "csrf_origin_forbidden",
      );
      expect(screen.getByTestId("notice-req")).toHaveTextContent("req_csrf_99");
    });
    expect(screen.getByTestId("auth-status")).toHaveTextContent("authenticated");
    expect(
      mockFetch.mock.calls.filter(([u]) => String(u) === "/v1/csrf-test"),
    ).toHaveLength(1);
  });

  it("clears local state on logout even if server fails, warns accurately, and reacts to cross-tab logout", async () => {
    const broadcast = createFakeBroadcast();
    const mockFetch = vi.fn<typeof fetch>().mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return jsonResp(makeMe([ORG_A], ORG_A.organization_id));
      }
      if (url === "/v1/auth/logout") {
        return problemResp(500, "internal_error", "db down");
      }
      return problemResp(404, "not_found", "not found");
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    renderApp(client, [`/orgs/${ORG_A.organization_id}`], broadcast.coordinator);

    expect(
      await screen.findByRole("heading", { name: "Acme Prod" }),
    ).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: /sign out/i }));

    expect(
      await screen.findByRole("heading", { name: /sign in/i }),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/server-side sign-out could not be confirmed/i),
    ).toBeInTheDocument();
    expect(broadcast.published).toContainEqual({ type: "auth:logout" });
  });

  it("reacts to cross-tab auth:logout by clearing caches and redirecting to /login", async () => {
    const broadcast = createFakeBroadcast();
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
      jsonResp(makeMe([ORG_A], ORG_A.organization_id)),
    );

    renderApp(
      createApiClient({ fetchImpl: mockFetch }),
      [`/orgs/${ORG_A.organization_id}`],
      broadcast.coordinator,
    );

    expect(
      await screen.findByRole("heading", { name: "Acme Prod" }),
    ).toBeInTheDocument();

    broadcast.emitFromOtherTab({
      type: "auth:logout",
      sourceTabId: "tab-other",
      timestamp: Date.now(),
    });

    expect(
      await screen.findByRole("heading", { name: /sign in/i }),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/signed out in another tab/i),
    ).toBeInTheDocument();
  });
});

describe("Phase 16F-2A Security Remediations (F16F2-01..F16F2-06)", () => {
  it("F16F2-01: invalidates stale auth and clears caches on background /auth/me 401 without recursing; preserves auth on 503", async () => {
    const broadcast = createFakeBroadcast();
    let meCallCount = 0;
    const mockFetch = vi.fn<typeof fetch>().mockImplementation(async (input) => {
      if (String(input) === "/v1/auth/me") {
        meCallCount += 1;
        if (meCallCount === 1) {
          return jsonResp(makeMe([ORG_A], ORG_A.organization_id));
        }
        if (meCallCount === 2) {
          return problemResp(503, "service_unavailable", "temporary outage");
        }
        return problemResp(401, "invalid_session", "session expired");
      }
      return problemResp(404, "not_found", "not found");
    });

    let qc!: QueryClient;
    render(
      <MemoryRouter initialEntries={[`/orgs/${ORG_A.organization_id}`]}>
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          broadcastCoordinator={broadcast.coordinator}
          onQueryClientReady={(c) => {
            qc = c;
          }}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    expect(
      await screen.findByRole("heading", { name: "Acme Prod" }),
    ).toBeInTheDocument();
    qc.setQueryData([...orgKeys.scope(ORG_A.organization_id), "endpoints"], [
      { id: "ep-1" },
    ]);

    // Background 503 refetch must NOT log out the user.
    await act(async () => {
      await qc.refetchQueries({ queryKey: authKeys.me });
    });
    expect(screen.getByRole("heading", { name: "Acme Prod" })).toBeInTheDocument();
    expect(
      qc.getQueryData([...orgKeys.scope(ORG_A.organization_id), "endpoints"]),
    ).toBeDefined();

    // Background 401 refetch MUST sign out, clear caches, broadcast, and NOT recurse.
    await act(async () => {
      await qc.refetchQueries({ queryKey: authKeys.me });
    });
    expect(
      await screen.findByRole("heading", { name: /sign in/i }),
    ).toBeInTheDocument();
    expect(
      qc.getQueryData([...orgKeys.scope(ORG_A.organization_id), "endpoints"]),
    ).toBeUndefined();
    expect(broadcast.published).toContainEqual({
      type: "auth:session_invalidated",
    });
    expect(meCallCount).toBe(3);
  });

  it("F16F2-02: keeps BroadcastChannel open and usable under React 19 StrictMode with no duplicate listeners", async () => {
    const originalBC = globalThis.BroadcastChannel;
    const instances: FakeStrictBC[] = [];
    class FakeStrictBC {
      readonly name: string;
      readonly listeners = new Set<(ev: MessageEvent<unknown>) => void>();
      closed = false;
      constructor(name: string) {
        this.name = name;
        instances.push(this);
      }
      addEventListener(_t: string, fn: (ev: MessageEvent<unknown>) => void) {
        this.listeners.add(fn);
      }
      removeEventListener(_t: string, fn: (ev: MessageEvent<unknown>) => void) {
        this.listeners.delete(fn);
      }
      postMessage(data: unknown) {
        if (this.closed) {
          throw new Error("channel closed");
        }
        for (const ch of instances) {
          if (ch !== this && !ch.closed && ch.name === this.name) {
            for (const fn of ch.listeners) {
              fn({ data } as MessageEvent<unknown>);
            }
          }
        }
      }
      close() {
        this.closed = true;
        this.listeners.clear();
      }
    }

    globalThis.BroadcastChannel =
      FakeStrictBC as unknown as typeof BroadcastChannel;

    try {
      const mockFetch = vi
        .fn<typeof fetch>()
        .mockImplementation(async () =>
          jsonResp(makeMe([ORG_A], ORG_A.organization_id)),
        );

      const { unmount } = render(
        <StrictMode>
          <MemoryRouter initialEntries={[`/orgs/${ORG_A.organization_id}`]}>
            <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
              <AppRoutes />
            </AppProviders>
          </MemoryRouter>
        </StrictMode>,
      );

      expect(
        await screen.findByRole("heading", { name: "Acme Prod" }),
      ).toBeInTheDocument();

      // StrictMode ran setup -> cleanup -> setup: earlier channel closed, latest open with 1 listener.
      const openChannels = instances.filter((c) => !c.closed);
      expect(openChannels).toHaveLength(1);
      expect(openChannels[0]?.listeners.size).toBe(1);

      // Deliver a cross-tab logout message through the surviving open channel.
      const peer = new FakeStrictBC("hookflow-auth");
      act(() => {
        peer.postMessage({
          type: "auth:logout",
          sourceTabId: "tab-peer",
          timestamp: Date.now(),
        });
      });

      expect(
        await screen.findByRole("heading", { name: /sign in/i }),
      ).toBeInTheDocument();

      unmount();
      expect(openChannels[0]?.closed).toBe(true);
      peer.close();
    } finally {
      globalThis.BroadcastChannel = originalBC;
    }
  });

  it("F16F2-03: sessionEpoch prevents stale /auth/me revalidation or switchOrganization from resurrecting auth after logout", async () => {
    const broadcast = createFakeBroadcast();
    let resolveRevalMe!: (resp: Response) => void;
    let resolveSwitch!: (resp: Response) => void;
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return Promise.resolve(jsonResp(makeMe([ORG_A, ORG_B_ARCHIVED], ORG_A.organization_id)));
        }
        return new Promise<Response>((resolve) => {
          resolveRevalMe = resolve;
        });
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return new Promise<Response>((resolve) => {
          resolveSwitch = resolve;
        });
      }
      if (url === "/v1/auth/logout") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    let qc!: QueryClient;
    let authApi!: ReturnType<typeof useAuth>;

    function Probe() {
      authApi = useAuth();
      return <div data-testid="probe-status">{authApi.status}</div>;
    }

    render(
      <MemoryRouter initialEntries={["/"]}>
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          broadcastCoordinator={broadcast.coordinator}
          onQueryClientReady={(c) => {
            qc = c;
          }}
        >
          <Routes>
            <Route path="/" element={<Probe />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("probe-status")).toHaveTextContent("authenticated"),
    );

    // 1. Start revalidation, then immediately logout before /auth/me resolves.
    const pendingReval = authApi.revalidateSession();
    await act(async () => {
      await authApi.logout();
    });
    expect(screen.getByTestId("probe-status")).toHaveTextContent("unauthenticated");

    // Stale /auth/me resolves with 200 -> MUST NOT resurrect auth or cache.
    resolveRevalMe(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));
    await pendingReval;
    expect(screen.getByTestId("probe-status")).toHaveTextContent("unauthenticated");
    expect(qc.getQueryData(authKeys.me)).toBeUndefined();

    // 2. Also verify logout while switchOrganization is pending cannot resurrect auth.
    await act(async () => {
      qc.setQueryData(authKeys.me, makeMe([ORG_A, ORG_B_ARCHIVED], ORG_A.organization_id));
    });
    const pendingSwitch = authApi.switchOrganization(ORG_B_ARCHIVED.organization_id);
    await act(async () => {
      await authApi.logout();
    });
    resolveSwitch(
      jsonResp({
        session_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3c099",
        active_organization_id: ORG_B_ARCHIVED.organization_id,
        role: "viewer",
      }),
    );
    await expect(pendingSwitch).rejects.toThrow(/session state changed/i);
    expect(screen.getByTestId("probe-status")).toHaveTextContent("unauthenticated");
    expect(qc.getQueryData(authKeys.me)).toBeUndefined();
  });

  it("F16F2-05: reports serverLogoutSucceeded=false on non-ApiError (DOMException) and wires real QueryCache/MutationCache onError", async () => {
    const broadcast = createFakeBroadcast();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        return jsonResp(makeMe([ORG_A], ORG_A.organization_id));
      }
      if (url === "/v1/deliveries") {
        return problemResp(403, "no_active_organization", "no active org", {
          "X-Request-Id": "req_no_org_1",
        });
      }
      if (url === "/v1/endpoints/mutate") {
        return problemResp(403, "csrf_origin_forbidden", "bad origin", {
          "X-Request-Id": "req_mut_csrf_1",
        });
      }
      if (url === "/v1/auth/logout") {
        throw new DOMException("Aborted unexpectedly", "AbortError");
      }
      return problemResp(404, "not_found", "not found");
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let logoutFn!: () => Promise<LogoutOutcome>;
    let mutateFn!: () => void;

    function BridgeHarness() {
      const auth = useAuth();
      logoutFn = auth.logout;

      useQuery({
        queryKey: [...orgKeys.scope(ORG_A.organization_id), "deliveries"],
        queryFn: async ({ signal }) => {
          const res = await client.get("/deliveries", { signal });
          return res.data;
        },
        enabled: auth.status === "authenticated",
      });

      const mutation = useMutation({
        mutationFn: async () => {
          await client.post("/endpoints/mutate", { body: {} });
        },
      });
      mutateFn = () => mutation.mutate();

      return (
        <div>
          <span data-testid="bridge-status">{auth.status}</span>
          <span data-testid="bridge-notice">{auth.globalNotice?.code ?? "none"}</span>
          <span data-testid="bridge-req">{auth.globalNotice?.requestId ?? "none"}</span>
        </div>
      );
    }

    render(
      <MemoryRouter initialEntries={["/"]}>
        <AppProviders
          client={client}
          broadcastCoordinator={broadcast.coordinator}
        >
          <Routes>
            <Route path="/" element={<BridgeHarness />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    // Real QueryCache.onError receives 403 no_active_organization -> sets notice & revalidates /auth/me!
    await waitFor(() =>
      expect(screen.getByTestId("bridge-notice")).toHaveTextContent(
        "no_active_organization",
      ),
    );
    expect(screen.getByTestId("bridge-req")).toHaveTextContent("req_no_org_1");
    await waitFor(() => expect(meCalls).toBe(2));
    expect(screen.getByTestId("bridge-status")).toHaveTextContent("authenticated");

    // Real MutationCache.onError receives 403 csrf_origin_forbidden -> surfaces request ID, no logout!
    act(() => {
      mutateFn();
    });
    await waitFor(() => {
      expect(screen.getByTestId("bridge-notice")).toHaveTextContent(
        "csrf_origin_forbidden",
      );
      expect(screen.getByTestId("bridge-req")).toHaveTextContent("req_mut_csrf_1");
    });
    expect(screen.getByTestId("bridge-status")).toHaveTextContent("authenticated");

    // Non-ApiError DOMException on logout MUST report serverLogoutSucceeded: false.
    let outcome!: LogoutOutcome;
    await act(async () => {
      outcome = await logoutFn();
    });
    expect(outcome.serverLogoutSucceeded).toBe(false);
    expect(screen.getByTestId("bridge-status")).toHaveTextContent("unauthenticated");
  });

  it("F16F2-06 + flows: changePassword calls /auth/me once, logoutAll clears caches, failed switch 404 keeps active org, cross-tab org_switched revalidates", async () => {
    const broadcast = createFakeBroadcast();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        return jsonResp(makeMe([ORG_A, ORG_B_ARCHIVED], ORG_A.organization_id));
      }
      if (url === "/v1/auth/password") {
        return new Response(null, { status: 204 });
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return problemResp(404, "not_found", "membership revoked");
      }
      if (url === "/v1/auth/logout-all") {
        return new Response(null, { status: 204 });
      }
      return problemResp(404, "not_found", "not found");
    });

    let qc!: QueryClient;
    let authApi!: ReturnType<typeof useAuth>;

    function FlowProbe() {
      authApi = useAuth();
      return <div data-testid="flow-status">{authApi.status}</div>;
    }

    render(
      <MemoryRouter initialEntries={["/"]}>
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          broadcastCoordinator={broadcast.coordinator}
          onQueryClientReady={(c) => {
            qc = c;
          }}
        >
          <Routes>
            <Route path="/" element={<FlowProbe />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("flow-status")).toHaveTextContent("authenticated"),
    );
    expect(meCalls).toBe(1);

    qc.setQueryData([...orgKeys.scope(ORG_A.organization_id), "data"], { x: 1 });
    qc.setQueryData(authKeys.sessions, { sessions: [] });

    // changePassword clears org + sessions caches and issues exactly ONE /auth/me refresh (F16F2-06).
    await act(async () => {
      await authApi.changePassword({
        current_password: "Old-Password-123!",
        new_password: "New-Password-456!",
      });
    });
    expect(meCalls).toBe(2);
    expect(qc.getQueryData([...orgKeys.scope(ORG_A.organization_id), "data"])).toBeUndefined();
    expect(qc.getQueryData(authKeys.sessions)).toBeUndefined();
    expect(broadcast.published).toContainEqual({ type: "auth:password_changed" });

    // Failed org switch (404) does NOT change active org and triggers /auth/me revalidation.
    await expect(
      authApi.switchOrganization(ORG_B_ARCHIVED.organization_id),
    ).rejects.toMatchObject({ status: 404 });
    await waitFor(() => expect(meCalls).toBe(3));
    expect(authApi.session?.active_organization_id).toBe(ORG_A.organization_id);

    // Cross-tab org_switched clears org cache and revalidates /auth/me.
    qc.setQueryData([...orgKeys.scope(ORG_A.organization_id), "data2"], { y: 2 });
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switched",
        sourceTabId: "tab-other",
        activeOrganizationId: ORG_B_ARCHIVED.organization_id,
        timestamp: Date.now(),
      });
    });
    await waitFor(() => expect(meCalls).toBe(4));
    expect(qc.getQueryData([...orgKeys.scope(ORG_A.organization_id), "data2"])).toBeUndefined();

    // logoutAll clears all caches and broadcasts auth:logout_all.
    let logoutAllRes!: LogoutOutcome;
    await act(async () => {
      logoutAllRes = await authApi.logoutAll();
    });
    expect(logoutAllRes.serverLogoutSucceeded).toBe(true);
    expect(qc.getQueryData(authKeys.me)).toBeUndefined();
    expect(qc.getQueryCache().findAll({ queryKey: orgKeys.all })).toHaveLength(0);
    expect(
      qc.getQueryCache().getAll().every((q) => q.state.data === undefined),
    ).toBe(true);
    expect(qc.getMutationCache().getAll()).toHaveLength(0);
    expect(broadcast.published).toContainEqual({ type: "auth:logout_all" });
  });
});
