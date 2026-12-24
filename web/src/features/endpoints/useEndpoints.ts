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
  tryValidateEndpointSubscriptionListParams,
  type CreateEndpointRequest,
  type CreateEndpointSubscriptionResult,
  type Endpoint,
  type EndpointListQueryParams,
  type EndpointListResponse,
  type EndpointStatus,
  type EndpointSubscription,
  type EndpointSubscriptionListQueryParams,
  type EndpointSubscriptionListResponse,
  type EndpointTestResult,
  type PatchEndpointRequest,
  type RotateEndpointSecretSanitizedResult,
} from "../../lib/api/endpoints.ts";
import { isCanonicalUuid } from "../../lib/api/events.ts";
import {
  createIdempotencyKey,
  isApiError,
  validateIdempotencyKey,
  type ApiError,
} from "../../lib/api/index.ts";
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import { useSessionMutation } from "../../lib/auth/useSessionMutation.ts";
import {
  useOrgKeysetPagination,
  type KeysetPaginationState,
} from "../../lib/pagination/useKeysetPagination.ts";

export const DEFAULT_ENDPOINTS_PAGE_SIZE = 25;
export const DEFAULT_ENDPOINT_SUBSCRIPTIONS_PAGE_SIZE = 25;

/**
 * Canonical endpoint detail cache entry retaining the Contract A strong ETag
 * alongside the redacted Endpoint representation.
 */
export interface EndpointDetailData {
  readonly endpoint: Endpoint;
  readonly etag: string | undefined;
}

export function useEndpointsListQuery(
  organizationId: string | undefined,
  params: EndpointListQueryParams = {},
  options: { readonly enabled?: boolean } = {},
) {
  const client = useApiClient();
  const { canQueryOrganization } = useOrganization();
  const isEnabled =
    (options.enabled ?? true) &&
    organizationId !== undefined &&
    organizationId !== "" &&
    canQueryOrganization(organizationId);

  return useQuery<EndpointListResponse, Error>({
    queryKey: orgKeys.endpoints(organizationId ?? "", {
      cursor: params.cursor,
      pageSize: params.pageSize,
    }),
    enabled: isEnabled,
    queryFn: async ({ signal }) => {
      const response = await listEndpoints(
        organizationId as string,
        params,
        client,
        signal,
      );
      return response.data;
    },
  });
}

export function useEndpointDetailQuery(
  organizationId: string | undefined,
  endpointId: string | undefined,
  options: { readonly enabled?: boolean } = {},
) {
  const client = useApiClient();
  const { canQueryOrganization } = useOrganization();
  const isEnabled =
    (options.enabled ?? true) &&
    organizationId !== undefined &&
    organizationId !== "" &&
    endpointId !== undefined &&
    endpointId !== "" &&
    canQueryOrganization(organizationId);

  return useQuery<EndpointDetailData, Error>({
    queryKey: orgKeys.endpointDetail(organizationId ?? "", endpointId ?? ""),
    enabled: isEnabled,
    queryFn: async ({ signal }): Promise<EndpointDetailData> => {
      const response = await getEndpoint(
        organizationId as string,
        endpointId as string,
        client,
        signal,
      );
      return {
        endpoint: response.data,
        etag: response.headers.etag,
      };
    },
  });
}

export interface UseCreateEndpointMutationOptions {
  readonly onSecretCreated?: (secret: string) => void;
  readonly onCreated?: (created: EndpointDetailData) => void;
  /**
   * Optional predicate checked before revealing a newly created secret so a
   * late completion cannot overwrite an already-open secret disclosure.
   */
  readonly hasActiveDisclosure?: () => boolean;
}

/**
 * Creates a webhook endpoint while strictly isolating the one-time `whsec_`
 * secret from TanStack Query caches. The secret is separated inside mutationFn,
 * delivered only if the captured sessionEpoch and organizationId remain active,
 * this invocation is still the latest create request, and no disclosure is
 * already open, and omitted from the value returned to MutationCache.
 */
