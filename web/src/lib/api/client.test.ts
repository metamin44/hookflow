import { describe, expect, it, vi } from "vitest";

import {
  ApiError,
  buildApiUrl,
  createApiClient,
  createIdempotencyKey,
  isApiError,
  validateIdempotencyKey,
  validateIfMatch,
  type components,
} from "./index.ts";

function jsonResponse(
  body: unknown,
  init: { readonly status?: number; readonly headers?: Record<string, string> } = {},
): Response {
  return new Response(JSON.stringify(body), {
    status: init.status ?? 200,
    headers: {
      "Content-Type": "application/json",
      ...init.headers,
    },
  });
}

describe("buildApiUrl", () => {
  it("constructs same-origin /v1 URLs cleanly without duplicating /v1", () => {
    expect(buildApiUrl("/v1", "/auth/me")).toBe("/v1/auth/me");
    expect(buildApiUrl("/v1", "auth/me")).toBe("/v1/auth/me");
    expect(buildApiUrl("/v1", "/v1/auth/me")).toBe("/v1/auth/me");
    expect(
      buildApiUrl("/v1", "/deliveries", {
        state: "failed",
        page_size: 25,
        cursor: undefined,
      }),
    ).toBe("/v1/deliveries?state=failed&page_size=25");
  });

  it("rejects absolute, protocol-relative, and control-character URLs", () => {
    expect(() => buildApiUrl("/v1", "https://evil.example/v1/auth/me")).toThrow();
    expect(() => buildApiUrl("/v1", "//evil.example/v1/auth/me")).toThrow();
    expect(() => buildApiUrl("/v1", "javascript:alert(1)")).toThrow();
    expect(() => buildApiUrl("/v1", "/auth/me\r\nX-Injected: 1")).toThrow();
    expect(() => buildApiUrl("https://evil.example/v1", "/auth/me")).toThrow();
  });

  it("rejects literal and percent-encoded dot segments while preserving valid dotted paths (L-01)", () => {
    expect(() => buildApiUrl("/v1", "/../health/live")).toThrow(/dot segments/i);
    expect(() => buildApiUrl("/v1", "/v1/../health/live")).toThrow(/dot segments/i);
    expect(() => buildApiUrl("/v1", "/./auth/me")).toThrow(/dot segments/i);
    expect(() => buildApiUrl("/v1", "/%2e/auth/me")).toThrow(/dot segments/i);
    expect(() => buildApiUrl("/v1", "/%2e%2e/health/live")).toThrow(/dot segments/i);
    expect(() => buildApiUrl("/v1", "/.%2E/health/live")).toThrow(/dot segments/i);
    expect(() => buildApiUrl("/v1", "/auth/%2f../health")).toThrow(/dot segments/i);
    expect(() => buildApiUrl("/v1/..", "/auth/me")).toThrow();

    expect(
      buildApiUrl("/v1", "/organizations/org.1/endpoints?cursor=abc", {
        page_size: 20,
      }),
    ).toBe("/v1/organizations/org.1/endpoints?cursor=abc&page_size=20");
  });
});

describe("header validators (L-04)", () => {
  it("rejects whitespace-only, ASCII/C1 control, and >200-byte idempotency keys", () => {
    expect(() => validateIdempotencyKey("")).toThrow();
    expect(() => validateIdempotencyKey("   ")).toThrow();
    expect(() => validateIdempotencyKey("\t")).toThrow();
    expect(() => validateIdempotencyKey("key\nnext")).toThrow();
    expect(() => validateIdempotencyKey("key\x7f")).toThrow();
    expect(() => validateIdempotencyKey("key\u0080")).toThrow();
    expect(() => validateIdempotencyKey("key\u0085")).toThrow();
    expect(() => validateIdempotencyKey("key\u009f")).toThrow();
    expect(() => validateIdempotencyKey("a".repeat(201))).toThrow(/200 bytes/i);
    expect(() => validateIdempotencyKey("é".repeat(101))).toThrow(/200 bytes/i);

    expect(validateIdempotencyKey("a".repeat(200))).toBe("a".repeat(200));
    expect(validateIdempotencyKey("é".repeat(100))).toBe("é".repeat(100));
    expect(() => validateIfMatch("   ")).toThrow();
    expect(() => validateIfMatch('"etag"\u0080')).toThrow();
  });
});

