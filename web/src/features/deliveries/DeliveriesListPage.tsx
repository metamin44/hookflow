import {
  useEffect,
  useMemo,
  useState,
  type CSSProperties,
  type FormEvent,
} from "react";
import { Link, useSearchParams } from "react-router";

import { ApiErrorAlert } from "../../components/errors/ApiErrorPrimitives.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import {
  DELIVERY_STATES,
  isDeliveryState,
  type DeliveryListFilters,
  type DeliveryState,
} from "../../lib/api/deliveries.ts";
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import {
  DEFAULT_DELIVERIES_PAGE_SIZE,
  useDeliveriesListQuery,
  useDeliveriesPagination,
} from "./useDeliveries.ts";

const CANONICAL_UUID_PATTERN =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

const DATETIME_LOCAL_PATTERN =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?$/;

type DeliveryStateSelectValue = DeliveryState | "all";

type FilterErrorField =
  | "eventId"
  | "endpointId"
  | "createdFrom"
  | "createdTo"
  | "dateRange";

interface FilterValidationError {
  readonly message: string;
  readonly field: FilterErrorField;
}

interface DeliveryFilterFormValues {
  readonly state: DeliveryStateSelectValue;
  readonly eventId: string;
  readonly endpointId: string;
  readonly createdFrom: string;
  readonly createdTo: string;
}

interface DeliveryUrlFilters {
  readonly eventId: string | undefined;
  readonly endpointId: string | undefined;
}

interface ParsedUuidSearchParam {
  readonly value: string | undefined;
  readonly hasParam: boolean;
  readonly isDuplicate: boolean;
  readonly rawFirst: string | null;
}

interface PendingUrlSync {
  readonly target: DeliveryUrlFilters;
  readonly prior: readonly DeliveryUrlFilters[];
}

interface ScopedDeliveryFilterState {
  readonly scopeKey: string;
  readonly organizationId: string | undefined;
  readonly syncedUrlFilters: DeliveryUrlFilters;
  readonly pendingUrlSync: PendingUrlSync | null;
  readonly formValues: DeliveryFilterFormValues;
  readonly appliedFilters: DeliveryListFilters;
  readonly filterError: FilterValidationError | null;
}

const EMPTY_URL_FILTERS: DeliveryUrlFilters = {
  eventId: undefined,
  endpointId: undefined,
};

function urlFiltersEqual(
  a: DeliveryUrlFilters,
  b: DeliveryUrlFilters,
): boolean {
  return a.eventId === b.eventId && a.endpointId === b.endpointId;
}

function parseCanonicalUuidSearchParam(
  searchParams: URLSearchParams,
  paramName: string,
): ParsedUuidSearchParam {
  const allValues = searchParams.getAll(paramName);
  const hasParam = allValues.length > 0;
  const isDuplicate = allValues.length > 1;
  const rawFirst = allValues[0] ?? null;

  if (!hasParam || rawFirst === null || !CANONICAL_UUID_PATTERN.test(rawFirst)) {
    return { value: undefined, hasParam, isDuplicate, rawFirst };
  }

  // Conflicting or mixed-validity duplicate parameters fail closed to undefined
  // so no ambiguous filter is applied; identical repeated canonical UUIDs are
  // accepted and collapsed to a single parameter on Apply.
  if (isDuplicate && !allValues.every((entry) => entry === rawFirst)) {
    return { value: undefined, hasParam, isDuplicate, rawFirst };
  }

  return { value: rawFirst, hasParam, isDuplicate, rawFirst };
}

const FILTER_ERROR_ELEMENT_ID = "deliveries-filter-error";

const INITIAL_FORM_VALUES: DeliveryFilterFormValues = {
  state: "all",
  eventId: "",
  endpointId: "",
  createdFrom: "",
  createdTo: "",
};

const EMPTY_FILTERS: DeliveryListFilters = {};

/**
 * Strictly parses a browser `datetime-local` value (`YYYY-MM-DDTHH:mm[:ss]`)
 * using local calendar components and converts it to a UTC RFC 3339 string.
 * Rejects rollover dates (e.g. Feb 31) and malformed strings.
 */
export function parseDeliveryFilterDateTimeLocal(
  raw: string,
): { readonly iso?: string; readonly timestampMs?: number; readonly error?: string } {
  const trimmed = raw.trim();
  if (trimmed === "") {
    return {};
  }
  const match = DATETIME_LOCAL_PATTERN.exec(trimmed);
  if (match === null) {
    return { error: "Enter a valid date and time." };
  }
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = match[6] !== undefined ? Number(match[6]) : 0;

  if (
    month < 1 ||
    month > 12 ||
    day < 1 ||
    day > 31 ||
    hour > 23 ||
    minute > 59 ||
    second > 59
  ) {
    return { error: "Enter a valid date and time." };
  }

  const localDate = new Date(year, month - 1, day, hour, minute, second, 0);
  const timestampMs = localDate.getTime();
  if (
    !Number.isFinite(timestampMs) ||
    localDate.getFullYear() !== year ||
    localDate.getMonth() !== month - 1 ||
    localDate.getDate() !== day ||
    localDate.getHours() !== hour ||
    localDate.getMinutes() !== minute ||
    localDate.getSeconds() !== second
  ) {
    return { error: "Enter a valid date and time." };
  }

  return { iso: localDate.toISOString(), timestampMs };
}