export function useCreateEndpointMutation(
  organizationId: string | undefined,
  options: UseCreateEndpointMutationOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, getActiveOrganizationId, isCurrentSessionContext } =
    useAuth();

  const onSecretCreatedRef = useRef(options.onSecretCreated);
  const onCreatedRef = useRef(options.onCreated);
  const hasActiveDisclosureRef = useRef(options.hasActiveDisclosure);
  const latestInvocationIdRef = useRef(0);

  useLayoutEffect(() => {
    onSecretCreatedRef.current = options.onSecretCreated;
    onCreatedRef.current = options.onCreated;
    hasActiveDisclosureRef.current = options.hasActiveDisclosure;
  }, [
    options.hasActiveDisclosure,
    options.onCreated,
    options.onSecretCreated,
  ]);

  return useSessionMutation<EndpointDetailData, Error, CreateEndpointRequest>({
    ...(organizationId !== undefined ? { organizationId } : {}),
    mutationFn: async (
      payload: CreateEndpointRequest,
    ): Promise<EndpointDetailData> => {
      const targetOrgId = organizationId ?? getActiveOrganizationId();
      if (targetOrgId === undefined || targetOrgId === "") {
        throw new Error("No active organization selected");
      }

      const invocationId = latestInvocationIdRef.current + 1;
      latestInvocationIdRef.current = invocationId;

      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId: targetOrgId,
      };

      const response = await createEndpoint(targetOrgId, payload, client);
      const { secret, ...endpoint } = response.data;
      const sanitized: EndpointDetailData = {
        endpoint,
        etag: response.headers.etag,
      };

      const isLatestInvocation = latestInvocationIdRef.current === invocationId;
      const disclosureAlreadyOpen =
        hasActiveDisclosureRef.current?.() ?? false;

      if (
        secret !== "" &&
        isLatestInvocation &&
        !disclosureAlreadyOpen &&
        isCurrentSessionContext(capturedContext)
      ) {
        onSecretCreatedRef.current?.(secret);
      }

      return sanitized;
    },
    onSuccess: (created, _variables, _context, sessionContext) => {
      const targetOrgId = sessionContext.organizationId ?? organizationId;
      if (targetOrgId === undefined || targetOrgId === "") {
        return;
      }
      queryClient.setQueryData<EndpointDetailData>(
        orgKeys.endpointDetail(targetOrgId, created.endpoint.id),
        created,
      );
      void queryClient.invalidateQueries({
        queryKey: [...orgKeys.endpoints(targetOrgId), "list"],
      });
      onCreatedRef.current?.(created);
    },
  });
}

export interface PatchEndpointVariables {
  readonly endpointId: string;
  readonly patch: PatchEndpointRequest;
  readonly ifMatch: string;
}

export interface UsePatchEndpointMutationOptions {
  readonly onUpdated?: (
    updated: EndpointDetailData,
    endpointId: string,
  ) => void;
}

export function usePatchEndpointMutation(
  organizationId: string | undefined,
  options: UsePatchEndpointMutationOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const onUpdatedRef = useRef(options.onUpdated);

  useLayoutEffect(() => {
    onUpdatedRef.current = options.onUpdated;
  }, [options.onUpdated]);

  return useSessionMutation<EndpointDetailData, Error, PatchEndpointVariables>({
    ...(organizationId !== undefined ? { organizationId } : {}),
    mutationFn: async ({
      endpointId,
      patch,
      ifMatch,
    }: PatchEndpointVariables): Promise<EndpointDetailData> => {
      if (
        organizationId === undefined ||
        organizationId === "" ||
        endpointId === ""
      ) {
        throw new Error("Organization and endpoint identifiers are required");
      }
      const response = await patchEndpoint(
        organizationId,
        endpointId,
        patch,
        ifMatch,
        client,
      );
      return {
        endpoint: response.data,
        etag: response.headers.etag,
      };
    },
    onSuccess: (updated, variables, _context, sessionContext) => {
      const targetOrgId = sessionContext.organizationId ?? organizationId;
      const targetEndpointId = variables.endpointId;
      if (
        targetOrgId === undefined ||
        targetOrgId === "" ||
        targetEndpointId === ""
      ) {
        return;
      }
      queryClient.setQueryData<EndpointDetailData>(
        orgKeys.endpointDetail(targetOrgId, targetEndpointId),
        updated,
      );
      void queryClient.invalidateQueries({
        queryKey: [...orgKeys.endpoints(targetOrgId), "list"],
      });
      onUpdatedRef.current?.(updated, targetEndpointId);
    },
  });
}

export interface DeleteEndpointVariables {
  readonly endpointId: string;
}

export interface UseDeleteEndpointMutationOptions {
  readonly onDeleted?: (endpointId: string) => void;
}

export function useDeleteEndpointMutation(
  organizationId: string | undefined,
  options: UseDeleteEndpointMutationOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const onDeletedRef = useRef(options.onDeleted);

  useLayoutEffect(() => {
    onDeletedRef.current = options.onDeleted;
  }, [options.onDeleted]);

  return useSessionMutation<void, Error, DeleteEndpointVariables>({
    ...(organizationId !== undefined ? { organizationId } : {}),
    mutationFn: async ({
      endpointId,
    }: DeleteEndpointVariables): Promise<void> => {
      if (
        organizationId === undefined ||
        organizationId === "" ||
        endpointId === ""
      ) {
        throw new Error("Organization and endpoint identifiers are required");
      }
      await deleteEndpoint(organizationId, endpointId, client);
    },
    onSuccess: (_data, variables, _context, sessionContext) => {
      const targetOrgId = sessionContext.organizationId ?? organizationId;
      const targetEndpointId = variables.endpointId;
      if (
        targetOrgId === undefined ||
        targetOrgId === "" ||
        targetEndpointId === ""
      ) {
        return;
      }
      void queryClient.cancelQueries({
        queryKey: orgKeys.endpointDetail(targetOrgId, targetEndpointId),
      });
      queryClient.removeQueries({
        queryKey: orgKeys.endpointDetail(targetOrgId, targetEndpointId),
      });
      void queryClient.invalidateQueries({
        queryKey: [...orgKeys.endpoints(targetOrgId), "list"],
      });
      onDeletedRef.current?.(targetEndpointId);
    },
  });
}

/**
 * Query-level retry policy for endpoint subscriptions: never retries
 * `CancelledError` raised by session/org transition guards or client-side
 * `EndpointSubscriptionValidationError`, while delegating other errors to the
 * shared `shouldRetryQuery` policy.
 */
