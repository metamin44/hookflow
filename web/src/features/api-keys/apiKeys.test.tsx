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
  CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS,
  useAuth,
} from "../../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../../lib/api/auth.ts";
import { API_KEY_SCOPES, type ApiKey } from "../../lib/api/apiKeys.ts";
import { createApiClient } from "../../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
} from "../../lib/auth/broadcast.ts";
import { ApiKeysListPage } from "./ApiKeysListPage.tsx";
import {
  resolveApiKeyExpiresAt,
  validateCreateApiKeyForm,
} from "./CreateApiKeyForm.tsx";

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

const USER_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3d001";

const KEY_ACTIVE: ApiKey = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f001",
  organization_id: ORG_ACTIVE_OWNER.organization_id,
  name: "Production Ingest",
  key_prefix: "prodPref",
  hash_algorithm: "argon2id",
  scopes: ["events:write"],
  last_used_at: "2026-06-05T09:00:00Z",
  expires_at: "2099-01-01T00:00:00Z",
  revoked_at: null,
  created_by_user_id: USER_ID,
  revoked_by_user_id: null,
  created_at: "2026-06-01T10:00:00Z",
};

const KEY_EXPIRED: ApiKey = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f002",
  organization_id: ORG_ACTIVE_OWNER.organization_id,
  name: "Expired Integration",
  key_prefix: "expdPref",
  hash_algorithm: "argon2id",
  scopes: ["endpoints:read", "endpoints:write"],
  last_used_at: null,
  expires_at: "2020-01-01T00:00:00Z",
  revoked_at: null,
  created_by_user_id: null,
  revoked_by_user_id: null,
  created_at: "2019-06-01T10:00:00Z",
};

const KEY_REVOKED: ApiKey = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f003",
  organization_id: ORG_ACTIVE_OWNER.organization_id,
  name: "Old CI Key",
  key_prefix: "revkPref",
  hash_algorithm: "argon2id",
  scopes: ["deliveries:read"],
  last_used_at: "2026-05-01T08:00:00Z",
  expires_at: null,
  revoked_at: "2026-06-02T12:00:00Z",
  created_by_user_id: USER_ID,
  revoked_by_user_id: USER_ID,
  created_at: "2026-04-01T10:00:00Z",
};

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
      id: USER_ID,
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

