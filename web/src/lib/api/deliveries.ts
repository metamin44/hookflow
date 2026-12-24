import type {
  DeliveryAttemptsKeyParams,
  DeliveryListKeyParams,
  DeliveryStateFilter,
} from "../auth/queryKeys.ts";
import {
  ApiError,
  apiClient,
  type ApiClient,
  type ApiResponse,
  type components,
} from "./index.ts";

export type DeliveryState = components["schemas"]["DeliveryState"];
export type DeliverySummary = components["schemas"]["DeliverySummary"];
export type DeliveryListResponse =
  components["schemas"]["DeliveryListResponse"];
export type DeliveryDetail = components["schemas"]["DeliveryDetail"];
export type DeliveryAttempt = components["schemas"]["Attempt"];
export type AttemptOutcome = components["schemas"]["AttemptOutcome"];
export type AttemptErrorClass = components["schemas"]["AttemptErrorClass"];
export type AttemptListResponse = components["schemas"]["AttemptListResponse"];
export type RetryDeliveryResponse =
  components["schemas"]["RetryDeliveryResponse"];
export type { DeliveryStateFilter };

export const DELIVERY_STATES = [
  "pending",
  "retrying",
  "succeeded",
  "failed",
  "expired",
] as const satisfies readonly DeliveryState[];

const DELIVERY_STATE_SET: ReadonlySet<string> = new Set<string>(
  DELIVERY_STATES,
);

export const MIN_DELIVERY_PAGE_SIZE = 1;
export const MAX_DELIVERY_PAGE_SIZE = 100;
export const DEFAULT_DELIVERY_PAGE_SIZE = 50;

export function isDeliveryState(value: unknown): value is DeliveryState {
  return typeof value === "string" && DELIVERY_STATE_SET.has(value);
}

/**
 * Normalizes an optional page size to the backend-supported integer range
 * (1–100). Out-of-range or non-integer values normalize to `undefined` so
 * React Query cache keys and HTTP query strings remain consistent and fall back
 * to the backend default (50).
 */
export function normalizeDeliveryPageSize(
  pageSize: number | undefined,
): number | undefined {
  if (
    typeof pageSize !== "number" ||
    !Number.isInteger(pageSize) ||
    pageSize < MIN_DELIVERY_PAGE_SIZE ||
    pageSize > MAX_DELIVERY_PAGE_SIZE
  ) {
    return undefined;
  }
  return pageSize;
}

function normalizeOptionalFilter(
  value: string | undefined,
): string | undefined {
  if (value === undefined) {
    return undefined;
  }
  const trimmed = value.trim();
  return trimmed === "" ? undefined : trimmed;
}

export interface DeliveryListFilters {
  readonly eventId?: string | undefined;
  readonly endpointId?: string | undefined;
  readonly state?: DeliveryState | undefined;
  readonly createdFrom?: string | undefined;
  readonly createdTo?: string | undefined;
}

export interface DeliveryListQueryParams extends DeliveryListFilters {
  readonly cursor?: string | undefined;
  readonly pageSize?: number | undefined;
}

export interface DeliveryAttemptsQueryParams {
  readonly cursor?: string | undefined;
  readonly pageSize?: number | undefined;
}

/**
 * Normalizes delivery list query parameters into the exact subset supported by
 * `GET /v1/organizations/{organization_id}/deliveries` so HTTP requests and
 * React Query keys never diverge.
 */
export function normalizeDeliveryListParams(
  params: DeliveryListQueryParams = {},
): DeliveryListKeyParams {
  const eventId = normalizeOptionalFilter(params.eventId);
  const endpointId = normalizeOptionalFilter(params.endpointId);
  const state = isDeliveryState(params.state) ? params.state : undefined;
  const createdFrom = normalizeOptionalFilter(params.createdFrom);
  const createdTo = normalizeOptionalFilter(params.createdTo);
  const cursor =
    params.cursor !== undefined && params.cursor !== ""
      ? params.cursor
      : undefined;
  const pageSize = normalizeDeliveryPageSize(params.pageSize);

  return {
    ...(eventId !== undefined ? { eventId } : {}),
    ...(endpointId !== undefined ? { endpointId } : {}),
    ...(state !== undefined ? { state } : {}),
    ...(createdFrom !== undefined ? { createdFrom } : {}),
    ...(createdTo !== undefined ? { createdTo } : {}),
    ...(cursor !== undefined ? { cursor } : {}),
    ...(pageSize !== undefined ? { pageSize } : {}),
  };
}