export function shouldRetryEndpointSubscriptionQuery(
  failureCount: number,
  error: unknown,
): boolean {
  if (
    error instanceof CancelledError ||
    error instanceof EndpointSubscriptionValidationError
  ) {
    return false;
  }
  return shouldRetryQuery(failureCount, error);
}

function cancelStaleEndpointSubscriptionQuery(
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
 * Organization- and endpoint-scoped subscriptions list query:
 * `GET /v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions`.
 *
 * - Manual refresh only (no focus/reconnect auto-refetch, no polling).
 * - Fails closed on invalid UUIDs or query parameters.
 * - Cancels stale results if the session epoch, active organization, or
 *   transition state changes while the request is in flight.
 */
export function useEndpointSubscriptionsQuery(
  organizationId: string | undefined,
  endpointId: string | undefined,
  params: EndpointSubscriptionListQueryParams = {},
  options: { readonly enabled?: boolean } = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, isCurrentSessionContext } = useAuth();
  const { canQueryOrganization, isTransitioning } = useOrganization();

  const isValidOrg = isCanonicalUuid(organizationId);
  const isValidEndpoint = isCanonicalUuid(endpointId);
  const validation = tryValidateEndpointSubscriptionListParams(params);

  const queryKey =
    isValidOrg && isValidEndpoint && validation.ok
      ? orgKeys.endpointSubscriptions(
          organizationId,
          endpointId,
          validation.params,
        )
      : ([
          "org",
          organizationId ?? "",
          "endpoints",
          "detail",
          endpointId ?? "",
          "subscriptions",
          "invalid",
          validation.ok ? "id" : `${validation.error.field}:${validation.error.code}`,
        ] as const);

  const isTransitioningRef = useRef(isTransitioning);
  useLayoutEffect(() => {
    isTransitioningRef.current = isTransitioning;
  }, [isTransitioning]);

  const isEnabled =
    (options.enabled ?? true) &&
    isValidOrg &&
    isValidEndpoint &&
    validation.ok &&
    canQueryOrganization(organizationId);

  return useQuery<EndpointSubscriptionListResponse, Error>({
    queryKey,
    enabled: isEnabled,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: shouldRetryEndpointSubscriptionQuery,
    queryFn: async ({ signal }) => {
      if (!isValidOrg) {
        throw new EndpointSubscriptionValidationError(
          "organization_id",
          "invalid_organization_id",
          "Organization ID must be a canonical lowercase UUID.",
        );
      }
      if (!isValidEndpoint) {
        throw new EndpointSubscriptionValidationError(
          "endpoint_id",
          "invalid_endpoint_id",
          "Endpoint ID must be a canonical lowercase UUID.",
        );
      }
      if (!validation.ok) {
        throw validation.error;
      }

      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId,
      };
      if (
        signal.aborted ||
        isTransitioningRef.current ||
        !isCurrentSessionContext(capturedContext)
      ) {
        cancelStaleEndpointSubscriptionQuery(queryClient, queryKey, signal);
      }

      const response = await listEndpointSubscriptions(
        organizationId,
        endpointId,
        validation.params,
        client,
        signal,
      );

      if (
        signal.aborted ||
        isTransitioningRef.current ||
        !isCurrentSessionContext(capturedContext)
      ) {
        cancelStaleEndpointSubscriptionQuery(queryClient, queryKey, signal);
      }

      return response.data;
    },
  });
}

/**
 * Keyset pagination state for an endpoint's subscriptions list, synchronously
 * resetting when organizationId, sessionEpoch, endpointId, or pageSize changes.
 */
export function useEndpointSubscriptionsPagination(
  endpointId: string | undefined,
  pageSize: number = DEFAULT_ENDPOINT_SUBSCRIPTIONS_PAGE_SIZE,
): KeysetPaginationState {
  const filters = useMemo(
    () => ({
      endpointId,
      pageSize,
    }),
    [endpointId, pageSize],
  );
  return useOrgKeysetPagination(filters);
}

export interface CreateEndpointSubscriptionVariables {
  readonly organizationId?: string | undefined;
  readonly endpointId: string;
  readonly eventType: string;
}

export interface UseCreateEndpointSubscriptionMutationOptions {
  readonly onSubscribed?: (
    result: CreateEndpointSubscriptionResult,
    endpointId: string,
  ) => void;
}

/**
 * Creates a new subscription (`201 Created`) or reactivates an inactive
 * subscription (`200 OK`) for an endpoint.
 *
 * - Captures `organizationId` and `endpointId` at invocation time.
 * - Fails closed before sending POST if an organization/session transition is
 *   underway or the target context is no longer active.
 * - Suppresses component callbacks synchronously on unmount via `useLayoutEffect`
 *   while preserving valid active-org QueryCache invalidation.
 * - Disables automatic retries and performs no optimistic cache mutations.
 */
