import type { EventListKeyParams } from "../auth/queryKeys.ts";
import {
  apiClient,
  type ApiClient,
  type ApiResponse,
  type components,
  type operations,
} from "./index.ts";

export type EventDeliveryCounts = components["schemas"]["EventDeliveryCounts"];
export type EventSummary = components["schemas"]["EventSummary"];
export type EventListResponse = components["schemas"]["EventListResponse"];
export type EventDetail = components["schemas"]["EventDetail"];
export type OrganizationEventsListQuery = NonNullable<
  operations["listOrganizationEvents"]["parameters"]["query"]
>;
export type OrganizationEventDetailPath =
  operations["getOrganizationEvent"]["parameters"]["path"];

export const MIN_EVENT_PAGE_SIZE = 1;
export const MAX_EVENT_PAGE_SIZE = 100;
export const DEFAULT_EVENT_PAGE_SIZE = 50;
export const MAX_EVENT_TYPE_LENGTH = 160;
export const MAX_EVENT_CURSOR_BYTES = 2048;

const CANONICAL_UUID_PATTERN =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

const EVENT_TYPE_PATTERN = /^[a-z0-9_.-]{1,160}$/;

const RFC3339_PATTERN =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(?:Z|([+-])(\d{2}):(\d{2}))$/;

const utf8Encoder = new TextEncoder();

export type EventValidationField =
  | "organization_id"
  | "event_id"
  | "type"
  | "endpoint_id"
  | "received_from"
  | "received_to"
  | "cursor"
  | "page_size";

export type EventValidationCode =
  | "invalid_organization_id"
  | "invalid_event_id"
  | "invalid_event_type"
  | "invalid_endpoint_id"
  | "invalid_time_window"
  | "invalid_cursor"
  | "invalid_page_size";

/**
 * Client-side preflight validation error raised before any HTTP request is
 * sent. Uses static, non-sensitive messages that never echo payloads or
 * credentials.
 */
export class EventValidationError extends Error {
  readonly field: EventValidationField;
  readonly code: EventValidationCode;

  constructor(
    field: EventValidationField,
    code: EventValidationCode,
    message: string,
  ) {
    super(message);
    this.name = "EventValidationError";
    this.field = field;
    this.code = code;
  }
}

export interface EventListFilters {
  readonly type?: string | undefined;
  readonly endpointId?: string | undefined;
  readonly receivedFrom?: string | undefined;
  readonly receivedTo?: string | undefined;
}

export interface EventListQueryParams extends EventListFilters {
  readonly cursor?: string | undefined;
  readonly pageSize?: number | undefined;
}

interface ParsedTimestampMicros {
  readonly epochSeconds: number;
  readonly micros: number;
}

