// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  useMutation,
  useQuery,
  useQueryClient,
  type QueryClient,
} from "@tanstack/react-query";
import { MemoryRouter, Route, Routes, useParams } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "./AppProviders.tsx";
import { AppRoutes, RequireAuthRoute, RequireOrgRoute } from "./router.tsx";
import { AppShell } from "../components/layout/AppShell.tsx";
import { BootstrapErrorScreen } from "../components/layout/BootstrapState.tsx";
import { useAuth } from "../context/AuthContext.tsx";
import { useOrganization } from "../context/OrganizationContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../lib/api/auth.ts";
import { createApiClient } from "../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
  AuthBroadcastPayload,
} from "../lib/auth/broadcast.ts";
import { authKeys, orgKeys } from "../lib/auth/queryKeys.ts";
import { useSessionMutation } from "../lib/auth/useSessionMutation.ts";

afterEach(() => {
  cleanup();
});

const ORG_A: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a101",
  organization_name: "Org Alpha",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b101",
  role: "owner",
};

const ORG_B: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a102",
  organization_name: "Org Beta",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b102",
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
  sessionId = "0194f474-7f65-7b4d-a9a7-6f59e0d3c101",
): AuthMeResponse {
  return {
    user: {
      id: "0194f474-7f65-7b4d-a9a7-6f59e0d3d101",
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

function createSharedBroadcastBus(): {
  readonly createTab: (tabId: string) => {
    readonly coordinator: AuthBroadcastCoordinator;
    readonly published: AuthBroadcastPayload[];
  };
} {
  const tabs = new Map<string, Set<(m: AuthBroadcastMessage) => void>>();
  return {
    createTab: (tabId: string) => {
      const listeners = new Set<(m: AuthBroadcastMessage) => void>();
      tabs.set(tabId, listeners);
      const published: AuthBroadcastPayload[] = [];
      return {
        published,
        coordinator: {
          tabId,
          available: true,
          publish: (payload) => {
            published.push(payload);
            const message: AuthBroadcastMessage = {
              ...payload,
              sourceTabId: tabId,
              timestamp: Date.now(),
            };
            for (const [otherId, otherListeners] of tabs.entries()) {
              if (otherId !== tabId) {
                for (const fn of otherListeners) {
                  fn(message);
                }
              }
            }
          },
          subscribe: (listener) => {
            listeners.add(listener);
            return () => {
              listeners.delete(listener);
            };
          },
          close: () => {
            listeners.clear();
            tabs.delete(tabId);
          },
        },
      };
    },
  };
}

async function flushMicrotasks(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

describe("F16F2B-01: Stale /auth/me responses never invalidate newer sessions or crash bootstrap UI", () => {
  it("ignores stale 401 from an older /auth/me that settles after login", async () => {
    const broadcast = createFakeBroadcast();
    const initialMeDeferred = createDeferred<Response>();
    let meCalls = 0;

    // Deliberately ignore init.signal on the first /auth/me to simulate an
    // already-settled network response racing past AbortSignal cancellation.
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return initialMeDeferred.promise;
        }
        return Promise.resolve(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));
      }
      if (url === "/v1/auth/login") {
        return Promise.resolve(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));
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

    await act(async () => {
      await authApi.login({
        email: "alice@example.test",
        password: "valid-password-123",
      });
    });

    expect(screen.getByTestId("status")).toHaveTextContent("authenticated");

    // Stale pre-login /auth/me rejects with 401 after login committed.
    initialMeDeferred.resolve(
      problemResp(401, "session_required", "no session cookie"),
    );
    await flushMicrotasks();

    expect(screen.getByTestId("status")).toHaveTextContent("authenticated");
    expect(qc.getQueryData(authKeys.me)).toMatchObject({
      active_organization_id: ORG_A.organization_id,
    });
    expect(broadcast.published).not.toContainEqual({
      type: "auth:session_invalidated",
    });
  });

  it("ignores stale pre-rotation /auth/me 401 settling after switchOrganization and changePassword", async () => {
    const broadcast = createFakeBroadcast();
    const staleBgMeSwitch = createDeferred<Response>();
    const staleBgMePassword = createDeferred<Response>();
    let meCall = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCall += 1;
        if (meCall === 1) {
          return Promise.resolve(
            jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id, "sess-1")),
          );
        }
        if (meCall === 2) {
          // Background meQuery refetch started before switchOrganization
          return staleBgMeSwitch.promise;
        }
        if (meCall === 3) {
          // Authoritative fetchAuthMe inside switchOrganization
          return Promise.resolve(
            jsonResp(makeMe([ORG_A, ORG_B], ORG_B.organization_id, "sess-2")),
          );
        }
        if (meCall === 4) {
          // Background meQuery refetch started before changePassword
          return staleBgMePassword.promise;
        }
        // Authoritative fetchAuthMe inside changePassword
        return Promise.resolve(
          jsonResp(makeMe([ORG_A, ORG_B], ORG_B.organization_id, "sess-3")),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return Promise.resolve(
          jsonResp({
            session_id: "sess-2",
            active_organization_id: ORG_B.organization_id,
            role: "admin",
          }),
        );
      }
      if (url === "/v1/auth/password") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    let authApi!: ReturnType<typeof useAuth>;
    let qc!: QueryClient;

    function Probe() {
      authApi = useAuth();
      return (
        <div>
          <span data-testid="status">{authApi.status}</span>
          <span data-testid="org">
            {authApi.session?.active_organization_id ?? "none"}
          </span>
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
      expect(screen.getByTestId("status")).toHaveTextContent("authenticated"),
    );

    // Trigger a background meQuery refetch (call #2) while still on sess-1.
    void qc.refetchQueries({ queryKey: authKeys.me });
    await waitFor(() => expect(meCall).toBe(2));

    // Switch organization (rotates cookie to sess-2, fetches call #3).
    await act(async () => {
      await authApi.switchOrganization(ORG_B.organization_id);
    });
    expect(screen.getByTestId("org")).toHaveTextContent(ORG_B.organization_id);

    // Now the stale sess-1 /auth/me (call #2) returns 401 invalid_session!
    staleBgMeSwitch.resolve(
      problemResp(401, "invalid_session", "rotated cookie revoked"),
    );
    await flushMicrotasks();

    expect(screen.getByTestId("status")).toHaveTextContent("authenticated");
    expect(screen.getByTestId("org")).toHaveTextContent(ORG_B.organization_id);
    expect(broadcast.published).not.toContainEqual({
      type: "auth:session_invalidated",
    });

    // Repeat for changePassword: start background meQuery refetch (call #4).
    void qc.refetchQueries({ queryKey: authKeys.me });
    await waitFor(() => expect(meCall).toBe(4));

    await act(async () => {
      await authApi.changePassword({
        current_password: "Old-Password-123!",
        new_password: "New-Password-456!",
      });
    });

    // Stale sess-2 /auth/me (call #4) returns 401 after password rotation.
    staleBgMePassword.resolve(
      problemResp(401, "invalid_session", "old password session revoked"),
    );
    await flushMicrotasks();

    expect(screen.getByTestId("status")).toHaveTextContent("authenticated");
    expect(qc.getQueryData(authKeys.me)).toMatchObject({
      session_id: "sess-3",
      active_organization_id: ORG_B.organization_id,
    });
    expect(broadcast.published).not.toContainEqual({
      type: "auth:session_invalidated",
    });
  });

  it("ignores stale 200 /auth/me after epoch advance with empty cache without crashing BootstrapErrorScreen", async () => {
    const broadcast = createFakeBroadcast();
    const initialMeDeferred = createDeferred<Response>();
    const crossTabMeDeferred = createDeferred<Response>();
    let meCall = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      if (String(input) === "/v1/auth/me") {
        meCall += 1;
        if (meCall === 1) {
          return initialMeDeferred.promise;
        }
        return crossTabMeDeferred.promise;
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    render(
      <MemoryRouter initialEntries={[`/orgs/${ORG_B.organization_id}`]}>
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          broadcastCoordinator={broadcast.coordinator}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() => expect(meCall).toBe(1));
    expect(screen.getByText(/checking session/i)).toBeInTheDocument();

    // Cross-tab org switch advances epoch while initial bootstrap has no cached data.
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switched",
        sourceTabId: "tab-other",
        activeOrganizationId: ORG_B.organization_id,
        timestamp: Date.now(),
      });
    });
    await waitFor(() => expect(meCall).toBe(2));

    // Old /auth/me resolves 200 with Org A BEFORE the newer /auth/me resolves.
    initialMeDeferred.resolve(
      jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id)),
    );
    await flushMicrotasks();

    // Must NOT crash or render BootstrapErrorScreen or expose stale Org A.
    expect(
      screen.queryByRole("heading", { name: /unable to verify session/i }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("heading", { name: "Org Alpha" }),
    ).not.toBeInTheDocument();

    // Newer /auth/me resolves with Org B -> cleanly renders Org B.
    crossTabMeDeferred.resolve(
      jsonResp(makeMe([ORG_A, ORG_B], ORG_B.organization_id)),
    );
    expect(
      await screen.findByRole("heading", { name: "Org Beta" }),
    ).toBeInTheDocument();
  });

  it("renders BootstrapErrorScreen safely even when passed a non-ApiError value", () => {
    const onRetry = vi.fn();
    render(
      <BootstrapErrorScreen
        error={new DOMException("Aborted", "AbortError")}
        onRetry={onRetry}
      />,
    );
    expect(
      screen.getByRole("heading", { name: /unable to verify session/i }),
    ).toBeInTheDocument();
    expect(screen.getByText(/currently unreachable/i)).toBeInTheDocument();
  });
});