export function useCreateEndpointSubscriptionMutation(
  organizationId: string | undefined,
  options: UseCreateEndpointSubscriptionMutationOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, getActiveOrganizationId, isCurrentSessionContext } =
    useAuth();
  const { isTransitioning } = useOrganization();

  const isMountedRef = useRef(true);
  const onSubscribedRef = useRef(options.onSubscribed);
  const isTransitioningRef = useRef(isTransitioning);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    return () => {
      isMountedRef.current = false;
      onSubscribedRef.current = undefined;
    };
  }, []);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    onSubscribedRef.current = options.onSubscribed;
    isTransitioningRef.current = isTransitioning;
  }, [isTransitioning, options.onSubscribed]);

  return useSessionMutation<
    CreateEndpointSubscriptionResult,
    Error,
    CreateEndpointSubscriptionVariables
  >({
    ...(organizationId !== undefined ? { organizationId } : {}),
    retry: false,
    mutationFn: async (
      variables: CreateEndpointSubscriptionVariables,
    ): Promise<CreateEndpointSubscriptionResult> => {
      const targetOrgId =
        variables.organizationId ?? organizationId ?? getActiveOrganizationId();
      const currentActiveOrgId = getActiveOrganizationId();

      if (
        isTransitioningRef.current ||
        !isCanonicalUuid(targetOrgId) ||
        currentActiveOrgId === undefined ||
        targetOrgId !== currentActiveOrgId
      ) {
        throw new Error(
          "Organization or session context changed before submitting the subscription request",
        );
      }

      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId: targetOrgId,
      };
      if (!isCurrentSessionContext(capturedContext)) {
        throw new Error("Session context is no longer active");
      }

      const response = await createEndpointSubscription(
        targetOrgId,
        variables.endpointId,
        { event_type: variables.eventType },
        client,
      );

      return {
        subscription: response.data,
        outcome: response.status === 201 ? "created" : "reactivated",
        location: response.headers.location,
      };
    },
    onSuccess: (result, variables, _context, sessionContext) => {
      if (isTransitioningRef.current) {
        return;
      }
      const targetOrgId =
        variables.organizationId ??
        sessionContext.organizationId ??
        organizationId;
      const targetEndpointId = variables.endpointId;
      if (
        !isCanonicalUuid(targetOrgId) ||
        !isCanonicalUuid(targetEndpointId) ||
        (sessionContext.organizationId !== undefined &&
          targetOrgId !== sessionContext.organizationId)
      ) {
        return;
      }
      void queryClient.invalidateQueries({
        queryKey: orgKeys.endpointSubscriptions(targetOrgId, targetEndpointId),
      });
      if (isMountedRef.current) {
        onSubscribedRef.current?.(result, targetEndpointId);
      }
    },
  });
}

export interface DeactivateEndpointSubscriptionVariables {
  readonly organizationId?: string | undefined;
  readonly endpointId: string;
  readonly subscriptionId: string;
}

export interface UseDeactivateEndpointSubscriptionMutationOptions {
  readonly onDeactivated?: (
    subscription: EndpointSubscription,
    endpointId: string,
  ) => void;
}

/**
 * Soft-deactivates an endpoint event-type subscription (`DELETE`, `200 OK`
 * returning `{ is_active: false }`).
 *
 * - Captures `organizationId`, `endpointId`, and `subscriptionId` at invocation
 *   time.
 * - Fails closed before sending DELETE if an organization/session transition is
 *   underway or the target context is no longer active.
 * - Suppresses component callbacks synchronously on unmount via `useLayoutEffect`
 *   while preserving valid active-org QueryCache invalidation.
 * - Disables automatic retries and performs no optimistic cache mutations.
 */
export function useDeactivateEndpointSubscriptionMutation(
  organizationId: string | undefined,
  options: UseDeactivateEndpointSubscriptionMutationOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, getActiveOrganizationId, isCurrentSessionContext } =
    useAuth();
  const { isTransitioning } = useOrganization();

  const isMountedRef = useRef(true);
  const onDeactivatedRef = useRef(options.onDeactivated);
  const isTransitioningRef = useRef(isTransitioning);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    return () => {
      isMountedRef.current = false;
      onDeactivatedRef.current = undefined;
    };
  }, []);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    onDeactivatedRef.current = options.onDeactivated;
    isTransitioningRef.current = isTransitioning;
  }, [isTransitioning, options.onDeactivated]);

  return useSessionMutation<
    EndpointSubscription,
    Error,
    DeactivateEndpointSubscriptionVariables
  >({
    ...(organizationId !== undefined ? { organizationId } : {}),
    retry: false,
    mutationFn: async (
      variables: DeactivateEndpointSubscriptionVariables,
    ): Promise<EndpointSubscription> => {
      const targetOrgId =
        variables.organizationId ?? organizationId ?? getActiveOrganizationId();
      const currentActiveOrgId = getActiveOrganizationId();

      if (
        isTransitioningRef.current ||
        !isCanonicalUuid(targetOrgId) ||
        currentActiveOrgId === undefined ||
        targetOrgId !== currentActiveOrgId
      ) {
        throw new Error(
          "Organization or session context changed before deactivating the subscription",
        );
      }

      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId: targetOrgId,
      };
      if (!isCurrentSessionContext(capturedContext)) {
        throw new Error("Session context is no longer active");
      }

      const response = await deactivateEndpointSubscription(
        targetOrgId,
        variables.endpointId,
        variables.subscriptionId,
        client,
      );
      return response.data;
    },
    onSuccess: (subscription, variables, _context, sessionContext) => {
      if (isTransitioningRef.current) {
        return;
      }
      const targetOrgId =
        variables.organizationId ??
        sessionContext.organizationId ??
        organizationId;
      const targetEndpointId = variables.endpointId;
      if (
        !isCanonicalUuid(targetOrgId) ||
        !isCanonicalUuid(targetEndpointId) ||
        (sessionContext.organizationId !== undefined &&
          targetOrgId !== sessionContext.organizationId)
      ) {
        return;
      }
      void queryClient.invalidateQueries({
        queryKey: orgKeys.endpointSubscriptions(targetOrgId, targetEndpointId),
      });
      if (isMountedRef.current) {
        onDeactivatedRef.current?.(subscription, targetEndpointId);
      }
    },
  });
}