function validateAndBuildFilters(values: DeliveryFilterFormValues): {
  readonly filters?: DeliveryListFilters;
  readonly error?: FilterValidationError;
} {
  const trimmedEventId = values.eventId.trim();
  if (trimmedEventId !== "" && !CANONICAL_UUID_PATTERN.test(trimmedEventId)) {
    return {
      error: {
        field: "eventId",
        message: "Event ID must be a valid lowercase canonical UUID.",
      },
    };
  }

  const trimmedEndpointId = values.endpointId.trim();
  if (
    trimmedEndpointId !== "" &&
    !CANONICAL_UUID_PATTERN.test(trimmedEndpointId)
  ) {
    return {
      error: {
        field: "endpointId",
        message: "Endpoint ID must be a valid lowercase canonical UUID.",
      },
    };
  }

  const parsedFrom = parseDeliveryFilterDateTimeLocal(values.createdFrom);
  if (parsedFrom.error !== undefined) {
    return {
      error: {
        field: "createdFrom",
        message: `Created from: ${parsedFrom.error}`,
      },
    };
  }

  const parsedTo = parseDeliveryFilterDateTimeLocal(values.createdTo);
  if (parsedTo.error !== undefined) {
    return {
      error: {
        field: "createdTo",
        message: `Created to: ${parsedTo.error}`,
      },
    };
  }

  if (
    parsedFrom.timestampMs !== undefined &&
    parsedTo.timestampMs !== undefined &&
    parsedFrom.timestampMs >= parsedTo.timestampMs
  ) {
    return {
      error: {
        field: "dateRange",
        message:
          "Created from (inclusive) must be earlier than Created to (exclusive).",
      },
    };
  }

  const state =
    values.state !== "all" && isDeliveryState(values.state)
      ? values.state
      : undefined;

  return {
    filters: {
      ...(trimmedEventId !== "" ? { eventId: trimmedEventId } : {}),
      ...(trimmedEndpointId !== "" ? { endpointId: trimmedEndpointId } : {}),
      ...(state !== undefined ? { state } : {}),
      ...(parsedFrom.iso !== undefined ? { createdFrom: parsedFrom.iso } : {}),
      ...(parsedTo.iso !== undefined ? { createdTo: parsedTo.iso } : {}),
    },
  };
}

function hasActiveFilters(filters: DeliveryListFilters): boolean {
  return (
    filters.state !== undefined ||
    filters.eventId !== undefined ||
    filters.endpointId !== undefined ||
    filters.createdFrom !== undefined ||
    filters.createdTo !== undefined
  );
}

function deliveryStateBadgeStyle(state: DeliveryState): CSSProperties {
  switch (state) {
    case "succeeded":
      return {
        backgroundColor: "#e8f5e9",
        color: "#1b5e20",
      };
    case "failed":
      return {
        backgroundColor: "#ffebee",
        color: "#b71c1c",
      };
    case "retrying":
      return {
        backgroundColor: "#fff8e1",
        color: "#7a4f01",
      };
    case "pending":
      return {
        backgroundColor: "#e3f2fd",
        color: "#0d47a1",
      };
    case "expired":
      return {
        backgroundColor: "#f5f5f5",
        color: "#424242",
      };
  }
}

function buildInitialScopedState(
  scopeKey: string,
  organizationId: string | undefined,
  urlFilters: DeliveryUrlFilters,
): ScopedDeliveryFilterState {
  const appliedFilters: DeliveryListFilters = {
    ...(urlFilters.eventId !== undefined
      ? { eventId: urlFilters.eventId }
      : {}),
    ...(urlFilters.endpointId !== undefined
      ? { endpointId: urlFilters.endpointId }
      : {}),
  };

  return {
    scopeKey,
    organizationId,
    syncedUrlFilters: urlFilters,
    pendingUrlSync: null,
    formValues: {
      ...INITIAL_FORM_VALUES,
      eventId: urlFilters.eventId ?? "",
      endpointId: urlFilters.endpointId ?? "",
    },
    appliedFilters: hasActiveFilters(appliedFilters)
      ? appliedFilters
      : EMPTY_FILTERS,
    filterError: null,
  };
}

