import type { QueryKey } from "@tanstack/react-query";

import type { components } from "../api/index.ts";

export type DeliveryStateFilter = components["schemas"]["DeliveryState"];
export type AuditActorTypeFilter = components["schemas"]["AuditActorType"];
export type AuditTargetTypeFilter = components["schemas"]["AuditTargetType"];
export type ApiKeyStatusFilter = "active" | "revoked" | "all";

export interface PaginationKeyParams {
  readonly cursor?: string | undefined;
  readonly pageSize?: number | undefined;
}

export type EndpointListKeyParams = PaginationKeyParams;
export type EndpointSubscriptionsKeyParams = PaginationKeyParams;

export interface ApiKeyListKeyParams extends PaginationKeyParams {
  readonly status?: ApiKeyStatusFilter | undefined;
}

export interface EventListKeyParams extends PaginationKeyParams {
  readonly type?: string | undefined;
  readonly endpointId?: string | undefined;
  readonly receivedFrom?: string | undefined;
  readonly receivedTo?: string | undefined;
}

export interface DeliveryListKeyParams extends PaginationKeyParams {
  readonly eventId?: string | undefined;
  readonly endpointId?: string | undefined;
  readonly state?: DeliveryStateFilter | undefined;
  readonly createdFrom?: string | undefined;
  readonly createdTo?: string | undefined;
}

export type DeliveryAttemptsKeyParams = PaginationKeyParams;

export interface AuditLogListKeyParams extends PaginationKeyParams {
  readonly action?: string | undefined;
  readonly actorType?: AuditActorTypeFilter | undefined;
  readonly actorId?: string | undefined;
  readonly targetType?: AuditTargetTypeFilter | undefined;
  readonly targetId?: string | undefined;
  readonly occurredFrom?: string | undefined;
  readonly occurredTo?: string | undefined;
}

type NormalizedKeyParams = Readonly<Record<string, string | number>>;

/**
 * Produces a deterministic, non-sensitive parameter object for query keys by
 * omitting undefined/empty entries and sorting keys canonically.
 */
function normalizeKeyParams(params?: object): NormalizedKeyParams {
  if (params === undefined) {
    return {};
  }
  const entries = Object.entries(params)
    .filter(
      (entry): entry is [string, string | number] =>
        (typeof entry[1] === "string" && entry[1] !== "") ||
        (typeof entry[1] === "number" && Number.isFinite(entry[1])),
    )
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  return Object.fromEntries(entries);
}

export const authKeys = {
  all: ["auth"] as const,
  me: ["auth", "me"] as const,
  sessions: ["auth", "sessions"] as const,
} as const;

export const orgKeys = {
  all: ["org"] as const,
  scope: (orgId: string) => ["org", orgId] as const,

  endpoints: (orgId: string, params?: EndpointListKeyParams) =>
    params === undefined
      ? (["org", orgId, "endpoints"] as const)
      : (["org", orgId, "endpoints", "list", normalizeKeyParams(params)] as const),
  endpointDetail: (orgId: string, endpointId: string) =>
    ["org", orgId, "endpoints", "detail", endpointId] as const,
  endpointSubscriptions: (
    orgId: string,
    endpointId: string,
    params?: EndpointSubscriptionsKeyParams,
  ) =>
    params === undefined
      ? ([
          "org",
          orgId,
          "endpoints",
          "detail",
          endpointId,
          "subscriptions",
        ] as const)
      : ([
          "org",
          orgId,
          "endpoints",
          "detail",
          endpointId,
          "subscriptions",
          normalizeKeyParams(params),
        ] as const),

  apiKeys: (orgId: string, params?: ApiKeyListKeyParams) =>
    params === undefined
      ? (["org", orgId, "api-keys"] as const)
      : (["org", orgId, "api-keys", "list", normalizeKeyParams(params)] as const),
  apiKeyDetail: (orgId: string, apiKeyId: string) =>
    ["org", orgId, "api-keys", "detail", apiKeyId] as const,

  events: (orgId: string, params?: EventListKeyParams) =>
    params === undefined
      ? (["org", orgId, "events"] as const)
      : (["org", orgId, "events", "list", normalizeKeyParams(params)] as const),
  eventDetail: (orgId: string, eventId: string) =>
    ["org", orgId, "events", "detail", eventId] as const,

  deliveries: (orgId: string, params?: DeliveryListKeyParams) =>
    params === undefined
      ? (["org", orgId, "deliveries"] as const)
      : ([
          "org",
          orgId,
          "deliveries",
          "list",
          normalizeKeyParams(params),
        ] as const),
  deliveryDetail: (orgId: string, deliveryId: string) =>
    ["org", orgId, "deliveries", "detail", deliveryId] as const,
  deliveryAttempts: (
    orgId: string,
    deliveryId: string,
    params?: DeliveryAttemptsKeyParams,
  ) =>
    params === undefined
      ? ([
          "org",
          orgId,
          "deliveries",
          "detail",
          deliveryId,
          "attempts",
        ] as const)
      : ([
          "org",
          orgId,
          "deliveries",
          "detail",
          deliveryId,
          "attempts",
          normalizeKeyParams(params),
        ] as const),

  auditLogs: (orgId: string, params?: AuditLogListKeyParams) =>
    params === undefined
      ? (["org", orgId, "audit-logs"] as const)
      : ([
          "org",
          orgId,
          "audit-logs",
          "list",
          normalizeKeyParams(params),
        ] as const),
} as const;

export function isAuthQueryKey(queryKey: QueryKey): boolean {
  return queryKey[0] === "auth";
}

export function isOrgQueryKey(queryKey: QueryKey): boolean {
  return queryKey[0] === "org";
}