/**
 * Maximum number of unresolved (`pending` or `uncertain`) endpoint test-ping
 * idempotency keys retained in memory per application session (`QueryClient`).
 * The store fails closed rather than silently evicting an unresolved key.
 */
export const MAX_RETAINED_TEST_PING_KEYS = 200;

export type TestPingKeyState = "idle" | "pending" | "uncertain";

interface TestPingKeyEntry {
  readonly organizationId: string;
  readonly sessionEpoch: number;
  readonly endpointId: string;
  readonly key: string;
  status: "pending" | "uncertain";
}

interface SessionTestPingKeyStore {
  readonly entries: Map<string, TestPingKeyEntry>;
  readonly listeners: Set<() => void>;
  version: number;
}

/**
 * Session-scoped in-memory store bound to the application's `QueryClient`
 * instance (`WeakMap` ensures automatic GC and zero cross-test pollution).
 * Keys are never written to `localStorage`, `sessionStorage`, URLs, or cookies.
 */
const sessionTestPingKeyStores = new WeakMap<
  QueryClient,
  SessionTestPingKeyStore
>();

function getTestPingKeyStore(
  queryClient: QueryClient,
): SessionTestPingKeyStore {
  let store = sessionTestPingKeyStores.get(queryClient);
  if (store === undefined) {
    store = {
      entries: new Map<string, TestPingKeyEntry>(),
      listeners: new Set<() => void>(),
      version: 0,
    };
    sessionTestPingKeyStores.set(queryClient, store);
  }
  return store;
}

function notifyTestPingKeyStore(store: SessionTestPingKeyStore): void {
  store.version += 1;
  for (const listener of store.listeners) {
    listener();
  }
}

function buildTestPingStoreKey(
  organizationId: string,
  sessionEpoch: number,
  endpointId: string,
): string {
  return `${organizationId.length}:${organizationId}|${sessionEpoch}|${endpointId.length}:${endpointId}`;
}

function pruneStaleTestPingKeys(
  store: SessionTestPingKeyStore,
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
    notifyTestPingKeyStore(store);
  }
  return changed;
}

function isAbortLikeError(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    "name" in error &&
    (error as { readonly name: unknown }).name === "AbortError"
  );
}

/**
 * Returns true when a test-ping failure leaves server-side enqueueing
 * uncertain, so the same `Idempotency-Key` should be retained for retry within
 * the same `(organizationId, sessionEpoch, endpointId)` scope:
 * - Network failure (`kind === "network"`)
 * - Malformed/incomplete response (`kind === "invalid_response"`)
 * - HTTP 408 Request Timeout
 * - HTTP 5xx server error
 * - Aborted/timed-out request (`AbortError`)
 *
 * Definite 4xx rejections (400, 401, 403, 404, 405, 409, 413, 429) return
 * `false` so their key is cleared immediately.
 */
