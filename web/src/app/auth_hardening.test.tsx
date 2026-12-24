// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import { StrictMode, useState } from "react";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { QueryClient } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "./AppProviders.tsx";
import { AppRoutes } from "./router.tsx";
import {
  CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS,
  useAuth,
} from "../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../lib/api/auth.ts";
import { createApiClient, isApiError } from "../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
  AuthBroadcastPayload,
} from "../lib/auth/broadcast.ts";
import { authKeys, orgKeys } from "../lib/auth/queryKeys.ts";
import { useSessionMutation } from "../lib/auth/useSessionMutation.ts";

afterEach(() => {
  vi.useRealTimers();
  cleanup();
});

const ORG_A: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a201",
  organization_name: "Alpha Org",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b201",
  role: "owner",
};

const ORG_B: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a202",
  organization_name: "Beta Org",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b202",
  role: "admin",
};

interface Deferred<T> {
  readonly promise: Promise<T>;
  readonly resolve: (value: T) => void;
  readonly reject: (reason?: unknown) => void;
}

function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeMe(
  orgs: readonly UserOrganization[],
  activeOrgId?: string,
  sessionId = "0194f474-7f65-7b4d-a9a7-6f59e0d3c201",
): AuthMeResponse {
  return {
    user: {
      id: "0194f474-7f65-7b4d-a9a7-6f59e0d3d201",
      email: "alice@example.test",
      name: "Alice Owner",
      status: "active",
      mfa_enabled: false,
      created_at: "2026-01-01T00:00:00Z",
    },
    session_id: sessionId,
    ...(activeOrgId !== undefined
      ? { active_organization_id: activeOrgId }
      : {}),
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

function createFakeBroadcast(tabId = "tab-current"): {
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
      tabId,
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

async function flushMicrotasks(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
}

describe("F16F2B-07: Broadcast handler lifecycle & bounded cross-tab rotation deferral", () => {
  it("keeps broadcast handler fresh across rerenders and React StrictMode without reopening or losing events", async () => {
    const originalBC = globalThis.BroadcastChannel;
    const channels: FakeBC[] = [];
    class FakeBC {
      readonly name: string;
      readonly listeners = new Set<(ev: MessageEvent<unknown>) => void>();
      closed = false;
      constructor(name: string) {
        this.name = name;
        channels.push(this);
      }
      addEventListener(_t: string, fn: (ev: MessageEvent<unknown>) => void) {
        this.listeners.add(fn);
      }
      removeEventListener(_t: string, fn: (ev: MessageEvent<unknown>) => void) {
        this.listeners.delete(fn);
      }
      postMessage(data: unknown) {
        for (const ch of channels) {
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
    globalThis.BroadcastChannel = FakeBC as unknown as typeof BroadcastChannel;

    try {
      let activeOrg = ORG_A.organization_id;
      const mockFetch = vi.fn<typeof fetch>().mockImplementation(async (input) => {
        if (String(input) === "/v1/auth/me") {
          return jsonResp(makeMe([ORG_A, ORG_B], activeOrg));
        }
        return problemResp(404, "not_found", "not found");
      });

      function RerenderWrapper() {
        const [tick, setTick] = useState(0);
        return (
          <div>
            <button type="button" onClick={() => setTick((t) => t + 1)}>
              Rerender {tick}
            </button>
            <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
              <AppRoutes />
            </AppProviders>
          </div>
        );
      }

      const { unmount } = render(
        <StrictMode>
          <MemoryRouter initialEntries={[`/orgs/${ORG_A.organization_id}`]}>
            <RerenderWrapper />
          </MemoryRouter>
        </StrictMode>,
      );

      expect(
        await screen.findByRole("heading", { name: "Alpha Org" }),
      ).toBeInTheDocument();

      // Trigger parent rerender; channel should stay open with exactly 1 listener.
      await userEvent.click(screen.getByRole("button", { name: /rerender 0/i }));
      const openChannels = channels.filter((c) => !c.closed);
      expect(openChannels).toHaveLength(1);
      expect(openChannels[0]?.listeners.size).toBe(1);

      const peer = new FakeBC("hookflow-auth");
      activeOrg = ORG_B.organization_id;
      act(() => {
        peer.postMessage({
          type: "auth:org_switched",
          sourceTabId: "tab-peer",
          activeOrganizationId: ORG_B.organization_id,
          timestamp: Date.now(),
        });
      });

      expect(
        await screen.findByRole("heading", { name: /switch active organization/i }),
      ).toBeInTheDocument();

      unmount();
      expect(openChannels[0]?.closed).toBe(true);
      peer.close();
    } finally {
      globalThis.BroadcastChannel = originalBC;
    }
  });

  it("defers intermediate 401 during auth:org_switch_started, then converges cleanly on auth:org_switched", async () => {
    const broadcast = createFakeBroadcast();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        return jsonResp(
          makeMe(
            [ORG_A, ORG_B],
            meCalls === 1 ? ORG_A.organization_id : ORG_B.organization_id,
            `sess-${meCalls}`,
          ),
        );
      }
      if (url === "/v1/user/preferences") {
        return problemResp(401, "invalid_session", "old cookie during rotation");
      }
      return problemResp(404, "not_found", "not found");
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let authApi!: ReturnType<typeof useAuth>;

    function Probe() {
      authApi = useAuth();
      return (
        <div>
          <span data-testid="status">{authApi.status}</span>
          <span data-testid="org">
            {authApi.session?.active_organization_id ?? "none"}
          </span>
          <span data-testid="transitioning">
            {String(authApi.isOrgTransitioning)}
          </span>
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
            <Route path="/" element={<Probe />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("status")).toHaveTextContent("authenticated"),
    );
    expect(meCalls).toBe(1);

    // Peer tab starts org switch.
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switch_started",
        sourceTabId: "tab-peer",
        timestamp: Date.now(),
      });
    });
    expect(screen.getByTestId("transitioning")).toHaveTextContent("true");

    // Intermediate non-org 401 arrives during the cross-tab rotation deferral window.
    try {
      await client.get("/user/preferences");
    } catch (err) {
      act(() => {
        authApi.handleApiError(err);
      });
    }
    await flushMicrotasks();

    // Must NOT immediately revalidate or broadcast session_invalidated while peer rotates.
    expect(meCalls).toBe(1);
    expect(screen.getByTestId("status")).toHaveTextContent("authenticated");
    expect(broadcast.published).toEqual([]);

    // Peer tab completes switch and broadcasts auth:org_switched -> converges to Org B.
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switched",
        sourceTabId: "tab-peer",
        activeOrganizationId: ORG_B.organization_id,
        timestamp: Date.now(),
      });
    });

    await waitFor(() =>
      expect(screen.getByTestId("org")).toHaveTextContent(ORG_B.organization_id),
    );
    expect(meCalls).toBe(2);
    expect(screen.getByTestId("status")).toHaveTextContent("authenticated");
    expect(screen.getByTestId("transitioning")).toHaveTextContent("false");
    expect(broadcast.published).toEqual([]);
  });

  it("fails closed when bounded cross-tab rotation deferral expires and server rejects session", async () => {
    vi.useFakeTimers();
    const broadcast = createFakeBroadcast();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id));
        }
        return problemResp(401, "invalid_session", "rotation failed / session expired");
      }
      if (url === "/v1/user/preferences") {
        return problemResp(401, "invalid_session", "intermediate 401");
      }
      return problemResp(404, "not_found", "not found");
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let authApi!: ReturnType<typeof useAuth>;
    let qc!: QueryClient;

    function Probe() {
      authApi = useAuth();
      return (
        <div>
          <span data-testid="status">{authApi.status}</span>
          <span data-testid="transitioning">
            {String(authApi.isOrgTransitioning)}
          </span>
        </div>
      );
    }

    render(
      <MemoryRouter initialEntries={["/"]}>
        <AppProviders
          client={client}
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

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByTestId("status")).toHaveTextContent("authenticated");

    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switch_started",
        sourceTabId: "tab-peer",
        timestamp: Date.now(),
      });
    });

    // Intermediate 401 deferred while within bounded window.
    try {
      await client.get("/user/preferences");
    } catch (err) {
      act(() => {
        authApi.handleApiError(err);
      });
    }
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByTestId("status")).toHaveTextContent("authenticated");
    expect(meCalls).toBe(1);

    // Peer never sends auth:org_switched; bounded deferral expires -> revalidates & fails closed!
    await act(async () => {
      await vi.advanceTimersByTimeAsync(CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });

    expect(meCalls).toBe(2);
    expect(screen.getByTestId("status")).toHaveTextContent("unauthenticated");
    expect(screen.getByTestId("transitioning")).toHaveTextContent("false");
    expect(qc.getQueryData(authKeys.me)).toBeUndefined();
    expect(broadcast.published).toContainEqual({
      type: "auth:session_invalidated",
    });
  });

  it("ensures explicit auth:logout wins immediately during deferral and an older timer cannot clear a newer transition", async () => {
    vi.useFakeTimers();
    const broadcast = createFakeBroadcast();
    const secondSwitchMeDeferred = createDeferred<Response>();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      if (String(input) === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return Promise.resolve(
            jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id)),
          );
        }
        return secondSwitchMeDeferred.promise;
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    let authApi!: ReturnType<typeof useAuth>;

    function Probe() {
      authApi = useAuth();
      return (
        <div>
          <span data-testid="status">{authApi.status}</span>
          <span data-testid="transitioning">
            {String(authApi.isOrgTransitioning)}
          </span>
        </div>
      );
    }

    render(
      <MemoryRouter initialEntries={["/"]}>
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          broadcastCoordinator={broadcast.coordinator}
        >
          <Routes>
            <Route path="/" element={<Probe />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByTestId("status")).toHaveTextContent("authenticated");

    // Start cross-tab switch #1 (schedules 15s timer for token 1).
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switch_started",
        sourceTabId: "tab-peer",
        timestamp: Date.now(),
      });
    });
    expect(screen.getByTestId("transitioning")).toHaveTextContent("true");

    // 5 seconds later, auth:org_switched begins newer transition (token 2, pending /auth/me).
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switched",
        sourceTabId: "tab-peer",
        activeOrganizationId: ORG_B.organization_id,
        timestamp: Date.now(),
      });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(meCalls).toBe(2);

    // Advance past original 15s deadline -> older timer MUST NOT prematurely clear token 2!
    await act(async () => {
      await vi.advanceTimersByTimeAsync(CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS);
    });
    expect(screen.getByTestId("transitioning")).toHaveTextContent("true");

    // Resolve token 2 cleanly.
    secondSwitchMeDeferred.resolve(
      jsonResp(makeMe([ORG_A, ORG_B], ORG_B.organization_id)),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByTestId("transitioning")).toHaveTextContent("false");

    // Start another deferral window, then deliver explicit auth:logout -> must win immediately.
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switch_started",
        sourceTabId: "tab-peer",
        timestamp: Date.now(),
      });
    });
    expect(screen.getByTestId("transitioning")).toHaveTextContent("true");

    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:logout",
        sourceTabId: "tab-peer",
        timestamp: Date.now(),
      });
    });
    expect(screen.getByTestId("status")).toHaveTextContent("unauthenticated");
    expect(screen.getByTestId("transitioning")).toHaveTextContent("false");
  });

  it("clears pre-transition org cache without exposing unverified org if /auth/me fails with 503 after server rotation", async () => {
    const broadcast = createFakeBroadcast();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id));
        }
        return problemResp(503, "service_unavailable", "temporary outage");
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return jsonResp({
          session_id: "sess-rotated",
          active_organization_id: ORG_B.organization_id,
          role: "admin",
        });
      }
      return problemResp(404, "not_found", "not found");
    });

    let authApi!: ReturnType<typeof useAuth>;
    let qc!: QueryClient;

    function Probe() {
      authApi = useAuth();
      return (
        <div data-testid="org">
          {authApi.session?.active_organization_id ?? "none"}
        </div>
      );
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
      expect(screen.getByTestId("org")).toHaveTextContent(ORG_A.organization_id),
    );
    qc.setQueryData([...orgKeys.scope(ORG_A.organization_id), "endpoints"], [
      { id: "stale-org-a" },
    ]);

    await expect(
      authApi.switchOrganization(ORG_B.organization_id),
    ).rejects.toMatchObject({ status: 503 });

    // Stale Org A cache cleared, and unverified Org B is NOT exposed in authKeys.me.
    expect(
      qc.getQueryData([...orgKeys.scope(ORG_A.organization_id), "endpoints"]),
    ).toBeUndefined();
    expect(screen.getByTestId("org")).toHaveTextContent(ORG_A.organization_id);
  });
});