function daysInCalendarMonth(year: number, month: number): number {
  switch (month) {
    case 1:
    case 3:
    case 5:
    case 7:
    case 8:
    case 10:
    case 12:
      return 31;
    case 4:
    case 6:
    case 9:
    case 11:
      return 30;
    case 2: {
      const isLeap = (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0;
      return isLeap ? 29 : 28;
    }
    default:
      return 0;
  }
}

/**
 * Reports whether `value` is a canonical lowercase UUID string with no
 * surrounding whitespace.
 */
export function isCanonicalUuid(value: unknown): value is string {
  return typeof value === "string" && CANONICAL_UUID_PATTERN.test(value);
}

/**
 * Reports whether `value` satisfies HookFlow's exact lowercase event-type
 * routing key syntax (`1..160` ASCII characters from `[a-z0-9_.-]`).
 */
export function isValidEventType(value: unknown): value is string {
  return typeof value === "string" && EVENT_TYPE_PATTERN.test(value);
}

/**
 * Strictly parses an RFC 3339 timestamp without silent calendar rollover and
 * truncates fractional seconds to microsecond precision to match backend
 * `decodeTimeFilter` window semantics.
 */
function parseStrictRfc3339(value: unknown): ParsedTimestampMicros | null {
  if (typeof value !== "string") {
    return null;
  }
  const match = RFC3339_PATTERN.exec(value);
  if (match === null) {
    return null;
  }

  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = Number(match[6]);
  const frac = match[7];
  const offsetSign = match[8];
  const offsetHourRaw = match[9];
  const offsetMinuteRaw = match[10];

  if (
    month < 1 ||
    month > 12 ||
    day < 1 ||
    day > daysInCalendarMonth(year, month) ||
    hour > 23 ||
    minute > 59 ||
    second > 59
  ) {
    return null;
  }

  let offsetSeconds = 0;
  if (
    offsetSign !== undefined &&
    offsetHourRaw !== undefined &&
    offsetMinuteRaw !== undefined
  ) {
    const offsetHour = Number(offsetHourRaw);
    const offsetMinute = Number(offsetMinuteRaw);
    if (offsetHour > 23 || offsetMinute > 59) {
      return null;
    }
    const sign = offsetSign === "-" ? -1 : 1;
    offsetSeconds = sign * (offsetHour * 3600 + offsetMinute * 60);
  }

  const utcDate = new Date(0);
  utcDate.setUTCFullYear(year, month - 1, day);
  utcDate.setUTCHours(hour, minute, second, 0);
  const utcMs = utcDate.getTime();
  if (!Number.isFinite(utcMs)) {
    return null;
  }
  const epochSeconds = Math.trunc(utcMs / 1000) - offsetSeconds;
  const micros =
    frac !== undefined ? Number(frac.slice(0, 6).padEnd(6, "0")) : 0;

  return { epochSeconds, micros };
}

/**
 * Reports whether `value` is a valid strict RFC 3339 timestamp string.
 */
export function isValidRfc3339Timestamp(value: unknown): value is string {
  return parseStrictRfc3339(value) !== null;
}

/**
 * Reports whether `value` is a valid backend-supported event list page size
 * (`integer` in `1..100`).
 */
export function isValidEventPageSize(value: unknown): value is number {
  return (
    typeof value === "number" &&
    Number.isInteger(value) &&
    value >= MIN_EVENT_PAGE_SIZE &&
    value <= MAX_EVENT_PAGE_SIZE
  );
}

/**
 * Reports whether `value` is a non-empty opaque cursor within the backend's
 * 2048-byte limit. Never parses, trims, or mutates the cursor value.
 */
export function isValidEventCursor(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value.length > 0 &&
    utf8Encoder.encode(value).length <= MAX_EVENT_CURSOR_BYTES
  );
}

export type EventListParamsValidationResult =
  | { readonly ok: true; readonly params: EventListKeyParams }
  | { readonly ok: false; readonly error: EventValidationError };

/**
 * Validates optional event list query parameters strictly without silently
 * normalizing invalid input into a different filter value. Undefined optional
 * fields are omitted.
 */
export function tryValidateEventListParams(
  params: EventListQueryParams = {},
): EventListParamsValidationResult {
  let type: string | undefined;
  if (params.type !== undefined) {
    if (!isValidEventType(params.type)) {
      return {
        ok: false,
        error: new EventValidationError(
          "type",
          "invalid_event_type",
          "Event type must be 1 to 160 lowercase characters from a-z, 0-9, '_', '.' and '-'.",
        ),
      };
    }
    type = params.type;
  }

  let endpointId: string | undefined;
  if (params.endpointId !== undefined) {
    if (!isCanonicalUuid(params.endpointId)) {
      return {
        ok: false,
        error: new EventValidationError(
          "endpoint_id",
          "invalid_endpoint_id",
          "Endpoint ID must be a canonical lowercase UUID.",
        ),
      };
    }
    endpointId = params.endpointId;
  }

  let parsedFrom: ParsedTimestampMicros | null = null;
  let receivedFrom: string | undefined;
  if (params.receivedFrom !== undefined) {
    parsedFrom = parseStrictRfc3339(params.receivedFrom);
    if (parsedFrom === null) {
      return {
        ok: false,
        error: new EventValidationError(
          "received_from",
          "invalid_time_window",
          "received_from must be a valid RFC 3339 timestamp.",
        ),
      };
    }
    receivedFrom = params.receivedFrom;
  }

  let parsedTo: ParsedTimestampMicros | null = null;
  let receivedTo: string | undefined;
  if (params.receivedTo !== undefined) {
    parsedTo = parseStrictRfc3339(params.receivedTo);
    if (parsedTo === null) {
      return {
        ok: false,
        error: new EventValidationError(
          "received_to",
          "invalid_time_window",
          "received_to must be a valid RFC 3339 timestamp.",
        ),
      };
    }
    receivedTo = params.receivedTo;
  }

  if (parsedFrom !== null && parsedTo !== null) {
    const isStrictlyEarlier =
      parsedFrom.epochSeconds < parsedTo.epochSeconds ||
      (parsedFrom.epochSeconds === parsedTo.epochSeconds &&
        parsedFrom.micros < parsedTo.micros);
    if (!isStrictlyEarlier) {
      return {
        ok: false,
        error: new EventValidationError(
          "received_to",
          "invalid_time_window",
          "received_from must be earlier than received_to.",
        ),
      };
    }
  }

  let cursor: string | undefined;
  if (params.cursor !== undefined) {
    if (!isValidEventCursor(params.cursor)) {
      return {
        ok: false,
        error: new EventValidationError(
          "cursor",
          "invalid_cursor",
          "Cursor must be a non-empty opaque value of at most 2048 bytes.",
        ),
      };
    }
    cursor = params.cursor;
  }

  let pageSize: number | undefined;
  if (params.pageSize !== undefined) {
    if (!isValidEventPageSize(params.pageSize)) {
      return {
        ok: false,
        error: new EventValidationError(
          "page_size",
          "invalid_page_size",
          "page_size must be an integer between 1 and 100.",
        ),
      };
    }
    pageSize = params.pageSize;
  }

  return {
    ok: true,
    params: {
      ...(type !== undefined ? { type } : {}),
      ...(endpointId !== undefined ? { endpointId } : {}),
      ...(receivedFrom !== undefined ? { receivedFrom } : {}),
      ...(receivedTo !== undefined ? { receivedTo } : {}),
      ...(cursor !== undefined ? { cursor } : {}),
      ...(pageSize !== undefined ? { pageSize } : {}),
    },
  };
}