export function isUncertainTestPingOutcome(error: unknown): boolean {
  if (isAbortLikeError(error)) {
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
 * Returns true when a secret rotation failure is HookFlow's known pre-commit
 * KMS / secret-provider outage (`503` with ProblemDetails code
 * `secret_provider_unavailable`), where the existing signing secret was not
 * replaced. Generic or reverse-proxy `503` responses without this exact error
 * code return `false` and are treated as ambiguous outcomes.
 */
export function isSecretProviderUnavailableError(
  error: unknown,
): error is ApiError {
  return (
    isApiError(error) &&
    error.status === 503 &&
    error.code === "secret_provider_unavailable"
  );
}

/**
 * Returns true when a secret rotation failure leaves commit state unknown
 * (network error, timeout/408, 500, 502, non-`secret_provider_unavailable`
 * 503, 504, or malformed response where the server may have replaced the
 * stored secret while the plaintext response was lost). Excludes
 * `503 secret_provider_unavailable` (known pre-commit failure) and definite
 * 4xx errors.
 */
export function isAmbiguousSecretRotationError(error: unknown): boolean {
  if (isAbortLikeError(error)) {
    return true;
  }
  if (!isApiError(error)) {
    return false;
  }
  if (error.status === 503 && error.code === "secret_provider_unavailable") {
    return false;
  }
  if (error.kind === "network" || error.kind === "invalid_response") {
    return true;
  }
  return (
    error.status === 408 ||
    error.status === 500 ||
    error.status === 502 ||
    error.status === 503 ||
    error.status === 504
  );
}

export interface TestEndpointVariables {
  readonly organizationId?: string | undefined;
  readonly endpointId: string;
  readonly endpointStatus?: EndpointStatus | undefined;
  readonly idempotencyKey?: string | undefined;
}

export interface UseTestEndpointMutationOptions {
  readonly onTested?: (result: EndpointTestResult, endpointId: string) => void;
  readonly maxRetainedKeys?: number;
}

/**
 * Enqueues an asynchronous synthetic test delivery
 * (`POST /v1/organizations/{organization_id}/endpoints/{endpoint_id}/test`).
 *
 * - Captures `(organizationId, sessionEpoch, endpointId)` at invocation time.
 * - Retains an in-memory `Idempotency-Key` per `(orgId, sessionEpoch, endpointId)`
 *   only across uncertain failures (network, timeout/408, 5xx) and clears it on
 *   definite `202` success or definite `4xx` rejection (including `409`/`429`).
 * - Prevents duplicate concurrent submissions for the same endpoint.
 * - Disables automatic retries and suppresses callbacks on unmount or transition.
 */
export function useTestEndpointMutation(
  organizationId: string | undefined,
  options: UseTestEndpointMutationOptions = {},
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

  const store = getTestPingKeyStore(queryClient);
  const maxRetainedKeys =
    options.maxRetainedKeys !== undefined &&
    Number.isInteger(options.maxRetainedKeys) &&
    options.maxRetainedKeys >= 1
      ? options.maxRetainedKeys
      : MAX_RETAINED_TEST_PING_KEYS;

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
  const onTestedRef = useRef(options.onTested);
  const isTransitioningRef = useRef(isTransitioning);
  const activeRoleRef = useRef(activeRole);
  const activeStatusRef = useRef(activeStatus);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    return () => {
      isMountedRef.current = false;
      onTestedRef.current = undefined;
    };
  }, []);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    onTestedRef.current = options.onTested;
    isTransitioningRef.current = isTransitioning;
    activeRoleRef.current = activeRole;
    activeStatusRef.current = activeStatus;
  }, [activeRole, activeStatus, isTransitioning, options.onTested]);

  useLayoutEffect(() => {
    const isSignedOut = authStatus === "unauthenticated";
    pruneStaleTestPingKeys(
      store,
      activeOrganizationId,
      sessionEpoch,
      isSignedOut,
    );
  }, [activeOrganizationId, authStatus, sessionEpoch, store]);

  const getTestPingKeyState = useCallback(
    (endpointId: string): TestPingKeyState => {
      const targetOrgId = organizationId ?? activeOrganizationId;
      if (!isCanonicalUuid(targetOrgId) || !isCanonicalUuid(endpointId)) {
        return "idle";
      }
      const entry = store.entries.get(
        buildTestPingStoreKey(targetOrgId, sessionEpoch, endpointId),
      );
      return entry?.status ?? "idle";
    },
    [activeOrganizationId, organizationId, sessionEpoch, store],
  );

  const hasUnresolvedTestPingKey = useCallback(
    (endpointId: string): boolean => getTestPingKeyState(endpointId) !== "idle",
    [getTestPingKeyState],
  );

  const mutation = useSessionMutation<
    EndpointTestResult,
    Error,
    TestEndpointVariables
  >({
    ...(organizationId !== undefined ? { organizationId } : {}),
    retry: false,
    mutationFn: async (
      variables: TestEndpointVariables,
    ): Promise<EndpointTestResult> => {
      if (
        organizationId !== undefined &&
        variables.organizationId !== undefined &&
        variables.organizationId !== organizationId
      ) {
        throw new Error(
          "Organization context changed before sending the test ping",
        );
      }

      const targetOrgId =
        variables.organizationId ?? organizationId ?? getActiveOrganizationId();
      const currentActiveOrgId = getActiveOrganizationId();

      if (
        isTransitioningRef.current ||
        !isCanonicalUuid(targetOrgId) ||
        currentActiveOrgId === undefined ||
        targetOrgId !== currentActiveOrgId
      ) {
        throw new Error(
          "Organization or session context changed before sending the test ping",
        );
      }

      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId: targetOrgId,
      };
      if (!isCurrentSessionContext(capturedContext)) {
        throw new Error("Session context is no longer active");
      }

      const capabilities = getOrganizationCapabilities(
        activeRoleRef.current,
        activeStatusRef.current,
      );
      if (!capabilities.canTestEndpoint) {
        throw new Error(
          "You do not have permission to send test pings in this organization",
        );
      }

      if (!isCanonicalUuid(variables.endpointId)) {
        throw new Error("Endpoint ID must be a canonical lowercase UUID.");
      }

      if (
        variables.endpointStatus !== undefined &&
        variables.endpointStatus !== "active"
      ) {
        throw new Error("Paused endpoints cannot receive test pings.");
      }

      pruneStaleTestPingKeys(store, targetOrgId, capturedContext.sessionEpoch);

      const compositeKey = buildTestPingStoreKey(
        targetOrgId,
        capturedContext.sessionEpoch,
        variables.endpointId,
      );
      const existingEntry = store.entries.get(compositeKey);
      if (existingEntry?.status === "pending") {
        throw new Error(
          "A test ping request for this endpoint is already in progress",
        );
      }

      const usesManagedKey = variables.idempotencyKey === undefined;
      let key = variables.idempotencyKey;
      let ownedEntry: TestPingKeyEntry | undefined;

      if (usesManagedKey) {
        if (existingEntry !== undefined) {
          key = existingEntry.key;
          existingEntry.status = "pending";
          ownedEntry = existingEntry;
          notifyTestPingKeyStore(store);
        } else {
          if (store.entries.size >= maxRetainedKeys) {
            throw new Error(
              "Too many unresolved test pings in this session; resolve an existing test ping before starting another",
            );
          }
          key = createIdempotencyKey();
          ownedEntry = {
            organizationId: targetOrgId,
            sessionEpoch: capturedContext.sessionEpoch,
            endpointId: variables.endpointId,
            key,
            status: "pending",
          };
          store.entries.set(compositeKey, ownedEntry);
          notifyTestPingKeyStore(store);
        }
      } else {
        const validExplicitKey = validateIdempotencyKey(key as string);
        key = validExplicitKey;
        if (existingEntry === undefined) {
          if (store.entries.size >= maxRetainedKeys) {
            throw new Error(
              "Too many unresolved test pings in this session; resolve an existing test ping before starting another",
            );
          }
          ownedEntry = {
            organizationId: targetOrgId,
            sessionEpoch: capturedContext.sessionEpoch,
            endpointId: variables.endpointId,
            key: validExplicitKey,
            status: "pending",
          };
          store.entries.set(compositeKey, ownedEntry);
          notifyTestPingKeyStore(store);
        } else {
          existingEntry.status = "pending";
          ownedEntry = existingEntry;
          notifyTestPingKeyStore(store);
        }
      }

      try {
        const response = await testEndpoint(
          targetOrgId,
          variables.endpointId,
          key as string,
          client,
        );
        if (store.entries.get(compositeKey) === ownedEntry) {
          store.entries.delete(compositeKey);
          notifyTestPingKeyStore(store);
        }
        return {
          test: response.data,
          idempotentReplay: response.headers.idempotentReplay,
        };
      } catch (error: unknown) {
        if (store.entries.get(compositeKey) === ownedEntry) {
          if (usesManagedKey && isUncertainTestPingOutcome(error)) {
            ownedEntry.status = "uncertain";
            notifyTestPingKeyStore(store);
          } else if (!usesManagedKey && existingEntry === ownedEntry) {
            ownedEntry.status = "uncertain";
            notifyTestPingKeyStore(store);
          } else {
            store.entries.delete(compositeKey);
            notifyTestPingKeyStore(store);
          }
        }
        throw error;
      }
    },
    onSuccess: (result, variables, _context, sessionContext) => {
      if (isTransitioningRef.current) {
        return;
      }
      const targetOrgId =
        variables.organizationId ??
        sessionContext.organizationId ??
        organizationId;
      const targetEndpointId = variables.endpointId;
      if (
        !isCanonicalUuid(targetOrgId) ||
        !isCanonicalUuid(targetEndpointId) ||
        (sessionContext.organizationId !== undefined &&
          targetOrgId !== sessionContext.organizationId)
      ) {
        return;
      }
      void queryClient.invalidateQueries({
        queryKey: [...orgKeys.deliveries(targetOrgId), "list"],
      });
      void queryClient.invalidateQueries({
        queryKey: [...orgKeys.events(targetOrgId), "list"],
      });
      if (isMountedRef.current) {
        onTestedRef.current?.(result, targetEndpointId);
      }
    },
  });

  return {
    ...mutation,
    getTestPingKeyState,
    hasUnresolvedTestPingKey,
  };
}

