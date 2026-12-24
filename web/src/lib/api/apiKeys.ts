import type { ApiKeyStatusFilter } from "../auth/queryKeys.ts";
import {
  apiClient,
  type ApiClient,
  type ApiResponse,
  type components,
} from "./index.ts";

export type ApiKey = components["schemas"]["APIKey"];
export type ApiKeyListResponse = components["schemas"]["APIKeyListResponse"];
export type CreateApiKeyRequest = components["schemas"]["CreateAPIKeyRequest"];
export type CreateApiKeyResponse =
  components["schemas"]["CreateAPIKeyResponse"];
export type { ApiKeyStatusFilter };

export const DEFAULT_API_KEY_STATUS_FILTER: ApiKeyStatusFilter = "all";

/**
 * Exact 12 API key scopes enforced by the HookFlow backend
 * (internal/modules/apikey/scopes.go).
 */
export const API_KEY_SCOPES = [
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
] as const;

export type ApiKeyScope = (typeof API_KEY_SCOPES)[number];

export interface ApiKeyScopeDefinition {
  readonly scope: ApiKeyScope;
  readonly label: string;
  readonly description: string;
  readonly implies?: readonly ApiKeyScope[];
}

export const API_KEY_SCOPE_DEFINITIONS: readonly ApiKeyScopeDefinition[] = [
  {
    scope: "events:write",
    label: "Ingest events",
    description: "Accept webhook events for delivery.",
  },
  {
    scope: "endpoints:read",
    label: "Read endpoints",
    description: "List and inspect webhook endpoints and subscriptions.",
  },
  {
    scope: "endpoints:write",
    label: "Manage endpoints",
    description:
      "Create, update, pause, activate, test, and delete endpoints and subscriptions.",
    implies: ["endpoints:read"],
  },
  {
    scope: "endpoints:secrets:rotate",
    label: "Rotate endpoint secrets",
    description: "Rotate webhook endpoint signing secrets.",
  },
  {
    scope: "billing:read",
    label: "Read billing",
    description: "View organization subscription and plan metadata.",
  },
  {
    scope: "billing:write",
    label: "Manage billing",
    description: "Update organization subscription and plan settings.",
    implies: ["billing:read"],
  },
  {
    scope: "deliveries:read",
    label: "Read deliveries",
    description: "Inspect events, deliveries, and delivery attempts.",
  },
  {
    scope: "deliveries:retry",
    label: "Retry deliveries",
    description: "Trigger single and bulk manual delivery retries.",
  },
  {
    scope: "operations:read",
    label: "Read operations",
    description: "View operational overview and endpoint health metrics.",
  },
  {
    scope: "audit:read",
    label: "Read audit logs",
    description: "Read organization security and governance audit logs.",
  },
  {
    scope: "api_keys:read",
    label: "Read API keys",
    description: "List and inspect non-secret API key metadata.",
  },
  {
    scope: "api_keys:write",
    label: "Manage API keys",
    description:
      "Create and revoke organization API keys within caller scope permissions.",
    implies: ["api_keys:read"],
  },
] as const;

const SUPPORTED_SCOPE_SET: ReadonlySet<string> = new Set<string>(
  API_KEY_SCOPES,
);

export function isSupportedApiKeyScope(value: string): value is ApiKeyScope {
  return SUPPORTED_SCOPE_SET.has(value);
}

export type ApiKeyLifecycleState = "active" | "expired" | "revoked";

/**
 * Classifies an API key's lifecycle state deterministically against an
 * explicit reference timestamp (milliseconds since epoch or Date).
 *
 * - Revoked takes precedence whenever `revoked_at` is present.
 * - Expired means not revoked and `expires_at <= referenceTime`.
 * - Active means not revoked and not expired.
 */
export function getApiKeyLifecycleState(
  apiKey: Pick<ApiKey, "revoked_at" | "expires_at">,
  referenceTime: Date | number,
): ApiKeyLifecycleState {
  if (typeof apiKey.revoked_at === "string" && apiKey.revoked_at !== "") {
    return "revoked";
  }

  if (typeof apiKey.expires_at === "string" && apiKey.expires_at !== "") {
    const expiresAtMs = Date.parse(apiKey.expires_at);
    const refMs =
      typeof referenceTime === "number"
        ? referenceTime
        : referenceTime.getTime();
    if (
      Number.isFinite(expiresAtMs) &&
      Number.isFinite(refMs) &&
      expiresAtMs <= refMs
    ) {
      return "expired";
    }
  }

  return "active";
}