function applyExternalUrlFilters(
  base: ScopedDeliveryFilterState,
  nextUrlFilters: DeliveryUrlFilters,
): ScopedDeliveryFilterState {
  const eventIdChanged =
    nextUrlFilters.eventId !== base.syncedUrlFilters.eventId;
  const endpointIdChanged =
    nextUrlFilters.endpointId !== base.syncedUrlFilters.endpointId;

  const nextEventId = eventIdChanged
    ? nextUrlFilters.eventId
    : base.appliedFilters.eventId;
  const nextEndpointId = endpointIdChanged
    ? nextUrlFilters.endpointId
    : base.appliedFilters.endpointId;

  const nextAppliedFilters: DeliveryListFilters = {
    ...(base.appliedFilters.state !== undefined
      ? { state: base.appliedFilters.state }
      : {}),
    ...(nextEventId !== undefined ? { eventId: nextEventId } : {}),
    ...(nextEndpointId !== undefined ? { endpointId: nextEndpointId } : {}),
    ...(base.appliedFilters.createdFrom !== undefined
      ? { createdFrom: base.appliedFilters.createdFrom }
      : {}),
    ...(base.appliedFilters.createdTo !== undefined
      ? { createdTo: base.appliedFilters.createdTo }
      : {}),
  };

  const nextFilterError =
    (eventIdChanged && base.filterError?.field === "eventId") ||
    (endpointIdChanged && base.filterError?.field === "endpointId")
      ? null
      : base.filterError;

  return {
    scopeKey: base.scopeKey,
    organizationId: base.organizationId,
    syncedUrlFilters: nextUrlFilters,
    pendingUrlSync: null,
    formValues: {
      ...base.formValues,
      eventId: eventIdChanged
        ? (nextUrlFilters.eventId ?? "")
        : base.formValues.eventId,
      endpointId: endpointIdChanged
        ? (nextUrlFilters.endpointId ?? "")
        : base.formValues.endpointId,
    },
    appliedFilters: hasActiveFilters(nextAppliedFilters)
      ? nextAppliedFilters
      : EMPTY_FILTERS,
    filterError: nextFilterError,
  };
}

function deriveEffectiveFilterState(
  state: ScopedDeliveryFilterState,
  scopeKey: string,
  activeOrganizationId: string | undefined,
  urlFilters: DeliveryUrlFilters,
): {
  readonly effectiveState: ScopedDeliveryFilterState;
  readonly needsPersist: boolean;
  readonly isScopeChange: boolean;
} {
  // Security boundary: when organization or sessionEpoch changes, drop all
  // filters synchronously on the very first render and never carry a previous
  // organization's URL filters into the new scope.
  if (state.scopeKey !== scopeKey) {
    // Initial auth hydration (undefined -> first activeOrganizationId) adopts
    // deep-linked URL filters rather than treating bootstrap as an org switch.
    if (
      state.organizationId === undefined &&
      activeOrganizationId !== undefined
    ) {
      return {
        effectiveState: buildInitialScopedState(
          scopeKey,
          activeOrganizationId,
          urlFilters,
        ),
        needsPersist: true,
        isScopeChange: false,
      };
    }

    const hasValidUrlFilter = !urlFiltersEqual(urlFilters, EMPTY_URL_FILTERS);
    return {
      effectiveState: {
        scopeKey,
        organizationId: activeOrganizationId,
        syncedUrlFilters: urlFilters,
        pendingUrlSync: hasValidUrlFilter
          ? { target: EMPTY_URL_FILTERS, prior: [urlFilters] }
          : null,
        formValues: INITIAL_FORM_VALUES,
        appliedFilters: EMPTY_FILTERS,
        filterError: null,
      },
      needsPersist: true,
      isScopeChange: true,
    };
  }

  // Reconcile an internally initiated setSearchParams transition (which React
  // Router v7 schedules via React.startTransition) so urgent local filter
  // updates are never overwritten by the not-yet-committed previous URL.
  if (state.pendingUrlSync !== null) {
    if (urlFiltersEqual(urlFilters, state.pendingUrlSync.target)) {
      return {
        effectiveState: {
          ...state,
          syncedUrlFilters: urlFilters,
          pendingUrlSync: null,
        },
        needsPersist: true,
        isScopeChange: false,
      };
    }
    if (
      state.pendingUrlSync.prior.some((priorFilters) =>
        urlFiltersEqual(priorFilters, urlFilters),
      )
    ) {
      return {
        effectiveState: state,
        needsPersist: false,
        isScopeChange: false,
      };
    }
    return {
      effectiveState: applyExternalUrlFilters(state, urlFilters),
      needsPersist: true,
      isScopeChange: false,
    };
  }

  // Reconcile external URL navigation (Back/Forward, new deep-link, or
  // external removal of event_id / endpoint_id) while preserving unrelated filters.
  if (!urlFiltersEqual(urlFilters, state.syncedUrlFilters)) {
    return {
      effectiveState: applyExternalUrlFilters(state, urlFilters),
      needsPersist: true,
      isScopeChange: false,
    };
  }

  return {
    effectiveState: state,
    needsPersist: false,
    isScopeChange: false,
  };
}