describe("F16F2B-08: Background 401 racing with login & org selector disabled during logout", () => {
  it("does not abort valid in-flight login when pre-login /auth/me or revalidateSession returns 401, while current-session 401 after login still invalidates", async () => {
    const broadcast = createFakeBroadcast();
    const preLoginMeDeferred = createDeferred<Response>();
    const preLoginRevalDeferred = createDeferred<Response>();
    const loginDeferred = createDeferred<Response>();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return preLoginMeDeferred.promise;
        }
        if (meCalls === 2) {
          return preLoginRevalDeferred.promise;
        }
        return Promise.resolve(
          problemResp(401, "invalid_session", "current session expired"),
        );
      }
      if (url === "/v1/auth/login") {
        return loginDeferred.promise;
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    let authApi!: ReturnType<typeof useAuth>;
    let qc!: QueryClient;

    function Probe() {
      authApi = useAuth();
      return <div data-testid="status">{authApi.status}</div>;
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

    await waitFor(() => expect(meCalls).toBe(1));

    // Also start an in-flight revalidateSession (call #2) before login begins.
    const preLoginReval = authApi.revalidateSession();
    await waitFor(() => expect(meCalls).toBe(2));

    // Begin login (advances epoch synchronously before postAuthLogin).
    const loginPromise = authApi.login({
      email: "alice@example.test",
      password: "valid-password-123",
    });

    // Both stale pre-login /auth/me and revalidateSession return 401 WHILE login is pending!
    preLoginMeDeferred.resolve(
      problemResp(401, "session_required", "stale bootstrap 401"),
    );
    preLoginRevalDeferred.resolve(
      problemResp(401, "invalid_session", "stale reval 401"),
    );
    await preLoginReval;
    await flushMicrotasks();

    // Now login resolves -> MUST succeed cleanly without being aborted!
    loginDeferred.resolve(
      jsonResp(makeMe([ORG_A], ORG_A.organization_id, "sess-new")),
    );
    await act(async () => {
      await loginPromise;
    });

    expect(screen.getByTestId("status")).toHaveTextContent("authenticated");
    expect(qc.getQueryData(authKeys.me)).toMatchObject({
      session_id: "sess-new",
      active_organization_id: ORG_A.organization_id,
    });
    expect(broadcast.published).toEqual([]);

    // Genuine current-session 401 AFTER login MUST still invalidate normally!
    await act(async () => {
      await qc.refetchQueries({ queryKey: authKeys.me });
    });
    expect(screen.getByTestId("status")).toHaveTextContent("unauthenticated");
    expect(broadcast.published).toContainEqual({
      type: "auth:session_invalidated",
    });
  });

  it("aborts pending login when explicit logout or cross-tab session invalidation occurs mid-login", async () => {
    const broadcast = createFakeBroadcast();
    const loginDeferred1 = createDeferred<Response>();
    const loginDeferred2 = createDeferred<Response>();
    let loginCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          problemResp(401, "session_required", "signed out"),
        );
      }
      if (url === "/v1/auth/login") {
        loginCalls += 1;
        return loginCalls === 1
          ? loginDeferred1.promise
          : loginDeferred2.promise;
      }
      if (url === "/v1/auth/logout") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    let authApi!: ReturnType<typeof useAuth>;
    let qc!: QueryClient;

    function Probe() {
      authApi = useAuth();
      return <div data-testid="status">{authApi.status}</div>;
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
      expect(screen.getByTestId("status")).toHaveTextContent("unauthenticated"),
    );

    // 1. Explicit logout during pending login -> must abort login and stay signed out.
    const pendingLogin1 = authApi.login({
      email: "alice@example.test",
      password: "valid-password-123",
    });
    await waitFor(() => expect(loginCalls).toBe(1));

    await act(async () => {
      await authApi.logout();
    });
    loginDeferred1.resolve(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));
    await expect(pendingLogin1).rejects.toThrow(/authentication state changed/i);
    expect(screen.getByTestId("status")).toHaveTextContent("unauthenticated");
    expect(qc.getQueryData(authKeys.me)).toBeUndefined();

    // 2. Cross-tab auth:session_invalidated during pending login -> must abort login.
    const pendingLogin2 = authApi.login({
      email: "alice@example.test",
      password: "valid-password-123",
    });
    await waitFor(() => expect(loginCalls).toBe(2));

    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:session_invalidated",
        sourceTabId: "tab-peer",
        timestamp: Date.now(),
      });
    });
    loginDeferred2.resolve(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));
    await expect(pendingLogin2).rejects.toThrow(/authentication state changed/i);
    expect(screen.getByTestId("status")).toHaveTextContent("unauthenticated");
    expect(qc.getQueryData(authKeys.me)).toBeUndefined();
  });

  it("disables organization selector and blocks switch requests while logout or logoutAll is in progress", async () => {
    const logoutDeferred = createDeferred<Response>();
    const logoutAllDeferred = createDeferred<Response>();
    let switchCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id)),
        );
      }
      if (url === "/v1/auth/logout") {
        return logoutDeferred.promise;
      }
      if (url === "/v1/auth/logout-all") {
        return logoutAllDeferred.promise;
      }
      if (url === "/v1/auth/sessions/current/organization") {
        switchCalls += 1;
        return Promise.resolve(
          jsonResp({
            session_id: "sess-2",
            active_organization_id: ORG_B.organization_id,
            role: "admin",
          }),
        );
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    // 1. Verify UI Sign out (logout) disables selector and blocks switching.
    const view1 = render(
      <MemoryRouter initialEntries={[`/orgs/${ORG_A.organization_id}`]}>
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    expect(
      await view1.findByRole("heading", { name: "Alpha Org" }),
    ).toBeInTheDocument();

    const selector1 = view1.getByLabelText(/active organization/i);
    expect(selector1).toBeEnabled();

    await userEvent.click(view1.getByRole("button", { name: /sign out/i }));
    expect(selector1).toBeDisabled();

    await userEvent.selectOptions(selector1, ORG_B.organization_id).catch(() => {
      // Disabled control rejects/ignores interaction.
    });
    expect(switchCalls).toBe(0);

    logoutDeferred.resolve(new Response(null, { status: 204 }));
    expect(
      await view1.findByRole("heading", { name: /sign in/i }),
    ).toBeInTheDocument();
    expect(switchCalls).toBe(0);
    view1.unmount();

    // 2. Verify logoutAll() also disables AppShell's organization selector and rejects switchOrganization.
    let authApi!: ReturnType<typeof useAuth>;
    function LogoutAllBridge() {
      authApi = useAuth();
      return null;
    }

    const view2 = render(
      <MemoryRouter initialEntries={[`/orgs/${ORG_A.organization_id}`]}>
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <LogoutAllBridge />
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    expect(
      await view2.findByRole("heading", { name: "Alpha Org" }),
    ).toBeInTheDocument();
    const selector2 = view2.getByLabelText(/active organization/i);
    expect(selector2).toBeEnabled();

    let pendingLogoutAll!: ReturnType<typeof authApi.logoutAll>;
    act(() => {
      pendingLogoutAll = authApi.logoutAll();
    });
    expect(selector2).toBeDisabled();
    await expect(
      authApi.switchOrganization(ORG_B.organization_id),
    ).rejects.toThrow(/signing out/i);
    expect(switchCalls).toBe(0);

    logoutAllDeferred.resolve(new Response(null, { status: 204 }));
    await act(async () => {
      await pendingLogoutAll;
    });
    expect(
      await view2.findByRole("heading", { name: /sign in/i }),
    ).toBeInTheDocument();
    expect(switchCalls).toBe(0);
  });
});