/**
 * Normalizes delivery attempts query parameters into the exact subset supported
 * by `GET /v1/organizations/{organization_id}/deliveries/{delivery_id}/attempts`.
 */
export function normalizeDeliveryAttemptsParams(
  params: DeliveryAttemptsQueryParams = {},
): DeliveryAttemptsKeyParams {
  const cursor =
    params.cursor !== undefined && params.cursor !== ""
      ? params.cursor
      : undefined;
  const pageSize = normalizeDeliveryPageSize(params.pageSize);

  return {
    ...(cursor !== undefined ? { cursor } : {}),
    ...(pageSize !== undefined ? { pageSize } : {}),
  };
}

/**
 * Reports whether a delivery is eligible for manual retry on the frontend.
 *
 * Only terminal `failed` deliveries that are not currently leased
 * (`in_progress === false`) can be retried. `pending`, `retrying`, `succeeded`,
 * and `expired` deliveries are never manually retryable. Backend authorization
 * and eligibility checks remain authoritative.
 */
export function isDeliveryManuallyRetryable(
  delivery: Pick<DeliverySummary, "state" | "in_progress">,
): boolean {
  return delivery.state === "failed" && !delivery.in_progress;
}

function deliveriesBasePath(organizationId: string): string {
  return `/organizations/${encodeURIComponent(organizationId)}/deliveries`;
}

function deliveryDetailPath(
  organizationId: string,
  deliveryId: string,
): string {
  return `${deliveriesBasePath(organizationId)}/${encodeURIComponent(deliveryId)}`;
}

function deliveryAttemptsPath(
  organizationId: string,
  deliveryId: string,
): string {
  return `${deliveryDetailPath(organizationId, deliveryId)}/attempts`;
}

function deliveryRetryPath(organizationId: string, deliveryId: string): string {
  return `${deliveryDetailPath(organizationId, deliveryId)}/retry`;
}

function assertValidOrganizationId(organizationId: string): string {
  if (!isStrictNonEmptyIdentifier(organizationId)) {
    throw new Error(
      "Organization ID must be a non-empty identifier without leading or trailing whitespace",
    );
  }
  return organizationId;
}

function assertValidDeliveryId(deliveryId: string): string {
  if (!isStrictNonEmptyIdentifier(deliveryId)) {
    throw new Error(
      "Delivery ID must be a non-empty identifier without leading or trailing whitespace",
    );
  }
  return deliveryId;
}

/**
 * Lists deliveries for an organization using keyset pagination ordered
 * newest-first (`created_at DESC, id DESC`).
 */
