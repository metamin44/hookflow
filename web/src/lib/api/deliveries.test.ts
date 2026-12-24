import { describe, expect, it, vi } from "vitest";

import { isApiError } from "./errors.ts";
import { createApiClient } from "./index.ts";
import {
  DELIVERY_STATES,
  getDelivery,
  isDeliveryManuallyRetryable,
  isDeliveryState,
  isStrictNonEmptyIdentifier,
  listDeliveries,
  listDeliveryAttempts,
  normalizeDeliveryAttemptsParams,
  normalizeDeliveryListParams,
  normalizeDeliveryPageSize,
  parseRetryDeliveryResult,
  retryDelivery,
  type AttemptListResponse,
  type DeliveryDetail,
  type DeliveryListResponse,
  type DeliverySummary,
  type RetryDeliveryResponse,
} from "./deliveries.ts";

const ORG_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3a001";
const EVENT_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e001";
const ENDPOINT_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3d001";
const DELIVERY_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f001";
const RETRY_DELIVERY_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f002";

const SAMPLE_SUMMARY: DeliverySummary = {
  id: DELIVERY_ID,
  event_id: EVENT_ID,
  endpoint_id: ENDPOINT_ID,
  state: "failed",
  attempt_count: 3,
  in_progress: false,
  generation: 1,
  parent_delivery_id: null,
  created_at: "2026-06-01T12:00:00Z",
  next_attempt_at: null,
  last_attempt_at: "2026-06-01T12:05:00Z",
  completed_at: "2026-06-01T12:05:00Z",
  last_response_status: 500,
  diagnostic: "HTTP endpoint returned a retryable status",
};

const SAMPLE_DETAIL: DeliveryDetail = {
  ...SAMPLE_SUMMARY,
  event_type: "order.created",
  updated_at: "2026-06-01T12:05:01Z",
};