describe("F16F2B-02: Cross-tab revalidation coalescing and rotation-await concurrency", () => {
  it("does not drop auth:org_switched refresh when an earlier revalidateSession is pending and discards late older response", async () => {
    const broadcast = createFakeBroadcast();
    const olderRevalDeferred = createDeferred<Response>();
    const orgSwitchedRevalDeferred = createDeferred<Response>();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      if (String(input) === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return Promise.resolve(
            jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id, "sess-1")),
          );
        }
        if (meCalls === 2) {
          return olderRevalDeferred.promise;
        }
        return orgSwitchedRevalDeferred.promise;
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    let authApi!: ReturnType<typeof useAuth>;
    let qc!: QueryClient;

    function Probe() {
      authApi = useAuth();
      return (
        <div data-testid="active-org">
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
      expect(screen.getByTestId("active-org")).toHaveTextContent(
        ORG_A.organization_id,
      ),
    );

    // Start an earlier revalidation at epoch E1.
    const olderPromise = authApi.revalidateSession();
    await waitFor(() => expect(meCalls).toBe(2));

    // Before E1 resolves, Tab A switches to Org B and broadcasts auth:org_switched.
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switched",
        sourceTabId: "tab-other",
        activeOrganizationId: ORG_B.organization_id,
        timestamp: Date.now(),
      });
    });

    // A brand-new /auth/me (call #3) MUST be issued for E2 rather than dropped.
    await waitFor(() => expect(meCalls).toBe(3));

    // E2 resolves first with Org B.
    orgSwitchedRevalDeferred.resolve(
      jsonResp(makeMe([ORG_A, ORG_B], ORG_B.organization_id, "sess-2")),
    );
    await waitFor(() =>
      expect(screen.getByTestId("active-org")).toHaveTextContent(
        ORG_B.organization_id,
      ),
    );

    // Late E1 response resolves afterward with stale Org A -> MUST NOT overwrite Org B.
    olderRevalDeferred.resolve(
      jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id, "sess-1")),
    );
    await olderPromise;
    await flushMicrotasks();

    expect(screen.getByTestId("active-org")).toHaveTextContent(
      ORG_B.organization_id,
    );
    expect(qc.getQueryData(authKeys.me)).toMatchObject({
      session_id: "sess-2",
      active_organization_id: ORG_B.organization_id,
    });
  });

  it("does not drop auth:password_changed refresh when an earlier revalidateSession is pending", async () => {
    const broadcast = createFakeBroadcast();
    const olderRevalDeferred = createDeferred<Response>();
    const passwordRevalDeferred = createDeferred<Response>();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      if (String(input) === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return Promise.resolve(
            jsonResp(makeMe([ORG_A], ORG_A.organization_id, "sess-before")),
          );
        }
        if (meCalls === 2) {
          return olderRevalDeferred.promise;
        }
        return passwordRevalDeferred.promise;
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    let authApi!: ReturnType<typeof useAuth>;
    let qc!: QueryClient;

    function Probe() {
      authApi = useAuth();
      return (
        <div data-testid="sess-id">{authApi.session?.session_id ?? "none"}</div>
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
      expect(screen.getByTestId("sess-id")).toHaveTextContent("sess-before"),
    );

    const olderPromise = authApi.revalidateSession();
    await waitFor(() => expect(meCalls).toBe(2));

    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:password_changed",
        sourceTabId: "tab-other",
        timestamp: Date.now(),
      });
    });

    // Must schedule call #3 for the password_changed epoch.
    await waitFor(() => expect(meCalls).toBe(3));

    passwordRevalDeferred.resolve(
      jsonResp(makeMe([ORG_A], ORG_A.organization_id, "sess-after-pw")),
    );
    await waitFor(() =>
      expect(screen.getByTestId("sess-id")).toHaveTextContent("sess-after-pw"),
    );

    // Late E1 response must not overwrite sess-after-pw.
    olderRevalDeferred.resolve(
      jsonResp(makeMe([ORG_A], ORG_A.organization_id, "sess-before")),
    );
    await olderPromise;
    await flushMicrotasks();

    expect(qc.getQueryData(authKeys.me)).toMatchObject({
      session_id: "sess-after-pw",
    });
  });

  it("ensures cross-tab auth:logout wins when auth:org_switched revalidation is awaiting an active rotation", async () => {
    const broadcast = createFakeBroadcast();
    const switchPostDeferred = createDeferred<Response>();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        // Even if server hasn't revoked cookie yet (returns 200), logout must win!
        return Promise.resolve(
          jsonResp(makeMe([ORG_A, ORG_B], ORG_B.organization_id, "sess-still-200")),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return switchPostDeferred.promise;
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
      expect(screen.getByTestId("status")).toHaveTextContent("authenticated"),
    );
    expect(meCalls).toBe(1);

    // Start local rotation (rotationPromiseRef is now non-null).
    const pendingSwitch = authApi.switchOrganization(ORG_B.organization_id);

    // Cross-tab auth:org_switched arrives -> revalidateSession({ allowWhenSignedOut: true })
    // suspends awaiting rotationPromiseRef.
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switched",
        sourceTabId: "tab-other",
        activeOrganizationId: ORG_B.organization_id,
        timestamp: Date.now(),
      });
    });

    // Cross-tab auth:logout arrives BEFORE rotation settles!
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:logout",
        sourceTabId: "tab-other",
        timestamp: Date.now(),
      });
    });

    expect(screen.getByTestId("status")).toHaveTextContent("unauthenticated");

    // Now the earlier rotation settles.
    switchPostDeferred.resolve(
      jsonResp({
        session_id: "sess-2",
        active_organization_id: ORG_B.organization_id,
        role: "admin",
      }),
    );
    await expect(pendingSwitch).rejects.toThrow(/session state changed/i);
    await flushMicrotasks();

    // Must remain strictly unauthenticated, zero post-logout /auth/me calls, empty cache.
    expect(screen.getByTestId("status")).toHaveTextContent("unauthenticated");
    expect(qc.getQueryData(authKeys.me)).toBeUndefined();
    expect(meCalls).toBe(1);
  });
});