export function listDeliveries(
  organizationId: string,
  params: DeliveryListQueryParams = {},
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<DeliveryListResponse>> {
  const validOrgId = assertValidOrganizationId(organizationId);
  const normalized = normalizeDeliveryListParams(params);
  const query: Record<string, string | number> = {};

  if (normalized.eventId !== undefined) {
    query["event_id"] = normalized.eventId;
  }
  if (normalized.endpointId !== undefined) {
    query["endpoint_id"] = normalized.endpointId;
  }
  if (normalized.state !== undefined) {
    query["state"] = normalized.state;
  }
  if (normalized.createdFrom !== undefined) {
    query["created_from"] = normalized.createdFrom;
  }
  if (normalized.createdTo !== undefined) {
    query["created_to"] = normalized.createdTo;
  }
  if (normalized.cursor !== undefined) {
    query["cursor"] = normalized.cursor;
  }
  if (normalized.pageSize !== undefined) {
    query["page_size"] = normalized.pageSize;
  }

  return client.get<DeliveryListResponse>(deliveriesBasePath(validOrgId), {
    query,
    ...(signal !== undefined ? { signal } : {}),
  });
}

/**
 * Fetches bounded delivery detail for a single delivery belonging to the
 * specified organization.
 */
export function getDelivery(
  organizationId: string,
  deliveryId: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<DeliveryDetail>> {
  const validOrgId = assertValidOrganizationId(organizationId);
  const validId = assertValidDeliveryId(deliveryId);
  return client.get<DeliveryDetail>(deliveryDetailPath(validOrgId, validId), {
    ...(signal !== undefined ? { signal } : {}),
  });
}

/**
 * Lists completed HTTP delivery attempts ordered oldest-first
 * (`attempt_number ASC`) for a delivery in the specified organization.
 */
export function listDeliveryAttempts(
  organizationId: string,
  deliveryId: string,
  params: DeliveryAttemptsQueryParams = {},
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<AttemptListResponse>> {
  const validOrgId = assertValidOrganizationId(organizationId);
  const validId = assertValidDeliveryId(deliveryId);
  const normalized = normalizeDeliveryAttemptsParams(params);
  const query: Record<string, string | number> = {};

  if (normalized.cursor !== undefined) {
    query["cursor"] = normalized.cursor;
  }
  if (normalized.pageSize !== undefined) {
    query["page_size"] = normalized.pageSize;
  }

  return client.get<AttemptListResponse>(
    deliveryAttemptsPath(validOrgId, validId),
    {
      query,
      ...(signal !== undefined ? { signal } : {}),
    },
  );
}

/**
 * Triggers a manual single-delivery retry
 * (`POST /v1/organizations/{organization_id}/deliveries/{delivery_id}/retry`).
 *
 * Requires an `Idempotency-Key` header and sends no request body. Creates a new
 * delivery generation (`201 Created`) or replays a previously created retry
 * generation (`200 OK` with `HookFlow-Idempotent-Replay: true`).
 */
export function retryDelivery(
  organizationId: string,
  deliveryId: string,
  idempotencyKey: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<RetryDeliveryResponse>> {
  const validOrgId = assertValidOrganizationId(organizationId);
  const validId = assertValidDeliveryId(deliveryId);
  return client.post<RetryDeliveryResponse>(
    deliveryRetryPath(validOrgId, validId),
    {
      idempotencyKey,
      ...(signal !== undefined ? { signal } : {}),
    },
  );
}

export interface RetryDeliveryMutationResult {
  readonly delivery: RetryDeliveryResponse;
  readonly newDeliveryId: string;
  readonly sourceDeliveryId: string;
  readonly idempotentReplay: boolean;
  readonly location?: string;
  readonly requestId?: string;
}

/**
 * Reports whether a value is a non-empty string with no leading or trailing
 * whitespace. Used to reject empty, whitespace-only, or padded identifiers
 * before building request paths or accepting retry response references.
 */
export function isStrictNonEmptyIdentifier(value: unknown): value is string {
  return typeof value === "string" && value.length > 0 && value.trim() === value;
}

function isNonNegativeInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 0;
}

function isValidRetryDeliveryResponse(
  value: unknown,
): value is RetryDeliveryResponse {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    return false;
  }
  const record = value as Record<string, unknown>;
  const parentId = record["parent_delivery_id"];
  const generation = record["generation"];

  return (
    isStrictNonEmptyIdentifier(record["id"]) &&
    isStrictNonEmptyIdentifier(record["event_id"]) &&
    isStrictNonEmptyIdentifier(record["endpoint_id"]) &&
    typeof generation === "number" &&
    Number.isInteger(generation) &&
    generation >= 2 &&
    (parentId === null || isStrictNonEmptyIdentifier(parentId)) &&
    isDeliveryState(record["state"]) &&
    isNonNegativeInteger(record["attempt_count"]) &&
    isStrictNonEmptyIdentifier(record["created_at"])
  );
}

/**
 * Strictly validates a manual retry response before exposing the new delivery
 * reference to callers. Rejects malformed or incomplete payloads without
 * fabricating IDs or leaking raw response contents.
 */
export function parseRetryDeliveryResult(
  sourceDeliveryId: string,
  response: ApiResponse<RetryDeliveryResponse>,
): RetryDeliveryMutationResult {
  if (!isValidRetryDeliveryResponse(response.data)) {
    throw new ApiError({
      kind: "invalid_response",
      status: response.status,
      code: "invalid_response",
      title: "Invalid Response",
      detail: "Delivery retry returned an incomplete or malformed payload",
      type: "about:blank",
      headers: response.headers,
      isProblemDetails: false,
    });
  }

  return {
    delivery: response.data,
    newDeliveryId: response.data.id,
    sourceDeliveryId,
    idempotentReplay: response.headers.idempotentReplay,
    ...(response.headers.location !== undefined
      ? { location: response.headers.location }
      : {}),
    ...(response.headers.requestId !== undefined
      ? { requestId: response.headers.requestId }
      : {}),
  };
}
