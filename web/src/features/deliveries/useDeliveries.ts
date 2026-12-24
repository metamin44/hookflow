import {
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useSyncExternalStore,
} from "react";
import {
  CancelledError,
  useQuery,
  useQueryClient,
  type QueryClient,
} from "@tanstack/react-query";

import {
  shouldRetryQuery,
  type SessionMutationContext,
} from "../../app/queryClient.ts";
import { useApiClient } from "../../context/ApiClientContext.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import {
  DEFAULT_DELIVERY_PAGE_SIZE,
  getDelivery,
  isDeliveryManuallyRetryable,
  isStrictNonEmptyIdentifier,
  listDeliveries,
  listDeliveryAttempts,
  normalizeDeliveryAttemptsParams,
  normalizeDeliveryListParams,
  normalizeDeliveryPageSize,
  parseRetryDeliveryResult,
  retryDelivery,
  type AttemptListResponse,
  type DeliveryAttemptsQueryParams,
  type DeliveryDetail,
  type DeliveryListFilters,
  type DeliveryListQueryParams,
  type DeliveryListResponse,
  type DeliverySummary,
  type RetryDeliveryMutationResult,
} from "../../lib/api/deliveries.ts";
import { createIdempotencyKey, isApiError } from "../../lib/api/index.ts";
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import { useSessionMutation } from "../../lib/auth/useSessionMutation.ts";
import {
  useOrgKeysetPagination,
  type KeysetPaginationState,
} from "../../lib/pagination/useKeysetPagination.ts";

export const DEFAULT_DELIVERIES_PAGE_SIZE = DEFAULT_DELIVERY_PAGE_SIZE;

/**
 * Maximum number of unresolved (`pending` or `uncertain`) retry idempotency
 * keys retained in memory per application session (`QueryClient`). The store
 * fails closed rather than silently evicting an unresolved key.
 */
export const MAX_RETAINED_RETRY_KEYS = 200;

export type RetryKeyState = "idle" | "pending" | "uncertain";

interface RetryKeyEntry {
  readonly organizationId: string;
  readonly sessionEpoch: number;
  readonly deliveryId: string;
  readonly key: string;
  status: "pending" | "uncertain";
}

interface SessionRetryKeyStore {
  readonly entries: Map<string, RetryKeyEntry>;
  readonly listeners: Set<() => void>;
  version: number;
}

/**
 * Session-scoped in-memory store bound to the application's `QueryClient`
 * instance (`WeakMap` ensures automatic GC and zero cross-test pollution).
 *
 * - Keys survive route component unmount/remount within the same SPA session.
 * - Never persisted to `localStorage`, `sessionStorage`, or cookies.
 * - Limitation: because this store is strictly in-memory, retained uncertain
 *   keys cannot survive a full browser page reload.
 */
const sessionRetryKeyStores = new WeakMap<QueryClient, SessionRetryKeyStore>();

function getRetryKeyStore(queryClient: QueryClient): SessionRetryKeyStore {
  let store = sessionRetryKeyStores.get(queryClient);
  if (store === undefined) {
    store = {
      entries: new Map<string, RetryKeyEntry>(),
      listeners: new Set<() => void>(),
      version: 0,
    };
    sessionRetryKeyStores.set(queryClient, store);
  }
  return store;
}

function notifyRetryKeyStore(store: SessionRetryKeyStore): void {
  store.version += 1;
  for (const listener of store.listeners) {
    listener();
  }
}

function buildRetryStoreKey(
  organizationId: string,
  sessionEpoch: number,
  deliveryId: string,
): string {
  return `${organizationId.length}:${organizationId}|${sessionEpoch}|${deliveryId.length}:${deliveryId}`;
}

function pruneStaleRetryKeys(
  store: SessionRetryKeyStore,
  activeOrganizationId: string | undefined,
  sessionEpoch: number,
  clearAll = false,
): boolean {
  if (store.entries.size === 0) {
    return false;
  }
  let changed = false;
  for (const [compositeKey, entry] of store.entries) {
    if (
      clearAll ||
      activeOrganizationId === undefined ||
      activeOrganizationId === "" ||
      entry.organizationId !== activeOrganizationId ||
      entry.sessionEpoch !== sessionEpoch
    ) {
      store.entries.delete(compositeKey);
      changed = true;
    }
  }
  if (changed) {
    notifyRetryKeyStore(store);
  }
  return changed;
}