describe("F16F2B-03: Mounted org observers cannot refetch or repopulate old-org cache during local or cross-tab switches", () => {
  it("prevents mounted old-org observer from refetching or repopulating cache during local switchOrganization and loads new org cleanly", async () => {
    const broadcast = createFakeBroadcast();
    const switchPostDeferred = createDeferred<Response>();
    const postSwitchMeDeferred = createDeferred<Response>();
    let activeOrg = ORG_A.organization_id;
    let meCalls = 0;
    let orgAEndpointCalls = 0;
    let orgBEndpointCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return Promise.resolve(
            jsonResp(makeMe([ORG_A, ORG_B], activeOrg, "sess-1")),
          );
        }
        return postSwitchMeDeferred.promise;
      }
      if (url === "/v1/auth/sessions/current/organization") {
        return switchPostDeferred.promise;
      }
      if (url === `/v1/organizations/${ORG_A.organization_id}/endpoints`) {
        orgAEndpointCalls += 1;
        return Promise.resolve(
          jsonResp({ items: [{ id: "ep-alpha-secret" }] }),
        );
      }
      if (url === `/v1/organizations/${ORG_B.organization_id}/endpoints`) {
        orgBEndpointCalls += 1;
        return Promise.resolve(
          jsonResp({ items: [{ id: "ep-beta-fresh" }] }),
        );
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let qc!: QueryClient;

    function OrgEndpointsView() {
      const { orgId } = useParams<{ orgId: string }>();
      const { canQueryOrganization } = useOrganization();
      const query = useQuery({
        queryKey: [...orgKeys.scope(orgId ?? ""), "endpoints"],
        queryFn: async ({ signal }) => {
          const res = await client.get<{ readonly items: readonly { readonly id: string }[] }>(
            `/organizations/${orgId}/endpoints`,
            { signal },
          );
          return res.data;
        },
        enabled: canQueryOrganization(orgId),
      });
      return (
        <div data-testid="endpoint-list">
          {query.data?.items.map((item) => item.id).join(",") ?? "loading"}
        </div>
      );
    }

    render(
      <MemoryRouter initialEntries={[`/orgs/${ORG_A.organization_id}`]}>
        <AppProviders
          client={client}
          broadcastCoordinator={broadcast.coordinator}
          onQueryClientReady={(c) => {
            qc = c;
          }}
        >
          <Routes>
            <Route element={<RequireAuthRoute />}>
              <Route path="/orgs/:orgId" element={<RequireOrgRoute />}>
                <Route element={<AppShell />}>
                  <Route index element={<OrgEndpointsView />} />
                </Route>
              </Route>
            </Route>
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    expect(await screen.findByText("ep-alpha-secret")).toBeInTheDocument();
    expect(orgAEndpointCalls).toBe(1);

    // User initiates switch to Org B via AppShell dropdown.
    await userEvent.selectOptions(
      screen.getByLabelText(/active organization/i),
      ORG_B.organization_id,
    );

    // Transition gate unmounts OrgEndpointsView immediately while switch is in flight.
    expect(screen.queryByTestId("endpoint-list")).not.toBeInTheDocument();

    activeOrg = ORG_B.organization_id;
    switchPostDeferred.resolve(
      jsonResp({
        session_id: "sess-2",
        active_organization_id: ORG_B.organization_id,
        role: "admin",
      }),
    );
    await waitFor(() => expect(meCalls).toBe(2));

    // Resolve authoritative /auth/me for Org B.
    postSwitchMeDeferred.resolve(
      jsonResp(makeMe([ORG_A, ORG_B], ORG_B.organization_id, "sess-2")),
    );

    expect(await screen.findByText("ep-beta-fresh")).toBeInTheDocument();

    // Critical assertions: Org A was NEVER refetched, Org A cache is completely gone, Org B loaded cleanly.
    expect(orgAEndpointCalls).toBe(1);
    expect(orgBEndpointCalls).toBe(1);
    expect(
      qc.getQueryData([...orgKeys.scope(ORG_A.organization_id), "endpoints"]),
    ).toBeUndefined();
    expect(
      qc.getQueryData([...orgKeys.scope(ORG_B.organization_id), "endpoints"]),
    ).toEqual({ items: [{ id: "ep-beta-fresh" }] });
  });

  it("prevents mounted old-org observer from refetching or repopulating cache during cross-tab auth:org_switched", async () => {
    const broadcast = createFakeBroadcast();
    const revalMeDeferred = createDeferred<Response>();
    let meCalls = 0;
    let orgAEndpointCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return Promise.resolve(
            jsonResp(makeMe([ORG_A, ORG_B], ORG_A.organization_id, "sess-1")),
          );
        }
        return revalMeDeferred.promise;
      }
      if (url === `/v1/organizations/${ORG_A.organization_id}/endpoints`) {
        orgAEndpointCalls += 1;
        return Promise.resolve(
          jsonResp({ items: [{ id: "ep-alpha-cross-tab" }] }),
        );
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let qc!: QueryClient;

    // Intentionally test a component that does NOT manually check isTransitioning
    // (only enabled: auth.status === "authenticated") to verify AppShell + commit-before-remove protection.
    function UngatedOrgEndpointsView() {
      const auth = useAuth();
      const { orgId } = useParams<{ orgId: string }>();
      const query = useQuery({
        queryKey: [...orgKeys.scope(orgId ?? ""), "endpoints"],
        queryFn: async ({ signal }) => {
          const res = await client.get<{ readonly items: readonly { readonly id: string }[] }>(
            `/organizations/${orgId}/endpoints`,
            { signal },
          );
          return res.data;
        },
        enabled: auth.status === "authenticated",
      });
      return (
        <div data-testid="ungated-endpoints">
          {query.data?.items.map((item) => item.id).join(",") ?? "loading"}
        </div>
      );
    }

    render(
      <MemoryRouter initialEntries={[`/orgs/${ORG_A.organization_id}`]}>
        <AppProviders
          client={client}
          broadcastCoordinator={broadcast.coordinator}
          onQueryClientReady={(c) => {
            qc = c;
          }}
        >
          <Routes>
            <Route element={<RequireAuthRoute />}>
              <Route path="/orgs/:orgId" element={<RequireOrgRoute />}>
                <Route element={<AppShell />}>
                  <Route index element={<UngatedOrgEndpointsView />} />
                </Route>
              </Route>
            </Route>
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    expect(await screen.findByText("ep-alpha-cross-tab")).toBeInTheDocument();
    expect(orgAEndpointCalls).toBe(1);

    // Tab A broadcasts auth:org_switched (even without auth:org_switch_started).
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:org_switched",
        sourceTabId: "tab-other",
        activeOrganizationId: ORG_B.organization_id,
        timestamp: Date.now(),
      });
    });

    await waitFor(() => expect(meCalls).toBe(2));
    // While /auth/me is pending, old observer is unmounted and did NOT refetch Org A!
    expect(orgAEndpointCalls).toBe(1);

    revalMeDeferred.resolve(
      jsonResp(makeMe([ORG_A, ORG_B], ORG_B.organization_id, "sess-2")),
    );

    // RequireOrgRoute now detects URL (/orgs/orgA) != active org (orgB) and shows switch confirmation.
    expect(
      await screen.findByRole("heading", { name: /switch active organization/i }),
    ).toBeInTheDocument();

    await flushMicrotasks();

    expect(orgAEndpointCalls).toBe(1);
    expect(
      qc.getQueryData([...orgKeys.scope(ORG_A.organization_id), "endpoints"]),
    ).toBeUndefined();
  });
});