const SAMPLE_RETRY_RESPONSE: RetryDeliveryResponse = {
  id: RETRY_DELIVERY_ID,
  event_id: EVENT_ID,
  endpoint_id: ENDPOINT_ID,
  generation: 2,
  parent_delivery_id: DELIVERY_ID,
  state: "pending",
  attempt_count: 0,
  created_at: "2026-06-01T12:10:00Z",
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

describe("Deliveries API client module (Phase 16F-3C org-scoped cutover)", () => {
  it("listDeliveries calls /v1/organizations/{orgId}/deliveries and serializes only supported filters", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockImplementation(() =>
      Promise.resolve(
        jsonResp({
          deliveries: [SAMPLE_SUMMARY],
          next_cursor: "cur_next",
        } satisfies DeliveryListResponse),
      ),
    );
    const client = createApiClient({ fetchImpl: mockFetch });

    const defaultRes = await listDeliveries(ORG_ID, {}, client);
    expect(defaultRes.data.deliveries).toHaveLength(1);
    expect(mockFetch).toHaveBeenLastCalledWith(
      `/v1/organizations/${ORG_ID}/deliveries`,
      expect.objectContaining({ method: "GET", credentials: "include" }),
    );

    await listDeliveries(
      ORG_ID,
      {
        eventId: EVENT_ID,
        endpointId: ENDPOINT_ID,
        state: "failed",
        createdFrom: "2026-06-01T00:00:00Z",
        createdTo: "2026-06-02T00:00:00Z",
        cursor: "cur_page_1",
        pageSize: 25,
      },
      client,
    );

    const lastUrl = String(mockFetch.mock.lastCall?.[0] ?? "");
    const parsed = new URL(lastUrl, "http://localhost");
    expect(parsed.pathname).toBe(`/v1/organizations/${ORG_ID}/deliveries`);
    expect(parsed.searchParams.get("event_id")).toBe(EVENT_ID);
    expect(parsed.searchParams.get("endpoint_id")).toBe(ENDPOINT_ID);
    expect(parsed.searchParams.get("state")).toBe("failed");
    expect(parsed.searchParams.get("created_from")).toBe(
      "2026-06-01T00:00:00Z",
    );
    expect(parsed.searchParams.get("created_to")).toBe("2026-06-02T00:00:00Z");
    expect(parsed.searchParams.get("cursor")).toBe("cur_page_1");
    expect(parsed.searchParams.get("page_size")).toBe("25");
  });

  it("omits empty filters and out-of-range or non-integer page sizes", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockImplementation(() =>
      Promise.resolve(jsonResp({ deliveries: [] } satisfies DeliveryListResponse)),
    );
    const client = createApiClient({ fetchImpl: mockFetch });

    expect(normalizeDeliveryPageSize(undefined)).toBeUndefined();
    expect(normalizeDeliveryPageSize(0)).toBeUndefined();
    expect(normalizeDeliveryPageSize(-5)).toBeUndefined();
    expect(normalizeDeliveryPageSize(101)).toBeUndefined();
    expect(normalizeDeliveryPageSize(12.5)).toBeUndefined();
    expect(normalizeDeliveryPageSize(Number.NaN)).toBeUndefined();
    expect(normalizeDeliveryPageSize(1)).toBe(1);
    expect(normalizeDeliveryPageSize(50)).toBe(50);
    expect(normalizeDeliveryPageSize(100)).toBe(100);

    expect(
      normalizeDeliveryListParams({
        eventId: "   ",
        endpointId: "",
        state: "dead_letter" as unknown as "failed",
        createdFrom: "",
        createdTo: "  ",
        cursor: "",
        pageSize: 101,
      }),
    ).toEqual({});

    await listDeliveries(
      ORG_ID,
      {
        eventId: "  ",
        endpointId: "",
        cursor: "",
        pageSize: 0,
      },
      client,
    );
    expect(mockFetch).toHaveBeenLastCalledWith(
      `/v1/organizations/${ORG_ID}/deliveries`,
      expect.objectContaining({ method: "GET" }),
    );
  });

  it("getDelivery and listDeliveryAttempts target /v1/organizations/{orgId}/deliveries/{id} paths", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(jsonResp(SAMPLE_DETAIL))
      .mockResolvedValueOnce(
        jsonResp({
          attempts: [
            {
              attempt_number: 1,
              outcome: "retryable_failure",
              response_status: 500,
              error_class: "http_status",
              error_message: "HTTP endpoint returned a retryable status",
              duration_ms: 142,
              started_at: "2026-06-01T12:00:01Z",
              finished_at: "2026-06-01T12:00:01Z",
            },
          ],
          next_cursor: "att_2",
        } satisfies AttemptListResponse),
      );
    const client = createApiClient({ fetchImpl: mockFetch });

    const detail = await getDelivery(ORG_ID, DELIVERY_ID, client);
    expect(detail.data.event_type).toBe("order.created");
    expect(mockFetch).toHaveBeenNthCalledWith(
      1,
      `/v1/organizations/${ORG_ID}/deliveries/${DELIVERY_ID}`,
      expect.objectContaining({ method: "GET", credentials: "include" }),
    );

    const attempts = await listDeliveryAttempts(
      ORG_ID,
      DELIVERY_ID,
      { cursor: "att_1", pageSize: 10 },
      client,
    );
    expect(attempts.data.attempts).toHaveLength(1);
    expect(attempts.data.next_cursor).toBe("att_2");
    expect(mockFetch).toHaveBeenNthCalledWith(
      2,
      `/v1/organizations/${ORG_ID}/deliveries/${DELIVERY_ID}/attempts?cursor=att_1&page_size=10`,
      expect.objectContaining({ method: "GET", credentials: "include" }),
    );

    expect(
      normalizeDeliveryAttemptsParams({ cursor: "", pageSize: 200 }),
    ).toEqual({});
  });

  it("URL-encodes organizationId and deliveryId path segments across all operations", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(jsonResp({ deliveries: [] } satisfies DeliveryListResponse))
      .mockResolvedValueOnce(jsonResp(SAMPLE_DETAIL))
      .mockResolvedValueOnce(jsonResp({ attempts: [] } satisfies AttemptListResponse))
      .mockResolvedValueOnce(jsonResp(SAMPLE_RETRY_RESPONSE, 201));
    const client = createApiClient({ fetchImpl: mockFetch });

    const rawOrg = "org+with?special#chars";
    const rawDelivery = "del+with?special#chars";
    const encOrg = encodeURIComponent(rawOrg);
    const encDelivery = encodeURIComponent(rawDelivery);

    await listDeliveries(rawOrg, {}, client);
    await getDelivery(rawOrg, rawDelivery, client);
    await listDeliveryAttempts(rawOrg, rawDelivery, {}, client);
    await retryDelivery(rawOrg, rawDelivery, "idem-enc", client);

    expect(mockFetch.mock.calls[0]?.[0]).toBe(
      `/v1/organizations/${encOrg}/deliveries`,
    );
    expect(mockFetch.mock.calls[1]?.[0]).toBe(
      `/v1/organizations/${encOrg}/deliveries/${encDelivery}`,
    );
    expect(mockFetch.mock.calls[2]?.[0]).toBe(
      `/v1/organizations/${encOrg}/deliveries/${encDelivery}/attempts`,
    );
    expect(mockFetch.mock.calls[3]?.[0]).toBe(
      `/v1/organizations/${encOrg}/deliveries/${encDelivery}/retry`,
    );
  });

  it("retryDelivery sends Idempotency-Key with no body to org-scoped retry path and surfaces replay, Location, and request ID", async () => {
    const orgRetryLocation = `/v1/organizations/${ORG_ID}/deliveries/${RETRY_DELIVERY_ID}`;
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(
        jsonResp(SAMPLE_RETRY_RESPONSE, 201, {
          Location: orgRetryLocation,
          "X-Request-Id": "req-retry-201",
        }),
      )
      .mockResolvedValueOnce(
        jsonResp(SAMPLE_RETRY_RESPONSE, 200, {
          Location: orgRetryLocation,
          "HookFlow-Idempotent-Replay": "true",
          "X-Request-Id": "req-retry-200",
        }),
      );
    const client = createApiClient({ fetchImpl: mockFetch });

    const createdRes = await retryDelivery(
      ORG_ID,
      DELIVERY_ID,
      "idem-key-1",
      client,
    );
    const [, firstInit] = mockFetch.mock.calls[0] ?? [];
    const firstHeaders = firstInit?.headers as Headers;
    expect(mockFetch.mock.calls[0]?.[0]).toBe(
      `/v1/organizations/${ORG_ID}/deliveries/${DELIVERY_ID}/retry`,
    );
    expect(firstInit?.method).toBe("POST");
    expect(firstInit?.body).toBeUndefined();
    expect(firstHeaders.get("Idempotency-Key")).toBe("idem-key-1");
    expect(firstHeaders.get("Content-Type")).toBeNull();

    const parsedCreated = parseRetryDeliveryResult(DELIVERY_ID, createdRes);
    expect(parsedCreated).toEqual({
      delivery: SAMPLE_RETRY_RESPONSE,
      newDeliveryId: RETRY_DELIVERY_ID,
      sourceDeliveryId: DELIVERY_ID,
      idempotentReplay: false,
      location: orgRetryLocation,
      requestId: "req-retry-201",
    });

    const replayRes = await retryDelivery(
      ORG_ID,
      DELIVERY_ID,
      "idem-key-1",
      client,
    );
    const parsedReplay = parseRetryDeliveryResult(DELIVERY_ID, replayRes);
    expect(parsedReplay.idempotentReplay).toBe(true);
    expect(parsedReplay.newDeliveryId).toBe(RETRY_DELIVERY_ID);
    expect(parsedReplay.requestId).toBe("req-retry-200");
  });

  it("parseRetryDeliveryResult rejects malformed or incomplete responses without fabricating an ID", () => {
    const baseHeaders = {
      idempotentReplay: false,
      location: `/v1/organizations/${ORG_ID}/deliveries/${RETRY_DELIVERY_ID}`,
      requestId: "req-bad",
    };

    const malformedPayloads: unknown[] = [
      null,
      [],
      {},
      { ...SAMPLE_RETRY_RESPONSE, id: "" },
      { ...SAMPLE_RETRY_RESPONSE, id: "   " },
      { ...SAMPLE_RETRY_RESPONSE, id: ` ${RETRY_DELIVERY_ID}` },
      { ...SAMPLE_RETRY_RESPONSE, id: `${RETRY_DELIVERY_ID} ` },
      { ...SAMPLE_RETRY_RESPONSE, event_id: ` ${EVENT_ID} ` },
      { ...SAMPLE_RETRY_RESPONSE, endpoint_id: "   " },
      { ...SAMPLE_RETRY_RESPONSE, generation: 1 },
      { ...SAMPLE_RETRY_RESPONSE, state: "dead_letter" },
      { ...SAMPLE_RETRY_RESPONSE, attempt_count: -1 },
      { ...SAMPLE_RETRY_RESPONSE, created_at: "" },
      { ...SAMPLE_RETRY_RESPONSE, created_at: " 2026-06-01T12:10:00Z" },
      { ...SAMPLE_RETRY_RESPONSE, parent_delivery_id: "" },
      { ...SAMPLE_RETRY_RESPONSE, parent_delivery_id: "   " },
      { ...SAMPLE_RETRY_RESPONSE, parent_delivery_id: `${DELIVERY_ID} ` },
    ];

    expect(isStrictNonEmptyIdentifier("")).toBe(false);
    expect(isStrictNonEmptyIdentifier("   ")).toBe(false);
    expect(isStrictNonEmptyIdentifier(` ${DELIVERY_ID}`)).toBe(false);
    expect(isStrictNonEmptyIdentifier(`${DELIVERY_ID} `)).toBe(false);
    expect(isStrictNonEmptyIdentifier(DELIVERY_ID)).toBe(true);

    for (const payload of malformedPayloads) {
      try {
        parseRetryDeliveryResult(DELIVERY_ID, {
          status: 201,
          data: payload as RetryDeliveryResponse,
          headers: baseHeaders,
        });
        expect.unreachable("expected parseRetryDeliveryResult to throw");
      } catch (error: unknown) {
        expect(isApiError(error)).toBe(true);
        if (isApiError(error)) {
          expect(error.kind).toBe("invalid_response");
          expect(error.code).toBe("invalid_response");
          expect(error.headers.requestId).toBe("req-bad");
        }
      }
    }
  });

  it("preserves RFC 9457 error details, Retry-After, and request IDs", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockResolvedValueOnce(
      problemResp(
        {
          status: 429,
          code: "rate_limit_exceeded",
          title: "Too Many Requests",
          detail: "rate limit exceeded; retry after the indicated delay",
        },
        {
          "Retry-After": "12",
          "X-Request-Id": "req-429",
        },
      ),
    );
    const client = createApiClient({ fetchImpl: mockFetch });

    try {
      await retryDelivery(ORG_ID, DELIVERY_ID, "idem-429", client);
      expect.unreachable("expected 429 ApiError");
    } catch (error: unknown) {
      expect(isApiError(error)).toBe(true);
      if (isApiError(error)) {
        expect(error.status).toBe(429);
        expect(error.code).toBe("rate_limit_exceeded");
        expect(error.headers.retryAfterSeconds).toBe(12);
        expect(error.headers.requestId).toBe("req-429");
      }
    }
  });

  it("enforces delivery state enum and failed-only manual retry eligibility", () => {
    expect(DELIVERY_STATES).toEqual([
      "pending",
      "retrying",
      "succeeded",
      "failed",
      "expired",
    ]);
    for (const state of DELIVERY_STATES) {
      expect(isDeliveryState(state)).toBe(true);
    }
    expect(isDeliveryState("in_progress")).toBe(false);
    expect(isDeliveryState("dead_letter")).toBe(false);

    expect(
      isDeliveryManuallyRetryable({ state: "failed", in_progress: false }),
    ).toBe(true);
    expect(
      isDeliveryManuallyRetryable({ state: "failed", in_progress: true }),
    ).toBe(false);
    expect(
      isDeliveryManuallyRetryable({ state: "pending", in_progress: false }),
    ).toBe(false);
    expect(
      isDeliveryManuallyRetryable({ state: "retrying", in_progress: false }),
    ).toBe(false);
    expect(
      isDeliveryManuallyRetryable({ state: "succeeded", in_progress: false }),
    ).toBe(false);
    expect(
      isDeliveryManuallyRetryable({ state: "expired", in_progress: false }),
    ).toBe(false);
  });

  it("F16F3C1R-03: all delivery wrappers synchronously reject empty, whitespace-only, and padded organization or delivery IDs", () => {
    const mockFetch = vi.fn<typeof fetch>();
    const client = createApiClient({ fetchImpl: mockFetch });

    for (const invalidOrg of ["", "   ", ` ${ORG_ID}`, `${ORG_ID} `]) {
      expect(() => listDeliveries(invalidOrg, {}, client)).toThrow(
        /Organization ID must be a non-empty identifier/i,
      );
      expect(() => getDelivery(invalidOrg, DELIVERY_ID, client)).toThrow(
        /Organization ID must be a non-empty identifier/i,
      );
      expect(() =>
        listDeliveryAttempts(invalidOrg, DELIVERY_ID, {}, client),
      ).toThrow(/Organization ID must be a non-empty identifier/i);
      expect(() =>
        retryDelivery(invalidOrg, DELIVERY_ID, "idem-key", client),
      ).toThrow(/Organization ID must be a non-empty identifier/i);
    }

    for (const invalidId of ["", "   ", ` ${DELIVERY_ID}`, `${DELIVERY_ID} `]) {
      expect(() => getDelivery(ORG_ID, invalidId, client)).toThrow(
        /Delivery ID must be a non-empty identifier/i,
      );
      expect(() => listDeliveryAttempts(ORG_ID, invalidId, {}, client)).toThrow(
        /Delivery ID must be a non-empty identifier/i,
      );
      expect(() =>
        retryDelivery(ORG_ID, invalidId, "idem-key", client),
      ).toThrow(/Delivery ID must be a non-empty identifier/i);
    }

    expect(mockFetch).not.toHaveBeenCalled();
  });
});
