import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";

export type PaginationFilterPrimitive = string | number | boolean | undefined;

export type PaginationFilters = Readonly<
  Record<string, PaginationFilterPrimitive>
>;

export interface KeysetPaginationOptions {
  readonly organizationId: string | undefined;
  readonly sessionEpoch: number;
  readonly filters?: PaginationFilters;
  readonly filterKey?: string;
}

export interface KeysetPaginationState {
  readonly cursor: string | undefined;
  readonly previousCursors: readonly (string | undefined)[];
  readonly canGoPrevious: boolean;
  readonly isFirstPage: boolean;
  readonly goToNextPage: (nextCursor: string | undefined) => void;
  readonly goToPreviousPage: () => void;
  readonly goToFirstPage: () => void;
  readonly reset: () => void;
}

interface InternalPaginationState {
  readonly scopeKey: string;
  readonly currentCursor: string | undefined;
  readonly previousCursors: readonly (string | undefined)[];
}

const EMPTY_CURSOR_STACK: readonly (string | undefined)[] = [];

function lengthPrefix(value: string): string {
  return `${value.length}:${value}`;
}

/**
 * Deterministically serializes non-sensitive query filter values into a
 * collision-free fingerprint. Undefined and empty-string entries are omitted so
 * equivalent filter states produce identical fingerprints.
 */
export function serializePaginationFilters(
  filters?: PaginationFilters,
): string {
  if (filters === undefined) {
    return "";
  }
  const entries = Object.entries(filters)
    .filter(
      (entry): entry is [string, string | number | boolean] =>
        (typeof entry[1] === "string" && entry[1] !== "") ||
        (typeof entry[1] === "number" && Number.isFinite(entry[1])) ||
        typeof entry[1] === "boolean",
    )
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));

  return entries
    .map(([key, value]) => `${lengthPrefix(key)}=${lengthPrefix(String(value))}`)
    .join("|");
}

/**
 * Builds an unambiguous scope key binding pagination state to the active
 * organization, session epoch, and filter fingerprint.
 */
export function buildPaginationScopeKey(
  organizationId: string | undefined,
  sessionEpoch: number,
  filterFingerprint: string,
): string {
  return [
    lengthPrefix(organizationId ?? ""),
    lengthPrefix(String(sessionEpoch)),
    lengthPrefix(filterFingerprint),
  ].join("|");
}

/**
 * Reusable keyset pagination state hook for HookFlow's HMAC-signed opaque
 * cursors. Synchronously resets to the first page whenever organizationId,
 * sessionEpoch, or filters change so a cursor is never reused across tenants,
 * rotated sessions, or mismatched filter fingerprints.
 */
export function useKeysetPagination(
  options: KeysetPaginationOptions,
): KeysetPaginationState {
  const { organizationId, sessionEpoch, filters, filterKey } = options;

  const filterFingerprint = useMemo(
    () =>
      filterKey !== undefined ? filterKey : serializePaginationFilters(filters),
    [filterKey, filters],
  );

  const scopeKey = useMemo(
    () => buildPaginationScopeKey(organizationId, sessionEpoch, filterFingerprint),
    [organizationId, sessionEpoch, filterFingerprint],
  );

  const currentScopeKeyRef = useRef(scopeKey);
  useLayoutEffect(() => {
    currentScopeKeyRef.current = scopeKey;
  }, [scopeKey]);

  const [state, setState] = useState<InternalPaginationState>(() => ({
    scopeKey,
    currentCursor: undefined,
    previousCursors: EMPTY_CURSOR_STACK,
  }));

  // Drop superseded cursor history from React state when scope changes.
  useEffect(() => {
    setState((prev) =>
      prev.scopeKey === scopeKey
        ? prev
        : {
            scopeKey,
            currentCursor: undefined,
            previousCursors: EMPTY_CURSOR_STACK,
          },
    );
  }, [scopeKey]);

  // Synchronous scope guard: never expose a stale cursor even on the first
  // render frame of an org switch, session rotation, or filter change.
  const activeState: InternalPaginationState =
    state.scopeKey === scopeKey
      ? state
      : {
          scopeKey,
          currentCursor: undefined,
          previousCursors: EMPTY_CURSOR_STACK,
        };

  const goToNextPage = useCallback(
    (nextCursor: string | undefined) => {
      if (
        nextCursor === undefined ||
        nextCursor === "" ||
        scopeKey !== currentScopeKeyRef.current
      ) {
        return;
      }
      setState((prev) => {
        if (scopeKey !== currentScopeKeyRef.current) {
          return prev;
        }
        const base =
          prev.scopeKey === scopeKey
            ? prev
            : {
                scopeKey,
                currentCursor: undefined,
                previousCursors: EMPTY_CURSOR_STACK,
              };
        if (base.currentCursor === nextCursor) {
          return base;
        }
        return {
          scopeKey,
          currentCursor: nextCursor,
          previousCursors: [...base.previousCursors, base.currentCursor],
        };
      });
    },
    [scopeKey],
  );

  const goToPreviousPage = useCallback(() => {
    if (scopeKey !== currentScopeKeyRef.current) {
      return;
    }
    setState((prev) => {
      if (scopeKey !== currentScopeKeyRef.current) {
        return prev;
      }
      if (prev.scopeKey !== scopeKey || prev.previousCursors.length === 0) {
        return {
          scopeKey,
          currentCursor: undefined,
          previousCursors: EMPTY_CURSOR_STACK,
        };
      }
      const nextStack = prev.previousCursors.slice(0, -1);
      const previousCursor =
        prev.previousCursors[prev.previousCursors.length - 1];
      return {
        scopeKey,
        currentCursor: previousCursor,
        previousCursors: nextStack,
      };
    });
  }, [scopeKey]);

  const reset = useCallback(() => {
    if (scopeKey !== currentScopeKeyRef.current) {
      return;
    }
    setState((prev) => {
      if (scopeKey !== currentScopeKeyRef.current) {
        return prev;
      }
      return {
        scopeKey,
        currentCursor: undefined,
        previousCursors: EMPTY_CURSOR_STACK,
      };
    });
  }, [scopeKey]);

  return {
    cursor: activeState.currentCursor,
    previousCursors: activeState.previousCursors,
    canGoPrevious: activeState.previousCursors.length > 0,
    isFirstPage:
      activeState.currentCursor === undefined &&
      activeState.previousCursors.length === 0,
    goToNextPage,
    goToPreviousPage,
    goToFirstPage: reset,
    reset,
  };
}

/**
 * Convenience wrapper that automatically binds keyset pagination to the active
 * organization and sessionEpoch from context.
 */
export function useOrgKeysetPagination(
  filters?: PaginationFilters,
): KeysetPaginationState {
  const { sessionEpoch } = useAuth();
  const { activeOrganizationId } = useOrganization();
  return useKeysetPagination({
    organizationId: activeOrganizationId,
    sessionEpoch,
    ...(filters !== undefined ? { filters } : {}),
  });
}