export interface DeliveryQueryOptions {
  readonly enabled?: boolean;
}

/**
 * Query-level retry wrapper for Delivery read queries: never retries a
 * `CancelledError` raised by session/org transition guards, while delegating
 * all other errors to the shared `shouldRetryQuery` policy.
 */
function shouldRetryDeliveryQuery(
  failureCount: number,
  error: unknown,
): boolean {
  if (error instanceof CancelledError) {
    return false;
  }
  return shouldRetryQuery(failureCount, error);
}

/**
 * Cancels the exact in-flight delivery query via TanStack Query's revert path
 * (restoring prior cached data or pending state and `fetchStatus: "idle"`
 * without entering a spurious error state) and aborts `queryFn` with a
 * reverting `CancelledError`.
 *
 * When `signal.aborted` is already `true`, this fetch has already been
 * cancelled or superseded (e.g. by a newer fetch for the same `queryKey` after
 * a session epoch rotation), so `queryClient.cancelQueries` MUST NOT be called
 * or it would cancel the newer active fetch.
 */
function cancelStaleDeliveryQuery(
  queryClient: QueryClient,
  queryKey: readonly unknown[],
  signal: AbortSignal,
): never {
  if (!signal.aborted) {
    void queryClient.cancelQueries({ queryKey, exact: true });
  }
  throw new CancelledError({ revert: true });
}

/**
 * Organization-scoped deliveries list query
 * (`GET /v1/organizations/{organization_id}/deliveries`).
 *
 * - The active `organizationId` is explicitly bound in both the URL path and
 *   the React Query key.
 * - `refetchOnWindowFocus` is explicitly disabled (manual refresh only).
 * - Captured `(sessionEpoch, organizationId)` and transition state are checked
 *   before sending and before accepting results so stale/transition-window
 *   responses are cancelled rather than cached.
 */
export function useDeliveriesListQuery(
  organizationId: string | undefined,
  params: DeliveryListQueryParams = {},
  options: DeliveryQueryOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, isCurrentSessionContext } = useAuth();
  const { canQueryOrganization, isTransitioning } = useOrganization();
  const normalized = normalizeDeliveryListParams(params);
  const queryKey = orgKeys.deliveries(organizationId ?? "", normalized);

  const isTransitioningRef = useRef(isTransitioning);
  useLayoutEffect(() => {
    isTransitioningRef.current = isTransitioning;
  }, [isTransitioning]);

  const isEnabled =
    (options.enabled ?? true) &&
    isStrictNonEmptyIdentifier(organizationId) &&
    canQueryOrganization(organizationId);

  return useQuery<DeliveryListResponse, Error>({
    queryKey,
    enabled: isEnabled,
    refetchOnWindowFocus: false,
    retry: shouldRetryDeliveryQuery,
    queryFn: async ({ signal }) => {
      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId: organizationId as string,
      };
      if (
        signal.aborted ||
        isTransitioningRef.current ||
        !isCurrentSessionContext(capturedContext)
      ) {
        cancelStaleDeliveryQuery(queryClient, queryKey, signal);
      }
      const response = await listDeliveries(
        capturedContext.organizationId as string,
        normalized,
        client,
        signal,
      );
      if (
        signal.aborted ||
        isTransitioningRef.current ||
        !isCurrentSessionContext(capturedContext)
      ) {
        cancelStaleDeliveryQuery(queryClient, queryKey, signal);
      }
      return response.data;
    },
  });
}

export interface UseDeliveriesPaginationOptions extends DeliveryListFilters {
  readonly pageSize?: number | undefined;
}

/**
 * Keyset pagination state for
 * `GET /v1/organizations/{organization_id}/deliveries`, synchronously
 * resetting whenever the active organization, sessionEpoch, or any supported
 * filter changes.
 */
export function useDeliveriesPagination(
  options: UseDeliveriesPaginationOptions = {},
): KeysetPaginationState {
  const normalized = normalizeDeliveryListParams(options);
  const filters = useMemo(
    () => ({
      eventId: normalized.eventId,
      endpointId: normalized.endpointId,
      state: normalized.state,
      createdFrom: normalized.createdFrom,
      createdTo: normalized.createdTo,
      pageSize: normalized.pageSize,
    }),
    [
      normalized.createdFrom,
      normalized.createdTo,
      normalized.endpointId,
      normalized.eventId,
      normalized.pageSize,
      normalized.state,
    ],
  );
  return useOrgKeysetPagination(filters);
}

