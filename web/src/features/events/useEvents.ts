import { useLayoutEffect, useMemo, useRef } from "react";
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
  DEFAULT_EVENT_PAGE_SIZE,
  EventValidationError,
  getEvent,
  isCanonicalUuid,
  listEvents,
  tryValidateEventListParams,
  type EventDetail,
  type EventListFilters,
  type EventListQueryParams,
  type EventListResponse,
} from "../../lib/api/events.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import {
  useOrgKeysetPagination,
  type KeysetPaginationState,
} from "../../lib/pagination/useKeysetPagination.ts";

export const DEFAULT_EVENTS_PAGE_SIZE = DEFAULT_EVENT_PAGE_SIZE;

export interface EventQueryOptions {
  readonly enabled?: boolean;
}

/**
 * Query-level retry wrapper for Events read queries: never retries a
 * `CancelledError` raised by session/org transition guards or a client-side
 * `EventValidationError`, while delegating all other errors to the shared
 * `shouldRetryQuery` policy (which already skips all 4xx auth/permission/
 * invalid_cursor/rate-limit errors and `invalid_response`).
 */
export function shouldRetryEventQuery(
  failureCount: number,
  error: unknown,
): boolean {
  if (error instanceof CancelledError || error instanceof EventValidationError) {
    return false;
  }
  return shouldRetryQuery(failureCount, error);
}

/**
 * Cancels the exact in-flight event query via TanStack Query's revert path
 * (restoring prior cached data or pending state and `fetchStatus: "idle"`
 * without entering a spurious error state) and aborts `queryFn` with a
 * reverting `CancelledError`.
 *
 * When `signal.aborted` is already `true`, this fetch has already been
 * cancelled or superseded (e.g. by a newer fetch for the same `queryKey` after
 * a session epoch rotation), so `queryClient.cancelQueries` MUST NOT be called
 * or it would cancel the newer active fetch.
 */
function cancelStaleEventQuery(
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
 * Organization-scoped events list query
 * (`GET /v1/organizations/{organization_id}/events`).
 *
 * - Explicitly binds `organizationId` in both the URL path and React Query key.
 * - Never calls the Bearer-only legacy `/v1/events` route.
 * - Manual refresh only (`refetchOnWindowFocus: false`, `refetchOnReconnect: false`,
 *   no polling / `refetchInterval`).
 * - Disabled whenever `organizationId` is invalid/missing, any supplied filter
 *   fails client-side validation, or org/session context is transitioning.
 * - Captures `(sessionEpoch, organizationId)` at invocation and cancels stale
 *   results before they can populate the cache.
 */
export function useEventsListQuery(
  organizationId: string | undefined,
  params: EventListQueryParams = {},
  options: EventQueryOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, isCurrentSessionContext } = useAuth();
  const { canQueryOrganization, isTransitioning } = useOrganization();

  const isValidOrg = isCanonicalUuid(organizationId);
  const validation = tryValidateEventListParams(params);
  const queryKey = validation.ok
    ? orgKeys.events(organizationId ?? "", validation.params)
    : ([
        "org",
        organizationId ?? "",
        "events",
        "invalid",
        validation.error.field,
        validation.error.code,
      ] as const);

  const isTransitioningRef = useRef(isTransitioning);
  useLayoutEffect(() => {
    isTransitioningRef.current = isTransitioning;
  }, [isTransitioning]);

  const isEnabled =
    (options.enabled ?? true) &&
    isValidOrg &&
    validation.ok &&
    canQueryOrganization(organizationId);

  return useQuery<EventListResponse, Error>({
    queryKey,
    enabled: isEnabled,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: shouldRetryEventQuery,
    queryFn: async ({ signal }) => {
      if (!isValidOrg) {
        throw new EventValidationError(
          "organization_id",
          "invalid_organization_id",
          "Organization ID must be a canonical lowercase UUID.",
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
        cancelStaleEventQuery(queryClient, queryKey, signal);
      }

      const response = await listEvents(
        organizationId,
        validation.params,
        client,
        signal,
      );

      if (
        signal.aborted ||
        isTransitioningRef.current ||
        !isCurrentSessionContext(capturedContext)
      ) {
        cancelStaleEventQuery(queryClient, queryKey, signal);
      }
      return response.data;
    },
  });
}

export interface UseEventsPaginationOptions extends EventListFilters {
  readonly pageSize?: number | undefined;
}

/**
 * Keyset pagination state for `GET /v1/organizations/{organization_id}/events`,
 * synchronously resetting whenever the active organization, `sessionEpoch`, or
 * any supported filter/page size changes.
 */
export function useEventsPagination(
  options: UseEventsPaginationOptions = {},
): KeysetPaginationState {
  const filters = useMemo(
    () => ({
      type: options.type,
      endpointId: options.endpointId,
      receivedFrom: options.receivedFrom,
      receivedTo: options.receivedTo,
      pageSize: options.pageSize,
    }),
    [
      options.endpointId,
      options.pageSize,
      options.receivedFrom,
      options.receivedTo,
      options.type,
    ],
  );
  return useOrgKeysetPagination(filters);
}

/**
 * Organization-scoped event detail query
 * (`GET /v1/organizations/{organization_id}/events/{event_id}`).
 *
 * - Security-audited by the backend (`security.payload_read`): never prefetched,
 *   never polled, and `refetchOnWindowFocus` / `refetchOnReconnect` are disabled.
 * - Disabled whenever `organizationId` or `eventId` is not a canonical
 *   lowercase UUID or org/session context is unavailable/transitioning.
 * - Cancels stale/transition-window responses before they can enter cache.
 * - Never persists event payloads to browser storage.
 */
export function useEventDetailQuery(
  organizationId: string | undefined,
  eventId: string | undefined,
  options: EventQueryOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, isCurrentSessionContext } = useAuth();
  const { canQueryOrganization, isTransitioning } = useOrganization();

  const isValidOrg = isCanonicalUuid(organizationId);
  const isValidEvent = isCanonicalUuid(eventId);
  const queryKey = orgKeys.eventDetail(organizationId ?? "", eventId ?? "");

  const isTransitioningRef = useRef(isTransitioning);
  useLayoutEffect(() => {
    isTransitioningRef.current = isTransitioning;
  }, [isTransitioning]);

  const isEnabled =
    (options.enabled ?? true) &&
    isValidOrg &&
    isValidEvent &&
    canQueryOrganization(organizationId);

  return useQuery<EventDetail, Error>({
    queryKey,
    enabled: isEnabled,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: shouldRetryEventQuery,
    queryFn: async ({ signal }) => {
      if (!isValidOrg) {
        throw new EventValidationError(
          "organization_id",
          "invalid_organization_id",
          "Organization ID must be a canonical lowercase UUID.",
        );
      }
      if (!isValidEvent) {
        throw new EventValidationError(
          "event_id",
          "invalid_event_id",
          "Event ID must be a canonical lowercase UUID.",
        );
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
        cancelStaleEventQuery(queryClient, queryKey, signal);
      }

      const response = await getEvent(organizationId, eventId, client, signal);

      if (
        signal.aborted ||
        isTransitioningRef.current ||
        !isCurrentSessionContext(capturedContext)
      ) {
        cancelStaleEventQuery(queryClient, queryKey, signal);
      }
      return response.data;
    },
  });
}