function buildPendingUrlSync(
  currentPending: PendingUrlSync | null,
  currentUrlFilters: DeliveryUrlFilters,
  targetUrlFilters: DeliveryUrlFilters,
): PendingUrlSync | null {
  if (urlFiltersEqual(targetUrlFilters, currentUrlFilters)) {
    return null;
  }
  const prior =
    currentPending !== null
      ? [...currentPending.prior, currentPending.target, currentUrlFilters]
      : [currentUrlFilters];
  return {
    target: targetUrlFilters,
    prior,
  };
}

export function DeliveriesListPage() {
  const { sessionEpoch } = useAuth();
  const {
    activeOrganizationId,
    activeRole,
    activeStatus,
    canQueryOrganization,
    isTransitioning,
  } = useOrganization();
  const [searchParams, setSearchParams] = useSearchParams();

  const capabilities = useMemo(
    () => getOrganizationCapabilities(activeRole, activeStatus),
    [activeRole, activeStatus],
  );

  const eventParam = parseCanonicalUuidSearchParam(searchParams, "event_id");
  const endpointParam = parseCanonicalUuidSearchParam(
    searchParams,
    "endpoint_id",
  );
  const urlFilters = useMemo<DeliveryUrlFilters>(
    () => ({
      eventId: eventParam.value,
      endpointId: endpointParam.value,
    }),
    [endpointParam.value, eventParam.value],
  );

  // Keep the security scope key strictly limited to (organizationId, sessionEpoch)
  // so URL query changes are never confused with tenant/session transitions.
  const scopeKey = `${activeOrganizationId ?? ""}:${sessionEpoch}`;

  const [scopedState, setScopedState] = useState<ScopedDeliveryFilterState>(
    () => buildInitialScopedState(scopeKey, activeOrganizationId, urlFilters),
  );

  // Derive effective filter state synchronously from (scopeKey, urlFilters) so
  // the very first render after an organization, session, or external URL
  // change never queries with stale filters, while in-flight Apply/Clear URL
  // transitions never wipe simultaneously submitted filters.
  const { effectiveState, needsPersist, isScopeChange } =
    deriveEffectiveFilterState(
      scopedState,
      scopeKey,
      activeOrganizationId,
      urlFilters,
    );
  const { formValues, appliedFilters, filterError } = effectiveState;

  // Persist reconciled state and strip any leftover event_id / endpoint_id from
  // the URL on organization/session changes so returning to a prior scope cannot
  // resurrect obsolete filters.
  useEffect(() => {
    if (
      isScopeChange &&
      (searchParams.has("event_id") || searchParams.has("endpoint_id"))
    ) {
      const nextParams = new URLSearchParams(searchParams);
      nextParams.delete("event_id");
      nextParams.delete("endpoint_id");
      setSearchParams(nextParams, { replace: true });
    }
    if (needsPersist) {
      setScopedState(
        (prev) =>
          deriveEffectiveFilterState(
            prev,
            scopeKey,
            activeOrganizationId,
            urlFilters,
          ).effectiveState,
      );
    }
  }, [
    activeOrganizationId,
    isScopeChange,
    needsPersist,
    scopeKey,
    searchParams,
    setSearchParams,
    urlFilters,
  ]);

  const pagination = useDeliveriesPagination({
    ...appliedFilters,
    pageSize: DEFAULT_DELIVERIES_PAGE_SIZE,
  });

  const listQuery = useDeliveriesListQuery(
    activeOrganizationId,
    {
      ...appliedFilters,
      cursor: pagination.cursor,
      pageSize: DEFAULT_DELIVERIES_PAGE_SIZE,
    },
    { enabled: capabilities.canReadDeliveries },
  );

  if (activeOrganizationId === undefined) {
    return null;
  }

  const deliveries = listQuery.data?.deliveries ?? [];
  const nextCursor = listQuery.data?.next_cursor;
  const hasNextPage = nextCursor !== undefined && nextCursor !== "";
  const filtersApplied = hasActiveFilters(appliedFilters);
  const canManualRefresh =
    capabilities.canReadDeliveries &&
    canQueryOrganization(activeOrganizationId) &&
    !isTransitioning &&
    !listQuery.isFetching;

  const eventIdInvalid = filterError?.field === "eventId";
  const endpointIdInvalid = filterError?.field === "endpointId";
  const createdFromInvalid =
    filterError?.field === "createdFrom" || filterError?.field === "dateRange";
  const createdToInvalid =
    filterError?.field === "createdTo" || filterError?.field === "dateRange";

  const updateFormValues = (
    updater: (prev: DeliveryFilterFormValues) => DeliveryFilterFormValues,
  ) => {
    setScopedState((prev) => {
      const base = deriveEffectiveFilterState(
        prev,
        scopeKey,
        activeOrganizationId,
        urlFilters,
      ).effectiveState;
      return {
        ...base,
        formValues: updater(base.formValues),
      };
    });
  };

  const handleApplyFilters = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (isTransitioning) {
      return;
    }
    const result = validateAndBuildFilters(formValues);
    if (result.error !== undefined || result.filters === undefined) {
      const nextError: FilterValidationError = result.error ?? {
        field: "eventId",
        message: "Invalid filter values.",
      };
      setScopedState((prev) => {
        const base = deriveEffectiveFilterState(
          prev,
          scopeKey,
          activeOrganizationId,
          urlFilters,
        ).effectiveState;
        return {
          ...base,
          filterError: nextError,
        };
      });
      return;
    }
    const nextFilters = result.filters;
    const desiredRawEventId = nextFilters.eventId ?? null;
    const desiredRawEndpointId = nextFilters.endpointId ?? null;

    // Synchronize the URL whenever a deep-link parameter is currently present
    // (valid, malformed, or duplicated — F16F3D2R-01) or an internal URL sync
    // for that parameter is already pending, without promoting manual
    // non-deep-link filters into the URL where they would outlive AppShell
    // session-rotation remounts.
    const hasPendingEventSync =
      effectiveState.pendingUrlSync !== null &&
      effectiveState.pendingUrlSync.target.eventId !== urlFilters.eventId;
    const hasPendingEndpointSync =
      effectiveState.pendingUrlSync !== null &&
      effectiveState.pendingUrlSync.target.endpointId !== urlFilters.endpointId;

    const shouldSyncEventParam =
      (eventParam.hasParam &&
        (eventParam.isDuplicate || eventParam.rawFirst !== desiredRawEventId)) ||
      hasPendingEventSync;
    const shouldSyncEndpointParam =
      (endpointParam.hasParam &&
        (endpointParam.isDuplicate ||
          endpointParam.rawFirst !== desiredRawEndpointId)) ||
      hasPendingEndpointSync;
    const shouldUpdateUrl = shouldSyncEventParam || shouldSyncEndpointParam;

    const nextTargetUrlFilters: DeliveryUrlFilters = {
      eventId: shouldSyncEventParam
        ? nextFilters.eventId
        : effectiveState.pendingUrlSync !== null
          ? effectiveState.pendingUrlSync.target.eventId
          : urlFilters.eventId,
      endpointId: shouldSyncEndpointParam
        ? nextFilters.endpointId
        : effectiveState.pendingUrlSync !== null
          ? effectiveState.pendingUrlSync.target.endpointId
          : urlFilters.endpointId,
    };

    if (shouldUpdateUrl) {
      const nextParams = new URLSearchParams(searchParams);
      if (shouldSyncEventParam) {
        if (nextFilters.eventId !== undefined) {
          nextParams.set("event_id", nextFilters.eventId);
        } else {
          nextParams.delete("event_id");
        }
      }
      if (shouldSyncEndpointParam) {
        if (nextFilters.endpointId !== undefined) {
          nextParams.set("endpoint_id", nextFilters.endpointId);
        } else {
          nextParams.delete("endpoint_id");
        }
      }
      setSearchParams(nextParams, { replace: true });
    }
    setScopedState((prev) => {
      const base = deriveEffectiveFilterState(
        prev,
        scopeKey,
        activeOrganizationId,
        urlFilters,
      ).effectiveState;
      const pendingUrlSync = shouldUpdateUrl
        ? buildPendingUrlSync(
            base.pendingUrlSync,
            urlFilters,
            nextTargetUrlFilters,
          )
        : base.pendingUrlSync;
      return {
        ...base,
        syncedUrlFilters: shouldUpdateUrl
          ? pendingUrlSync === null
            ? nextTargetUrlFilters
            : urlFilters
          : base.syncedUrlFilters,
        pendingUrlSync,
        appliedFilters: nextFilters,
        filterError: null,
      };
    });
  };

  const handleClearFilters = () => {
    if (isTransitioning) {
      return;
    }
    const shouldUpdateUrl =
      searchParams.has("event_id") ||
      searchParams.has("endpoint_id") ||
      effectiveState.pendingUrlSync !== null;
    if (shouldUpdateUrl) {
      const nextParams = new URLSearchParams(searchParams);
      nextParams.delete("event_id");
      nextParams.delete("endpoint_id");
      setSearchParams(nextParams, { replace: true });
    }
    setScopedState((prev) => {
      const base = deriveEffectiveFilterState(
        prev,
        scopeKey,
        activeOrganizationId,
        urlFilters,
      ).effectiveState;
      const pendingUrlSync = shouldUpdateUrl
        ? buildPendingUrlSync(
            base.pendingUrlSync,
            urlFilters,
            EMPTY_URL_FILTERS,
          )
        : null;
      return {
        scopeKey,
        organizationId: activeOrganizationId,
        syncedUrlFilters:
          pendingUrlSync === null ? EMPTY_URL_FILTERS : urlFilters,
        pendingUrlSync,
        formValues: INITIAL_FORM_VALUES,
        appliedFilters: EMPTY_FILTERS,
        filterError: null,
      };
    });
  };

  return (
    <section aria-label="Organization deliveries">
      <div
        style={{
          display: "flex",
          justifyContent: "space-between",
          alignItems: "center",
          flexWrap: "wrap",
          gap: "0.75rem",
          marginBottom: "1rem",
        }}
      >
        <h1 style={{ margin: 0 }}>Deliveries</h1>

        {capabilities.canReadDeliveries ? (
          <button
            type="button"
            disabled={!canManualRefresh}
            onClick={() => void listQuery.refetch()}
          >
            {listQuery.isFetching ? "Refreshing…" : "Refresh"}
          </button>
        ) : null}
      </div>

      {!capabilities.canReadDeliveries ? (
        <div
          role="status"
          data-testid="deliveries-forbidden-notice"
          style={{
            padding: "1rem",
            border: "1px solid #d0d7de",
            borderRadius: "6px",
            backgroundColor: "#fafafa",
          }}
        >
          You do not have permission to view deliveries in this organization.
        </div>
      ) : (
        <>
          <form
            aria-label="Filter deliveries"
            onSubmit={handleApplyFilters}
            style={{
              display: "grid",
              gridTemplateColumns: "repeat(auto-fit, minmax(13rem, 1fr))",
              gap: "0.75rem",
              padding: "0.9rem 1rem",
              border: "1px solid #e5e5e5",
              borderRadius: "6px",
              backgroundColor: "#fafafa",
              marginBottom: "1rem",
            }}
          >
            <div style={{ display: "flex", flexDirection: "column", gap: "0.25rem" }}>
              <label htmlFor="deliveries-state-filter" style={{ fontWeight: 600 }}>
                State
              </label>
              <select
                id="deliveries-state-filter"
                value={formValues.state}
                disabled={isTransitioning}
                onChange={(e) => {
                  const next = e.target.value as DeliveryStateSelectValue;
                  updateFormValues((prev) => ({ ...prev, state: next }));
                }}
                style={{ padding: "0.35rem 0.5rem" }}
              >
                <option value="all">All states</option>
                {DELIVERY_STATES.map((state) => (
                  <option key={state} value={state}>
                    {state}
                  </option>
                ))}
              </select>
            </div>

            <div style={{ display: "flex", flexDirection: "column", gap: "0.25rem" }}>
              <label htmlFor="deliveries-event-id-filter" style={{ fontWeight: 600 }}>
                Event ID
              </label>
              <input
                id="deliveries-event-id-filter"
                type="text"
                placeholder="Canonical event UUID"
                value={formValues.eventId}
                disabled={isTransitioning}
                aria-invalid={eventIdInvalid || undefined}
                aria-describedby={
                  eventIdInvalid ? FILTER_ERROR_ELEMENT_ID : undefined
                }
                onChange={(e) => {
                  const next = e.target.value;
                  updateFormValues((prev) => ({ ...prev, eventId: next }));
                }}
                style={{ padding: "0.35rem 0.5rem", fontFamily: "monospace" }}
              />
            </div>

            <div style={{ display: "flex", flexDirection: "column", gap: "0.25rem" }}>
              <label
                htmlFor="deliveries-endpoint-id-filter"
                style={{ fontWeight: 600 }}
              >
                Endpoint ID
              </label>
              <input
                id="deliveries-endpoint-id-filter"
                type="text"
                placeholder="Canonical endpoint UUID"
                value={formValues.endpointId}
                disabled={isTransitioning}
                aria-invalid={endpointIdInvalid || undefined}
                aria-describedby={
                  endpointIdInvalid ? FILTER_ERROR_ELEMENT_ID : undefined
                }
                onChange={(e) => {
                  const next = e.target.value;
                  updateFormValues((prev) => ({ ...prev, endpointId: next }));
                }}
                style={{ padding: "0.35rem 0.5rem", fontFamily: "monospace" }}
              />
            </div>

            <div style={{ display: "flex", flexDirection: "column", gap: "0.25rem" }}>
              <label
                htmlFor="deliveries-created-from-filter"
                style={{ fontWeight: 600 }}
              >
                Created from (inclusive)
              </label>
              <input
                id="deliveries-created-from-filter"
                type="datetime-local"
                value={formValues.createdFrom}
                disabled={isTransitioning}
                aria-invalid={createdFromInvalid || undefined}
                aria-describedby={
                  createdFromInvalid ? FILTER_ERROR_ELEMENT_ID : undefined
                }
                onChange={(e) => {
                  const next = e.target.value;
                  updateFormValues((prev) => ({ ...prev, createdFrom: next }));
                }}
                style={{ padding: "0.35rem 0.5rem" }}
              />
            </div>

            <div style={{ display: "flex", flexDirection: "column", gap: "0.25rem" }}>
              <label
                htmlFor="deliveries-created-to-filter"
                style={{ fontWeight: 600 }}
              >
                Created to (exclusive)
              </label>
              <input
                id="deliveries-created-to-filter"
                type="datetime-local"
                value={formValues.createdTo}
                disabled={isTransitioning}
                aria-invalid={createdToInvalid || undefined}
                aria-describedby={
                  createdToInvalid ? FILTER_ERROR_ELEMENT_ID : undefined
                }
                onChange={(e) => {
                  const next = e.target.value;
                  updateFormValues((prev) => ({ ...prev, createdTo: next }));
                }}
                style={{ padding: "0.35rem 0.5rem" }}
              />
            </div>

            <div
              style={{
                display: "flex",
                alignItems: "flex-end",
                gap: "0.5rem",
              }}
            >
              <button type="submit" disabled={isTransitioning}>
                Apply filters
              </button>
              <button
                type="button"
                disabled={
                  isTransitioning ||
                  (!filtersApplied &&
                    formValues.state === "all" &&
                    formValues.eventId === "" &&
                    formValues.endpointId === "" &&
                    formValues.createdFrom === "" &&
                    formValues.createdTo === "")
                }
                onClick={handleClearFilters}
              >
                Clear filters
              </button>
            </div>

            {filterError !== null ? (
              <p
                id={FILTER_ERROR_ELEMENT_ID}
                role="alert"
                data-testid="deliveries-filter-error"
                style={{
                  gridColumn: "1 / -1",
                  margin: 0,
                  color: "#b71c1c",
                  fontSize: "0.9rem",
                }}
              >
                {filterError.message}
              </p>
            ) : null}
          </form>

          {!canQueryOrganization(activeOrganizationId) || listQuery.isPending ? (
            <p role="status" data-testid="deliveries-loading">
              Loading deliveries…
            </p>
          ) : listQuery.isError ? (
            <ApiErrorAlert
              error={listQuery.error}
              title="Unable to load deliveries"
              onRetry={() => void listQuery.refetch()}
            />
          ) : deliveries.length === 0 ? (
            <div
              data-testid="deliveries-empty"
              style={{
                padding: "1.5rem",
                border: "1px solid #e5e5e5",
                borderRadius: "6px",
                color: "#555",
              }}
            >
              <p style={{ margin: 0 }}>
                {filtersApplied
                  ? "No deliveries match the current filters."
                  : "No deliveries found in this organization."}
              </p>
              {filtersApplied ? (
                <p style={{ marginTop: "0.75rem", marginBottom: 0 }}>
                  <button
                    type="button"
                    disabled={isTransitioning}
                    onClick={handleClearFilters}
                  >
                    Reset filters
                  </button>
                </p>
              ) : null}
            </div>
          ) : (
            <>
              <div style={{ overflowX: "auto" }}>
                <table
                  data-testid="deliveries-table"
                  style={{
                    width: "100%",
                    borderCollapse: "collapse",
                    textAlign: "left",
                  }}
                >
                  <thead>
                    <tr style={{ borderBottom: "2px solid #e5e5e5" }}>
                      <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                        Delivery ID
                      </th>
                      <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                        State
                      </th>
                      <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                        Event ID
                      </th>
                      <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                        Endpoint ID
                      </th>
                      <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                        Attempts
                      </th>
                      <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                        Last status
                      </th>
                      <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                        Created
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {deliveries.map((delivery) => {
                      const badgeColors = deliveryStateBadgeStyle(
                        delivery.state,
                      );
                      return (
                        <tr
                          key={delivery.id}
                          style={{ borderBottom: "1px solid #eee" }}
                        >
                          <td
                            style={{
                              padding: "0.65rem 0.75rem",
                              fontFamily: "monospace",
                              fontSize: "0.875rem",
                              whiteSpace: "nowrap",
                            }}
                          >
                            <Link
                              to={`/orgs/${encodeURIComponent(activeOrganizationId)}/deliveries/${encodeURIComponent(delivery.id)}`}
                              aria-label={`View delivery ${delivery.id}`}
                            >
                              <code>{delivery.id}</code>
                            </Link>
                          </td>
                          <td
                            style={{
                              padding: "0.65rem 0.75rem",
                              whiteSpace: "nowrap",
                            }}
                          >
                            <span
                              data-testid={`delivery-state-${delivery.id}`}
                              style={{
                                display: "inline-block",
                                padding: "0.15rem 0.5rem",
                                borderRadius: "999px",
                                fontSize: "0.85rem",
                                ...badgeColors,
                              }}
                            >
                              {delivery.state}
                            </span>
                            {delivery.in_progress ? (
                              <span
                                data-testid={`delivery-in-progress-${delivery.id}`}
                                style={{
                                  marginLeft: "0.4rem",
                                  fontSize: "0.8rem",
                                  color: "#555",
                                }}
                              >
                                (in progress)
                              </span>
                            ) : null}
                          </td>
                          <td
                            style={{
                              padding: "0.65rem 0.75rem",
                              fontFamily: "monospace",
                              fontSize: "0.85rem",
                              whiteSpace: "nowrap",
                            }}
                          >
                            {capabilities.canReadEvents &&
                            CANONICAL_UUID_PATTERN.test(delivery.event_id) ? (
                              <Link
                                to={`/orgs/${encodeURIComponent(activeOrganizationId)}/events/${encodeURIComponent(delivery.event_id)}`}
                                aria-label={`View event ${delivery.event_id}`}
                              >
                                <code>{delivery.event_id}</code>
                              </Link>
                            ) : (
                              <code>{delivery.event_id}</code>
                            )}
                          </td>
                          <td
                            style={{
                              padding: "0.65rem 0.75rem",
                              fontFamily: "monospace",
                              fontSize: "0.85rem",
                              whiteSpace: "nowrap",
                            }}
                          >
                            {capabilities.canReadEndpoints &&
                            CANONICAL_UUID_PATTERN.test(
                              delivery.endpoint_id,
                            ) ? (
                              <Link
                                to={`/orgs/${encodeURIComponent(activeOrganizationId)}/endpoints/${encodeURIComponent(delivery.endpoint_id)}`}
                                aria-label={`View endpoint ${delivery.endpoint_id}`}
                              >
                                <code>{delivery.endpoint_id}</code>
                              </Link>
                            ) : (
                              <code>{delivery.endpoint_id}</code>
                            )}
                          </td>
                          <td
                            style={{
                              padding: "0.65rem 0.75rem",
                              fontSize: "0.875rem",
                              whiteSpace: "nowrap",
                            }}
                          >
                            {delivery.attempt_count}
                            {delivery.generation > 1 ? (
                              <span
                                style={{
                                  marginLeft: "0.35rem",
                                  fontSize: "0.8rem",
                                  color: "#555",
                                }}
                              >
                                (gen {delivery.generation})
                              </span>
                            ) : null}
                          </td>
                          <td
                            style={{
                              padding: "0.65rem 0.75rem",
                              fontSize: "0.875rem",
                              whiteSpace: "nowrap",
                            }}
                          >
                            {delivery.last_response_status !== null
                              ? String(delivery.last_response_status)
                              : "—"}
                          </td>
                          <td
                            style={{
                              padding: "0.65rem 0.75rem",
                              fontSize: "0.85rem",
                              whiteSpace: "nowrap",
                            }}
                          >
                            <time dateTime={delivery.created_at}>
                              {delivery.created_at}
                            </time>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>

              <nav
                aria-label="Deliveries pagination"
                style={{
                  display: "flex",
                  gap: "0.5rem",
                  alignItems: "center",
                  marginTop: "1rem",
                }}
              >
                <button
                  type="button"
                  disabled={
                    pagination.isFirstPage ||
                    listQuery.isFetching ||
                    isTransitioning
                  }
                  onClick={() => pagination.goToFirstPage()}
                >
                  First
                </button>
                <button
                  type="button"
                  disabled={
                    !pagination.canGoPrevious ||
                    listQuery.isFetching ||
                    isTransitioning
                  }
                  onClick={() => pagination.goToPreviousPage()}
                >
                  Previous
                </button>
                <span
                  data-testid="deliveries-page-indicator"
                  style={{ fontSize: "0.9rem", color: "#555" }}
                >
                  Page {pagination.previousCursors.length + 1}
                </span>
                <button
                  type="button"
                  disabled={
                    !hasNextPage || listQuery.isFetching || isTransitioning
                  }
                  onClick={() => {
                    if (nextCursor !== undefined && nextCursor !== "") {
                      pagination.goToNextPage(nextCursor);
                    }
                  }}
                >
                  Next
                </button>
              </nav>
            </>
          )}
        </>
      )}
    </section>
  );
}