/**
 * Organization-scoped delivery detail query
 * (`GET /v1/organizations/{organization_id}/deliveries/{delivery_id}`).
 * Manual refresh only (`refetchOnWindowFocus: false`); cancels results settling
 * after a known transition or context change.
 */
export function useDeliveryDetailQuery(
  organizationId: string | undefined,
  deliveryId: string | undefined,
  options: DeliveryQueryOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, isCurrentSessionContext } = useAuth();
  const { canQueryOrganization, isTransitioning } = useOrganization();
  const queryKey = orgKeys.deliveryDetail(
    organizationId ?? "",
    deliveryId ?? "",
  );

  const isTransitioningRef = useRef(isTransitioning);
  useLayoutEffect(() => {
    isTransitioningRef.current = isTransitioning;
  }, [isTransitioning]);

  const isEnabled =
    (options.enabled ?? true) &&
    isStrictNonEmptyIdentifier(organizationId) &&
    isStrictNonEmptyIdentifier(deliveryId) &&
    canQueryOrganization(organizationId);

  return useQuery<DeliveryDetail, Error>({
    queryKey,
    enabled: isEnabled,
    refetchOnWindowFocus: false,
    retry: shouldRetryDeliveryQuery,
    queryFn: async ({ signal }) => {
      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId: organizationId as string,
      };
      if (
        signal.aborted ||
        isTransitioningRef.current ||
        !isCurrentSessionContext(capturedContext)
      ) {
        cancelStaleDeliveryQuery(queryClient, queryKey, signal);
      }
      const response = await getDelivery(
        capturedContext.organizationId as string,
        deliveryId as string,
        client,
        signal,
      );
      if (
        signal.aborted ||
        isTransitioningRef.current ||
        !isCurrentSessionContext(capturedContext)
      ) {
        cancelStaleDeliveryQuery(queryClient, queryKey, signal);
      }
      return response.data;
    },
  });
}

/**
 * Organization-scoped delivery attempts query
 * (`GET /v1/organizations/{organization_id}/deliveries/{delivery_id}/attempts`,
 * oldest-first). Manual refresh only (`refetchOnWindowFocus: false`); cancels
 * results settling after a known transition or context change.
 */
export function useDeliveryAttemptsQuery(
  organizationId: string | undefined,
  deliveryId: string | undefined,
  params: DeliveryAttemptsQueryParams = {},
  options: DeliveryQueryOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, isCurrentSessionContext } = useAuth();
  const { canQueryOrganization, isTransitioning } = useOrganization();
  const normalized = normalizeDeliveryAttemptsParams(params);
  const queryKey = orgKeys.deliveryAttempts(
    organizationId ?? "",
    deliveryId ?? "",
    normalized,
  );

  const isTransitioningRef = useRef(isTransitioning);
  useLayoutEffect(() => {
    isTransitioningRef.current = isTransitioning;
  }, [isTransitioning]);

  const isEnabled =
    (options.enabled ?? true) &&
    isStrictNonEmptyIdentifier(organizationId) &&
    isStrictNonEmptyIdentifier(deliveryId) &&
    canQueryOrganization(organizationId);

  return useQuery<AttemptListResponse, Error>({
    queryKey,
    enabled: isEnabled,
    refetchOnWindowFocus: false,
    retry: shouldRetryDeliveryQuery,
    queryFn: async ({ signal }) => {
      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId: organizationId as string,
      };
      if (
        signal.aborted ||
        isTransitioningRef.current ||
        !isCurrentSessionContext(capturedContext)
      ) {
        cancelStaleDeliveryQuery(queryClient, queryKey, signal);
      }
      const response = await listDeliveryAttempts(
        capturedContext.organizationId as string,
        deliveryId as string,
        normalized,
        client,
        signal,
      );
      if (
        signal.aborted ||
        isTransitioningRef.current ||
        !isCurrentSessionContext(capturedContext)
      ) {
        cancelStaleDeliveryQuery(queryClient, queryKey, signal);
      }
      return response.data;
    },
  });
}

/**
 * Keyset pagination state for
 * `GET /v1/organizations/{organization_id}/deliveries/{delivery_id}/attempts`,
 * synchronously resetting whenever the active organization, sessionEpoch,
 * deliveryId, or pageSize changes.
 */