/**
 * Validates optional event list query parameters and throws
 * `EventValidationError` if any supplied field violates the backend contract.
 */
export function validateEventListParams(
  params: EventListQueryParams = {},
): EventListKeyParams {
  const result = tryValidateEventListParams(params);
  if (!result.ok) {
    throw result.error;
  }
  return result.params;
}

function assertValidOrganizationId(organizationId: string): string {
  if (!isCanonicalUuid(organizationId)) {
    throw new EventValidationError(
      "organization_id",
      "invalid_organization_id",
      "Organization ID must be a canonical lowercase UUID.",
    );
  }
  return organizationId;
}

function assertValidEventId(eventId: string): string {
  if (!isCanonicalUuid(eventId)) {
    throw new EventValidationError(
      "event_id",
      "invalid_event_id",
      "Event ID must be a canonical lowercase UUID.",
    );
  }
  return eventId;
}

function eventsBasePath(organizationId: string): string {
  return `/organizations/${encodeURIComponent(organizationId)}/events`;
}

function eventDetailPath(organizationId: string, eventId: string): string {
  return `${eventsBasePath(organizationId)}/${encodeURIComponent(eventId)}`;
}

/**
 * Lists ingested events for an organization using keyset pagination ordered
 * newest-first (`received_at DESC, id DESC`):
 * `GET /v1/organizations/{organization_id}/events`.
 *
 * Strictly validates inputs before dispatching any HTTP request. Never calls
 * the Bearer-only legacy `/v1/events` route.
 */
export async function listEvents(
  organizationId: string,
  params: EventListQueryParams = {},
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<EventListResponse>> {
  const validOrgId = assertValidOrganizationId(organizationId);
  const validated = validateEventListParams(params);
  const query: Record<string, string | number> = {};

  if (validated.type !== undefined) {
    query["type"] = validated.type;
  }
  if (validated.endpointId !== undefined) {
    query["endpoint_id"] = validated.endpointId;
  }
  if (validated.receivedFrom !== undefined) {
    query["received_from"] = validated.receivedFrom;
  }
  if (validated.receivedTo !== undefined) {
    query["received_to"] = validated.receivedTo;
  }
  if (validated.cursor !== undefined) {
    query["cursor"] = validated.cursor;
  }
  if (validated.pageSize !== undefined) {
    query["page_size"] = validated.pageSize;
  }

  return client.get<EventListResponse>(eventsBasePath(validOrgId), {
    query,
    ...(signal !== undefined ? { signal } : {}),
  });
}

/**
 * Fetches full detail (stored JSON payload and up to 100 inline delivery
 * summaries) for a single event belonging to the specified organization:
 * `GET /v1/organizations/{organization_id}/events/{event_id}`.
 *
 * Note: Successful backend reads emit `security.payload_read` audit logs.
 * Do not prefetch or speculatively call this endpoint.
 */
export async function getEvent(
  organizationId: string,
  eventId: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<EventDetail>> {
  const validOrgId = assertValidOrganizationId(organizationId);
  const validEventId = assertValidEventId(eventId);
  return client.get<EventDetail>(eventDetailPath(validOrgId, validEventId), {
    ...(signal !== undefined ? { signal } : {}),
  });
}