describe("F16F2B-04: Cold unauthenticated bootstrap vs expired authenticated session", () => {
  it("cold 401 session_required shows no expiration banner, publishes no broadcast, and does not disrupt concurrent login in another tab", async () => {
    const bus = createSharedBroadcastBus();
    const tabA = bus.createTab("tab-a");
    const tabB = bus.createTab("tab-b");
    const tabBMeDeferred = createDeferred<Response>();

    // Tab A signs in cleanly.
    const fetchTabA = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(problemResp(401, "session_required", "no cookie"))
      .mockResolvedValueOnce(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));

    // Tab B starts cold bootstrap before Tab A's cookie commits.
    const fetchTabB = vi.fn<typeof fetch>().mockImplementation(() => {
      return tabBMeDeferred.promise;
    });

    const viewA = render(
      <MemoryRouter initialEntries={["/login"]}>
        <AppProviders
          client={createApiClient({ fetchImpl: fetchTabA })}
          broadcastCoordinator={tabA.coordinator}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    // Tab A lands on /login with NO misleading "session has expired" banner and NO broadcast!
    expect(
      await viewA.findByRole("heading", { name: /sign in/i }),
    ).toBeInTheDocument();
    expect(
      viewA.queryByText(/session has expired/i),
    ).not.toBeInTheDocument();
    expect(tabA.published).toEqual([]);

    // Mount Tab B concurrently while Tab A logs in.
    const viewB = render(
      <MemoryRouter initialEntries={["/login"]}>
        <AppProviders
          client={createApiClient({ fetchImpl: fetchTabB })}
          broadcastCoordinator={tabB.coordinator}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    // Tab A completes sign-in.
    await userEvent.type(viewA.getByLabelText(/email/i), "alice@example.test");
    await userEvent.type(viewA.getByLabelText(/password/i), "valid-password-123");
    await userEvent.click(viewA.getByRole("button", { name: /sign in/i }));
    expect(
      await viewA.findByRole("heading", { name: "Org Alpha" }),
    ).toBeInTheDocument();

    // Now Tab B's cold /auth/me resolves with 401 session_required.
    tabBMeDeferred.resolve(problemResp(401, "session_required", "no cookie"));
    expect(
      await viewB.findByRole("heading", { name: /sign in/i }),
    ).toBeInTheDocument();
    await flushMicrotasks();

    // Tab B shows no expiration banner, broadcasts nothing, and Tab A remains authenticated!
    expect(viewB.queryByText(/session has expired/i)).not.toBeInTheDocument();
    expect(tabB.published).toEqual([]);
    expect(
      viewA.getByRole("heading", { name: "Org Alpha" }),
    ).toBeInTheDocument();
  });

  it("still shows expiration banner and broadcasts auth:session_invalidated when a previously authenticated session expires", async () => {
    const broadcast = createFakeBroadcast();
    let meCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      if (String(input) === "/v1/auth/me") {
        meCalls += 1;
        if (meCalls === 1) {
          return Promise.resolve(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));
        }
        return Promise.resolve(
          problemResp(401, "invalid_session", "session expired"),
        );
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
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
      await screen.findByRole("heading", { name: "Org Alpha" }),
    ).toBeInTheDocument();

    await act(async () => {
      await qc.refetchQueries({ queryKey: authKeys.me });
    });

    expect(
      await screen.findByText(/your session has expired/i),
    ).toBeInTheDocument();
    expect(broadcast.published).toContainEqual({
      type: "auth:session_invalidated",
    });
  });
});