describe("ApiClient", () => {
  it("sends same-origin /v1 requests with credentials: 'include' and parses JSON", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
      jsonResponse(
        {
          session_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3d001",
          organizations: [],
        },
        {
          status: 200,
          headers: {
            "X-Request-Id": "req_12345",
          },
        },
      ),
    );

    const client = createApiClient({ fetchImpl: mockFetch });
    const res = await client.get<{
      readonly session_id: string;
      readonly organizations: readonly unknown[];
    }>("/auth/me");

    expect(mockFetch).toHaveBeenCalledTimes(1);
    const [url, init] = mockFetch.mock.calls[0] ?? [];
    expect(url).toBe("/v1/auth/me");
    expect(init?.method).toBe("GET");
    expect(init?.credentials).toBe("include");
    const reqHeaders = new Headers(init?.headers);
    expect(reqHeaders.get("Accept")).toBe(
      "application/json, application/problem+json",
    );
    expect(reqHeaders.has("Authorization")).toBe(false);
    expect(res.status).toBe(200);
    expect(res.data.session_id).toBe("0194f474-7f65-7b4d-a9a7-6f59e0d3d001");
    expect(res.headers.requestId).toBe("req_12345");
  });

  it("serializes JSON request bodies with Content-Type and preserves response headers", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
      jsonResponse(
        { id: "0194f474-7f65-7b4d-a9a7-6f59e0d3d002", state: "pending" },
        {
          status: 201,
          headers: {
            ETag: '"etag-abc123"',
            Location: "/v1/deliveries/0194f474-7f65-7b4d-a9a7-6f59e0d3d002",
            "X-Request-Id": "req_retry_1",
            "HookFlow-Idempotent-Replay": "true",
          },
        },
      ),
    );

    const client = createApiClient({ fetchImpl: mockFetch });
    const idempotencyKey = createIdempotencyKey();
    const res = await client.post<{ readonly id: string; readonly state: string }>(
      "/deliveries/0194f474-7f65-7b4d-a9a7-6f59e0d3d001/retry",
      {
        body: { reason: "manual" },
        idempotencyKey,
        ifMatch: '"etag-prev"',
      },
    );

    expect(mockFetch).toHaveBeenCalledTimes(1);
    const [url, init] = mockFetch.mock.calls[0] ?? [];
    expect(url).toBe(
      "/v1/deliveries/0194f474-7f65-7b4d-a9a7-6f59e0d3d001/retry",
    );
    expect(init?.credentials).toBe("include");
    expect(init?.body).toBe(JSON.stringify({ reason: "manual" }));

    const reqHeaders = new Headers(init?.headers);
    expect(reqHeaders.get("Content-Type")).toBe("application/json");
    expect(reqHeaders.get("Idempotency-Key")).toBe(idempotencyKey);
    expect(reqHeaders.get("If-Match")).toBe('"etag-prev"');

    expect(res.status).toBe(201);
    expect(res.headers).toEqual({
      etag: '"etag-abc123"',
      location: "/v1/deliveries/0194f474-7f65-7b4d-a9a7-6f59e0d3d002",
      requestId: "req_retry_1",
      idempotentReplay: true,
    });
  });

  it("handles HTTP 204 No Content safely without parsing JSON", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
      new Response(null, {
        status: 204,
        headers: { "X-Request-Id": "req_logout_1" },
      }),
    );

    const client = createApiClient({ fetchImpl: mockFetch });
    const res = await client.post<void>("/auth/logout");

    expect(res.status).toBe(204);
    expect(res.data).toBeUndefined();
    expect(res.headers.requestId).toBe("req_logout_1");
    expect(res.headers.idempotentReplay).toBe(false);
  });

  it("parses RFC 9457 ProblemDetails and preserves ETag, Retry-After, and X-Request-Id", async () => {
    const problemPayload: components["schemas"]["ProblemDetails"] = {
      type: "about:blank",
      title: "Precondition Failed",
      status: 412,
      detail: "the If-Match validator does not match the current representation",
      code: "precondition_failed",
    };
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
      new Response(JSON.stringify(problemPayload), {
        status: 412,
        statusText: "Precondition Failed",
        headers: {
          "Content-Type": "application/problem+json",
          ETag: '"etag-latest-99"',
          "X-Request-Id": "req_412_1",
        },
      }),
    );

    const client = createApiClient({ fetchImpl: mockFetch });
    let caught: unknown;
    try {
      await client.patch("/organizations/org-1/endpoints/ep-1", {
        body: { name: "Updated" },
        ifMatch: '"etag-stale"',
      });
    } catch (err: unknown) {
      caught = err;
    }

    expect(isApiError(caught)).toBe(true);
    if (isApiError(caught)) {
      expect(caught.kind).toBe("http");
      expect(caught.status).toBe(412);
      expect(caught.code).toBe("precondition_failed");
      expect(caught.isProblemDetails).toBe(true);
      expect(caught.headers.etag).toBe('"etag-latest-99"');
      expect(caught.headers.requestId).toBe("req_412_1");
    }
  });

  it("preserves field and Retry-After on 429 and 400 ProblemDetails", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            type: "about:blank",
            title: "Too Many Requests",
            status: 429,
            detail: "rate limit exceeded; retry after the indicated delay",
            code: "rate_limit_exceeded",
          }),
          {
            status: 429,
            headers: {
              "Content-Type": "application/problem+json",
              "Retry-After": "17",
              "X-Request-Id": "req_429_1",
            },
          },
        ),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            type: "about:blank",
            title: "Bad Request",
            status: 400,
            detail: "email is required",
            code: "invalid_email",
            field: "email",
          }),
          {
            status: 400,
            headers: { "Content-Type": "application/problem+json" },
          },
        ),
      );

    const client = createApiClient({ fetchImpl: mockFetch });

    await expect(client.post("/auth/login", { body: {} })).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ApiError &&
        err.status === 429 &&
        err.code === "rate_limit_exceeded" &&
        err.headers.retryAfter === "17" &&
        err.headers.retryAfterSeconds === 17,
    );

    await expect(client.post("/auth/login", { body: {} })).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ApiError &&
        err.status === 400 &&
        err.code === "invalid_email" &&
        err.field === "email",
    );
  });

  it("does not automatically retry failed mutations or silently generate an Idempotency-Key", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockRejectedValue(new TypeError("socket hang up"));

    const client = createApiClient({ fetchImpl: mockFetch });

    await expect(
      client.post("/deliveries/retry", { body: { delivery_ids: [] } }),
    ).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ApiError &&
        err.kind === "network" &&
        err.status === 0 &&
        err.code === "network_error" &&
        !err.detail.includes("socket hang up"),
    );

    expect(mockFetch).toHaveBeenCalledTimes(1);
    const [, init] = mockFetch.mock.calls[0] ?? [];
    expect(new Headers(init?.headers).has("Idempotency-Key")).toBe(false);
  });

  it("preserves a caller-provided Idempotency-Key unchanged across explicit retries", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockRejectedValueOnce(new TypeError("transient disconnect"))
      .mockResolvedValueOnce(jsonResponse({ status: "accepted" }, { status: 202 }));

    const client = createApiClient({ fetchImpl: mockFetch });
    const stableKey = createIdempotencyKey();

    await expect(
      client.post("/organizations/org-1/endpoints/ep-1/test", {
        idempotencyKey: stableKey,
      }),
    ).rejects.toBeInstanceOf(ApiError);

    const retryResult = await client.post<{ readonly status: string }>(
      "/organizations/org-1/endpoints/ep-1/test",
      { idempotencyKey: stableKey },
    );

    expect(retryResult.status).toBe(202);
    expect(mockFetch).toHaveBeenCalledTimes(2);
    const firstKey = new Headers(mockFetch.mock.calls[0]?.[1]?.headers).get(
      "Idempotency-Key",
    );
    const secondKey = new Headers(mockFetch.mock.calls[1]?.[1]?.headers).get(
      "Idempotency-Key",
    );
    expect(firstKey).toBe(stableKey);
    expect(secondKey).toBe(stableKey);
  });

  it("rejects Authorization, Proxy-Authorization, Cookie, and unvalidated raw conditional headers (L-02)", async () => {
    const mockFetch = vi.fn<typeof fetch>();
    const client = createApiClient({ fetchImpl: mockFetch });

    for (const forbidden of [
      { Authorization: "Bearer secret-token" },
      { "  aUtHoRiZaTiOn  ": "Bearer secret-token" },
      { Cookie: "__Host-hookflow_session=abc" },
      { "  cOoKiE ": "__Host-hookflow_session=abc" },
      { "Proxy-Authorization": "Basic secret" },
      { "  pRoXy-AuThOrIzAtIoN  ": "Basic secret" },
    ]) {
      await expect(
        client.get("/auth/me", { headers: forbidden }),
      ).rejects.toThrow(/forbidden/i);
    }

    await expect(
      client.post("/deliveries/retry", {
        headers: { "  iDeMpOtEnCy-KeY  ": "   " },
      }),
    ).rejects.toThrow(/Idempotency-Key/i);

    await expect(
      client.post("/deliveries/retry", {
        headers: { "idempotency-key": "bad\u0085key" },
      }),
    ).rejects.toThrow(/Idempotency-Key/i);

    await expect(
      client.patch("/organizations/org-1/endpoints/ep-1", {
        headers: { "  iF-mAtCh  ": "   " },
      }),
    ).rejects.toThrow(/If-Match/i);

    expect(mockFetch).not.toHaveBeenCalled();
  });

  it("does not expose untrusted detail from non-RFC-9457 JSON error responses (L-03)", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: "raw",
            detail: "internal information",
            code: "upstream_debug",
          }),
          {
            status: 500,
            statusText: "Internal Server Error",
            headers: {
              "Content-Type": "application/json",
              "X-Request-Id": "req_upstream_json",
            },
          },
        ),
      )
      .mockResolvedValueOnce(
        new Response("{broken-json", {
          status: 500,
          statusText: "Internal Server Error",
          headers: {
            "Content-Type": "application/problem+json",
            "X-Request-Id": "req_broken_problem",
          },
        }),
      );

    const client = createApiClient({ fetchImpl: mockFetch });

    await expect(client.get("/auth/me")).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ApiError &&
        err.kind === "http" &&
        err.status === 500 &&
        err.code === "http_error" &&
        err.isProblemDetails === false &&
        !err.detail.includes("internal information") &&
        err.headers.requestId === "req_upstream_json",
    );

    await expect(client.get("/auth/me")).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ApiError &&
        err.kind === "http" &&
        err.status === 500 &&
        err.code === "http_error" &&
        err.isProblemDetails === false &&
        err.headers.requestId === "req_broken_problem",
    );
  });

  it("preserves custom AbortController abort reasons without wrapping as network_error (I-01)", async () => {
    const controller = new AbortController();
    const customReason = new Error("user_cancelled");
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((_url, init) => {
      controller.abort(customReason);
      return Promise.reject(init?.signal?.reason ?? customReason);
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    await expect(
      client.get("/auth/me", { signal: controller.signal }),
    ).rejects.toBe(customReason);
  });

  it("handles malformed JSON and unexpected non-JSON responses safely without leaking raw bodies", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(
        new Response("{not-json", {
          status: 200,
          headers: {
            "Content-Type": "application/json",
            "X-Request-Id": "req_bad_json",
          },
        }),
      )
      .mockResolvedValueOnce(
        new Response("<html>internal stack trace secret</html>", {
          status: 502,
          statusText: "Bad Gateway",
          headers: {
            "Content-Type": "text/html",
            "X-Request-Id": "req_502_html",
          },
        }),
      )
      .mockResolvedValueOnce(
        new Response("plain text ok", {
          status: 200,
          headers: { "Content-Type": "text/plain" },
        }),
      );

    const client = createApiClient({ fetchImpl: mockFetch });

    await expect(client.get("/auth/me")).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ApiError &&
        err.kind === "invalid_response" &&
        err.code === "malformed_json" &&
        err.headers.requestId === "req_bad_json",
    );

    await expect(client.get("/auth/me")).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ApiError &&
        err.kind === "http" &&
        err.status === 502 &&
        err.code === "http_error" &&
        !err.detail.includes("stack trace") &&
        !err.detail.includes("secret") &&
        err.headers.requestId === "req_502_html",
    );

    await expect(client.get("/auth/me")).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof ApiError &&
        err.kind === "invalid_response" &&
        err.code === "unexpected_content_type",
    );
  });
});
