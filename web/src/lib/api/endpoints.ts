import {
  ApiError,
  apiClient,
  validateIdempotencyKey,
  validateIfMatch,
  type ApiClient,
  type ApiResponse,
  type components,
} from "./index.ts";
import { isCanonicalUuid, isValidEventType } from "./events.ts";

export type Endpoint = components["schemas"]["Endpoint"];
export type EndpointStatus = components["schemas"]["EndpointStatus"];
export type AllowedCustomHeaders = components["schemas"]["AllowedCustomHeaders"];
export type EndpointListResponse = components["schemas"]["EndpointListResponse"];
export type CreateEndpointRequest =
  components["schemas"]["CreateEndpointRequest"];
export type CreateEndpointResponse =
  components["schemas"]["CreateEndpointResponse"];
export type PatchEndpointRequest = components["schemas"]["PatchEndpointRequest"];
export type EndpointSubscription =
  components["schemas"]["EndpointSubscription"];
export type EndpointSubscriptionListResponse =
  components["schemas"]["EndpointSubscriptionListResponse"];
export type CreateEndpointSubscriptionRequest =
  components["schemas"]["CreateEndpointSubscriptionRequest"];
export type EndpointTestResponse =
  components["schemas"]["EndpointTestResponse"];
export type RotateEndpointSecretResponse =
  components["schemas"]["RotateEndpointSecretResponse"];

export interface EndpointTestResult {
  readonly test: EndpointTestResponse;
  readonly idempotentReplay: boolean;
}

/**
 * Sanitized metadata returned from `useRotateEndpointSecretMutation` into
 * TanStack MutationCache. Never contains the plaintext `whsec_` signing secret.
 */
export interface RotateEndpointSecretSanitizedResult {
  readonly endpointId: string;
  readonly etag: string | undefined;
}

export const MIN_ENDPOINT_SUBSCRIPTION_PAGE_SIZE = 1;
export const MAX_ENDPOINT_SUBSCRIPTION_PAGE_SIZE = 100;
export const MAX_ENDPOINT_SUBSCRIPTION_CURSOR_BYTES = 2048;

export interface EndpointListQueryParams {
  readonly cursor?: string | undefined;
  readonly pageSize?: number | undefined;
}

export interface EndpointSubscriptionListQueryParams {
  readonly cursor?: string | undefined;
  readonly pageSize?: number | undefined;
}

export type EndpointSubscriptionCreateOutcome = "created" | "reactivated";

export interface CreateEndpointSubscriptionResult {
  readonly subscription: EndpointSubscription;
  readonly outcome: EndpointSubscriptionCreateOutcome;
  readonly location: string | undefined;
}

const utf8Encoder = new TextEncoder();

export { isValidEventType };

const STRONG_QUOTED_ETAG_PATTERN = /^"[\x21\x23-\x7E]+"$/;

function hasControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f || (code >= 0x80 && code <= 0x9f)) {
      return true;
    }
  }
  return false;
}

function parseStrongETag(etag: string | undefined): string | undefined {
  if (etag === undefined || hasControlChars(etag)) {
    return undefined;
  }
  const trimmed = etag.trim();
  if (!STRONG_QUOTED_ETAG_PATTERN.test(trimmed)) {
    return undefined;
  }
  return trimmed;
}

/**
 * Validates that an If-Match value is a concrete quoted strong ETag validator
 * (e.g. `"hf1-..."`) using visible ASCII characters only. Rejects empty values,
 * control characters, whitespace inside quotes, weak validators (`W/...`), and
 * unconditional wildcards (`*`) so UI writes always enforce optimistic
 * concurrency.
 */
export function assertStrongIfMatch(ifMatch: string | undefined): string {
  const parsed = parseStrongETag(ifMatch);
  if (parsed === undefined) {
    throw new Error(
      "If-Match must be a quoted strong ETag validator (wildcards, weak tags, and control characters are not permitted)",
    );
  }
  return validateIfMatch(parsed);
}

export function isStrongETag(etag: string | undefined): etag is string {
  return parseStrongETag(etag) !== undefined;
}

function endpointsBasePath(organizationId: string): string {
  return `/organizations/${encodeURIComponent(organizationId)}/endpoints`;
}

