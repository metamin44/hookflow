import { describe, expect, it, vi } from "vitest";

import {
  buildCreateEndpointPayload,
  buildPatchEndpointPayload,
  validateEndpointFormValues,
} from "../../features/endpoints/EndpointForm.tsx";
import { ApiError, createApiClient } from "./index.ts";
import {
  assertStrongIfMatch,
  createEndpoint,
  createEndpointSubscription,
  deactivateEndpointSubscription,
  deleteEndpoint,
  EndpointSubscriptionValidationError,
  getEndpoint,
  isStrongETag,
  listEndpoints,
  listEndpointSubscriptions,
  patchEndpoint,
  rotateEndpointSecret,
  testEndpoint,
  type Endpoint,
  type EndpointSubscription,
  type EndpointTestResponse,
} from "./endpoints.ts";

const ORG_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3a001";
const ENDPOINT_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e001";
const SUBSCRIPTION_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f001";

const SAMPLE_SUBSCRIPTION: EndpointSubscription = {
  id: SUBSCRIPTION_ID,
  endpoint_id: ENDPOINT_ID,
  event_type: "order.created",
  is_active: true,
};

const SAMPLE_ENDPOINT: Endpoint = {
  id: ENDPOINT_ID,
  name: "Orders Webhook",
  description: "Primary orders receiver",
  url: "https://hooks.example.com/orders",
  status: "active",
  signing_scheme: "hmac_sha256",
  http_headers: { "x-env": "prod" },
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
      ...extraHeaders,
    },
  });
}

