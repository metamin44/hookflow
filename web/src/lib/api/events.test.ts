import { describe, expect, it, vi } from "vitest";

import { isApiError } from "./errors.ts";
import {
  EventValidationError,
  MAX_EVENT_CURSOR_BYTES,
  MAX_EVENT_TYPE_LENGTH,
  getEvent,
  isCanonicalUuid,
  isValidEventCursor,
  isValidEventPageSize,
  isValidEventType,
  isValidRfc3339Timestamp,
  listEvents,
  validateEventListParams,
  type EventDetail,
  type EventListResponse,
  type EventSummary,
} from "./events.ts";
import { createApiClient } from "./index.ts";

const ORG_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3a001";
const EVENT_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3e001";
const ENDPOINT_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3d001";
const DELIVERY_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3f001";

const SAMPLE_EVENT_SUMMARY: EventSummary = {
  id: EVENT_ID,
  type: "order.created",
  received_at: "2026-06-01T12:00:00Z",
  created_at: "2026-06-01T12:00:00Z",
  delivery_summary: {
    total: 1,
    initial_total: 1,
    retry_total: 0,
    pending: 0,
    retrying: 0,
    succeeded: 0,
    failed: 1,
    expired: 0,
  },
};

const SAMPLE_EVENT_DETAIL: EventDetail = {
  ...SAMPLE_EVENT_SUMMARY,
  payload: { order_id: "ord_123", amount: 4200 },
  destination_count: 1,
  deliveries: [
    {
      id: DELIVERY_ID,
      event_id: EVENT_ID,
      endpoint_id: ENDPOINT_ID,
      state: "failed",
      attempt_count: 3,
      in_progress: false,
      generation: 1,
      parent_delivery_id: null,
      created_at: "2026-06-01T12:00:01Z",
      next_attempt_at: null,
      last_attempt_at: "2026-06-01T12:05:00Z",
      completed_at: "2026-06-01T12:05:00Z",
      last_response_status: 500,
    },
  ],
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

function assertNotLegacyEventUrl(input: RequestInfo | URL): void {
  const parsed = new URL(String(input), "http://localhost");
  if (
    parsed.pathname === "/v1/events" ||
    parsed.pathname.startsWith("/v1/events/")
  ) {
    throw new Error(`Forbidden legacy top-level events request: ${parsed.pathname}`);
  }
}

describe("Events API client module (Phase 16F-3D Batch 1)", () => {
  it("listEvents targets /v1/organizations/{org_id}/events, serializes supported filters, and omits undefined filters", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      assertNotLegacyEventUrl(input);
      return Promise.resolve(
        jsonResp(
          {
            events: [SAMPLE_EVENT_SUMMARY],
            next_cursor: "opaque.cursor_token-1",
          } satisfies EventListResponse,
          200,
          { "X-Request-Id": "req-events-list-1" },
        ),
      );
    });
    const client = createApiClient({ fetchImpl: mockFetch });

    // 1. Default call with omitted/undefined optional filters sends clean URL with no query string
    const defaultRes = await listEvents(
      ORG_ID,
      {
        type: undefined,
        endpointId: undefined,
        receivedFrom: undefined,
        receivedTo: undefined,
        cursor: undefined,
        pageSize: undefined,
      },
      client,
    );
    expect(defaultRes.data.events).toHaveLength(1);
    expect(defaultRes.data.next_cursor).toBe("opaque.cursor_token-1");
    expect(defaultRes.headers.requestId).toBe("req-events-list-1");
    expect(mockFetch).toHaveBeenLastCalledWith(
      `/v1/organizations/${ORG_ID}/events`,
      expect.objectContaining({ method: "GET", credentials: "include" }),
    );

    // 2. Populated filters + opaque cursor + pageSize serialize with exact backend query parameter names
    const opaqueCursor = "eyJ2IjoxLCJrIjoib3JnX2V2ZW50cyJ9.sig_with-dash_123";
    await listEvents(
      ORG_ID,
      {
        type: "order.created_v2-beta",
        endpointId: ENDPOINT_ID,
        receivedFrom: "2026-06-01T00:00:00Z",
        receivedTo: "2026-06-02T00:00:00+02:00",
        cursor: opaqueCursor,
        pageSize: 25,
      },
      client,
    );

    const parsed = new URL(
      String(mockFetch.mock.lastCall?.[0] ?? ""),
      "http://localhost",
    );
    expect(parsed.pathname).toBe(`/v1/organizations/${ORG_ID}/events`);
    expect(parsed.searchParams.get("type")).toBe("order.created_v2-beta");
    expect(parsed.searchParams.get("endpoint_id")).toBe(ENDPOINT_ID);
    expect(parsed.searchParams.get("received_from")).toBe(
      "2026-06-01T00:00:00Z",
    );
    expect(parsed.searchParams.get("received_to")).toBe(
      "2026-06-02T00:00:00+02:00",
    );
    expect(parsed.searchParams.get("cursor")).toBe(opaqueCursor);
    expect(parsed.searchParams.get("page_size")).toBe("25");
  });

  it("getEvent targets /v1/organizations/{org_id}/events/{event_id} and preserves payload and inline deliveries", async () => {
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      assertNotLegacyEventUrl(input);
      return Promise.resolve(
        jsonResp(SAMPLE_EVENT_DETAIL, 200, {
          "X-Request-Id": "req-event-detail-1",
        }),
      );
    });
    const client = createApiClient({ fetchImpl: mockFetch });

    const controller = new AbortController();
    const res = await getEvent(ORG_ID, EVENT_ID, client, controller.signal);
    expect(res.data.id).toBe(EVENT_ID);
    expect(res.data.payload).toEqual({ order_id: "ord_123", amount: 4200 });
    expect(res.data.deliveries).toHaveLength(1);
    expect(res.headers.requestId).toBe("req-event-detail-1");
    expect(mockFetch).toHaveBeenCalledTimes(1);
    expect(mockFetch).toHaveBeenCalledWith(
      `/v1/organizations/${ORG_ID}/events/${EVENT_ID}`,
      expect.objectContaining({
        method: "GET",
        credentials: "include",
        signal: controller.signal,
      }),
    );
  });

  it("rejects invalid UUIDs, event types, timestamps, date ranges, cursors, and page sizes without issuing HTTP requests", async () => {
    const mockFetch = vi.fn<typeof fetch>();
    const client = createApiClient({ fetchImpl: mockFetch });

    // UUID validation
    expect(isCanonicalUuid(ORG_ID)).toBe(true);
    expect(isCanonicalUuid(ORG_ID.toUpperCase())).toBe(false);
    expect(isCanonicalUuid(` ${ORG_ID}`)).toBe(false);
    expect(isCanonicalUuid(`${ORG_ID} `)).toBe(false);
    expect(isCanonicalUuid("not-a-uuid")).toBe(false);
    expect(isCanonicalUuid("")).toBe(false);

    await expect(listEvents("not-a-uuid", {}, client)).rejects.toMatchObject({
      name: "EventValidationError",
      field: "organization_id",
      code: "invalid_organization_id",
    });
    await expect(
      listEvents(ORG_ID.toUpperCase(), {}, client),
    ).rejects.toBeInstanceOf(EventValidationError);
    await expect(
      getEvent(ORG_ID, EVENT_ID.toUpperCase(), client),
    ).rejects.toMatchObject({
      field: "event_id",
      code: "invalid_event_id",
    });
    await expect(
      getEvent(ORG_ID, ` ${EVENT_ID}`, client),
    ).rejects.toBeInstanceOf(EventValidationError);

    // Endpoint ID filter validation (must not silently normalize or drop invalid values)
    await expect(
      listEvents(ORG_ID, { endpointId: "" }, client),
    ).rejects.toMatchObject({
      field: "endpoint_id",
      code: "invalid_endpoint_id",
    });
    await expect(
      listEvents(ORG_ID, { endpointId: ENDPOINT_ID.toUpperCase() }, client),
    ).rejects.toMatchObject({
      field: "endpoint_id",
      code: "invalid_endpoint_id",
    });
    await expect(
      listEvents(ORG_ID, { endpointId: ` ${ENDPOINT_ID}` }, client),
    ).rejects.toBeInstanceOf(EventValidationError);

    // Event type validation
    expect(isValidEventType("order.created")).toBe(true);
    expect(isValidEventType("a".repeat(MAX_EVENT_TYPE_LENGTH))).toBe(true);
    expect(isValidEventType("a".repeat(MAX_EVENT_TYPE_LENGTH + 1))).toBe(false);
    expect(isValidEventType("Order.created")).toBe(false);
    expect(isValidEventType("order.*")).toBe(false);
    expect(isValidEventType(" order.created")).toBe(false);
    expect(isValidEventType("")).toBe(false);

    await expect(
      listEvents(ORG_ID, { type: "Order.Created" }, client),
    ).rejects.toMatchObject({
      field: "type",
      code: "invalid_event_type",
    });
    await expect(
      listEvents(ORG_ID, { type: "order.*" }, client),
    ).rejects.toMatchObject({
      field: "type",
      code: "invalid_event_type",
    });

    // RFC 3339 timestamp & window validation
    expect(isValidRfc3339Timestamp("2026-06-01T12:00:00Z")).toBe(true);
    expect(isValidRfc3339Timestamp("2024-02-29T23:59:59.123456Z")).toBe(true);
    expect(isValidRfc3339Timestamp("2026-06-01T12:00:00+05:30")).toBe(true);
    expect(isValidRfc3339Timestamp("2026-06-01t12:00:00z")).toBe(false); // Go time.RFC3339 requires uppercase T and Z
    expect(isValidRfc3339Timestamp("2026-06-01T12:00:00z")).toBe(false);
    expect(isValidRfc3339Timestamp("2026-02-29T00:00:00Z")).toBe(false); // non-leap year
    expect(isValidRfc3339Timestamp("2026-04-31T00:00:00Z")).toBe(false); // rollover day
    expect(isValidRfc3339Timestamp("2026-06-01")).toBe(false); // date only
    expect(isValidRfc3339Timestamp("2026-06-01T12:00:00")).toBe(false); // missing tz
    expect(isValidRfc3339Timestamp("2026-06-01T24:00:00Z")).toBe(false);
    expect(isValidRfc3339Timestamp("2026-06-01T12:00:00+24:00")).toBe(false);

    await expect(
      listEvents(ORG_ID, { receivedFrom: "not-a-timestamp" }, client),
    ).rejects.toMatchObject({
      field: "received_from",
      code: "invalid_time_window",
    });
    await expect(
      listEvents(ORG_ID, { receivedTo: "2026-02-30T00:00:00Z" }, client),
    ).rejects.toMatchObject({
      field: "received_to",
      code: "invalid_time_window",
    });
    // Equal window rejected (received_from must be strictly earlier than received_to)
    await expect(
      listEvents(
        ORG_ID,
        {
          receivedFrom: "2026-06-01T12:00:00Z",
          receivedTo: "2026-06-01T14:00:00+02:00",
        },
        client,
      ),
    ).rejects.toMatchObject({
      field: "received_to",
      code: "invalid_time_window",
    });
    // Reversed window rejected
    await expect(
      listEvents(
        ORG_ID,
        {
          receivedFrom: "2026-06-02T00:00:00Z",
          receivedTo: "2026-06-01T00:00:00Z",
        },
        client,
      ),
    ).rejects.toMatchObject({
      field: "received_to",
      code: "invalid_time_window",
    });

    // Cursor validation (opaque: rejects empty or > 2048 UTF-8 bytes)
    expect(isValidEventCursor("opaque_cur")).toBe(true);
    expect(isValidEventCursor("")).toBe(false);
    expect(isValidEventCursor("a".repeat(MAX_EVENT_CURSOR_BYTES + 1))).toBe(
      false,
    );
    await expect(
      listEvents(ORG_ID, { cursor: "" }, client),
    ).rejects.toMatchObject({
      field: "cursor",
      code: "invalid_cursor",
    });

    // Page size validation (integer 1..100, never silently dropped)
    expect(isValidEventPageSize(1)).toBe(true);
    expect(isValidEventPageSize(50)).toBe(true);
    expect(isValidEventPageSize(100)).toBe(true);
    expect(isValidEventPageSize(0)).toBe(false);
    expect(isValidEventPageSize(101)).toBe(false);
    expect(isValidEventPageSize(12.5)).toBe(false);
    expect(isValidEventPageSize(Number.NaN)).toBe(false);

    for (const badPageSize of [0, -1, 101, 12.5, Number.NaN]) {
      await expect(
        listEvents(ORG_ID, { pageSize: badPageSize }, client),
      ).rejects.toMatchObject({
        field: "page_size",
        code: "invalid_page_size",
      });
    }

    // Valid params pass cleanly without altering values
    expect(
      validateEventListParams({
        type: "invoice.paid",
        receivedFrom: "2026-06-01T00:00:00.000001Z",
        receivedTo: "2026-06-01T00:00:00.000002Z",
        pageSize: 100,
      }),
    ).toEqual({
      type: "invoice.paid",
      receivedFrom: "2026-06-01T00:00:00.000001Z",
      receivedTo: "2026-06-01T00:00:00.000002Z",
      pageSize: 100,
    });

    // Zero network requests were issued across all validation failures
    expect(mockFetch).not.toHaveBeenCalled();
  });

  it("propagates RFC 9457 API errors, Retry-After, and X-Request-Id through the shared ApiClient error contract", async () => {
    const mockFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(
        problemResp(
          {
            status: 400,
            code: "invalid_cursor",
            title: "Bad Request",
            detail: "the cursor is invalid or does not belong to this query",
            field: "cursor",
          },
          { "X-Request-Id": "req-bad-cursor" },
        ),
      )
      .mockResolvedValueOnce(
        problemResp(
          {
            status: 429,
            code: "rate_limit_exceeded",
            title: "Too Many Requests",
            detail: "rate limit exceeded",
          },
          { "Retry-After": "12", "X-Request-Id": "req-events-429" },
        ),
      )
      .mockResolvedValueOnce(
        problemResp(
          {
            status: 404,
            code: "not_found",
            title: "Not Found",
            detail: "resource not found",
          },
          { "X-Request-Id": "req-event-404" },
        ),
      );
    const client = createApiClient({ fetchImpl: mockFetch });

    try {
      await listEvents(ORG_ID, { cursor: "bad_cur" }, client);
      expect.unreachable("expected ApiError");
    } catch (err) {
      expect(isApiError(err)).toBe(true);
      if (isApiError(err)) {
        expect(err.status).toBe(400);
        expect(err.code).toBe("invalid_cursor");
        expect(err.field).toBe("cursor");
        expect(err.headers.requestId).toBe("req-bad-cursor");
      }
    }

    try {
      await listEvents(ORG_ID, {}, client);
      expect.unreachable("expected ApiError");
    } catch (err) {
      expect(isApiError(err)).toBe(true);
      if (isApiError(err)) {
        expect(err.status).toBe(429);
        expect(err.code).toBe("rate_limit_exceeded");
        expect(err.headers.retryAfterSeconds).toBe(12);
        expect(err.headers.requestId).toBe("req-events-429");
      }
    }

    try {
      await getEvent(ORG_ID, EVENT_ID, client);
      expect.unreachable("expected ApiError");
    } catch (err) {
      expect(isApiError(err)).toBe(true);
      if (isApiError(err)) {
        expect(err.status).toBe(404);
        expect(err.code).toBe("not_found");
        expect(err.headers.requestId).toBe("req-event-404");
      }
    }
  });
});