function endpointDetailPath(organizationId: string, endpointId: string): string {
  return `${endpointsBasePath(organizationId)}/${encodeURIComponent(endpointId)}`;
}

/**
 * Lists live webhook endpoints for an organization using keyset pagination.
 * Only forwards the backend-supported `cursor` and `page_size` parameters.
 */
export function listEndpoints(
  organizationId: string,
  params: EndpointListQueryParams = {},
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<EndpointListResponse>> {
  const query: Record<string, string | number> = {};
  if (params.cursor !== undefined && params.cursor !== "") {
    query["cursor"] = params.cursor;
  }
  if (
    params.pageSize !== undefined &&
    Number.isInteger(params.pageSize) &&
    params.pageSize >= 1 &&
    params.pageSize <= 100
  ) {
    query["page_size"] = params.pageSize;
  }

  return client.get<EndpointListResponse>(endpointsBasePath(organizationId), {
    ...(Object.keys(query).length > 0 ? { query } : {}),
    ...(signal !== undefined ? { signal } : {}),
  });
}

/**
 * Fetches one live webhook endpoint together with its Contract A strong ETag
 * in `response.headers.etag`.
 */
export function getEndpoint(
  organizationId: string,
  endpointId: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<Endpoint>> {
  return client.get<Endpoint>(endpointDetailPath(organizationId, endpointId), {
    ...(signal !== undefined ? { signal } : {}),
  });
}

/**
 * Creates a new active webhook endpoint. The response contains the one-time
 * `whsec_` signing secret and strong `ETag`; callers must immediately separate
 * `secret` so it never enters query/mutation caches or persistent storage.
 */
export function createEndpoint(
  organizationId: string,
  payload: CreateEndpointRequest,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<CreateEndpointResponse>> {
  return client.post<CreateEndpointResponse>(endpointsBasePath(organizationId), {
    body: payload,
    ...(signal !== undefined ? { signal } : {}),
  });
}

/**
 * Partially updates a live webhook endpoint using Contract A optimistic
 * concurrency (`If-Match` required with a concrete strong ETag). Preserves
 * explicit `description: null` and `http_headers: {}` while omitting undefined
 * fields.
 */
export async function patchEndpoint(
  organizationId: string,
  endpointId: string,
  payload: PatchEndpointRequest,
  ifMatch: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<Endpoint>> {
  const strongIfMatch = assertStrongIfMatch(ifMatch);

  const body: PatchEndpointRequest = {};
  if (payload.name !== undefined) {
    body.name = payload.name;
  }
  if ("description" in payload && payload.description !== undefined) {
    body.description = payload.description;
  }
  if (payload.url !== undefined) {
    body.url = payload.url;
  }
  if (payload.http_headers !== undefined) {
    body.http_headers = payload.http_headers;
  }
  if (payload.status !== undefined) {
    body.status = payload.status;
  }

  if (Object.keys(body).length === 0) {
    throw new Error("PATCH request must include at least one writable field");
  }

  return client.patch<Endpoint>(endpointDetailPath(organizationId, endpointId), {
    body,
    ifMatch: strongIfMatch,
    ...(signal !== undefined ? { signal } : {}),
  });
}

/**
 * Unconditionally soft-deletes a live webhook endpoint without `If-Match`.
 */
export function deleteEndpoint(
  organizationId: string,
  endpointId: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<void>> {
  return client.delete<void>(endpointDetailPath(organizationId, endpointId), {
    ...(signal !== undefined ? { signal } : {}),
  });
}

export type EndpointSubscriptionValidationField =
  | "organization_id"
  | "endpoint_id"
  | "subscription_id"
  | "event_type"
  | "cursor"
  | "page_size";

export type EndpointSubscriptionValidationCode =
  | "invalid_organization_id"
  | "invalid_endpoint_id"
  | "invalid_subscription_id"
  | "invalid_event_type"
  | "invalid_cursor"
  | "invalid_page_size";

/**
 * Client-side preflight validation error raised before any HTTP request is
 * sent for endpoint subscription operations.
 */
export class EndpointSubscriptionValidationError extends Error {
  readonly field: EndpointSubscriptionValidationField;
  readonly code: EndpointSubscriptionValidationCode;

  constructor(
    field: EndpointSubscriptionValidationField,
    code: EndpointSubscriptionValidationCode,
    message: string,
  ) {
    super(message);
    this.name = "EndpointSubscriptionValidationError";
    this.field = field;
    this.code = code;
  }
}

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isValidEndpointSubscription(
  value: unknown,
): value is EndpointSubscription {
  if (!isPlainRecord(value)) {
    return false;
  }
  return (
    typeof value["id"] === "string" &&
    value["id"] !== "" &&
    typeof value["endpoint_id"] === "string" &&
    value["endpoint_id"] !== "" &&
    typeof value["event_type"] === "string" &&
    value["event_type"] !== "" &&
    typeof value["is_active"] === "boolean"
  );
}

function isValidEndpointSubscriptionListResponse(
  value: unknown,
): value is EndpointSubscriptionListResponse {
  if (!isPlainRecord(value) || !Array.isArray(value["subscriptions"])) {
    return false;
  }
  if (
    value["next_cursor"] !== undefined &&
    typeof value["next_cursor"] !== "string"
  ) {
    return false;
  }
  return value["subscriptions"].every((item) =>
    isValidEndpointSubscription(item),
  );
}

function invalidSubscriptionResponseError(
  response: ApiResponse<unknown>,
  detail: string,
): ApiError {
  return new ApiError({
    kind: "invalid_response",
    status: response.status,
    code: "invalid_response",
    title: "Invalid API Response",
    detail,
    type: "about:blank",
    headers: response.headers,
    isProblemDetails: false,
  });
}

function assertCanonicalSubscriptionOrgId(organizationId: string): string {
  if (!isCanonicalUuid(organizationId)) {
    throw new EndpointSubscriptionValidationError(
      "organization_id",
      "invalid_organization_id",
      "Organization ID must be a canonical lowercase UUID.",
    );
  }
  return organizationId;
}

function assertCanonicalSubscriptionEndpointId(endpointId: string): string {
  if (!isCanonicalUuid(endpointId)) {
    throw new EndpointSubscriptionValidationError(
      "endpoint_id",
      "invalid_endpoint_id",
      "Endpoint ID must be a canonical lowercase UUID.",
    );
  }
  return endpointId;
}

function assertCanonicalSubscriptionId(subscriptionId: string): string {
  if (!isCanonicalUuid(subscriptionId)) {
    throw new EndpointSubscriptionValidationError(
      "subscription_id",
      "invalid_subscription_id",
      "Subscription ID must be a canonical lowercase UUID.",
    );
  }
  return subscriptionId;
}

function assertValidSubscriptionEventType(eventType: string): string {
  if (!isValidEventType(eventType)) {
    throw new EndpointSubscriptionValidationError(
      "event_type",
      "invalid_event_type",
      "Event type must be 1 to 160 lowercase characters from a-z, 0-9, '_', '.' and '-'.",
    );
  }
  return eventType;
}

export type EndpointSubscriptionListParamsValidationResult =
  | { readonly ok: true; readonly params: EndpointSubscriptionListQueryParams }
  | { readonly ok: false; readonly error: EndpointSubscriptionValidationError };

/**
 * Strictly validates optional query parameters for listing endpoint
 * subscriptions (`cursor` and `page_size`) without sending unsupported keys.
 */
export function tryValidateEndpointSubscriptionListParams(
  params: EndpointSubscriptionListQueryParams = {},
): EndpointSubscriptionListParamsValidationResult {
  let cursor: string | undefined;
  if (params.cursor !== undefined && params.cursor !== "") {
    if (
      hasControlChars(params.cursor) ||
      utf8Encoder.encode(params.cursor).byteLength >
        MAX_ENDPOINT_SUBSCRIPTION_CURSOR_BYTES
    ) {
      return {
        ok: false,
        error: new EndpointSubscriptionValidationError(
          "cursor",
          "invalid_cursor",
          "Pagination cursor is invalid.",
        ),
      };
    }
    cursor = params.cursor;
  }

  let pageSize: number | undefined;
  if (params.pageSize !== undefined) {
    if (
      !Number.isInteger(params.pageSize) ||
      params.pageSize < MIN_ENDPOINT_SUBSCRIPTION_PAGE_SIZE ||
      params.pageSize > MAX_ENDPOINT_SUBSCRIPTION_PAGE_SIZE
    ) {
      return {
        ok: false,
        error: new EndpointSubscriptionValidationError(
          "page_size",
          "invalid_page_size",
          `Page size must be an integer between ${MIN_ENDPOINT_SUBSCRIPTION_PAGE_SIZE} and ${MAX_ENDPOINT_SUBSCRIPTION_PAGE_SIZE}.`,
        ),
      };
    }
    pageSize = params.pageSize;
  }

  return {
    ok: true,
    params: {
      ...(cursor !== undefined ? { cursor } : {}),
      ...(pageSize !== undefined ? { pageSize } : {}),
    },
  };
}

function endpointSubscriptionsPath(
  organizationId: string,
  endpointId: string,
): string {
  return `${endpointDetailPath(organizationId, endpointId)}/subscriptions`;
}

function endpointSubscriptionDetailPath(
  organizationId: string,
  endpointId: string,
  subscriptionId: string,
): string {
  return `${endpointSubscriptionsPath(organizationId, endpointId)}/${encodeURIComponent(subscriptionId)}`;
}

/**
 * Lists active and inactive event-type subscriptions for a live endpoint using
 * `(event_type ASC, id ASC)` keyset pagination:
 * `GET /v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions`.
 */
export async function listEndpointSubscriptions(
  organizationId: string,
  endpointId: string,
  params: EndpointSubscriptionListQueryParams = {},
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<EndpointSubscriptionListResponse>> {
  const validOrgId = assertCanonicalSubscriptionOrgId(organizationId);
  const validEndpointId = assertCanonicalSubscriptionEndpointId(endpointId);
  const validation = tryValidateEndpointSubscriptionListParams(params);
  if (!validation.ok) {
    throw validation.error;
  }

  const query: Record<string, string | number> = {};
  if (validation.params.cursor !== undefined) {
    query["cursor"] = validation.params.cursor;
  }
  if (validation.params.pageSize !== undefined) {
    query["page_size"] = validation.params.pageSize;
  }

  const response = await client.get<EndpointSubscriptionListResponse>(
    endpointSubscriptionsPath(validOrgId, validEndpointId),
    {
      ...(Object.keys(query).length > 0 ? { query } : {}),
      ...(signal !== undefined ? { signal } : {}),
    },
  );

  if (!isValidEndpointSubscriptionListResponse(response.data)) {
    throw invalidSubscriptionResponseError(
      response,
      "Received a malformed endpoint subscriptions list response.",
    );
  }
  return response;
}

/**
 * Creates a new exact-match event-type subscription (`201 Created` with
 * `Location`) or reactivates a previously deactivated rule (`200 OK`):
 * `POST /v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions`.
 */
export async function createEndpointSubscription(
  organizationId: string,
  endpointId: string,
  payload: CreateEndpointSubscriptionRequest,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<EndpointSubscription>> {
  const validOrgId = assertCanonicalSubscriptionOrgId(organizationId);
  const validEndpointId = assertCanonicalSubscriptionEndpointId(endpointId);
  const validEventType = assertValidSubscriptionEventType(payload.event_type);

  const response = await client.post<EndpointSubscription>(
    endpointSubscriptionsPath(validOrgId, validEndpointId),
    {
      body: { event_type: validEventType } satisfies CreateEndpointSubscriptionRequest,
      ...(signal !== undefined ? { signal } : {}),
    },
  );

  if (
    (response.status !== 201 && response.status !== 200) ||
    !isValidEndpointSubscription(response.data)
  ) {
    throw invalidSubscriptionResponseError(
      response,
      "Received a malformed endpoint subscription response.",
    );
  }
  return response;
}

/**
 * Soft-deactivates an endpoint event-type subscription (`is_active: false`) and
 * returns the updated representation (`200 OK`, idempotent if already inactive):
 * `DELETE /v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions/{subscription_id}`.
 */
export async function deactivateEndpointSubscription(
  organizationId: string,
  endpointId: string,
  subscriptionId: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<EndpointSubscription>> {
  const validOrgId = assertCanonicalSubscriptionOrgId(organizationId);
  const validEndpointId = assertCanonicalSubscriptionEndpointId(endpointId);
  const validSubscriptionId = assertCanonicalSubscriptionId(subscriptionId);

  const response = await client.delete<EndpointSubscription>(
    endpointSubscriptionDetailPath(
      validOrgId,
      validEndpointId,
      validSubscriptionId,
    ),
    {
      ...(signal !== undefined ? { signal } : {}),
    },
  );

  if (
    response.status !== 200 ||
    !isValidEndpointSubscription(response.data) ||
    response.data.is_active !== false
  ) {
    throw invalidSubscriptionResponseError(
      response,
      "Received a malformed deactivated endpoint subscription response.",
    );
  }
  return response;
}

function endpointTestPath(organizationId: string, endpointId: string): string {
  return `${endpointDetailPath(organizationId, endpointId)}/test`;
}

function endpointSecretRotatePath(
  organizationId: string,
  endpointId: string,
): string {
  return `${endpointDetailPath(organizationId, endpointId)}/secret/rotate`;
}

function isValidEndpointTestResponse(
  value: unknown,
): value is EndpointTestResponse {
  if (!isPlainRecord(value)) {
    return false;
  }
  return (
    isCanonicalUuid(value["event_id"]) &&
    isCanonicalUuid(value["delivery_id"]) &&
    isCanonicalUuid(value["endpoint_id"]) &&
    value["event_type"] === "hookflow.endpoint.test" &&
    value["status"] === "accepted" &&
    typeof value["created_at"] === "string" &&
    value["created_at"] !== ""
  );
}

function isValidRotateEndpointSecretResponse(
  value: unknown,
): value is RotateEndpointSecretResponse {
  if (!isPlainRecord(value)) {
    return false;
  }
  return typeof value["secret"] === "string" && value["secret"] !== "";
}

/**
 * Enqueues an asynchronous synthetic test delivery (`hookflow.endpoint.test`)
 * for an active endpoint:
 * `POST /v1/organizations/{organization_id}/endpoints/{endpoint_id}/test`.
 *
 * - Requires a valid `Idempotency-Key` header.
 * - Sends no request body and no `If-Match` header.
 * - Validates `202 Accepted` and response UUIDs/constants strictly; ignores the
 *   backend `Location` header (which targets the legacy Bearer-only route).
 */
export async function testEndpoint(
  organizationId: string,
  endpointId: string,
  idempotencyKey: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<EndpointTestResponse>> {
  const validOrgId = assertCanonicalSubscriptionOrgId(organizationId);
  const validEndpointId = assertCanonicalSubscriptionEndpointId(endpointId);
  const validKey = validateIdempotencyKey(idempotencyKey);

  const response = await client.post<EndpointTestResponse>(
    endpointTestPath(validOrgId, validEndpointId),
    {
      idempotencyKey: validKey,
      ...(signal !== undefined ? { signal } : {}),
    },
  );

  if (
    response.status !== 202 ||
    !isValidEndpointTestResponse(response.data)
  ) {
    throw invalidSubscriptionResponseError(
      response,
      "Received a malformed endpoint test ping response.",
    );
  }
  return response;
}

/**
 * Immediately rotates an endpoint's signing secret subject to Contract A
 * optimistic concurrency (`If-Match` concrete strong ETag required):
 * `POST /v1/organizations/{organization_id}/endpoints/{endpoint_id}/secret/rotate`.
 *
 * - Sends no request body and no `Idempotency-Key`.
 * - Callers MUST immediately separate `response.data.secret` so plaintext never
 *   enters TanStack Query caches, router state, logs, or browser storage.
 */
export async function rotateEndpointSecret(
  organizationId: string,
  endpointId: string,
  ifMatch: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<RotateEndpointSecretResponse>> {
  const validOrgId = assertCanonicalSubscriptionOrgId(organizationId);
  const validEndpointId = assertCanonicalSubscriptionEndpointId(endpointId);
  const strongIfMatch = assertStrongIfMatch(ifMatch);

  const response = await client.post<RotateEndpointSecretResponse>(
    endpointSecretRotatePath(validOrgId, validEndpointId),
    {
      ifMatch: strongIfMatch,
      ...(signal !== undefined ? { signal } : {}),
    },
  );

  if (
    response.status !== 200 ||
    !isValidRotateEndpointSecretResponse(response.data)
  ) {
    throw invalidSubscriptionResponseError(
      response,
      "Received a malformed endpoint secret rotation response.",
    );
  }
  return response;
}