describe("Endpoints API module (Phase 16F-3A-2)", () => {
  it("listEndpoints sends only supported cursor and page_size query parameters", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockImplementation(() =>
        Promise.resolve(jsonResp({ endpoints: [], next_cursor: "cur_2" })),
      );
    const client = createApiClient({ fetchImpl: mockFetch });

    await listEndpoints(ORG_ID, { cursor: "cur_1", pageSize: 25 }, client);
    expect(mockFetch).toHaveBeenLastCalledWith(
      `/v1/organizations/${ORG_ID}/endpoints?cursor=cur_1&page_size=25`,
      expect.objectContaining({ method: "GET", credentials: "include" }),
    );

    // Empty cursor and out-of-range page sizes are omitted
    await listEndpoints(ORG_ID, { cursor: "", pageSize: 101 }, client);
    expect(mockFetch).toHaveBeenLastCalledWith(
      `/v1/organizations/${ORG_ID}/endpoints`,
      expect.objectContaining({ method: "GET" }),
    );
  });

  it("getEndpoint preserves strong ETag and X-Request-Id response headers", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
      jsonResp(SAMPLE_ENDPOINT, 200, {
        ETag: '"hf1-abc123"',
        "X-Request-Id": "req-get-1",
      }),
    );
    const client = createApiClient({ fetchImpl: mockFetch });

    const res = await getEndpoint(ORG_ID, ENDPOINT_ID, client);
    expect(res.data).toEqual(SAMPLE_ENDPOINT);
    expect(res.headers.etag).toBe('"hf1-abc123"');
    expect(res.headers.requestId).toBe("req-get-1");
  });

  it("createEndpoint posts payload and preserves ETag and Location headers", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
      jsonResp(
        {
          ...SAMPLE_ENDPOINT,
          secret: "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
        },
        201,
        {
          ETag: '"hf1-created"',
          Location: `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}`,
        },
      ),
    );
    const client = createApiClient({ fetchImpl: mockFetch });

    const res = await createEndpoint(
      ORG_ID,
      {
        name: SAMPLE_ENDPOINT.name,
        url: SAMPLE_ENDPOINT.url,
        description: SAMPLE_ENDPOINT.description,
        http_headers: SAMPLE_ENDPOINT.http_headers,
      },
      client,
    );

    expect(res.status).toBe(201);
    expect(res.headers.etag).toBe('"hf1-created"');
    expect(res.headers.location).toBe(
      `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}`,
    );
  });

  it("patchEndpoint requires a concrete strong ETag, rejects wildcards/weak tags/empty patches, and preserves null description and empty headers", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValue(
      jsonResp(
        { ...SAMPLE_ENDPOINT, description: null, http_headers: {} },
        200,
        { ETag: '"hf1-updated"' },
      ),
    );
    const client = createApiClient({ fetchImpl: mockFetch });

    // Reject wildcard, weak tag, unquoted tag, empty string
    expect(() => assertStrongIfMatch("*")).toThrow(/strong ETag/i);
    expect(() => assertStrongIfMatch('W/"hf1-abc"')).toThrow(/strong ETag/i);
    expect(() => assertStrongIfMatch("hf1-abc")).toThrow(/strong ETag/i);
    expect(() => assertStrongIfMatch(undefined)).toThrow(/strong ETag/i);
    expect(isStrongETag('"hf1-abc123"')).toBe(true);
    expect(isStrongETag("*")).toBe(false);
    expect(isStrongETag('W/"hf1-abc123"')).toBe(false);

    await expect(
      patchEndpoint(ORG_ID, ENDPOINT_ID, { name: "New" }, "*", client),
    ).rejects.toThrow(/strong ETag/i);
    await expect(
      patchEndpoint(ORG_ID, ENDPOINT_ID, {}, '"hf1-abc123"', client),
    ).rejects.toThrow(/at least one writable field/i);
    expect(mockFetch).not.toHaveBeenCalled();

    // Preserves explicit description: null and http_headers: {}
    const res = await patchEndpoint(
      ORG_ID,
      ENDPOINT_ID,
      { description: null, http_headers: {} },
      '"hf1-abc123"',
      client,
    );
    expect(res.headers.etag).toBe('"hf1-updated"');

    const callInit = mockFetch.mock.calls[0]?.[1];
    const sentHeaders = callInit?.headers as Headers;
    expect(sentHeaders.get("If-Match")).toBe('"hf1-abc123"');
    expect(JSON.parse(String(callInit?.body))).toEqual({
      description: null,
      http_headers: {},
    });
  });

  it("deleteEndpoint sends DELETE without an If-Match header", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValue(new Response(null, { status: 204 }));
    const client = createApiClient({ fetchImpl: mockFetch });

    const res = await deleteEndpoint(ORG_ID, ENDPOINT_ID, client);
    expect(res.status).toBe(204);

    const [calledUrl, callInit] = mockFetch.mock.calls[0] ?? [];
    expect(calledUrl).toBe(
      `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}`,
    );
    expect(callInit?.method).toBe("DELETE");
    const sentHeaders = callInit?.headers as Headers;
    expect(sentHeaders.get("If-Match")).toBeNull();
  });

  it("EndpointForm helpers compute minimal diffs, never include url/http_headers in suspended mode, and validate constraints", () => {
    // Unchanged values produce null (no empty PATCH)
    expect(
      buildPatchEndpointPayload(
        SAMPLE_ENDPOINT,
        {
          name: SAMPLE_ENDPOINT.name,
          description: SAMPLE_ENDPOINT.description ?? "",
          url: SAMPLE_ENDPOINT.url,
          headers: [{ id: 1, name: "X-Env", value: "prod" }],
        },
        { canEditDeliveryConfig: true },
      ),
    ).toBeNull();

    // Suspended mode omits url and http_headers even if values differ
    expect(
      buildPatchEndpointPayload(
        SAMPLE_ENDPOINT,
        {
          name: "Renamed Endpoint",
          description: "",
          url: "https://changed.example.com/hook",
          headers: [],
        },
        { canEditDeliveryConfig: false },
      ),
    ).toEqual({
      name: "Renamed Endpoint",
      description: null,
    });

    // Active mode includes clearing headers as {}
    expect(
      buildPatchEndpointPayload(
        SAMPLE_ENDPOINT,
        {
          name: SAMPLE_ENDPOINT.name,
          description: SAMPLE_ENDPOINT.description ?? "",
          url: SAMPLE_ENDPOINT.url,
          headers: [],
        },
        { canEditDeliveryConfig: true },
      ),
    ).toEqual({
      http_headers: {},
    });

    // Create payload canonicalizes header names to lowercase
    expect(
      buildCreateEndpointPayload({
        name: "Billing",
        description: "",
        url: "https://hooks.example.com/billing",
        headers: [{ id: 1, name: "X-Tenant-Env", value: "staging" }],
      }),
    ).toEqual({
      name: "Billing",
      url: "https://hooks.example.com/billing",
      http_headers: { "x-tenant-env": "staging" },
    });

    // Validation catches non-HTTPS URL, non-X- headers, and case-insensitive duplicates
    const errs = validateEndpointFormValues(
      {
        name: "",
        description: "ok",
        url: "http://hooks.example.com/insecure",
        headers: [
          { id: 1, name: "X-Env", value: "a" },
          { id: 2, name: "x-env", value: "b" },
        ],
      },
      { validateDeliveryConfig: true },
    );
    expect(errs.name).toBeDefined();
    expect(errs.url).toMatch(/https/i);
    expect(errs.http_headers).toMatch(/duplicate/i);
  });

  it("isStrongETag and assertStrongIfMatch agree strictly across valid visible ASCII, control chars, whitespace, weak, wildcard, and malformed ETags (F16F3A2-04)", () => {
    const validCases = [
      '"hf1-abc123"',
      '"hf1-A_Z-09~!#$%&\'()*+,-./:;<=>?@[\\]^`{|}"',
      '  "hf1-trimmed"  ',
    ];

    for (const candidate of validCases) {
      expect(isStrongETag(candidate), `expected valid: ${JSON.stringify(candidate)}`).toBe(true);
      expect(() => assertStrongIfMatch(candidate)).not.toThrow();
    }

    const invalidCases: Array<string | undefined> = [
      undefined,
      "",
      "   ",
      '""',
      "*",
      'W/"hf1-abc"',
      "hf1-abc",
      '"hf1 abc"',
      '"hf1\tabc"',
      '"hf1\rabc"',
      '"hf1\nabc"',
      '"hf1\r\nabc"',
      '\r\n"hf1-abc"',
      '"hf1-abc"\n',
      '"hf1\x00abc"',
      '"hf1\x07abc"',
      '"hf1\x1fabc"',
      '"hf1\x7fabc"',
      '"hf1\x85abc"',
      '"hf1-é"',
      '"a", "b"',
      '"unclosed',
    ];

    for (const candidate of invalidCases) {
      expect(
        isStrongETag(candidate),
        `expected invalid: ${JSON.stringify(candidate)}`,
      ).toBe(false);
      expect(
        () => assertStrongIfMatch(candidate),
        `expected throw: ${JSON.stringify(candidate)}`,
      ).toThrow();
    }
  });
});