function assertRawTokenAbsentFromPersistence(
  queryClient: QueryClient | undefined,
  rawToken: string,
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
    querySerialized.includes(rawToken),
    "raw API key must never enter TanStack QueryCache",
  ).toBe(false);
  expect(
    mutationSerialized.includes(rawToken),
    "raw API key must never enter TanStack MutationCache",
  ).toBe(false);
  expect(
    JSON.stringify(window.localStorage).includes(rawToken),
    "raw API key must never enter localStorage",
  ).toBe(false);
  expect(
    JSON.stringify(window.sessionStorage).includes(rawToken),
    "raw API key must never enter sessionStorage",
  ).toBe(false);
  expect(
    window.location.href.includes(rawToken),
    "raw API key must never enter URL",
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

describe("CreateApiKeyForm validation & expiry serialization (Phase 16F-3B Batch 2)", () => {
  it("validates name, scopes, expiry presets, and converts custom datetime-local to UTC RFC 3339", () => {
    const refTime = new Date("2026-06-15T12:00:00Z");

    expect(resolveApiKeyExpiresAt("never", "", refTime)).toEqual({});
    expect(resolveApiKeyExpiresAt("30d", "", refTime)).toEqual({
      expiresAt: "2026-07-15T12:00:00.000Z",
    });
    expect(resolveApiKeyExpiresAt("90d", "", refTime)).toEqual({
      expiresAt: "2026-09-13T12:00:00.000Z",
    });
    expect(resolveApiKeyExpiresAt("1y", "", refTime)).toEqual({
      expiresAt: "2027-06-15T12:00:00.000Z",
    });

    // Custom future datetime-local (with and without seconds) converts cleanly to UTC RFC 3339
    const futureLocal = "2027-03-01T15:30";
    const expectedUtc = new Date(2027, 2, 1, 15, 30, 0, 0).toISOString();
    expect(resolveApiKeyExpiresAt("custom", futureLocal, refTime)).toEqual({
      expiresAt: expectedUtc,
    });
    const futureLocalWithSeconds = "2027-03-01T15:30:45";
    const expectedUtcWithSeconds = new Date(
      2027,
      2,
      1,
      15,
      30,
      45,
      0,
    ).toISOString();
    expect(
      resolveApiKeyExpiresAt("custom", futureLocalWithSeconds, refTime),
    ).toEqual({
      expiresAt: expectedUtcWithSeconds,
    });

    // Past custom datetime-local is rejected
    expect(
      resolveApiKeyExpiresAt("custom", "2026-06-14T00:00", refTime).error,
    ).toMatch(/future/i);

    // Invalid calendar dates (rollover), invalid times, date-only strings, and malformed formats are rejected
    for (const invalidInput of [
      "2027-02-31T10:00",
      "2027-04-31T12:00",
      "2027-03-01T25:00",
      "2027-03-01T10:60",
      "2027-03-01T10:00:60",
      "2027-03-01",
      "2027-03-01T10:00Z",
      "not-a-date",
    ]) {
      expect(
        resolveApiKeyExpiresAt("custom", invalidInput, refTime).error,
      ).toMatch(/valid expiration date/i);
    }

    // Non-finite reference timestamps return validation error without throwing RangeError
    expect(resolveApiKeyExpiresAt("30d", "", Number.NaN).error).toMatch(
      /unable to validate/i,
    );
    expect(
      resolveApiKeyExpiresAt("custom", futureLocal, new Date(Number.NaN)).error,
    ).toMatch(/unable to validate/i);
    expect(
      resolveApiKeyExpiresAt("1y", "", Number.POSITIVE_INFINITY).error,
    ).toMatch(/unable to validate/i);

    // Validation catches empty name, control chars, >80 chars, and empty scopes
    const invalidEmpty = validateCreateApiKeyForm(
      { name: "   ", scopes: [], expiryPreset: "custom", customExpiresAt: "" },
      refTime,
    );
    expect(invalidEmpty.payload).toBeUndefined();
    expect(invalidEmpty.errors.name).toBeDefined();
    expect(invalidEmpty.errors.scopes).toBeDefined();
    expect(invalidEmpty.errors.expires_at).toBeDefined();

    const invalidCtrl = validateCreateApiKeyForm(
      {
        name: "Bad\u0007Name",
        scopes: ["events:write"],
        expiryPreset: "never",
        customExpiresAt: "",
      },
      refTime,
    );
    expect(invalidCtrl.errors.name).toMatch(/control/i);

    const valid = validateCreateApiKeyForm(
      {
        name: "  Worker Key  ",
        scopes: ["events:write", "endpoints:read"],
        expiryPreset: "30d",
        customExpiresAt: "",
      },
      refTime,
    );
    expect(valid.payload).toEqual({
      name: "Worker Key",
      scopes: ["events:write", "endpoints:read"],
      expires_at: "2026-07-15T12:00:00.000Z",
    });
  });
});

describe("API Keys List Page, Filtering, Pagination & Creation (Phase 16F-3B Batch 2)", () => {
  it("renders loading, error with manual retry, lifecycle badges (active/expired/revoked), status filters, keyset pagination, and resets cursor on filter/org change", async () => {
    const user = userEvent.setup();
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let failFirstList = true;
    const requestedUrls: string[] = [];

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
            active_organization_id: ORG_ACTIVE_MEMBER.organization_id,
            organization: ORG_ACTIVE_MEMBER,
          }),
        );
      }
      if (
        url.startsWith(
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/api-keys`,
        )
      ) {
        requestedUrls.push(url);
        if (failFirstList) {
          failFirstList = false;
          return Promise.resolve(
            problemResp(
              {
                status: 400,
                code: "invalid_cursor",
                title: "Bad Request",
                detail: "temporary query error",
              },
              { "X-Request-Id": "req-list-400" },
            ),
          );
        }
        if (url.includes("status=all") && !url.includes("cursor=")) {
          return Promise.resolve(
            jsonResp({
              api_keys: [KEY_ACTIVE, KEY_EXPIRED],
              next_cursor: "cur_keys_p2",
            }),
          );
        }
        if (url.includes("cursor=cur_keys_p2")) {
          return Promise.resolve(jsonResp({ api_keys: [KEY_REVOKED] }));
        }
        if (url.includes("status=active")) {
          return Promise.resolve(jsonResp({ api_keys: [KEY_ACTIVE] }));
        }
        if (url.includes("status=revoked")) {
          return Promise.resolve(jsonResp({ api_keys: [KEY_REVOKED] }));
        }
      }
      if (
        url.startsWith(
          `/v1/organizations/${ORG_ACTIVE_MEMBER.organization_id}/api-keys`,
        )
      ) {
        requestedUrls.push(url);
        return Promise.resolve(jsonResp({ api_keys: [] }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys`]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    // 1. Error state with Request ID and manual retry
    const alert = await screen.findByTestId("api-error-alert");
    expect(alert).toHaveTextContent("temporary query error");
    expect(alert).toHaveTextContent("req-list-400");
    await user.click(within(alert).getByRole("button", { name: "Try again" }));

    // 2. Populated page 1 under default status=all with active + expired badges and detail link
    await screen.findByTestId("api-keys-table");
    expect(
      screen.getByTestId(`api-key-status-${KEY_ACTIVE.id}`),
    ).toHaveTextContent("active");
    expect(
      screen.getByTestId(`api-key-status-${KEY_EXPIRED.id}`),
    ).toHaveTextContent("expired");
    expect(screen.getByTestId("api-keys-expiry-hint")).toHaveTextContent(
      /Expired keys that have not been revoked appear under All/i,
    );
    expect(
      screen.getByRole("link", { name: KEY_ACTIVE.name }),
    ).toHaveAttribute(
      "href",
      `/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_ACTIVE.id}`,
    );
    // Multiple rows expose unique accessible names for their Revoke buttons (F16F3B2-02)
    expect(
      screen.getByRole("button", { name: `Revoke ${KEY_ACTIVE.name}` }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: `Revoke ${KEY_EXPIRED.name}` }),
    ).toBeInTheDocument();

    // 3. Keyset pagination Next -> Page 2 (shows revoked key), then Previous -> Page 1
    await user.click(screen.getByRole("button", { name: "Next" }));
    await screen.findByText(KEY_REVOKED.name);
    expect(
      screen.getByTestId(`api-key-status-${KEY_REVOKED.id}`),
    ).toHaveTextContent("revoked");

    // 4. Switching status filter to Active synchronously resets cursor (never sends cur_keys_p2 with status=active)
    await user.selectOptions(
      screen.getByLabelText("Status filter"),
      "active",
    );
    await screen.findByText(KEY_ACTIVE.name);
    expect(screen.queryByText(KEY_EXPIRED.name)).not.toBeInTheDocument();
    expect(
      requestedUrls.some(
        (u) => u.includes("status=active") && u.includes("cursor=cur_keys_p2"),
      ),
    ).toBe(false);

    // 5. Switch to Revoked
    await user.selectOptions(
      screen.getByLabelText("Status filter"),
      "revoked",
    );
    await screen.findByText(KEY_REVOKED.name);

    // 6. Switch organization -> empty state, cursor reset
    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_ACTIVE_MEMBER.organization_id,
    );
    await screen.findByRole("heading", { name: "Acme Active Member" });
    await user.click(screen.getByRole("link", { name: "API Keys" }));
    await screen.findByTestId("api-keys-empty");
  });

  it("creates API key with all 12 scopes available, discloses secret once without caching it, provides detail link after dismiss, and clears open secret on org switch and logout", async () => {
    const user = userEvent.setup();
    const token1 = "CrEaTeTk01_1234567890abcdefghijklmnopqrstuv";
    const token2 = "CrEaTeTk02_1234567890abcdefghijklmnopqrstuv";
    const token3 = "CrEaTeTk03_1234567890abcdefghijklmnopqrstuv";
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let createSeq = 0;
    let capturedQC: QueryClient | undefined;
    let authApi!: ReturnType<typeof useAuth>;
    const keysList: ApiKey[] = [];

    const postedBodies: Array<{
      name: string;
      scopes: string[];
      expires_at?: string;
    }> = [];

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
      if (url === "/v1/auth/sessions/current/organization" && method === "POST") {
        const body = JSON.parse(String(init?.body)) as {
          organization_id: string;
        };
        activeOrg = body.organization_id;
        const targetOrg =
          activeOrg === ORG_ACTIVE_OWNER.organization_id
            ? ORG_ACTIVE_OWNER
            : ORG_ACTIVE_MEMBER;
        return Promise.resolve(
          jsonResp({
            active_organization_id: targetOrg.organization_id,
            organization: targetOrg,
          }),
        );
      }
      if (url === "/v1/auth/logout" && method === "POST") {
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      if (url.includes("/api-keys") && method === "GET") {
        return Promise.resolve(jsonResp({ api_keys: [...keysList] }));
      }
      if (url.endsWith("/api-keys") && method === "POST") {
        createSeq += 1;
        const body = JSON.parse(String(init?.body)) as {
          name: string;
          scopes: string[];
          expires_at?: string;
        };
        postedBodies.push(body);
        const created: ApiKey = {
          ...KEY_ACTIVE,
          id: `0194f474-7f65-7b4d-a9a7-6f59e0d3f90${createSeq}`,
          name: body.name,
          scopes: body.scopes,
          expires_at: body.expires_at ?? null,
        };
        keysList.unshift(created);
        const token =
          createSeq === 1 ? token1 : createSeq === 2 ? token2 : token3;
        return Promise.resolve(jsonResp({ ...created, api_key: token }, 201));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys`]}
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

    await screen.findByTestId("api-keys-empty");
    await user.click(screen.getByRole("button", { name: "New API key" }));

    // Verify all 12 approved scopes are rendered as checkboxes
    const form = screen.getByTestId("create-api-key-form");
    for (const scope of API_KEY_SCOPES) {
      expect(within(form).getByText(scope)).toBeInTheDocument();
    }

    // Submit empty form -> client validation messages appear without calling POST
    await user.click(within(form).getByRole("button", { name: "Create API key" }));
    expect(
      within(form).getByText(/Name must be between 1 and 80 characters/i),
    ).toBeInTheDocument();
    expect(
      within(form).getByText(/Select at least one API key scope/i),
    ).toBeInTheDocument();
    expect(createSeq).toBe(0);

    // Fill valid form with custom datetime-local and verify UTC RFC 3339 serialization in POST body
    await user.type(within(form).getByLabelText("Key name"), "Ingest Worker");
    await user.click(within(form).getByLabelText(/Ingest events/i));
    await user.selectOptions(
      within(form).getByLabelText("Expiration preset"),
      "custom",
    );
    await user.type(
      within(form).getByLabelText("Custom expiration (local time)"),
      "2099-03-01T15:30",
    );
    await user.click(within(form).getByRole("button", { name: "Create API key" }));

    // One-time secret disclosure opens with token1 and POST body contains UTC RFC 3339
    const disclosure = await screen.findByTestId("one-time-secret-disclosure");
    expect(postedBodies[0]).toEqual({
      name: "Ingest Worker",
      scopes: ["events:write"],
      expires_at: new Date(2099, 2, 1, 15, 30, 0, 0).toISOString(),
    });
    expect(
      within(disclosure).getByTestId("one-time-secret-value"),
    ).toHaveValue(token1);
    assertRawTokenAbsentFromPersistence(capturedQC, token1);

    // New API key button stays disabled while disclosure is open
    expect(screen.getByRole("button", { name: "New API key" })).toBeDisabled();

    // Dismiss disclosure -> secret removed from DOM, confirmation banner links to detail page
    await user.click(
      within(disclosure).getByRole("button", {
        name: "I have saved this secret",
      }),
    );
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.textContent ?? "").not.toContain(token1);

    const createdBanner = await screen.findByTestId("api-key-created-banner");
    expect(
      within(createdBanner).getByRole("link", { name: "View API key details" }),
    ).toHaveAttribute(
      "href",
      `/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys/0194f474-7f65-7b4d-a9a7-6f59e0d3f901`,
    );

    // Create a second key, leave disclosure open, then switch organizations -> disclosure clears and never reappears
    await user.click(screen.getByRole("button", { name: "New API key" }));
    const form2 = screen.getByTestId("create-api-key-form");
    await user.type(within(form2).getByLabelText("Key name"), "Org Switch Key");
    await user.click(within(form2).getByLabelText(/Read audit logs/i));
    await user.click(within(form2).getByRole("button", { name: "Create API key" }));

    const disclosure2 = await screen.findByTestId("one-time-secret-disclosure");
    expect(
      within(disclosure2).getByTestId("one-time-secret-value"),
    ).toHaveValue(token2);

    await act(async () => {
      await authApi.switchOrganization(ORG_ACTIVE_MEMBER.organization_id);
    });
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.textContent ?? "").not.toContain(token2);
    assertRawTokenAbsentFromPersistence(capturedQC, token2);

    // Switching back to ORG_ACTIVE_OWNER must not resurrect token2
    await act(async () => {
      await authApi.switchOrganization(ORG_ACTIVE_OWNER.organization_id);
    });
    await screen.findByRole("button", { name: "New API key" });
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.textContent ?? "").not.toContain(token2);

    // Create a third key, leave disclosure open, then logout -> disclosure clears immediately
    await user.click(screen.getByRole("button", { name: "New API key" }));
    const form3 = screen.getByTestId("create-api-key-form");
    await user.type(within(form3).getByLabelText("Key name"), "Logout Key");
    await user.click(within(form3).getByLabelText(/Read audit logs/i));
    await user.click(within(form3).getByRole("button", { name: "Create API key" }));

    const disclosure3 = await screen.findByTestId("one-time-secret-disclosure");
    expect(
      within(disclosure3).getByTestId("one-time-secret-value"),
    ).toHaveValue(token3);

    await act(async () => {
      await authApi.logout();
    });
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.textContent ?? "").not.toContain(token3);
    assertRawTokenAbsentFromPersistence(capturedQC, token3);
  });

  it("renders 400 field errors, 409 name conflict & 50-key cap, 429 Retry-After, 403, and malformed 201 responses safely without secret leakage", async () => {
    const user = userEvent.setup();
    const malformedSecret = "MaLfOrMeD201_1234567890abcdefghijklmnopqrst";
    const responses: Response[] = [
      problemResp({
        status: 400,
        code: "invalid_expires_at",
        title: "Bad Request",
        detail: "expires_at must be a future RFC 3339 timestamp",
        field: "expires_at",
      }),
      problemResp({
        status: 409,
        code: "api_key_name_conflict",
        title: "Conflict",
        detail: "an active api key with this name already exists",
      }),
      problemResp(
        {
          status: 409,
          code: "active_api_key_cap",
          title: "Conflict",
          detail: "the organization has reached its active api key limit",
        },
        { "X-Request-Id": "req-cap-50" },
      ),
      problemResp(
        {
          status: 429,
          code: "rate_limited",
          title: "Too Many Requests",
          detail: "rate limit exceeded",
        },
        { "Retry-After": "12", "X-Request-Id": "req-429-keys" },
      ),
      problemResp({
        status: 403,
        code: "insufficient_scope",
        title: "Forbidden",
        detail: "requested scopes exceed caller permissions",
      }),
      jsonResp({ ...KEY_ACTIVE, scopes: "bad-scopes", api_key: malformedSecret }, 201),
    ];
    let respIdx = 0;
    let capturedQC: QueryClient | undefined;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (url.includes("/api-keys") && method === "GET") {
        return Promise.resolve(jsonResp({ api_keys: [] }));
      }
      if (url.endsWith("/api-keys") && method === "POST") {
        const next = responses[respIdx];
        respIdx += 1;
        return Promise.resolve(next ?? new Response(null, { status: 500 }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys`]}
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

    await screen.findByTestId("api-keys-empty");
    await user.click(screen.getByRole("button", { name: "New API key" }));
    const form = screen.getByTestId("create-api-key-form");
    await user.type(within(form).getByLabelText("Key name"), "Edge Key");
    await user.click(within(form).getByLabelText(/Ingest events/i));

    // 1. 400 invalid_expires_at -> inline field error
    await user.click(within(form).getByRole("button", { name: "Create API key" }));
    expect(
      await within(form).findByText(/expires_at must be a future RFC 3339/i),
    ).toBeInTheDocument();

    // 2. 409 api_key_name_conflict -> inline on name field
    await user.click(within(form).getByRole("button", { name: "Create API key" }));
    expect(
      await within(form).findByText(/an active api key with this name already exists/i),
    ).toBeInTheDocument();

    // 3. 409 active_api_key_cap -> top-level ApiErrorAlert with request ID
    await user.click(within(form).getByRole("button", { name: "Create API key" }));
    const capAlert = await screen.findByTestId("api-error-alert");
    expect(capAlert).toHaveTextContent(/active api key limit/i);
    expect(capAlert).toHaveTextContent("req-cap-50");

    // 4. 429 rate_limited -> RateLimitNotice with Retry-After and Request ID
    await user.click(within(form).getByRole("button", { name: "Create API key" }));
    const rateAlert = await screen.findByTestId("rate-limit-notice");
    expect(rateAlert).toHaveTextContent(/Wait 12 seconds/i);
    expect(rateAlert).toHaveTextContent("req-429-keys");

    // 5. 403 insufficient_scope -> ApiErrorAlert
    await user.click(within(form).getByRole("button", { name: "Create API key" }));
    expect(await screen.findByTestId("api-error-alert")).toHaveTextContent(
      /requested scopes exceed caller permissions/i,
    );

    // 6. Malformed 201 response -> safe ApiErrorAlert, NO secret disclosure, NO leakage
    await user.click(within(form).getByRole("button", { name: "Create API key" }));
    const malformedAlert = await screen.findByTestId("api-error-alert");
    expect(malformedAlert).toHaveTextContent(/incomplete or malformed payload/i);
    expect(
      screen.queryByTestId("one-time-secret-disclosure"),
    ).not.toBeInTheDocument();
    expect(document.body.textContent ?? "").not.toContain(malformedSecret);
    assertRawTokenAbsentFromPersistence(capturedQC, malformedSecret);
  });

  it("enforces RBAC and org-status UX across active member, active viewer, suspended admin, and archived owner", async () => {
    const scenarios = [
      {
        org: ORG_ACTIVE_MEMBER,
        canCreate: false,
        canRevoke: false,
        noticeTestId: null,
      },
      {
        org: ORG_ACTIVE_VIEWER,
        canCreate: false,
        canRevoke: false,
        noticeTestId: null,
      },
      {
        org: ORG_SUSPENDED_ADMIN,
        canCreate: false,
        canRevoke: true,
        noticeTestId: "api-keys-suspended-notice",
      },
      {
        org: ORG_ARCHIVED_OWNER,
        canCreate: false,
        canRevoke: false,
        noticeTestId: "api-keys-archived-notice",
      },
    ] as const;

    for (const scenario of scenarios) {
      cleanup();
      const orgKey: ApiKey = {
        ...KEY_ACTIVE,
        organization_id: scenario.org.organization_id,
      };
      const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
        const url = String(input);
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(makeMe([scenario.org], scenario.org.organization_id)),
          );
        }
        if (url.includes("/api-keys")) {
          return Promise.resolve(jsonResp({ api_keys: [orgKey] }));
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });

      const client = createApiClient({ fetchImpl: mockFetch });

      render(
        <MemoryRouter
          initialEntries={[`/orgs/${scenario.org.organization_id}/api-keys`]}
        >
          <AppProviders client={client}>
            <AppRoutes />
          </AppProviders>
        </MemoryRouter>,
      );

      await screen.findByTestId("api-keys-table");

      if (scenario.canCreate) {
        expect(
          screen.getByRole("button", { name: "New API key" }),
        ).toBeInTheDocument();
      } else {
        expect(
          screen.queryByRole("button", { name: "New API key" }),
        ).not.toBeInTheDocument();
      }

      if (scenario.canRevoke) {
        expect(
          screen.getByRole("button", { name: `Revoke ${orgKey.name}` }),
        ).toBeInTheDocument();
      } else {
        expect(
          screen.queryByRole("button", { name: `Revoke ${orgKey.name}` }),
        ).not.toBeInTheDocument();
      }

      if (scenario.noticeTestId !== null) {
        expect(screen.getByTestId(scenario.noticeTestId)).toBeInTheDocument();
      }
    }
  });

  it("handles cross-tab auth:org_switch_started without flashing empty state or sticking secret disclosure state", async () => {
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

      const secret1 = "CrOsStAb01_1234567890abcdefghijklmnopqrstuv";
      const secret2 = "CrOsStAb02_1234567890abcdefghijklmnopqrstuv";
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
          if (url.includes("/api-keys") && method === "GET") {
            return Promise.resolve(jsonResp({ api_keys: [KEY_ACTIVE] }));
          }
          if (url.endsWith("/api-keys") && method === "POST") {
            postCount += 1;
            if (postCount === 1) {
              return new Promise<Response>((resolve) => {
                resolveFirstPost = resolve;
              });
            }
            return Promise.resolve(
              jsonResp({ ...KEY_EXPIRED, id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f777", name: "Post Recovery Key", expires_at: null, api_key: secret2 }, 201),
            );
          }
          return Promise.resolve(new Response(null, { status: 404 }));
        });

      const client = createApiClient({ fetchImpl: mockFetch });

      render(
        <MemoryRouter
          initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys`]}
        >
          <AppProviders
            client={client}
            broadcastCoordinator={coordinator}
            onQueryClientReady={(qc) => {
              capturedQC = qc;
            }}
          >
            <ApiKeysListPage />
          </AppProviders>
        </MemoryRouter>,
      );

      await screen.findByTestId("api-keys-table");

      await user.click(screen.getByRole("button", { name: "New API key" }));
      const form1 = screen.getByTestId("create-api-key-form");
      await user.type(within(form1).getByLabelText("Key name"), "Race Key 1");
      await user.click(within(form1).getByLabelText(/Ingest events/i));
      await user.click(within(form1).getByRole("button", { name: "Create API key" }));
      await waitFor(() => expect(postCount).toBe(1));

      // Peer tab begins org switch -> loading state shown (never empty state)
      await act(async () => {
        coordinator.emit({
          type: "auth:org_switch_started",
          sourceTabId: "peer-tab",
          timestamp: Date.now(),
        });
        await Promise.resolve();
      });
      await screen.findByTestId("api-keys-loading");
      expect(screen.queryByTestId("api-keys-empty")).not.toBeInTheDocument();

      // Resolve POST #1 during transition -> secret1 suppressed
      await act(async () => {
        resolveFirstPost(jsonResp({ ...KEY_ACTIVE, id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f776", api_key: secret1 }, 201));
        await Promise.resolve();
      });
      expect(
        screen.queryByTestId("one-time-secret-disclosure"),
      ).not.toBeInTheDocument();
      assertRawTokenAbsentFromPersistence(capturedQC, secret1);

      // Transition aborts in same org -> second create discloses secret2 cleanly
      await act(async () => {
        await vi.advanceTimersByTimeAsync(
          CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS + 50,
        );
      });
      await screen.findByTestId("api-keys-table");
      await user.click(screen.getByRole("button", { name: "New API key" }));
      const form2 = screen.getByTestId("create-api-key-form");
      await user.type(within(form2).getByLabelText("Key name"), "Post Recovery Key");
      await user.click(within(form2).getByLabelText(/Ingest events/i));
      await user.click(within(form2).getByRole("button", { name: "Create API key" }));

      const disclosure = await screen.findByTestId("one-time-secret-disclosure");
      expect(
        within(disclosure).getByTestId("one-time-secret-value"),
      ).toHaveValue(secret2);
      assertRawTokenAbsentFromPersistence(capturedQC, secret2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("supports list-row revocation, clears revoke notice on status filter change, and renders 403/404/409/429 errors inside RevokeApiKeyDialog (F16F3B2-01, F16F3B2-04)", async () => {
    const user = userEvent.setup();
    let currentKey: ApiKey = { ...KEY_ACTIVE };
    const deleteResponses: Response[] = [
      problemResp({
        status: 403,
        code: "organization_archived",
        title: "Forbidden",
        detail: "archived organizations reject management writes",
      }),
      problemResp({
        status: 404,
        code: "not_found",
        title: "Not Found",
        detail: "api key not found",
      }),
      problemResp({
        status: 409,
        code: "self_revocation_forbidden",
        title: "Conflict",
        detail: "an api key cannot revoke itself",
      }),
      problemResp(
        {
          status: 429,
          code: "rate_limited",
          title: "Too Many Requests",
          detail: "too many requests",
        },
        { "Retry-After": "9", "X-Request-Id": "req-del-429" },
      ),
    ];
    let deleteAttempt = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (url.includes("/api-keys") && method === "GET") {
        return Promise.resolve(jsonResp({ api_keys: [currentKey] }));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_ACTIVE.id}` &&
        method === "DELETE"
      ) {
        const nextErr = deleteResponses[deleteAttempt];
        deleteAttempt += 1;
        if (nextErr !== undefined) {
          return Promise.resolve(nextErr);
        }
        currentKey = {
          ...currentKey,
          revoked_at: "2026-06-08T10:00:00Z",
          revoked_by_user_id: USER_ID,
        };
        return Promise.resolve(jsonResp(currentKey, 200));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys`]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("api-keys-table");
    await user.click(
      screen.getByRole("button", { name: `Revoke ${KEY_ACTIVE.name}` }),
    );
    const dialog = await screen.findByTestId("revoke-api-key-dialog");

    // 403 error inside dialog
    await user.click(
      within(dialog).getByRole("button", { name: "Confirm revoke" }),
    );
    expect(await within(dialog).findByTestId("api-error-alert")).toHaveTextContent(
      /archived organizations reject management writes/i,
    );

    // 404 error inside dialog
    await user.click(
      within(dialog).getByRole("button", { name: "Confirm revoke" }),
    );
    expect(await within(dialog).findByTestId("api-error-alert")).toHaveTextContent(
      /api key not found/i,
    );

    // 409 error inside dialog
    await user.click(
      within(dialog).getByRole("button", { name: "Confirm revoke" }),
    );
    expect(await within(dialog).findByTestId("api-error-alert")).toHaveTextContent(
      /an api key cannot revoke itself/i,
    );

    // 429 error inside dialog -> RateLimitNotice
    await user.click(
      within(dialog).getByRole("button", { name: "Confirm revoke" }),
    );
    const rateNotice = await within(dialog).findByTestId("rate-limit-notice");
    expect(rateNotice).toHaveTextContent(/Wait 9 seconds/i);
    expect(rateNotice).toHaveTextContent("req-del-429");

    // 200 OK revoke succeeds, closes dialog, and shows list revoke banner
    await user.click(
      within(dialog).getByRole("button", { name: "Confirm revoke" }),
    );
    await waitFor(() =>
      expect(
        screen.queryByTestId("revoke-api-key-dialog"),
      ).not.toBeInTheDocument(),
    );
    expect(screen.getByTestId("api-key-revoked-banner")).toHaveTextContent(
      new RegExp(`API key "${KEY_ACTIVE.name}"`, "i"),
    );

    // Changing status filter clears stale revokeNotice (F16F3B2-04)
    await user.selectOptions(
      screen.getByLabelText("Status filter"),
      "revoked",
    );
    expect(
      screen.queryByTestId("api-key-revoked-banner"),
    ).not.toBeInTheDocument();
  });
});

describe("API Key Detail Page & Revocation Dialog (Phase 16F-3B Batch 2)", () => {
  it("renders canonical metadata without edit/rotate controls, manages revoke dialog keyboard focus/Escape, and updates in place on 200 OK revoke", async () => {
    const user = userEvent.setup();
    let currentKey: ApiKey = { ...KEY_EXPIRED }; // expired-but-unrevoked key is still revocable!
    let deleteCount = 0;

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
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_EXPIRED.id}` &&
        method === "GET"
      ) {
        return Promise.resolve(jsonResp(currentKey));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_EXPIRED.id}` &&
        method === "DELETE"
      ) {
        deleteCount += 1;
        const headers = init?.headers as Headers;
        expect(headers.get("If-Match")).toBeNull();
        expect(init?.body).toBeUndefined();
        currentKey = {
          ...currentKey,
          revoked_at: "2026-06-06T12:00:00Z",
          revoked_by_user_id: USER_ID,
        };
        return Promise.resolve(jsonResp(currentKey, 200));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_EXPIRED.id}`,
        ]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    const details = await screen.findByTestId("api-key-canonical-details");
    expect(details).toHaveTextContent(KEY_EXPIRED.id);
    expect(details).toHaveTextContent(`${KEY_EXPIRED.key_prefix}…`);
    expect(details).toHaveTextContent("argon2id");
    expect(details).toHaveTextContent("endpoints:read");
    expect(details).toHaveTextContent("endpoints:write");
    expect(screen.getByTestId("api-key-detail-status")).toHaveTextContent(
      "expired",
    );

    // No unsupported edit or rotate controls exist
    expect(
      screen.queryByRole("button", { name: /edit|save|rotate/i }),
    ).not.toBeInTheDocument();

    // Open revoke dialog -> Escape cancels with zero DELETE calls and restores focus
    const revokeTrigger = screen.getByRole("button", {
      name: "Revoke API key",
    });
    revokeTrigger.focus();
    await user.click(revokeTrigger);

    const dialog = await screen.findByTestId("revoke-api-key-dialog");
    expect(dialog).toHaveTextContent(/irreversible/i);
    expect(dialog).toHaveFocus();

    // Tab and Shift+Tab remain contained inside dialog
    await user.tab();
    const cancelBtn = within(dialog).getByRole("button", { name: "Cancel" });
    const confirmBtn = within(dialog).getByRole("button", {
      name: "Confirm revoke",
    });
    expect(cancelBtn).toHaveFocus();
    await user.tab();
    expect(confirmBtn).toHaveFocus();
    await user.tab();
    expect(cancelBtn).toHaveFocus();
    await user.tab({ shift: true });
    expect(confirmBtn).toHaveFocus();

    await user.keyboard("{Escape}");
    expect(
      screen.queryByTestId("revoke-api-key-dialog"),
    ).not.toBeInTheDocument();
    expect(revokeTrigger).toHaveFocus();
    expect(deleteCount).toBe(0);

    // Reopen and confirm revoke -> updates in place to "revoked" and hides Revoke button
    await user.click(revokeTrigger);
    const dialog2 = await screen.findByTestId("revoke-api-key-dialog");
    await user.click(
      within(dialog2).getByRole("button", { name: "Confirm revoke" }),
    );

    await waitFor(() =>
      expect(screen.getByTestId("api-key-detail-status")).toHaveTextContent(
        "revoked",
      ),
    );
    expect(deleteCount).toBe(1);
    expect(
      screen.getByTestId("api-key-detail-status-message"),
    ).toHaveTextContent(/has been revoked/i);
    expect(
      screen.queryByRole("button", { name: "Revoke API key" }),
    ).not.toBeInTheDocument();
  });

  it("renders dedicated 404 not-found state on missing API key detail", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      return Promise.resolve(
        problemResp({
          status: 404,
          code: "not_found",
          title: "Not Found",
          detail: "api key not found",
        }),
      );
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys/0194f474-7f65-7b4d-a9a7-6f59e0d3f999`,
        ]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    const notFound = await screen.findByTestId("api-key-not-found");
    expect(notFound).toHaveTextContent(/API key not found/i);
    expect(
      within(notFound).getByRole("link", { name: "Return to API keys" }),
    ).toHaveAttribute(
      "href",
      `/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys`,
    );
  });

  it("handles detail non-404 error with manual retry and guards key A -> key B navigation while revoke is in flight (F16F3B2-01)", async () => {
    const user = userEvent.setup();
    let failFirstDetail = true;
    let resolveRevokeA!: (resp: Response) => void;
    let revokeStarted = false;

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
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_ACTIVE.id}` &&
        method === "GET"
      ) {
        if (failFirstDetail) {
          failFirstDetail = false;
          return Promise.resolve(
            problemResp(
              {
                status: 400,
                code: "bad_request",
                title: "Bad Request",
                detail: "temporary query failure",
              },
              { "X-Request-Id": "req-detail-400" },
            ),
          );
        }
        return Promise.resolve(jsonResp(KEY_ACTIVE));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_EXPIRED.id}` &&
        method === "GET"
      ) {
        return Promise.resolve(jsonResp(KEY_EXPIRED));
      }
      if (
        url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_ACTIVE.id}` &&
        method === "DELETE"
      ) {
        revokeStarted = true;
        return new Promise<Response>((resolve) => {
          resolveRevokeA = resolve;
        });
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });

    function NavShortcut() {
      return (
        <Link
          to={`/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_EXPIRED.id}`}
        >
          Jump to Key B
        </Link>
      );
    }

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_ACTIVE.id}`,
        ]}
      >
        <AppProviders client={client}>
          <NavShortcut />
          <Routes>
            <Route path="*" element={<AppRoutes />} />
          </Routes>
        </AppProviders>
      </MemoryRouter>,
    );

    // 1. Non-404 error state with Request ID and manual retry
    const errorAlert = await screen.findByTestId("api-error-alert");
    expect(errorAlert).toHaveTextContent(/temporary query failure/i);
    expect(errorAlert).toHaveTextContent("req-detail-400");
    await user.click(within(errorAlert).getByRole("button", { name: "Try again" }));
    await screen.findByRole("heading", { name: KEY_ACTIVE.name });

    // 2. Start revoke on Key A, navigate to Key B while DELETE is in flight, then resolve Key A
    await user.click(screen.getByRole("button", { name: "Revoke API key" }));
    const dialog = await screen.findByTestId("revoke-api-key-dialog");
    await user.click(
      within(dialog).getByRole("button", { name: "Confirm revoke" }),
    );
    await waitFor(() => expect(revokeStarted).toBe(true));

    await user.click(screen.getByRole("link", { name: "Jump to Key B" }));
    await screen.findByRole("heading", { name: KEY_EXPIRED.name });

    await act(async () => {
      resolveRevokeA(
        jsonResp(
          {
            ...KEY_ACTIVE,
            revoked_at: "2026-06-09T00:00:00Z",
            revoked_by_user_id: USER_ID,
          },
          200,
        ),
      );
      await Promise.resolve();
    });

    // Stale completion for Key A must not display a revoke banner on Key B or mutate Key B's status
    expect(
      screen.queryByTestId("api-key-detail-status-message"),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("heading", { name: KEY_EXPIRED.name })).toBeInTheDocument();
    expect(screen.getByTestId("api-key-detail-status")).toHaveTextContent(
      "expired",
    );
  });

  it("Phase 16F-3E Batch 1: gates API Keys list/detail reads fail-closed, handles HTTP 403/429 explicitly, and supports manual Refresh", async () => {
    const user = userEvent.setup();
    const unknownRoleOrg = {
      ...ORG_ACTIVE_OWNER,
      role: "unknown_role" as unknown as UserOrganization["role"],
    };

    // 1. Unavailable read capability issues ZERO API key requests on list and detail
    let apiKeyCalls = 0;
    const unknownFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([unknownRoleOrg], unknownRoleOrg.organization_id)),
        );
      }
      if (url.includes("/api-keys")) {
        apiKeyCalls += 1;
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const viewUnknownList = render(
      <MemoryRouter
        initialEntries={[`/orgs/${unknownRoleOrg.organization_id}/api-keys`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: unknownFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    expect(
      await screen.findByTestId("api-keys-forbidden-notice"),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Refresh" }),
    ).not.toBeInTheDocument();
    expect(apiKeyCalls).toBe(0);
    viewUnknownList.unmount();

    const viewUnknownDetail = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${unknownRoleOrg.organization_id}/api-keys/${KEY_ACTIVE.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: unknownFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    expect(
      await screen.findByTestId("api-key-detail-forbidden"),
    ).toBeInTheDocument();
    expect(apiKeyCalls).toBe(0);
    viewUnknownDetail.unmount();

    // 2. Backend HTTP 403 renders dedicated permission-denied notice (no Try again),
    //    while HTTP 429 renders RateLimitNotice
    const fetch403 = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(
            makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id),
          ),
        );
      }
      if (url.includes("/api-keys")) {
        return Promise.resolve(
          problemResp(
            {
              status: 403,
              code: "insufficient_scope",
              title: "Forbidden",
              detail: "api key read denied",
            },
            { "X-Request-Id": "req-key-403" },
          ),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const view403List = render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: fetch403 })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    const listForbidden = await screen.findByTestId("api-keys-forbidden-notice");
    expect(listForbidden).toHaveTextContent("req-key-403");
    expect(
      screen.queryByRole("button", { name: "Try again" }),
    ).not.toBeInTheDocument();
    view403List.unmount();

    const view403Detail = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_ACTIVE.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: fetch403 })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    const detailForbidden = await screen.findByTestId(
      "api-key-detail-forbidden",
    );
    expect(detailForbidden).toHaveTextContent("req-key-403");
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
      if (url.includes("/api-keys")) {
        return Promise.resolve(
          problemResp(
            {
              status: 429,
              code: "rate_limit_exceeded",
              title: "Too Many Requests",
              detail: "slow down",
            },
            { "Retry-After": "11", "X-Request-Id": "req-key-429" },
          ),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const view429 = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_ACTIVE.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: fetch429 })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );
    expect(await screen.findByTestId("rate-limit-notice")).toBeInTheDocument();
    expect(screen.getByText(/11 seconds/i)).toBeInTheDocument();
    expect(screen.getByText(/req-key-429/)).toBeInTheDocument();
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
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/api-keys?`,
        )
      ) {
        listFetches += 1;
        if (listFetches === 2) {
          return new Promise<Response>((resolve) => {
            resolveListRefresh = resolve;
          });
        }
        return Promise.resolve(jsonResp({ api_keys: [KEY_ACTIVE] }));
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/api-keys/${KEY_ACTIVE.id}`
      ) {
        detailFetches += 1;
        if (detailFetches === 2) {
          return new Promise<Response>((resolve) => {
            resolveDetailRefresh = resolve;
          });
        }
        return Promise.resolve(jsonResp(KEY_ACTIVE));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const viewRefresh = render(
      <MemoryRouter
        initialEntries={[`/orgs/${ORG_ACTIVE_OWNER.organization_id}/api-keys`]}
      >
        <AppProviders client={createApiClient({ fetchImpl: refreshFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("api-keys-table");
    expect(listFetches).toBe(1);

    await user.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Refreshing…" })).toBeDisabled();
    });
    expect(listFetches).toBe(2);

    await act(async () => {
      resolveListRefresh(jsonResp({ api_keys: [KEY_ACTIVE, KEY_EXPIRED] }));
    });
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Refresh" })).toBeEnabled();
      expect(screen.getByText(KEY_EXPIRED.name)).toBeInTheDocument();
    });

    // Navigate to detail and verify manual Refresh disables while fetching
    await user.click(screen.getByRole("link", { name: KEY_ACTIVE.name }));
    await screen.findByTestId("api-key-canonical-details");
    expect(detailFetches).toBe(1);

    await user.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Refreshing…" })).toBeDisabled();
    });
    expect(detailFetches).toBe(2);

    await act(async () => {
      resolveDetailRefresh(
        jsonResp({ ...KEY_ACTIVE, name: "Refreshed Production Key" }),
      );
    });
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Refresh" })).toBeEnabled();
      expect(
        screen.getByRole("heading", { name: "Refreshed Production Key" }),
      ).toBeInTheDocument();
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
          <ApiKeysListPage />
        </AppProviders>
      </MemoryRouter>,
    );
    await screen.findByTestId("api-keys-table");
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