export function useDeliveryAttemptsPagination(
  deliveryId: string | undefined,
  pageSize?: number,
): KeysetPaginationState {
  const normalizedPageSize = normalizeDeliveryPageSize(pageSize);
  const filters = useMemo(
    () => ({
      deliveryId: isStrictNonEmptyIdentifier(deliveryId)
        ? deliveryId
        : undefined,
      pageSize: normalizedPageSize,
    }),
    [deliveryId, normalizedPageSize],
  );
  return useOrgKeysetPagination(filters);
}

export interface RetryDeliveryVariables {
  readonly delivery: Pick<DeliverySummary, "id" | "state" | "in_progress">;
  readonly idempotencyKey?: string;
}

export interface UseRetryDeliveryMutationOptions {
  readonly onRetried?: (result: RetryDeliveryMutationResult) => void;
  /**
   * Optional upper bound on unresolved retry keys retained in memory for this
   * session (defaults to `MAX_RETAINED_RETRY_KEYS = 200`).
   */
  readonly maxRetainedKeys?: number;
}

function isAbortError(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    "name" in error &&
    (error as { readonly name: unknown }).name === "AbortError"
  );
}

/**
 * Returns true when a retry failure leaves server-side creation uncertain:
 * - Network failure (`kind === "network"`)
 * - Malformed or incomplete success response (`kind === "invalid_response"`)
 * - HTTP 5xx server error (`status >= 500`)
 * - HTTP 408 Request Timeout (`status === 408`)
 * - Aborted request (`AbortError`) that may already have reached the server
 *
 * Definite 4xx rejections (400, 401, 403, 404, 405, 409, 429) return `false`.
 */
export function isUncertainRetryOutcome(error: unknown): boolean {
  if (isAbortError(error)) {
    return true;
  }
  if (!isApiError(error)) {
    return false;
  }
  return (
    error.kind === "network" ||
    error.kind === "invalid_response" ||
    error.status === 408 ||
    error.status >= 500
  );
}

/**
 * Triggers a manual single-delivery retry
 * (`POST /v1/organizations/{organization_id}/deliveries/{delivery_id}/retry`)
 * creating a new `pending` delivery generation without mutating the source
 * delivery.
 *
 * - Enforces fail-closed preflight checks for active organization/session
 *   context, organization transition state, `canRetryDeliveries` capability,
 *   strict `delivery.id` validation, and `failed` + non-`in_progress` delivery
 *   eligibility.
 * - Retains unresolved `Idempotency-Key` entries in a bounded, session-scoped
 *   in-memory store keyed by `(organizationId, sessionEpoch, deliveryId)` so
 *   uncertain outcomes survive route unmount/remount within the same SPA
 *   session without overwriting other deliveries' keys. In-memory keys cannot
 *   survive a full page reload and are never written to browser storage.
 * - Prevents concurrent retry submissions for the same source delivery and
 *   refuses to discard pending or uncertain keys via `resetIdempotencyKey()`.
 * - Suppresses `onRetried` and cache invalidation when unmounted or while an
 *   organization/session transition is active.
 */