describe("F16F2B-05: In-flight mutations are isolated across logout, cross-tab invalidation, and org switching", () => {
  it("prevents stale mutation success/rejection after local logout or cross-tab invalidation from mutating cache or globalNotice", async () => {
    const broadcast = createFakeBroadcast();
    const resolveAfterLogout = createDeferred<Response>();
    const rejectAfterLogout = createDeferred<Response>();
    const resolveAfterCrossTabInvalidation = createDeferred<Response>();
    let loggedIn = true;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          loggedIn
            ? jsonResp(makeMe([ORG_A], ORG_A.organization_id))
            : problemResp(401, "session_required", "signed out"),
        );
      }
      if (url === "/v1/auth/login") {
        loggedIn = true;
        return Promise.resolve(jsonResp(makeMe([ORG_A], ORG_A.organization_id)));
      }
      if (url === "/v1/auth/logout") {
        loggedIn = false;
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      if (url === "/v1/mut/ok-after-logout") {
        return resolveAfterLogout.promise;
      }
      if (url === "/v1/mut/err-after-logout") {
        return rejectAfterLogout.promise;
      }
      if (url === "/v1/mut/ok-after-cross-tab") {
        return resolveAfterCrossTabInvalidation.promise;
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let qc!: QueryClient;
    let authApi!: ReturnType<typeof useAuth>;
    let triggerOkLogout!: () => void;
    let triggerErrLogout!: () => void;
    let triggerOkCrossTab!: () => void;

    function MutationHarness() {
      authApi = useAuth();
      const queryClient = useQueryClient();

      const okAfterLogoutMut = useSessionMutation({
        mutationFn: async () => {
          const res = await client.post<{ readonly secret: string }>(
            "/mut/ok-after-logout",
            { body: {} },
          );
          return res.data;
        },
        onSuccess: (data) => {
          queryClient.setQueryData(
            [...orgKeys.scope(ORG_A.organization_id), "mutated"],
            data,
          );
        },
      });
      triggerOkLogout = () => okAfterLogoutMut.mutate();

      // Plain useMutation (without useSessionMutation) must STILL be epoch-guarded by MutationCache!
      const errAfterLogoutMut = useMutation({
        mutationFn: async () => {
          await client.post("/mut/err-after-logout", { body: {} });
        },
      });
      triggerErrLogout = () => errAfterLogoutMut.mutate();

      const okAfterCrossTabMut = useSessionMutation({
        mutationFn: async () => {
          const res = await client.post<{ readonly secret: string }>(
            "/mut/ok-after-cross-tab",
            { body: {} },
          );
          return res.data;
        },
        onSuccess: (data) => {
          queryClient.setQueryData(
            [...orgKeys.scope(ORG_A.organization_id), "cross-tab-mutated"],
            data,
          );
        },
      });
      triggerOkCrossTab = () => okAfterCrossTabMut.mutate();

      return (
        <div>
          <span data-testid="mut-status">{authApi.status}</span>
          <span data-testid="mut-notice">
            {authApi.globalNotice?.code ?? "none"}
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
            <Route path="/" element={<MutationHarness />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("mut-status")).toHaveTextContent("authenticated"),
    );

    // Launch both mutations while authenticated, then logout locally.
    act(() => {
      triggerOkLogout();
      triggerErrLogout();
    });
    await act(async () => {
      await authApi.logout();
    });
    expect(screen.getByTestId("mut-status")).toHaveTextContent("unauthenticated");

    // Stale success & stale 403 rejection arrive after logout.
    resolveAfterLogout.resolve(jsonResp({ secret: "stale-after-logout" }));
    rejectAfterLogout.resolve(
      problemResp(403, "insufficient_scope", "forbidden in old session", {
        "X-Request-Id": "req_stale_403",
      }),
    );
    await flushMicrotasks();

    expect(
      qc.getQueryData([...orgKeys.scope(ORG_A.organization_id), "mutated"]),
    ).toBeUndefined();
    expect(screen.getByTestId("mut-notice")).toHaveTextContent("none");

    // Re-authenticate, launch mutation, then invalidate via cross-tab broadcast.
    await act(async () => {
      await authApi.login({
        email: "alice@example.test",
        password: "valid-password-123",
      });
    });
    expect(screen.getByTestId("mut-status")).toHaveTextContent("authenticated");

    act(() => {
      triggerOkCrossTab();
    });
    act(() => {
      broadcast.emitFromOtherTab({
        type: "auth:session_invalidated",
        sourceTabId: "tab-other",
        timestamp: Date.now(),
      });
    });
    expect(screen.getByTestId("mut-status")).toHaveTextContent("unauthenticated");

    resolveAfterCrossTabInvalidation.resolve(
      jsonResp({ secret: "stale-after-cross-tab" }),
    );
    await flushMicrotasks();

    expect(
      qc.getQueryData([
        ...orgKeys.scope(ORG_A.organization_id),
        "cross-tab-mutated",
      ]),
    ).toBeUndefined();
  });

  it("prevents Org A mutations from updating Org B cache or globalNotice after switch, while preserving current-session errors", async () => {
    const broadcast = createFakeBroadcast();
    const orgASuccessDeferred = createDeferred<Response>();
    const orgAErrorDeferred = createDeferred<Response>();
    let activeOrg = ORG_A.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_A, ORG_B], activeOrg, `sess-${activeOrg}`)),
        );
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
      if (url === "/v1/org-a/update") {
        return orgASuccessDeferred.promise;
      }
      if (url === "/v1/org-a/fail") {
        return orgAErrorDeferred.promise;
      }
      if (url === "/v1/org-b/current-fail") {
        return Promise.resolve(
          problemResp(403, "organization_archived", "org b write blocked", {
            "X-Request-Id": "req_org_b_current",
          }),
        );
      }
      return Promise.resolve(problemResp(404, "not_found", "not found"));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let qc!: QueryClient;
    let authApi!: ReturnType<typeof useAuth>;
    let triggerOrgASuccess!: () => void;
    let triggerOrgAError!: () => void;
    let triggerOrgBCurrentError!: () => void;

    function OrgMutationHarness() {
      authApi = useAuth();
      const queryClient = useQueryClient();

      const orgASuccessMut = useSessionMutation({
        mutationFn: async () => {
          const res = await client.post<{ readonly label: string }>(
            "/org-a/update",
            { body: {} },
          );
          return res.data;
        },
        onSuccess: (data) => {
          queryClient.setQueryData(
            [...orgKeys.scope(ORG_B.organization_id), "endpoints"],
            data,
          );
          queryClient.setQueryData(
            [...orgKeys.scope(ORG_A.organization_id), "endpoints"],
            data,
          );
        },
      });
      triggerOrgASuccess = () => orgASuccessMut.mutate();

      const orgAErrorMut = useMutation({
        mutationFn: async () => {
          await client.post("/org-a/fail", { body: {} });
        },
      });
      triggerOrgAError = () => orgAErrorMut.mutate();

      const orgBCurrentErrMut = useSessionMutation({
        mutationFn: async () => {
          await client.post("/org-b/current-fail", { body: {} });
        },
      });
      triggerOrgBCurrentError = () => orgBCurrentErrMut.mutate();

      return (
        <div>
          <span data-testid="active-org">
            {authApi.session?.active_organization_id ?? "none"}
          </span>
          <span data-testid="notice-code">
            {authApi.globalNotice?.code ?? "none"}
          </span>
          <span data-testid="notice-req">
            {authApi.globalNotice?.requestId ?? "none"}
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
            <Route path="/" element={<OrgMutationHarness />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("active-org")).toHaveTextContent(
        ORG_A.organization_id,
      ),
    );

    // Start two Org A mutations before switching to Org B.
    act(() => {
      triggerOrgASuccess();
      triggerOrgAError();
    });

    await act(async () => {
      await authApi.switchOrganization(ORG_B.organization_id);
    });
    expect(screen.getByTestId("active-org")).toHaveTextContent(
      ORG_B.organization_id,
    );

    // Seed legitimate Org B data.
    qc.setQueryData([...orgKeys.scope(ORG_B.organization_id), "endpoints"], {
      label: "org-b-legit",
    });

    // Stale Org A mutations now settle (one succeeds, one fails with 403).
    orgASuccessDeferred.resolve(jsonResp({ label: "org-a-stale-overwrite" }));
    orgAErrorDeferred.resolve(
      problemResp(403, "insufficient_role", "stale org a error", {
        "X-Request-Id": "req_stale_org_a",
      }),
    );
    await flushMicrotasks();

    // Neither Org B cache, Org A cache, nor Org B globalNotice may be touched.
    expect(
      qc.getQueryData([...orgKeys.scope(ORG_B.organization_id), "endpoints"]),
    ).toEqual({ label: "org-b-legit" });
    expect(
      qc.getQueryData([...orgKeys.scope(ORG_A.organization_id), "endpoints"]),
    ).toBeUndefined();
    expect(screen.getByTestId("notice-code")).toHaveTextContent("none");

    // Current-session Org B mutation error MUST still reach the global handler normally.
    act(() => {
      triggerOrgBCurrentError();
    });
    await waitFor(() => {
      expect(screen.getByTestId("notice-code")).toHaveTextContent(
        "organization_archived",
      );
      expect(screen.getByTestId("notice-req")).toHaveTextContent(
        "req_org_b_current",
      );
    });
  });
});