describe("Endpoint Subscriptions API wrappers (Phase 16F-4 Batch 1)", () => {
  it("listEndpointSubscriptions sends exact path and only supported cursor/page_size query parameters", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockImplementation(() =>
      Promise.resolve(
        jsonResp({
          subscriptions: [
            SAMPLE_SUBSCRIPTION,
            {
              ...SAMPLE_SUBSCRIPTION,
              id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f002",
              event_type: "order.refunded",
              is_active: false,
            },
          ],
          next_cursor: "sub_cur_2",
        }),
      ),
    );
    const client = createApiClient({ fetchImpl: mockFetch });

    const res = await listEndpointSubscriptions(
      ORG_ID,
      ENDPOINT_ID,
      { cursor: "sub_cur_1", pageSize: 25 },
      client,
    );
    expect(res.status).toBe(200);
    expect(res.data.subscriptions).toHaveLength(2);
    expect(res.data.next_cursor).toBe("sub_cur_2");
    expect(mockFetch).toHaveBeenLastCalledWith(
      `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}/subscriptions?cursor=sub_cur_1&page_size=25`,
      expect.objectContaining({ method: "GET", credentials: "include" }),
    );

    // Empty cursor and undefined pageSize are omitted
    await listEndpointSubscriptions(ORG_ID, ENDPOINT_ID, { cursor: "" }, client);
    expect(mockFetch).toHaveBeenLastCalledWith(
      `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}/subscriptions`,
      expect.objectContaining({ method: "GET" }),
    );
  });

  it("listEndpointSubscriptions fails closed on invalid UUIDs, page_size, cursor, and malformed responses", async () => {
    const mockFetch = vi.fn<typeof fetch>();
    const client = createApiClient({ fetchImpl: mockFetch });

    await expect(
      listEndpointSubscriptions("not-a-uuid", ENDPOINT_ID, {}, client),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    await expect(
      listEndpointSubscriptions(ORG_ID, ENDPOINT_ID.toUpperCase(), {}, client),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    await expect(
      listEndpointSubscriptions(ORG_ID, ENDPOINT_ID, { pageSize: 0 }, client),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    await expect(
      listEndpointSubscriptions(ORG_ID, ENDPOINT_ID, { pageSize: 101 }, client),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    await expect(
      listEndpointSubscriptions(ORG_ID, ENDPOINT_ID, { pageSize: 1.5 }, client),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    await expect(
      listEndpointSubscriptions(
        ORG_ID,
        ENDPOINT_ID,
        { cursor: "a".repeat(2049) },
        client,
      ),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    await expect(
      listEndpointSubscriptions(
        ORG_ID,
        ENDPOINT_ID,
        { cursor: "bad\ncursor" },
        client,
      ),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    expect(mockFetch).not.toHaveBeenCalled();

    // Malformed server payload raises ApiError(invalid_response)
    mockFetch.mockResolvedValueOnce(jsonResp({ subscriptions: "bad" }, 200));
    await expect(
      listEndpointSubscriptions(ORG_ID, ENDPOINT_ID, {}, client),
    ).rejects.toMatchObject({
      kind: "invalid_response",
      code: "invalid_response",
    });
  });

  it("createEndpointSubscription distinguishes 201 Created (+Location) and 200 OK reactivation, and propagates 409 subscription_exists", async () => {
    const mockFetch = vi.fn<typeof fetch>();
    const client = createApiClient({ fetchImpl: mockFetch });

    // 201 Created
    mockFetch.mockResolvedValueOnce(
      jsonResp(SAMPLE_SUBSCRIPTION, 201, {
        Location: `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}/subscriptions/${SUBSCRIPTION_ID}`,
      }),
    );
    const created = await createEndpointSubscription(
      ORG_ID,
      ENDPOINT_ID,
      { event_type: "order.created" },
      client,
    );
    expect(created.status).toBe(201);
    expect(created.data).toEqual(SAMPLE_SUBSCRIPTION);
    expect(created.headers.location).toBe(
      `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}/subscriptions/${SUBSCRIPTION_ID}`,
    );
    const [calledUrl, callInit] = mockFetch.mock.calls[0] ?? [];
    expect(calledUrl).toBe(
      `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}/subscriptions`,
    );
    expect(callInit?.method).toBe("POST");
    expect(JSON.parse(String(callInit?.body))).toEqual({
      event_type: "order.created",
    });

    // 200 OK Reactivated
    mockFetch.mockResolvedValueOnce(jsonResp(SAMPLE_SUBSCRIPTION, 200));
    const reactivated = await createEndpointSubscription(
      ORG_ID,
      ENDPOINT_ID,
      { event_type: "order.created" },
      client,
    );
    expect(reactivated.status).toBe(200);
    expect(reactivated.headers.location).toBeUndefined();
    expect(reactivated.data).toEqual(SAMPLE_SUBSCRIPTION);

    // 409 subscription_exists
    mockFetch.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          type: "about:blank",
          status: 409,
          code: "subscription_exists",
          title: "Conflict",
          detail: "the endpoint already subscribes to this event type",
        }),
        {
          status: 409,
          headers: {
            "Content-Type": "application/problem+json",
            "X-Request-Id": "req-sub-409",
          },
        },
      ),
    );
    await expect(
      createEndpointSubscription(
        ORG_ID,
        ENDPOINT_ID,
        { event_type: "order.created" },
        client,
      ),
    ).rejects.toSatisfy((error: unknown) => {
      return (
        error instanceof ApiError &&
        error.status === 409 &&
        error.code === "subscription_exists" &&
        error.headers.requestId === "req-sub-409"
      );
    });
  });

  it("createEndpointSubscription rejects invalid event types and UUIDs before fetch", async () => {
    const mockFetch = vi.fn<typeof fetch>();
    const client = createApiClient({ fetchImpl: mockFetch });

    const invalidEventTypes = [
      "",
      "   ",
      "Order.Created",
      "order.*",
      "order.created ",
      " order.created",
      "order/created",
      "a".repeat(161),
    ];
    for (const eventType of invalidEventTypes) {
      await expect(
        createEndpointSubscription(
          ORG_ID,
          ENDPOINT_ID,
          { event_type: eventType },
          client,
        ),
        `expected invalid event_type: ${JSON.stringify(eventType)}`,
      ).rejects.toThrow(EndpointSubscriptionValidationError);
    }
    await expect(
      createEndpointSubscription(
        "bad-org",
        ENDPOINT_ID,
        { event_type: "order.created" },
        client,
      ),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    expect(mockFetch).not.toHaveBeenCalled();

    // Valid boundary length 160 succeeds
    const maxEventType = "a".repeat(160);
    mockFetch.mockResolvedValueOnce(
      jsonResp({ ...SAMPLE_SUBSCRIPTION, event_type: maxEventType }, 201),
    );
    const res = await createEndpointSubscription(
      ORG_ID,
      ENDPOINT_ID,
      { event_type: maxEventType },
      client,
    );
    expect(res.data.event_type).toBe(maxEventType);
  });

  it("deactivateEndpointSubscription sends DELETE without body or If-Match and validates is_active: false", async () => {
    const mockFetch = vi.fn<typeof fetch>();
    const client = createApiClient({ fetchImpl: mockFetch });

    await expect(
      deactivateEndpointSubscription(ORG_ID, ENDPOINT_ID, "bad-sub", client),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    expect(mockFetch).not.toHaveBeenCalled();

    const inactiveSub: EndpointSubscription = {
      ...SAMPLE_SUBSCRIPTION,
      is_active: false,
    };
    mockFetch.mockResolvedValueOnce(jsonResp(inactiveSub, 200));

    const res = await deactivateEndpointSubscription(
      ORG_ID,
      ENDPOINT_ID,
      SUBSCRIPTION_ID,
      client,
    );
    expect(res.status).toBe(200);
    expect(res.data).toEqual(inactiveSub);

    const [calledUrl, callInit] = mockFetch.mock.calls[0] ?? [];
    expect(calledUrl).toBe(
      `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}/subscriptions/${SUBSCRIPTION_ID}`,
    );
    expect(callInit?.method).toBe("DELETE");
    expect(callInit?.body).toBeUndefined();
    const sentHeaders = callInit?.headers as Headers;
    expect(sentHeaders.get("If-Match")).toBeNull();

    // Rejects invalid response where is_active is still true
    mockFetch.mockResolvedValueOnce(jsonResp(SAMPLE_SUBSCRIPTION, 200));
    await expect(
      deactivateEndpointSubscription(
        ORG_ID,
        ENDPOINT_ID,
        SUBSCRIPTION_ID,
        client,
      ),
    ).rejects.toMatchObject({
      kind: "invalid_response",
      code: "invalid_response",
    });
  });
});

const SAMPLE_TEST_RESPONSE: EndpointTestResponse = {
  event_id: "0194f474-7f65-7b4d-a9a7-6f59e0d31001",
  delivery_id: "0194f474-7f65-7b4d-a9a7-6f59e0d32001",
  endpoint_id: ENDPOINT_ID,
  event_type: "hookflow.endpoint.test",
  status: "accepted",
  created_at: "2026-12-18T12:00:00Z",
};

describe("Endpoint Test Ping & Secret Rotation API wrappers (Phase 16F-4 Batch 2)", () => {
  it("testEndpoint sends POST with Idempotency-Key, no body/If-Match, handles 202 + replay, and validates inputs/responses", async () => {
    const mockFetch = vi.fn<typeof fetch>();
    const client = createApiClient({ fetchImpl: mockFetch });

    // Rejects invalid UUIDs and invalid Idempotency-Key before fetch
    await expect(
      testEndpoint("bad-org", ENDPOINT_ID, "idem-1", client),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    await expect(
      testEndpoint(ORG_ID, "bad-ep", "idem-1", client),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    await expect(
      testEndpoint(ORG_ID, ENDPOINT_ID, "", client),
    ).rejects.toThrow(/Idempotency-Key/i);
    await expect(
      testEndpoint(ORG_ID, ENDPOINT_ID, "   ", client),
    ).rejects.toThrow(/Idempotency-Key/i);
    await expect(
      testEndpoint(ORG_ID, ENDPOINT_ID, "bad\nkey", client),
    ).rejects.toThrow(/Idempotency-Key/i);
    await expect(
      testEndpoint(ORG_ID, ENDPOINT_ID, "k".repeat(201), client),
    ).rejects.toThrow(/Idempotency-Key/i);
    expect(mockFetch).not.toHaveBeenCalled();

    // 202 Accepted (fresh)
    mockFetch.mockResolvedValueOnce(
      jsonResp(SAMPLE_TEST_RESPONSE, 202, {
        Location: `/v1/deliveries/${SAMPLE_TEST_RESPONSE.delivery_id}`,
        "X-Request-Id": "req-test-1",
      }),
    );
    const accepted = await testEndpoint(
      ORG_ID,
      ENDPOINT_ID,
      "idem-test-1",
      client,
    );
    expect(accepted.status).toBe(202);
    expect(accepted.data).toEqual(SAMPLE_TEST_RESPONSE);
    expect(accepted.headers.idempotentReplay).toBe(false);

    const [calledUrl, callInit] = mockFetch.mock.calls[0] ?? [];
    expect(calledUrl).toBe(
      `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}/test`,
    );
    expect(callInit?.method).toBe("POST");
    expect(callInit?.credentials).toBe("include");
    expect(callInit?.body).toBeUndefined();
    const sentHeaders = callInit?.headers as Headers;
    expect(sentHeaders.get("Idempotency-Key")).toBe("idem-test-1");
    expect(sentHeaders.get("If-Match")).toBeNull();

    // 202 Accepted (idempotent replay)
    mockFetch.mockResolvedValueOnce(
      jsonResp(SAMPLE_TEST_RESPONSE, 202, {
        "HookFlow-Idempotent-Replay": "true",
      }),
    );
    const replayed = await testEndpoint(
      ORG_ID,
      ENDPOINT_ID,
      "idem-test-1",
      client,
    );
    expect(replayed.status).toBe(202);
    expect(replayed.headers.idempotentReplay).toBe(true);

    // Rejects wrong status or malformed body
    mockFetch.mockResolvedValueOnce(jsonResp(SAMPLE_TEST_RESPONSE, 200));
    await expect(
      testEndpoint(ORG_ID, ENDPOINT_ID, "idem-test-2", client),
    ).rejects.toMatchObject({ kind: "invalid_response" });

    mockFetch.mockResolvedValueOnce(
      jsonResp({ ...SAMPLE_TEST_RESPONSE, event_type: "other.event" }, 202),
    );
    await expect(
      testEndpoint(ORG_ID, ENDPOINT_ID, "idem-test-3", client),
    ).rejects.toMatchObject({ kind: "invalid_response" });
  });

  it("rotateEndpointSecret sends POST to /secret/rotate with strong If-Match only, no body/Idempotency-Key, and validates responses", async () => {
    const mockFetch = vi.fn<typeof fetch>();
    const client = createApiClient({ fetchImpl: mockFetch });

    // Rejects invalid UUIDs and weak/wildcard/missing If-Match before fetch
    await expect(
      rotateEndpointSecret("bad-org", ENDPOINT_ID, '"hf1-v1"', client),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    await expect(
      rotateEndpointSecret(ORG_ID, "bad-ep", '"hf1-v1"', client),
    ).rejects.toThrow(EndpointSubscriptionValidationError);
    await expect(
      rotateEndpointSecret(ORG_ID, ENDPOINT_ID, "*", client),
    ).rejects.toThrow(/strong ETag/i);
    await expect(
      rotateEndpointSecret(ORG_ID, ENDPOINT_ID, 'W/"hf1-v1"', client),
    ).rejects.toThrow(/strong ETag/i);
    await expect(
      rotateEndpointSecret(ORG_ID, ENDPOINT_ID, "", client),
    ).rejects.toThrow(/strong ETag/i);
    expect(mockFetch).not.toHaveBeenCalled();

    const rotatedSecret =
      "whsec_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=";
    mockFetch.mockResolvedValueOnce(
      jsonResp({ secret: rotatedSecret }, 200, {
        ETag: '"hf1-v2"',
        "Cache-Control": "no-store",
      }),
    );

    const res = await rotateEndpointSecret(
      ORG_ID,
      ENDPOINT_ID,
      '"hf1-v1"',
      client,
    );
    expect(res.status).toBe(200);
    expect(res.data.secret).toBe(rotatedSecret);
    expect(res.headers.etag).toBe('"hf1-v2"');

    const [calledUrl, callInit] = mockFetch.mock.calls[0] ?? [];
    expect(calledUrl).toBe(
      `/v1/organizations/${ORG_ID}/endpoints/${ENDPOINT_ID}/secret/rotate`,
    );
    expect(callInit?.method).toBe("POST");
    expect(callInit?.credentials).toBe("include");
    expect(callInit?.body).toBeUndefined();
    const sentHeaders = callInit?.headers as Headers;
    expect(sentHeaders.get("If-Match")).toBe('"hf1-v1"');
    expect(sentHeaders.get("Idempotency-Key")).toBeNull();

    // Rejects empty/malformed secret response without echoing body
    mockFetch.mockResolvedValueOnce(jsonResp({ secret: "" }, 200));
    await expect(
      rotateEndpointSecret(ORG_ID, ENDPOINT_ID, '"hf1-v2"', client),
    ).rejects.toMatchObject({ kind: "invalid_response" });
  });
});