export function useRetryDeliveryMutation(
  organizationId: string | undefined,
  options: UseRetryDeliveryMutationOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const {
    status: authStatus,
    sessionEpoch,
    getSessionEpoch,
    getActiveOrganizationId,
    isCurrentSessionContext,
  } = useAuth();
  const { activeOrganizationId, activeRole, activeStatus, isTransitioning } =
    useOrganization();

  const store = getRetryKeyStore(queryClient);
  const maxRetainedKeys =
    options.maxRetainedKeys !== undefined &&
    Number.isInteger(options.maxRetainedKeys) &&
    options.maxRetainedKeys >= 1
      ? options.maxRetainedKeys
      : MAX_RETAINED_RETRY_KEYS;

  // Subscribe to session-scoped retry key store updates so UI callers reading
  // `hasUnresolvedRetryKey` / `getRetryKeyState` stay reactive across remounts.
  useSyncExternalStore(
    useCallback(
      (onStoreChange: () => void) => {
        store.listeners.add(onStoreChange);
        return () => {
          store.listeners.delete(onStoreChange);
        };
      },
      [store],
    ),
    () => store.version,
  );

  const isMountedRef = useRef(true);
  const onRetriedRef = useRef(options.onRetried);
  const isTransitioningRef = useRef(isTransitioning);
  const activeRoleRef = useRef(activeRole);
  const activeStatusRef = useRef(activeStatus);

  // Synchronous unmount cleanup (compatible with React StrictMode). Does NOT
  // clear session-scoped retry idempotency keys so uncertain retries survive
  // route unmount/remount within the same application session.
  useLayoutEffect(() => {
    isMountedRef.current = true;
    return () => {
      isMountedRef.current = false;
      onRetriedRef.current = undefined;
    };
  }, []);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    onRetriedRef.current = options.onRetried;
    isTransitioningRef.current = isTransitioning;
    activeRoleRef.current = activeRole;
    activeStatusRef.current = activeStatus;
  }, [activeRole, activeStatus, isTransitioning, options.onRetried]);

  // Clear stale retry keys on confirmed organization/session change or logout.
  useLayoutEffect(() => {
    const isSignedOut = authStatus === "unauthenticated";
    pruneStaleRetryKeys(store, activeOrganizationId, sessionEpoch, isSignedOut);
  }, [activeOrganizationId, authStatus, sessionEpoch, store]);

  const getRetryKeyState = useCallback(
    (deliveryId: string): RetryKeyState => {
      const targetOrgId = organizationId ?? activeOrganizationId;
      if (
        !isStrictNonEmptyIdentifier(targetOrgId) ||
        !isStrictNonEmptyIdentifier(deliveryId)
      ) {
        return "idle";
      }
      const entry = store.entries.get(
        buildRetryStoreKey(targetOrgId, sessionEpoch, deliveryId),
      );
      return entry?.status ?? "idle";
    },
    [activeOrganizationId, organizationId, sessionEpoch, store],
  );

  const hasUnresolvedRetryKey = useCallback(
    (deliveryId: string): boolean => getRetryKeyState(deliveryId) !== "idle",
    [getRetryKeyState],
  );

  /**
   * Prunes any stale entries from prior organizations/sessions using the
   * authoritative active organization (`getActiveOrganizationId()`), and NEVER
   * discards a key for the current session while a request is `pending` or its
   * outcome remains `uncertain`. Returns `true` only if the requested context
   * matches the active organization and has no unresolved key.
   */
  const resetIdempotencyKey = useCallback(
    (deliveryId?: string): boolean => {
      const activeOrgId = getActiveOrganizationId();
      const currentEpoch = getSessionEpoch();
      pruneStaleRetryKeys(store, activeOrgId, currentEpoch);

      if (
        organizationId !== undefined &&
        organizationId !== activeOrgId
      ) {
        return false;
      }

      if (deliveryId !== undefined) {
        if (
          !isStrictNonEmptyIdentifier(activeOrgId) ||
          !isStrictNonEmptyIdentifier(deliveryId)
        ) {
          return false;
        }
        const entry = store.entries.get(
          buildRetryStoreKey(activeOrgId, currentEpoch, deliveryId),
        );
        // Never discard an in-flight (`pending`) or unresolved (`uncertain`) key.
        if (entry !== undefined) {
          return false;
        }
        return true;
      }

      // Without a specific deliveryId, refuse if any unresolved key exists in
      // the active session context.
      return store.entries.size === 0;
    },
    [getActiveOrganizationId, getSessionEpoch, organizationId, store],
  );

  const mutation = useSessionMutation<
    RetryDeliveryMutationResult,
    Error,
    RetryDeliveryVariables
  >({
    ...(organizationId !== undefined ? { organizationId } : {}),
    retry: false,
    mutationFn: async (
      variables: RetryDeliveryVariables,
    ): Promise<RetryDeliveryMutationResult> => {
      const targetOrgId = organizationId ?? getActiveOrganizationId();
      if (!isStrictNonEmptyIdentifier(targetOrgId)) {
        throw new Error("No active organization selected");
      }

      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId: targetOrgId,
      };

      if (isTransitioningRef.current) {
        throw new Error(
          "Cannot retry a delivery while an organization or session transition is in progress",
        );
      }
      if (!isCurrentSessionContext(capturedContext)) {
        throw new Error(
          "Cannot retry a delivery because the active session or organization context has changed",
        );
      }

      const capabilities = getOrganizationCapabilities(
        activeRoleRef.current,
        activeStatusRef.current,
      );
      if (!capabilities.canRetryDeliveries) {
        throw new Error(
          "You do not have permission to retry deliveries in this organization",
        );
      }

      const { delivery } = variables;
      if (!isStrictNonEmptyIdentifier(delivery.id)) {
        throw new Error("A valid delivery ID is required to retry");
      }
      if (!isDeliveryManuallyRetryable(delivery)) {
        throw new Error(
          "Only terminal failed deliveries that are not in progress can be manually retried",
        );
      }

      // Prune keys belonging to prior orgs/epochs before capacity/concurrency checks.
      pruneStaleRetryKeys(store, targetOrgId, capturedContext.sessionEpoch);

      const compositeKey = buildRetryStoreKey(
        targetOrgId,
        capturedContext.sessionEpoch,
        delivery.id,
      );
      const existingEntry = store.entries.get(compositeKey);
      if (existingEntry?.status === "pending") {
        throw new Error(
          "A retry request for this delivery is already in progress",
        );
      }

      const usesManagedKey = variables.idempotencyKey === undefined;
      let key = variables.idempotencyKey;
      let ownedEntry: RetryKeyEntry | undefined;

      if (usesManagedKey) {
        if (existingEntry !== undefined) {
          // Reuse the retained uncertain key for the same logical retry action.
          key = existingEntry.key;
          existingEntry.status = "pending";
          ownedEntry = existingEntry;
          notifyRetryKeyStore(store);
        } else {
          if (store.entries.size >= maxRetainedKeys) {
            throw new Error(
              "Too many unresolved delivery retries in this session; resolve an existing retry or refresh before starting another",
            );
          }
          key = createIdempotencyKey();
          ownedEntry = {
            organizationId: targetOrgId,
            sessionEpoch: capturedContext.sessionEpoch,
            deliveryId: delivery.id,
            key,
            status: "pending",
          };
          store.entries.set(compositeKey, ownedEntry);
          notifyRetryKeyStore(store);
        }
      } else {
        if (!isStrictNonEmptyIdentifier(key)) {
          throw new Error("Idempotency-Key must be a non-empty string");
        }
        if (existingEntry === undefined) {
          if (store.entries.size >= maxRetainedKeys) {
            throw new Error(
              "Too many unresolved delivery retries in this session; resolve an existing retry or refresh before starting another",
            );
          }
          ownedEntry = {
            organizationId: targetOrgId,
            sessionEpoch: capturedContext.sessionEpoch,
            deliveryId: delivery.id,
            key,
            status: "pending",
          };
          store.entries.set(compositeKey, ownedEntry);
          notifyRetryKeyStore(store);
        } else {
          existingEntry.status = "pending";
          ownedEntry = existingEntry;
          notifyRetryKeyStore(store);
        }
      }

      try {
        const response = await retryDelivery(
          targetOrgId,
          delivery.id,
          key as string,
          client,
        );
        const parsed = parseRetryDeliveryResult(delivery.id, response);
        if (store.entries.get(compositeKey) === ownedEntry) {
          store.entries.delete(compositeKey);
          notifyRetryKeyStore(store);
        }
        return parsed;
      } catch (error: unknown) {
        if (store.entries.get(compositeKey) === ownedEntry) {
          if (usesManagedKey && isUncertainRetryOutcome(error)) {
            ownedEntry.status = "uncertain";
            notifyRetryKeyStore(store);
          } else if (!usesManagedKey && existingEntry === ownedEntry) {
            // Preserve a previously retained managed uncertain key if an
            // explicit-key attempt fails.
            ownedEntry.status = "uncertain";
            notifyRetryKeyStore(store);
          } else {
            store.entries.delete(compositeKey);
            notifyRetryKeyStore(store);
          }
        }
        throw error;
      }
    },
    onSuccess: (result, _variables, _context, sessionContext) => {
      const targetOrgId = sessionContext.organizationId ?? organizationId;
      if (
        !isStrictNonEmptyIdentifier(targetOrgId) ||
        isTransitioningRef.current
      ) {
        return;
      }
      // Invalidate delivery lists so the newly created generation is visible on
      // refresh. Never mutate the immutable source delivery detail cache.
      void queryClient.invalidateQueries({
        queryKey: [...orgKeys.deliveries(targetOrgId), "list"],
      });
      if (isMountedRef.current) {
        onRetriedRef.current?.(result);
      }
    },
  });

  return {
    ...mutation,
    getRetryKeyState,
    hasUnresolvedRetryKey,
    resetIdempotencyKey,
  };
}