export interface RotateEndpointSecretVariables {
  readonly organizationId?: string | undefined;
  readonly endpointId: string;
  readonly ifMatch: string;
}

export interface UseRotateEndpointSecretMutationOptions {
  /**
   * Transient one-time disclosure callback receiving the rotated plaintext
   * `whsec_` signing secret. Invoked only if the host remains mounted, no
   * transition is active, the captured `(orgId, sessionEpoch)` context remains
   * current, this invocation is the latest rotation, and no disclosure is open.
   */
  readonly onSecretRotated?: (secret: string, endpointId: string) => void;
  readonly onRotated?: (
    result: RotateEndpointSecretSanitizedResult,
    endpointId: string,
  ) => void;
  readonly hasActiveDisclosure?: () => boolean;
}

/**
 * Rotates an endpoint signing secret
 * (`POST /v1/organizations/{organization_id}/endpoints/{endpoint_id}/secret/rotate`)
 * while strictly isolating the one-time plaintext secret from TanStack Query
 * caches and preventing concurrent or automatic retries.
 */
export function useRotateEndpointSecretMutation(
  organizationId: string | undefined,
  options: UseRotateEndpointSecretMutationOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, getActiveOrganizationId, isCurrentSessionContext } =
    useAuth();
  const { activeRole, activeStatus, isTransitioning } = useOrganization();

  const isMountedRef = useRef(true);
  const onSecretRotatedRef = useRef(options.onSecretRotated);
  const onRotatedRef = useRef(options.onRotated);
  const hasActiveDisclosureRef = useRef(options.hasActiveDisclosure);
  const isTransitioningRef = useRef(isTransitioning);
  const activeRoleRef = useRef(activeRole);
  const activeStatusRef = useRef(activeStatus);
  const latestInvocationIdRef = useRef(0);
  const inFlightKeysRef = useRef(new Set<string>());

  useLayoutEffect(() => {
    isMountedRef.current = true;
    return () => {
      isMountedRef.current = false;
      onSecretRotatedRef.current = undefined;
      onRotatedRef.current = undefined;
      hasActiveDisclosureRef.current = undefined;
    };
  }, []);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    onSecretRotatedRef.current = options.onSecretRotated;
    onRotatedRef.current = options.onRotated;
    hasActiveDisclosureRef.current = options.hasActiveDisclosure;
    isTransitioningRef.current = isTransitioning;
    activeRoleRef.current = activeRole;
    activeStatusRef.current = activeStatus;
  }, [
    activeRole,
    activeStatus,
    isTransitioning,
    options.hasActiveDisclosure,
    options.onRotated,
    options.onSecretRotated,
  ]);

  return useSessionMutation<
    RotateEndpointSecretSanitizedResult,
    Error,
    RotateEndpointSecretVariables
  >({
    ...(organizationId !== undefined ? { organizationId } : {}),
    retry: false,
    mutationFn: async (
      variables: RotateEndpointSecretVariables,
    ): Promise<RotateEndpointSecretSanitizedResult> => {
      if (
        organizationId !== undefined &&
        variables.organizationId !== undefined &&
        variables.organizationId !== organizationId
      ) {
        throw new Error(
          "Organization context changed before rotating the endpoint secret",
        );
      }

      const targetOrgId =
        variables.organizationId ?? organizationId ?? getActiveOrganizationId();
      const currentActiveOrgId = getActiveOrganizationId();

      if (
        isTransitioningRef.current ||
        !isCanonicalUuid(targetOrgId) ||
        currentActiveOrgId === undefined ||
        targetOrgId !== currentActiveOrgId
      ) {
        throw new Error(
          "Organization or session context changed before rotating the endpoint secret",
        );
      }

      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId: targetOrgId,
      };
      if (!isCurrentSessionContext(capturedContext)) {
        throw new Error("Session context is no longer active");
      }

      const capabilities = getOrganizationCapabilities(
        activeRoleRef.current,
        activeStatusRef.current,
      );
      if (!capabilities.canRotateEndpointSecret) {
        throw new Error(
          "You do not have permission to rotate endpoint secrets in this organization",
        );
      }

      if (!isCanonicalUuid(variables.endpointId)) {
        throw new Error("Endpoint ID must be a canonical lowercase UUID.");
      }

      if (!isStrongETag(variables.ifMatch)) {
        throw new Error(
          "A valid strong ETag (If-Match) is required to rotate the endpoint secret.",
        );
      }

      if (hasActiveDisclosureRef.current?.() === true) {
        throw new Error(
          "Dismiss the active secret disclosure before rotating the secret again.",
        );
      }

      const inFlightKey = buildTestPingStoreKey(
        targetOrgId,
        capturedContext.sessionEpoch,
        variables.endpointId,
      );
      if (inFlightKeysRef.current.has(inFlightKey)) {
        throw new Error(
          "A secret rotation for this endpoint is already in progress.",
        );
      }

      const invocationId = latestInvocationIdRef.current + 1;
      latestInvocationIdRef.current = invocationId;
      inFlightKeysRef.current.add(inFlightKey);

      try {
        const response = await rotateEndpointSecret(
          targetOrgId,
          variables.endpointId,
          variables.ifMatch,
          client,
        );

        // Strip plaintext secret immediately so it never enters MutationCache.
        const plaintextSecret = response.data.secret;
        const sanitized: RotateEndpointSecretSanitizedResult = {
          endpointId: variables.endpointId,
          etag: response.headers.etag,
        };

        const isLatestInvocation =
          latestInvocationIdRef.current === invocationId;
        const disclosureAlreadyOpen =
          hasActiveDisclosureRef.current?.() ?? false;

        if (
          plaintextSecret !== "" &&
          isMountedRef.current &&
          !isTransitioningRef.current &&
          isLatestInvocation &&
          !disclosureAlreadyOpen &&
          isCurrentSessionContext(capturedContext)
        ) {
          onSecretRotatedRef.current?.(plaintextSecret, variables.endpointId);
        }

        return sanitized;
      } finally {
        inFlightKeysRef.current.delete(inFlightKey);
      }
    },
    onSuccess: (result, variables, _context, sessionContext) => {
      if (isTransitioningRef.current) {
        return;
      }
      const targetOrgId =
        variables.organizationId ??
        sessionContext.organizationId ??
        organizationId;
      const targetEndpointId = variables.endpointId;
      if (
        !isCanonicalUuid(targetOrgId) ||
        !isCanonicalUuid(targetEndpointId) ||
        (sessionContext.organizationId !== undefined &&
          targetOrgId !== sessionContext.organizationId)
      ) {
        return;
      }

      if (isStrongETag(result.etag)) {
        queryClient.setQueryData<EndpointDetailData>(
          orgKeys.endpointDetail(targetOrgId, targetEndpointId),
          (previous) =>
            previous === undefined
              ? previous
              : {
                  ...previous,
                  etag: result.etag,
                },
        );
      }

      if (isMountedRef.current) {
        onRotatedRef.current?.(result, targetEndpointId);
      }
    },
  });
}