/**
 * Reports whether an API key has not yet been revoked. Both active and
 * expired-but-unrevoked keys remain revocable via DELETE.
 */
export function isApiKeyRevocable(apiKey: Pick<ApiKey, "revoked_at">): boolean {
  return typeof apiKey.revoked_at !== "string" || apiKey.revoked_at === "";
}

export interface ApiKeyListQueryParams {
  readonly status?: ApiKeyStatusFilter | undefined;
  readonly cursor?: string | undefined;
  readonly pageSize?: number | undefined;
}

export const MIN_API_KEY_PAGE_SIZE = 1;
export const MAX_API_KEY_PAGE_SIZE = 100;

/**
 * Normalizes an optional page size to the backend-supported integer range
 * (1–100). Out-of-range or non-integer values normalize to `undefined` so
 * React Query cache keys and HTTP query strings stay consistent.
 */
export function normalizeApiKeyPageSize(
  pageSize: number | undefined,
): number | undefined {
  if (
    typeof pageSize !== "number" ||
    !Number.isInteger(pageSize) ||
    pageSize < MIN_API_KEY_PAGE_SIZE ||
    pageSize > MAX_API_KEY_PAGE_SIZE
  ) {
    return undefined;
  }
  return pageSize;
}

const VALID_STATUS_FILTERS: ReadonlySet<string> = new Set<ApiKeyStatusFilter>([
  "active",
  "revoked",
  "all",
]);

export function normalizeApiKeyStatusFilter(
  status: ApiKeyStatusFilter | undefined,
): ApiKeyStatusFilter {
  return status !== undefined && VALID_STATUS_FILTERS.has(status)
    ? status
    : DEFAULT_API_KEY_STATUS_FILTER;
}

function apiKeysBasePath(organizationId: string): string {
  return `/organizations/${encodeURIComponent(organizationId)}/api-keys`;
}

function apiKeyDetailPath(organizationId: string, apiKeyId: string): string {
  return `${apiKeysBasePath(organizationId)}/${encodeURIComponent(apiKeyId)}`;
}

/**
 * Lists organization API keys (metadata only) using keyset pagination ordered
 * newest-first (`created_at DESC, id DESC`). Defaults status filter to `all`.
 */
export function listApiKeys(
  organizationId: string,
  params: ApiKeyListQueryParams = {},
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<ApiKeyListResponse>> {
  const status = normalizeApiKeyStatusFilter(params.status);
  const pageSize = normalizeApiKeyPageSize(params.pageSize);

  const query: Record<string, string | number> = {
    status,
  };
  if (params.cursor !== undefined && params.cursor !== "") {
    query["cursor"] = params.cursor;
  }
  if (pageSize !== undefined) {
    query["page_size"] = pageSize;
  }

  return client.get<ApiKeyListResponse>(apiKeysBasePath(organizationId), {
    query,
    ...(signal !== undefined ? { signal } : {}),
  });
}

/**
 * Fetches non-secret metadata for a single organization API key.
 */
export function getApiKey(
  organizationId: string,
  apiKeyId: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<ApiKey>> {
  return client.get<ApiKey>(apiKeyDetailPath(organizationId, apiKeyId), {
    ...(signal !== undefined ? { signal } : {}),
  });
}

/**
 * Mints a new organization API key (HTTP 201). The returned `api_key` field is
 * a one-time secret that callers must strip immediately and never retain in
 * QueryCache, MutationCache, storage, URLs, or logs.
 */
export function createApiKey(
  organizationId: string,
  payload: CreateApiKeyRequest,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<CreateApiKeyResponse>> {
  return client.post<CreateApiKeyResponse>(apiKeysBasePath(organizationId), {
    body: payload,
    ...(signal !== undefined ? { signal } : {}),
  });
}

/**
 * Idempotently revokes an organization API key (HTTP 200 with revoked metadata).
 */
export function revokeApiKey(
  organizationId: string,
  apiKeyId: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<ApiKey>> {
  return client.delete<ApiKey>(apiKeyDetailPath(organizationId, apiKeyId), {
    ...(signal !== undefined ? { signal } : {}),
  });
}
