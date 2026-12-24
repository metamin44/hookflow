import {
  MutationCache,
  QueryCache,
  QueryClient,
  type Mutation,
  type Query,
} from "@tanstack/react-query";

import { isApiError } from "../lib/api/index.ts";
import { authKeys, isOrgQueryKey } from "../lib/auth/queryKeys.ts";

export interface SessionMutationContext {
  readonly sessionEpoch: number;
  readonly organizationId?: string;
}

export const SESSION_MUTATION_META_KEY = "hookflowSessionContext";

export function extractSessionMutationContextFromMeta(
  meta: Record<string, unknown> | undefined,
): SessionMutationContext | undefined {
  if (meta === undefined) {
    return undefined;
  }
  const raw = meta[SESSION_MUTATION_META_KEY];
  if (typeof raw !== "object" || raw === null) {
    return undefined;
  }
  const record = raw as Record<string, unknown>;
  const epoch = record["sessionEpoch"];
  const orgId = record["organizationId"];
  if (typeof epoch !== "number" || !Number.isFinite(epoch)) {
    return undefined;
  }
  if (orgId !== undefined && typeof orgId !== "string") {
    return undefined;
  }
  return {
    sessionEpoch: epoch,
    ...(orgId !== undefined ? { organizationId: orgId } : {}),
  };
}

export interface AppQueryClientOptions {
  readonly onQueryError?: (error: unknown, queryKey: readonly unknown[]) => void;
  readonly onMutationStart?: (
    mutation: Mutation<unknown, unknown, unknown, unknown>,
  ) => void;
  readonly onMutationError?: (
    error: unknown,
    meta: Record<string, unknown> | undefined,
    mutation: Mutation<unknown, unknown, unknown, unknown>,
  ) => void;
}

export function shouldRetryQuery(failureCount: number, error: unknown): boolean {
  if (failureCount >= 1) {
    return false;
  }
  if (isApiError(error)) {
    // Never retry 401, 403, or any 4xx client/auth/CSRF/rate-limit error.
    if (error.status >= 400 && error.status < 500) {
      return false;
    }
    if (error.kind === "invalid_response") {
      return false;
    }
  }
  return true;
}

export function createAppQueryClient(
  options: AppQueryClientOptions = {},
): QueryClient {
  return new QueryClient({
    queryCache: new QueryCache({
      onError: (error, query) => {
        options.onQueryError?.(error, query.queryKey);
      },
    }),
    mutationCache: new MutationCache({
      onMutate: (_variables, mutation) => {
        options.onMutationStart?.(mutation);
      },
      onError: (error, _variables, _context, mutation) => {
        options.onMutationError?.(error, mutation.options.meta, mutation);
      },
    }),
    defaultOptions: {
      queries: {
        staleTime: 30_000,
        refetchOnWindowFocus: true,
        retry: shouldRetryQuery,
      },
      mutations: {
        // Never automatically retry mutations (prevents duplicate unsafe operations).
        retry: false,
      },
    },
  });
}

/**
 * Clears all TanStack Query and Mutation caches (used on logout, logout-all, and confirmed 401).
 */
export function clearAllSessionCaches(queryClient: QueryClient): void {
  queryClient.clear();
  queryClient.getMutationCache().clear();
}

/**
 * Removes all organization-scoped query data and cursor-dependent state.
 */
export function clearOrganizationCaches(queryClient: QueryClient): void {
  queryClient.removeQueries({
    predicate: (query) => isOrgQueryKey(query.queryKey),
  });
}

/**
 * Cancels and removes organization-scoped queries belonging to superseded
 * organizations (and any pre-transition snapshot queries) without touching
 * fresh queries belonging to the newly committed active organization.
 */
export async function cancelAndClearStaleOrganizationCaches(
  queryClient: QueryClient,
  nextActiveOrganizationId: string | undefined,
  preTransitionQueries?: ReadonlySet<Query>,
): Promise<void> {
  const isStaleOrgQuery = (query: Query): boolean => {
    if (!isOrgQueryKey(query.queryKey)) {
      return false;
    }
    if (preTransitionQueries !== undefined && preTransitionQueries.has(query)) {
      return true;
    }
    if (nextActiveOrganizationId === undefined) {
      return true;
    }
    return query.queryKey[1] !== nextActiveOrganizationId;
  };

  await queryClient.cancelQueries({ predicate: isStaleOrgQuery });
  queryClient.removeQueries({ predicate: isStaleOrgQuery });
}

/**
 * Clears session- and organization-dependent caches after a password change rotation.
 * Callers perform a single authoritative /v1/auth/me revalidation afterward.
 */
export function clearPasswordDependentCaches(queryClient: QueryClient): void {
  clearOrganizationCaches(queryClient);
  queryClient.removeQueries({ queryKey: authKeys.sessions });
}

/**
 * Invalidates session- and organization-dependent caches after a password change rotation.
 */
export async function invalidateAfterPasswordChange(
  queryClient: QueryClient,
): Promise<void> {
  clearPasswordDependentCaches(queryClient);
}