describe("useSessionMutation: Complete hook-level and per-call callback contract", () => {
  it("guards per-call onSuccess, onError, and onSettled across logout, org switch, and cross-tab invalidation while preserving current-session execution and mutateAsync semantics", async () => {
    const broadcast = createFakeBroadcast();
    const logoutOkDeferred = createDeferred<Response>();
    const orgSwitchErrDeferred = createDeferred<Response>();
    const crossTabSettledDeferred = createDeferred<Response>();
    let activeOrg = ORG_A.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A, ORG_B], activeOrg, `sess-${activeOrg}`)),
        );
      }
      if (url === "/v1/auth/login") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A, ORG_B], activeOrg, `sess-login-${activeOrg}`)),
        );
      }
      if (url === "/v1/auth/logout") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      if (url === "/v1/auth/sessions/current/organization") {
        activeOrg = ORG_B.organization_id;
        return Promise.resolve(
          jsonResp({
            session_id: `sess-${ORG_B.organization_id}`,
            active_organization_id: ORG_B.organization_id,
            role: "admin",
          }),
        );
      }
      if (url === "/v1/mut/current-ok") {
        return Promise.resolve(jsonResp({ createdId: "ep-123" }));
      }
      if (url === "/v1/mut/current-err") {
        return Promise.resolve(
          problemResp(422, "validation_failed", "invalid url", {
            "X-Request-Id": "req_val_1",
          }),
        );
      }
      if (url === "/v1/mut/stale-logout-ok") {
        return logoutOkDeferred.promise;
      }
      if (url === "/v1/mut/stale-switch-err") {
        return orgSwitchErrDeferred.promise;
      }
      if (url === "/v1/mut/stale-crosstab-settled") {
        return crossTabSettledDeferred.promise;
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    const callOrder: string[] = [];
    const hookSuccessSpy = vi.fn();
    const hookErrorSpy = vi.fn();
    const hookSettledSpy = vi.fn();

    let authApi!: ReturnType<typeof useAuth>;
    let sessionMut!: ReturnType<
      typeof useSessionMutation<
        { readonly createdId: string },
        unknown,
        { readonly path: string },
        { readonly rollbackTag: string }
      >
    >;

    function Harness() {
      authApi = useAuth();
      sessionMut = useSessionMutation<
        { readonly createdId: string },
        unknown,
        { readonly path: string },
        { readonly rollbackTag: string }
      >({
        mutationFn: async ({ path }) => {
          const res = await client.post<{ readonly createdId: string }>(path, {
            body: {},
          });
          return res.data;
        },
        onMutate: (variables) => ({ rollbackTag: `ctx:${variables.path}` }),
        onSuccess: (data, variables, ctx, sessionCtx) => {
          callOrder.push("hook:onSuccess");
          hookSuccessSpy(data, variables, ctx, sessionCtx);
        },
        onError: (err, variables, ctx, sessionCtx) => {
          callOrder.push("hook:onError");
          hookErrorSpy(err, variables, ctx, sessionCtx);
        },
        onSettled: (data, err, variables, ctx, sessionCtx) => {
          callOrder.push("hook:onSettled");
          hookSettledSpy(data, err, variables, ctx, sessionCtx);
        },
      });
      return (
        <div>
          <span data-testid="status">{authApi.status}</span>
          <span data-testid="mut-ctx">
            {sessionMut.context?.rollbackTag ?? "none"}
          </span>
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
            <Route path="/" element={<Harness />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("status")).toHaveTextContent("authenticated"),
    );

    // 1. Current-session mutateAsync resolves with exact data, unwraps onMutate context,
    //    and runs both hook-level and per-call callbacks in order with expected args.
    const perCallOk = vi.fn(() => callOrder.push("call:onSuccess"));
    const perCallSettledOk = vi.fn(() => callOrder.push("call:onSettled"));

    let resolved!: { readonly createdId: string };
    await act(async () => {
      resolved = await sessionMut.mutateAsync(
        { path: "/mut/current-ok" },
        { onSuccess: perCallOk, onSettled: perCallSettledOk },
      );
    });

    expect(resolved).toEqual({ createdId: "ep-123" });
    await waitFor(() =>
      expect(screen.getByTestId("mut-ctx")).toHaveTextContent(
        "ctx:/mut/current-ok",
      ),
    );
    expect(callOrder).toEqual([
      "hook:onSuccess",
      "hook:onSettled",
      "call:onSuccess",
      "call:onSettled",
    ]);
    expect(hookSuccessSpy).toHaveBeenCalledWith(
      { createdId: "ep-123" },
      { path: "/mut/current-ok" },
      { rollbackTag: "ctx:/mut/current-ok" },
      expect.objectContaining({ organizationId: ORG_A.organization_id }),
    );
    expect(perCallOk).toHaveBeenCalledWith(
      { createdId: "ep-123" },
      { path: "/mut/current-ok" },
      { rollbackTag: "ctx:/mut/current-ok" },
      expect.objectContaining({ organizationId: ORG_A.organization_id }),
    );
    expect(perCallSettledOk).toHaveBeenCalledWith(
      { createdId: "ep-123" },
      null,
      { path: "/mut/current-ok" },
      { rollbackTag: "ctx:/mut/current-ok" },
      expect.objectContaining({ organizationId: ORG_A.organization_id }),
    );

    // 2. Current-session mutateAsync rejects with exact original ApiError and fires per-call onError.
    const perCallErr = vi.fn();
    let caughtErr: unknown;
    await act(async () => {
      try {
        await sessionMut.mutateAsync(
          { path: "/mut/current-err" },
          { onError: perCallErr },
        );
      } catch (err) {
        caughtErr = err;
      }
    });
    expect(isApiError(caughtErr)).toBe(true);
    if (isApiError(caughtErr)) {
      expect(caughtErr.status).toBe(422);
      expect(caughtErr.code).toBe("validation_failed");
    }
    expect(perCallErr).toHaveBeenCalledTimes(1);
    expect(perCallErr).toHaveBeenCalledWith(
      caughtErr,
      { path: "/mut/current-err" },
      { rollbackTag: "ctx:/mut/current-err" },
      expect.objectContaining({ organizationId: ORG_A.organization_id }),
    );

    hookSuccessSpy.mockClear();
    hookErrorSpy.mockClear();
    hookSettledSpy.mockClear();

    // 3. Per-call onSuccess suppressed after local logout.
    const stalePerCallSuccess = vi.fn();
    const stalePerCallSettledLogout = vi.fn();
    act(() => {
      sessionMut.mutate(
        { path: "/mut/stale-logout-ok" },
        {
          onSuccess: stalePerCallSuccess,
          onSettled: stalePerCallSettledLogout,
        },
      );
    });
    await act(async () => {
      await authApi.logout();
    });
    logoutOkDeferred.resolve(jsonResp({ createdId: "stale-after-logout" }));
    await flushMicrotasks();

    expect(hookSuccessSpy).not.toHaveBeenCalled();
    expect(stalePerCallSuccess).not.toHaveBeenCalled();
    expect(stalePerCallSettledLogout).not.toHaveBeenCalled();

    // 4. Per-call & hook-level onError suppressed after organization switch.
    await act(async () => {
      await authApi.login({
        email: "alice@example.test",
        password: "valid-password-123",
      });
    });

    const stalePerCallError = vi.fn();
    const stalePerCallSettledSwitch = vi.fn();
    act(() => {
      sessionMut.mutate(
        { path: "/mut/stale-switch-err" },
        {
          onError: stalePerCallError,
          onSettled: stalePerCallSettledSwitch,
        },
      );
    });
    await act(async () => {
      await authApi.switchOrganization(ORG_B.organization_id);
    });
    orgSwitchErrDeferred.resolve(
      problemResp(403, "insufficient_role", "org a error after switch"),
    );
    await flushMicrotasks();

    expect(hookErrorSpy).not.toHaveBeenCalled();
    expect(stalePerCallError).not.toHaveBeenCalled();
    expect(stalePerCallSettledSwitch).not.toHaveBeenCalled();

    // 5. Per-call & hook-level onSettled suppressed after cross-tab session invalidation.
    const stalePerCallSettledCrossTab = vi.fn();
    const pendingCrossTabPromise = sessionMut.mutateAsync(
      { path: "/mut/stale-crosstab-settled" },
      { onSettled: stalePerCallSettledCrossTab },
    );
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:session_invalidated",
        sourceTabId: "tab-peer",
        timestamp: Date.now(),
      });
    });
    crossTabSettledDeferred.resolve(jsonResp({ createdId: "stale-crosstab" }));
    // mutateAsync still resolves with original result, while stale callbacks are suppressed.
    await expect(pendingCrossTabPromise).resolves.toEqual({
      createdId: "stale-crosstab",
    });
    await flushMicrotasks();

    expect(hookSuccessSpy).not.toHaveBeenCalled();
    expect(hookSettledSpy).not.toHaveBeenCalled();
    expect(stalePerCallSettledCrossTab).not.toHaveBeenCalled();
  });

  it("preserves hook-level and per-call onError/onSettled when sync or async onMutate throws in current session, suppresses stale throws, and isolates concurrent invocations (F16F2F-02)", async () => {
    const broadcast = createFakeBroadcast();
    let activeOrg = ORG_A.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A, ORG_B], activeOrg, `sess-${activeOrg}`)),
        );
      }
      if (url === "/v1/auth/login") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A, ORG_B], activeOrg, `sess-login-${activeOrg}`)),
        );
      }
      if (url === "/v1/auth/logout") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      if (url === "/v1/auth/sessions/current/organization") {
        activeOrg = ORG_B.organization_id;
        return Promise.resolve(
          jsonResp({
            session_id: `sess-${ORG_B.organization_id}`,
            active_organization_id: ORG_B.organization_id,
            role: "admin",
          }),
        );
      }
      return Promise.resolve(jsonResp({ ok: true }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    const callOrder: string[] = [];
    const hookErrorSpy = vi.fn();
    const hookSettledSpy = vi.fn();
    let authApi!: ReturnType<typeof useAuth>;

    type VarInput = {
      readonly id: string;
      readonly mode: "sync-throw" | "async-deferred";
      readonly errorToThrow: Error;
      readonly gate?: Deferred<void>;
    };

    let mut!: ReturnType<
      typeof useSessionMutation<{ readonly ok: boolean }, unknown, VarInput, string>
    >;

    function OnMutateThrowHarness() {
      authApi = useAuth();
      mut = useSessionMutation<{ readonly ok: boolean }, unknown, VarInput, string>({
        mutationFn: async () => {
          const res = await client.post<{ readonly ok: boolean }>("/mut/noop", {
            body: {},
          });
          return res.data;
        },
        onMutate: async (variables) => {
          if (variables.mode === "sync-throw") {
            throw variables.errorToThrow;
          }
          await variables.gate?.promise;
          throw variables.errorToThrow;
        },
        onError: (err, variables, ctx, sessionCtx) => {
          callOrder.push(`hook:onError:${variables.id}`);
          hookErrorSpy(err, variables, ctx, sessionCtx);
        },
        onSettled: (data, err, variables, ctx, sessionCtx) => {
          callOrder.push(`hook:onSettled:${variables.id}`);
          hookSettledSpy(data, err, variables, ctx, sessionCtx);
        },
      });
      return <div data-testid="status">{authApi.status}</div>;
    }

    render(
      <MemoryRouter initialEntries={["/"]}>
        <AppProviders
          client={client}
          broadcastCoordinator={broadcast.coordinator}
        >
          <Routes>
            <Route path="/" element={<OnMutateThrowHarness />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("status")).toHaveTextContent("authenticated"),
    );

    // 1. Synchronous onMutate throw in current session: both hook-level and per-call callbacks execute in order,
    //    and mutateAsync rejects with the original error.
    const syncErr = new Error("sync preflight error");
    const syncPerCallErr = vi.fn((_e, v: VarInput) =>
      callOrder.push(`call:onError:${v.id}`),
    );
    const syncPerCallSettled = vi.fn((_d, _e, v: VarInput) =>
      callOrder.push(`call:onSettled:${v.id}`),
    );

    await act(async () => {
      await expect(
        mut.mutateAsync(
          { id: "sync-1", mode: "sync-throw", errorToThrow: syncErr },
          { onError: syncPerCallErr, onSettled: syncPerCallSettled },
        ),
      ).rejects.toBe(syncErr);
    });

    expect(callOrder).toEqual([
      "hook:onError:sync-1",
      "hook:onSettled:sync-1",
      "call:onError:sync-1",
      "call:onSettled:sync-1",
    ]);
    expect(hookErrorSpy).toHaveBeenCalledWith(
      syncErr,
      expect.objectContaining({ id: "sync-1" }),
      undefined,
      expect.objectContaining({ organizationId: ORG_A.organization_id }),
    );
    expect(hookSettledSpy).toHaveBeenCalledWith(
      undefined,
      syncErr,
      expect.objectContaining({ id: "sync-1" }),
      undefined,
      expect.objectContaining({ organizationId: ORG_A.organization_id }),
    );
    expect(syncPerCallErr).toHaveBeenCalledWith(
      syncErr,
      expect.objectContaining({ id: "sync-1" }),
      undefined,
      expect.objectContaining({ organizationId: ORG_A.organization_id }),
    );
    expect(syncPerCallSettled).toHaveBeenCalledWith(
      undefined,
      syncErr,
      expect.objectContaining({ id: "sync-1" }),
      undefined,
      expect.objectContaining({ organizationId: ORG_A.organization_id }),
    );

    callOrder.length = 0;
    hookErrorSpy.mockClear();
    hookSettledSpy.mockClear();

    // 2. Asynchronous onMutate throw in current session: callbacks execute cleanly.
    const asyncErr = new Error("async preflight error");
    const asyncGate = createDeferred<void>();
    const asyncPerCallErr = vi.fn((_e, v: VarInput) =>
      callOrder.push(`call:onError:${v.id}`),
    );
    const asyncPerCallSettled = vi.fn((_d, _e, v: VarInput) =>
      callOrder.push(`call:onSettled:${v.id}`),
    );

    const asyncPromise = mut.mutateAsync(
      {
        id: "async-1",
        mode: "async-deferred",
        errorToThrow: asyncErr,
        gate: asyncGate,
      },
      { onError: asyncPerCallErr, onSettled: asyncPerCallSettled },
    );
    asyncGate.resolve(undefined);
    await act(async () => {
      await expect(asyncPromise).rejects.toBe(asyncErr);
    });
    expect(callOrder).toEqual([
      "hook:onError:async-1",
      "hook:onSettled:async-1",
      "call:onError:async-1",
      "call:onSettled:async-1",
    ]);

    callOrder.length = 0;
    hookErrorSpy.mockClear();
    hookSettledSpy.mockClear();

    // 3. Logout while async onMutate is pending, then onMutate throws -> all callbacks suppressed, mutateAsync rejects.
    const logoutThrowErr = new Error("stale logout onMutate error");
    const logoutGate = createDeferred<void>();
    const staleLogoutPerCallErr = vi.fn();
    const staleLogoutPerCallSettled = vi.fn();

    const logoutMutPromise = mut.mutateAsync(
      {
        id: "stale-logout",
        mode: "async-deferred",
        errorToThrow: logoutThrowErr,
        gate: logoutGate,
      },
      { onError: staleLogoutPerCallErr, onSettled: staleLogoutPerCallSettled },
    );
    await act(async () => {
      await authApi.logout();
    });
    logoutGate.resolve(undefined);
    await expect(logoutMutPromise).rejects.toBe(logoutThrowErr);
    await flushMicrotasks();

    expect(hookErrorSpy).not.toHaveBeenCalled();
    expect(hookSettledSpy).not.toHaveBeenCalled();
    expect(staleLogoutPerCallErr).not.toHaveBeenCalled();
    expect(staleLogoutPerCallSettled).not.toHaveBeenCalled();

    // 4. Concurrent overlapping async onMutate throws across org switch (even sharing the EXACT same Error instance):
    //    Org A invocation's callbacks are suppressed while Org B invocation's callbacks execute with Org B context.
    await act(async () => {
      await authApi.login({
        email: "alice@example.test",
        password: "valid-password-123",
      });
    });

    const sharedErr = new Error("shared concurrent error instance");
    const orgAGate = createDeferred<void>();
    const orgBGate = createDeferred<void>();
    const orgAPerCallErr = vi.fn();
    const orgBPerCallErr = vi.fn();

    const orgAPromise = mut.mutateAsync(
      {
        id: "concurrent-org-a",
        mode: "async-deferred",
        errorToThrow: sharedErr,
        gate: orgAGate,
      },
      { onError: orgAPerCallErr },
    );

    await act(async () => {
      await authApi.switchOrganization(ORG_B.organization_id);
    });

    const orgBPromise = mut.mutateAsync(
      {
        id: "concurrent-org-b",
        mode: "async-deferred",
        errorToThrow: sharedErr,
        gate: orgBGate,
      },
      { onError: orgBPerCallErr },
    );

    // Resolve stale Org A gate FIRST, then current Org B gate.
    orgAGate.resolve(undefined);
    await expect(orgAPromise).rejects.toBe(sharedErr);
    await flushMicrotasks();

    expect(hookErrorSpy).not.toHaveBeenCalled();
    expect(hookSettledSpy).not.toHaveBeenCalled();
    expect(orgAPerCallErr).not.toHaveBeenCalled();

    orgBGate.resolve(undefined);
    await act(async () => {
      await expect(orgBPromise).rejects.toBe(sharedErr);
    });

    expect(hookErrorSpy).toHaveBeenCalledTimes(1);
    expect(hookErrorSpy).toHaveBeenCalledWith(
      sharedErr,
      expect.objectContaining({ id: "concurrent-org-b" }),
      undefined,
      expect.objectContaining({ organizationId: ORG_B.organization_id }),
    );
    expect(hookSettledSpy).toHaveBeenCalledTimes(1);
    expect(orgBPerCallErr).toHaveBeenCalledTimes(1);
    expect(orgBPerCallErr).toHaveBeenCalledWith(
      sharedErr,
      expect.objectContaining({ id: "concurrent-org-b" }),
      undefined,
      expect.objectContaining({ organizationId: ORG_B.organization_id }),
    );
  });
});
