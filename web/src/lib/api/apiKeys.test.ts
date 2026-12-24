import { describe, expect, it, vi } from "vitest";

import { isApiError } from "./errors.ts";
import { createApiClient } from "./index.ts";
import {
  API_KEY_SCOPES,
  API_KEY_SCOPE_DEFINITIONS,
  DEFAULT_API_KEY_STATUS_FILTER,
  createApiKey,
  getApiKey,
  getApiKeyLifecycleState,
  isApiKeyRevocable,
  isSupportedApiKeyScope,
  listApiKeys,
  normalizeApiKeyPageSize,
  normalizeApiKeyStatusFilter,
  revokeApiKey,
  type ApiKey,
} from "./apiKeys.ts";

const ORG_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3a001";
const KEY_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f001";
const USER_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3d001";

const SAMPLE_KEY: ApiKey = {
  id: KEY_ID,
  organization_id: ORG_ID,
  name: "CI Deployer",
  key_prefix: "AbCdEfGh",
  hash_algorithm: "argon2id",
  scopes: ["endpoints:read", "endpoints:write"],
  last_used_at: null,
  expires_at: "2027-01-01T00:00:00Z",
  revoked_at: null,
  created_by_user_id: USER_ID,
  revoked_by_user_id: null,
  created_at: "2026-06-01T12:00:00Z",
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

describe("API Keys client module (Phase 16F-3B Batch 1)", () => {
  it("listApiKeys defaults status to all and encodes only supported query parameters", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockImplementation(() =>
        Promise.resolve(jsonResp({ api_keys: [SAMPLE_KEY], next_cursor: "c2" })),
      );
    const client = createApiClient({ fetchImpl: mockFetch });

    expect(DEFAULT_API_KEY_STATUS_FILTER).toBe("all");

    await listApiKeys(ORG_ID, {}, client);
    expect(mockFetch).toHaveBeenLastCalledWith(
      `/v1/organizations/${ORG_ID}/api-keys?status=all`,
      expect.objectContaining({ method: "GET", credentials: "include" }),
    );

    await listApiKeys(
      ORG_ID,
      { status: "active", cursor: "cur_1", pageSize: 50 },
      client,
    );
    expect(mockFetch).toHaveBeenLastCalledWith(
      `/v1/organizations/${ORG_ID}/api-keys?status=active&cursor=cur_1&page_size=50`,
      expect.objectContaining({ method: "GET" }),
    );

    await listApiKeys(
      ORG_ID,
      { status: "revoked", cursor: "", pageSize: 101 },
      client,
    );
    expect(mockFetch).toHaveBeenLastCalledWith(
      `/v1/organizations/${ORG_ID}/api-keys?status=revoked`,
      expect.objectContaining({ method: "GET" }),
    );
  });

  it("normalizeApiKeyPageSize and normalizeApiKeyStatusFilter enforce backend bounds consistently", () => {
    expect(normalizeApiKeyPageSize(undefined)).toBeUndefined();
    expect(normalizeApiKeyPageSize(0)).toBeUndefined();
    expect(normalizeApiKeyPageSize(-10)).toBeUndefined();
    expect(normalizeApiKeyPageSize(101)).toBeUndefined();
    expect(normalizeApiKeyPageSize(12.5)).toBeUndefined();
    expect(normalizeApiKeyPageSize(Number.NaN)).toBeUndefined();
    expect(normalizeApiKeyPageSize(Number.POSITIVE_INFINITY)).toBeUndefined();

    expect(normalizeApiKeyPageSize(1)).toBe(1);
    expect(normalizeApiKeyPageSize(50)).toBe(50);
    expect(normalizeApiKeyPageSize(100)).toBe(100);

    expect(normalizeApiKeyStatusFilter(undefined)).toBe("all");
    expect(normalizeApiKeyStatusFilter("all")).toBe("all");
    expect(normalizeApiKeyStatusFilter("active")).toBe("active");
    expect(normalizeApiKeyStatusFilter("revoked")).toBe("revoked");
    expect(
      normalizeApiKeyStatusFilter("invalid" as unknown as "all"),
    ).toBe("all");
  });

  it("getApiKey requests metadata endpoint without ETag requirements", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
      jsonResp(SAMPLE_KEY, 200, { "X-Request-Id": "req-key-get" }),
    );
    const client = createApiClient({ fetchImpl: mockFetch });

    const res = await getApiKey(ORG_ID, KEY_ID, client);
    expect(mockFetch).toHaveBeenCalledWith(
      `/v1/organizations/${ORG_ID}/api-keys/${KEY_ID}`,
      expect.objectContaining({ method: "GET", credentials: "include" }),
    );
    expect(res.data).toEqual(SAMPLE_KEY);
    expect(res.headers.requestId).toBe("req-key-get");
  });

  it("createApiKey posts name, scopes, and optional expires_at without Idempotency-Key or If-Match", async () => {
    const syntheticToken = "synthetic_api_key_fixture_".padEnd(43, "a");
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
      jsonResp(
        { ...SAMPLE_KEY, api_key: syntheticToken },
        201,
        {
          Location: `/v1/organizations/${ORG_ID}/api-keys/${KEY_ID}`,
          "X-Request-Id": "req-key-create",
        },
      ),
    );
    const client = createApiClient({ fetchImpl: mockFetch });

    const res = await createApiKey(
      ORG_ID,
      {
        name: "CI Deployer",
        scopes: ["endpoints:write"],
        expires_at: "2027-01-01T00:00:00Z",
      },
      client,
    );

    expect(res.status).toBe(201);
    expect(res.headers.location).toBe(
      `/v1/organizations/${ORG_ID}/api-keys/${KEY_ID}`,
    );
    expect(res.data.id).toBe(KEY_ID);
    expect(res.data.api_key === syntheticToken).toBe(true);

    const [calledUrl, init] = mockFetch.mock.calls[0] ?? [];
    expect(calledUrl).toBe(`/v1/organizations/${ORG_ID}/api-keys`);
    expect(init?.method).toBe("POST");
    const headers = init?.headers as Headers;
    expect(headers.get("Idempotency-Key")).toBeNull();
    expect(headers.get("If-Match")).toBeNull();
    expect(JSON.parse(String(init?.body))).toEqual({
      name: "CI Deployer",
      scopes: ["endpoints:write"],
      expires_at: "2027-01-01T00:00:00Z",
    });
  });

  it("revokeApiKey sends DELETE with no body or If-Match and returns HTTP 200 metadata", async () => {
    const revokedKey: ApiKey = {
      ...SAMPLE_KEY,
      revoked_at: "2026-06-02T10:00:00Z",
      revoked_by_user_id: USER_ID,
    };
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValue(jsonResp(revokedKey, 200));
    const client = createApiClient({ fetchImpl: mockFetch });

    const res = await revokeApiKey(ORG_ID, KEY_ID, client);
    expect(res.status).toBe(200);
    expect(res.data).toEqual(revokedKey);

    const [calledUrl, init] = mockFetch.mock.calls[0] ?? [];
    expect(calledUrl).toBe(`/v1/organizations/${ORG_ID}/api-keys/${KEY_ID}`);
    expect(init?.method).toBe("DELETE");
    expect(init?.body).toBeUndefined();
    const headers = init?.headers as Headers;
    expect(headers.get("If-Match")).toBeNull();
  });

  it("defines exactly the 12 backend-supported scopes and rejects unsupported values", () => {
    expect(API_KEY_SCOPES).toEqual([
      "events:write",
      "endpoints:read",
      "endpoints:write",
      "endpoints:secrets:rotate",
      "billing:read",
      "billing:write",
      "deliveries:read",
      "deliveries:retry",
      "operations:read",
      "audit:read",
      "api_keys:read",
      "api_keys:write",
    ]);
    expect(API_KEY_SCOPE_DEFINITIONS).toHaveLength(12);
    expect(API_KEY_SCOPE_DEFINITIONS.map((d) => d.scope)).toEqual([
      ...API_KEY_SCOPES,
    ]);

    const byScope = new Map(
      API_KEY_SCOPE_DEFINITIONS.map((def) => [def.scope, def]),
    );
    expect(byScope.get("endpoints:write")?.implies).toEqual(["endpoints:read"]);
    expect(byScope.get("billing:write")?.implies).toEqual(["billing:read"]);
    expect(byScope.get("api_keys:write")?.implies).toEqual(["api_keys:read"]);

    for (const scope of API_KEY_SCOPES) {
      expect(isSupportedApiKeyScope(scope)).toBe(true);
    }
    expect(isSupportedApiKeyScope("*")).toBe(false);
    expect(isSupportedApiKeyScope("")).toBe(false);
    expect(isSupportedApiKeyScope("events:read")).toBe(false);
    expect(isSupportedApiKeyScope("admin:all")).toBe(false);
  });

  it("classifies active, expired-but-unrevoked, and revoked keys deterministically from an explicit reference time", () => {
    const refTime = new Date("2026-06-15T12:00:00Z");
    const refMs = refTime.getTime();

    // Active without expiry
    const activeNoExpiry: Pick<ApiKey, "revoked_at" | "expires_at"> = {
      revoked_at: null,
      expires_at: null,
    };
    expect(getApiKeyLifecycleState(activeNoExpiry, refTime)).toBe("active");
    expect(isApiKeyRevocable(activeNoExpiry)).toBe(true);

    // Active with future expiry
    const activeFutureExpiry: Pick<ApiKey, "revoked_at" | "expires_at"> = {
      revoked_at: null,
      expires_at: "2026-06-15T12:00:01Z",
    };
    expect(getApiKeyLifecycleState(activeFutureExpiry, refTime)).toBe("active");
    expect(isApiKeyRevocable(activeFutureExpiry)).toBe(true);

    // Expired at exact boundary (expires_at === referenceTime) and in the past — still revocable!
    const expiredExact: Pick<ApiKey, "revoked_at" | "expires_at"> = {
      revoked_at: null,
      expires_at: "2026-06-15T12:00:00Z",
    };
    expect(getApiKeyLifecycleState(expiredExact, refMs)).toBe("expired");
    expect(isApiKeyRevocable(expiredExact)).toBe(true);

    const expiredPast: Pick<ApiKey, "revoked_at" | "expires_at"> = {
      revoked_at: null,
      expires_at: "2026-06-01T00:00:00Z",
    };
    expect(getApiKeyLifecycleState(expiredPast, refTime)).toBe("expired");
    expect(isApiKeyRevocable(expiredPast)).toBe(true);

    // Revoked takes precedence over both unexpired and expired timestamps
    const revokedUnexpired: Pick<ApiKey, "revoked_at" | "expires_at"> = {
      revoked_at: "2026-06-10T00:00:00Z",
      expires_at: "2027-01-01T00:00:00Z",
    };
    expect(getApiKeyLifecycleState(revokedUnexpired, refTime)).toBe("revoked");
    expect(isApiKeyRevocable(revokedUnexpired)).toBe(false);

    const revokedAndExpired: Pick<ApiKey, "revoked_at" | "expires_at"> = {
      revoked_at: "2026-06-10T00:00:00Z",
      expires_at: "2026-06-01T00:00:00Z",
    };
    expect(getApiKeyLifecycleState(revokedAndExpired, refTime)).toBe("revoked");
    expect(isApiKeyRevocable(revokedAndExpired)).toBe(false);

    // Defensive runtime handling (F16F3B1R-02): absent/undefined or empty
    // revoked_at must NOT be treated as revoked; malformed expires_at must not
    // misclassify an active key as expired.
    const undefinedFields = {
      revoked_at: undefined,
      expires_at: undefined,
    } as unknown as Pick<ApiKey, "revoked_at" | "expires_at">;
    expect(getApiKeyLifecycleState(undefinedFields, refTime)).toBe("active");
    expect(isApiKeyRevocable(undefinedFields)).toBe(true);

    const emptyStrings: Pick<ApiKey, "revoked_at" | "expires_at"> = {
      revoked_at: "",
      expires_at: "",
    };
    expect(getApiKeyLifecycleState(emptyStrings, refTime)).toBe("active");
    expect(isApiKeyRevocable(emptyStrings)).toBe(true);

    const malformedExpiry: Pick<ApiKey, "revoked_at" | "expires_at"> = {
      revoked_at: null,
      expires_at: "not-a-valid-timestamp",
    };
    expect(getApiKeyLifecycleState(malformedExpiry, refTime)).toBe("active");
    expect(isApiKeyRevocable(malformedExpiry)).toBe(true);
  });

  it("propagates 400, 403, 409, and 429 RFC 9457 ApiErrors with code, field, requestId, and Retry-After", async () => {
    const cases = [
      {
        status: 400,
        code: "invalid_expires_at",
        title: "Bad Request",
        detail: "expires_at must be a future RFC 3339 timestamp",
        field: "expires_at",
        requestId: "req-400",
        extraHeaders: {} as Record<string, string>,
      },
      {
        status: 403,
        code: "organization_suspended",
        title: "Forbidden",
        detail: "suspended organizations cannot create api keys",
        field: undefined,
        requestId: "req-403",
        extraHeaders: {} as Record<string, string>,
      },
      {
        status: 409,
        code: "active_api_key_cap",
        title: "Conflict",
        detail: "the organization has reached its active api key limit",
        field: undefined,
        requestId: "req-409",
        extraHeaders: {} as Record<string, string>,
      },
      {
        status: 429,
        code: "rate_limited",
        title: "Too Many Requests",
        detail: "too many requests",
        field: undefined,
        requestId: "req-429",
        extraHeaders: { "Retry-After": "15" } as Record<string, string>,
      },
    ] as const;

    for (const c of cases) {
      const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
        problemResp(
          {
            status: c.status,
            code: c.code,
            title: c.title,
            detail: c.detail,
            ...(c.field !== undefined ? { field: c.field } : {}),
          },
          { "X-Request-Id": c.requestId, ...c.extraHeaders },
        ),
      );
      const client = createApiClient({ fetchImpl: mockFetch });

      let caught: unknown;
      try {
        await createApiKey(
          ORG_ID,
          { name: "Test", scopes: ["events:write"] },
          client,
        );
      } catch (err) {
        caught = err;
      }

      expect(isApiError(caught)).toBe(true);
      if (isApiError(caught)) {
        expect(caught.status).toBe(c.status);
        expect(caught.code).toBe(c.code);
        expect(caught.field).toBe(c.field);
        expect(caught.headers.requestId).toBe(c.requestId);
        if (c.status === 429) {
          expect(caught.headers.retryAfterSeconds).toBe(15);
        }
      }
    }
  });
});
