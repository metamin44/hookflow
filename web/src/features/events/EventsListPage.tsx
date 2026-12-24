import {
  useEffect,
  useMemo,
  useState,
  type FormEvent,
} from "react";
import { Link, useSearchParams } from "react-router";

import { ApiErrorAlert } from "../../components/errors/ApiErrorPrimitives.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import {
  DEFAULT_EVENT_PAGE_SIZE,
  isCanonicalUuid,
  isValidEventPageSize,
  isValidEventType,
  type EventListFilters,
  type EventSummary,
} from "../../lib/api/events.ts";
import { isApiError } from "../../lib/api/index.ts";
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import {
  DEFAULT_EVENTS_PAGE_SIZE,
  useEventsListQuery,
  useEventsPagination,
} from "./useEvents.ts";

const DATETIME_LOCAL_PATTERN =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?$/;

const PAGE_SIZE_OPTIONS = [25, 50, 100] as const;

type FilterErrorField =
  | "type"
  | "endpointId"
  | "receivedFrom"
  | "receivedTo"
  | "dateRange"
  | "pageSize";

interface FilterValidationError {
  readonly field: FilterErrorField;
  readonly message: string;
}

interface EventFilterFormValues {
  readonly type: string;
  readonly endpointId: string;
  readonly receivedFrom: string;
  readonly receivedTo: string;
  readonly pageSize: number;
}

interface ParsedUuidSearchParam {
  readonly value: string | undefined;
  readonly hasParam: boolean;
  readonly isDuplicate: boolean;
  readonly rawFirst: string | null;
}

interface PendingEndpointUrlSync {
  readonly targetEndpointId: string | undefined;
  readonly priorEndpointIds: readonly (string | undefined)[];
}

interface ScopedEventFilterState {
  readonly scopeKey: string;
  readonly organizationId: string | undefined;
  readonly syncedUrlEndpointId: string | undefined;
  readonly pendingUrlSync: PendingEndpointUrlSync | null;
  readonly formValues: EventFilterFormValues;
  readonly appliedFilters: EventListFilters;
  readonly appliedPageSize: number;
  readonly filterError: FilterValidationError | null;
}

function parseCanonicalUuidSearchParam(
  searchParams: URLSearchParams,
  paramName: string,
): ParsedUuidSearchParam {
  const allValues = searchParams.getAll(paramName);
  const hasParam = allValues.length > 0;
  const isDuplicate = allValues.length > 1;
  const rawFirst = allValues[0] ?? null;

  if (!hasParam || rawFirst === null || !isCanonicalUuid(rawFirst)) {
    return { value: undefined, hasParam, isDuplicate, rawFirst };
  }

  // Conflicting or mixed-validity duplicate parameters fail closed to undefined;
  // identical repeated canonical UUIDs are accepted and normalized on Apply.
  if (isDuplicate && !allValues.every((entry) => entry === rawFirst)) {
    return { value: undefined, hasParam, isDuplicate, rawFirst };
  }

  return { value: rawFirst, hasParam, isDuplicate, rawFirst };
}

const FILTER_ERROR_ELEMENT_ID = "events-filter-error";

const INITIAL_FORM_VALUES: EventFilterFormValues = {
  type: "",
  endpointId: "",
  receivedFrom: "",
  receivedTo: "",
  pageSize: DEFAULT_EVENTS_PAGE_SIZE,
};

const EMPTY_FILTERS: EventListFilters = {};

/**
 * Strictly parses a browser `datetime-local` value (`YYYY-MM-DDTHH:mm[:ss]`)
 * using local calendar components and converts it to a UTC RFC 3339 string
 * (uppercase `T` and `Z`). Rejects rollover calendar dates (e.g. Feb 31).
 */
export function parseEventFilterDateTimeLocal(raw: string): {
  readonly iso?: string;
  readonly timestampMs?: number;
  readonly error?: string;
} {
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

function validateAndBuildEventFilters(values: EventFilterFormValues): {
  readonly filters?: EventListFilters;
  readonly pageSize?: number;
  readonly error?: FilterValidationError;
} {
  const trimmedType = values.type.trim();
  if (trimmedType !== "" && !isValidEventType(trimmedType)) {
    return {
      error: {
        field: "type",
        message:
          "Event type must be 1 to 160 lowercase characters from a-z, 0-9, '_', '.' and '-'.",
      },
    };
  }

  const trimmedEndpointId = values.endpointId.trim();
  if (trimmedEndpointId !== "" && !isCanonicalUuid(trimmedEndpointId)) {
    return {
      error: {
        field: "endpointId",
        message: "Endpoint ID must be a valid lowercase canonical UUID.",
      },
    };
  }

  const parsedFrom = parseEventFilterDateTimeLocal(values.receivedFrom);
  if (parsedFrom.error !== undefined) {
    return {
      error: {
        field: "receivedFrom",
        message: `Received from: ${parsedFrom.error}`,
      },
    };
  }

  const parsedTo = parseEventFilterDateTimeLocal(values.receivedTo);
  if (parsedTo.error !== undefined) {
    return {
      error: {
        field: "receivedTo",
        message: `Received to: ${parsedTo.error}`,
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
          "Received from (inclusive) must be earlier than Received to (exclusive).",
      },
    };
  }

  if (!isValidEventPageSize(values.pageSize)) {
    return {
      error: {
        field: "pageSize",
        message: "Page size must be an integer between 1 and 100.",
      },
    };
  }

  return {
    filters: {
      ...(trimmedType !== "" ? { type: trimmedType } : {}),
      ...(trimmedEndpointId !== "" ? { endpointId: trimmedEndpointId } : {}),
      ...(parsedFrom.iso !== undefined ? { receivedFrom: parsedFrom.iso } : {}),
      ...(parsedTo.iso !== undefined ? { receivedTo: parsedTo.iso } : {}),
    },
    pageSize: values.pageSize,
  };
}

function hasActiveFilters(
  filters: EventListFilters,
  pageSize: number,
): boolean {
  return (
    filters.type !== undefined ||
    filters.endpointId !== undefined ||
    filters.receivedFrom !== undefined ||
    filters.receivedTo !== undefined ||
    pageSize !== DEFAULT_EVENT_PAGE_SIZE
  );
}

function formatDeliverySummaryCell(event: EventSummary): string {
  const s = event.delivery_summary;
  if (s.total === 0) {
    return "0 deliveries";
  }
  const parts: string[] = [`${s.total} total`];
  if (s.succeeded > 0) {
    parts.push(`${s.succeeded} succeeded`);
  }
  if (s.failed > 0) {
    parts.push(`${s.failed} failed`);
  }
  if (s.retrying > 0) {
    parts.push(`${s.retrying} retrying`);
  }
  if (s.pending > 0) {
    parts.push(`${s.pending} pending`);
  }
  if (s.expired > 0) {
    parts.push(`${s.expired} expired`);
  }
  if (s.retry_total > 0) {
    parts.push(`${s.retry_total} retries`);
  }
  return parts.join(" · ");
}

function buildInitialEventScopedState(
  scopeKey: string,
  organizationId: string | undefined,
  urlEndpointId: string | undefined,
): ScopedEventFilterState {
  if (urlEndpointId !== undefined) {
    return {
      scopeKey,
      organizationId,
      syncedUrlEndpointId: urlEndpointId,
      pendingUrlSync: null,
      formValues: {
        ...INITIAL_FORM_VALUES,
        endpointId: urlEndpointId,
      },
      appliedFilters: {
        endpointId: urlEndpointId,
      },
      appliedPageSize: DEFAULT_EVENTS_PAGE_SIZE,
      filterError: null,
    };
  }
  return {
    scopeKey,
    organizationId,
    syncedUrlEndpointId: undefined,
    pendingUrlSync: null,
    formValues: INITIAL_FORM_VALUES,
    appliedFilters: EMPTY_FILTERS,
    appliedPageSize: DEFAULT_EVENTS_PAGE_SIZE,
    filterError: null,
  };
}

function applyExternalUrlEndpointId(
  base: ScopedEventFilterState,
  nextUrlEndpointId: string | undefined,
): ScopedEventFilterState {
  const nextAppliedFilters: EventListFilters = {
    ...(base.appliedFilters.type !== undefined
      ? { type: base.appliedFilters.type }
      : {}),
    ...(nextUrlEndpointId !== undefined
      ? { endpointId: nextUrlEndpointId }
      : {}),
    ...(base.appliedFilters.receivedFrom !== undefined
      ? { receivedFrom: base.appliedFilters.receivedFrom }
      : {}),
    ...(base.appliedFilters.receivedTo !== undefined
      ? { receivedTo: base.appliedFilters.receivedTo }
      : {}),
  };

  return {
    scopeKey: base.scopeKey,
    organizationId: base.organizationId,
    syncedUrlEndpointId: nextUrlEndpointId,
    pendingUrlSync: null,
    formValues: {
      ...base.formValues,
      endpointId: nextUrlEndpointId ?? "",
    },
    appliedFilters: nextAppliedFilters,
    appliedPageSize: base.appliedPageSize,
    filterError:
      base.filterError?.field === "endpointId" ? null : base.filterError,
  };
}

function deriveEffectiveEventFilterState(
  state: ScopedEventFilterState,
  scopeKey: string,
  activeOrganizationId: string | undefined,
  urlEndpointId: string | undefined,
): {
  readonly effectiveState: ScopedEventFilterState;
  readonly needsPersist: boolean;
  readonly isScopeChange: boolean;
} {
  // Security boundary: organization or sessionEpoch change drops all filters
  // synchronously on render and never carries a prior org's endpoint_id.
  if (state.scopeKey !== scopeKey) {
    if (
      state.organizationId === undefined &&
      activeOrganizationId !== undefined
    ) {
      return {
        effectiveState: buildInitialEventScopedState(
          scopeKey,
          activeOrganizationId,
          urlEndpointId,
        ),
        needsPersist: true,
        isScopeChange: false,
      };
    }

    return {
      effectiveState: {
        scopeKey,
        organizationId: activeOrganizationId,
        syncedUrlEndpointId: urlEndpointId,
        pendingUrlSync:
          urlEndpointId !== undefined
            ? {
                targetEndpointId: undefined,
                priorEndpointIds: [urlEndpointId],
              }
            : null,
        formValues: INITIAL_FORM_VALUES,
        appliedFilters: EMPTY_FILTERS,
        appliedPageSize: DEFAULT_EVENTS_PAGE_SIZE,
        filterError: null,
      },
      needsPersist: true,
      isScopeChange: true,
    };
  }

  // Reconcile an internally initiated setSearchParams transition (scheduled via
  // React.startTransition in React Router v7).
  if (state.pendingUrlSync !== null) {
    if (urlEndpointId === state.pendingUrlSync.targetEndpointId) {
      return {
        effectiveState: {
          ...state,
          syncedUrlEndpointId: urlEndpointId,
          pendingUrlSync: null,
        },
        needsPersist: true,
        isScopeChange: false,
      };
    }
    if (state.pendingUrlSync.priorEndpointIds.includes(urlEndpointId)) {
      return {
        effectiveState: state,
        needsPersist: false,
        isScopeChange: false,
      };
    }
    return {
      effectiveState: applyExternalUrlEndpointId(state, urlEndpointId),
      needsPersist: true,
      isScopeChange: false,
    };
  }

  // Reconcile external URL navigation (Back/Forward, new deep-link, removal).
  if (urlEndpointId !== state.syncedUrlEndpointId) {
    return {
      effectiveState: applyExternalUrlEndpointId(state, urlEndpointId),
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

function buildPendingEndpointUrlSync(
  currentPending: PendingEndpointUrlSync | null,
  currentUrlEndpointId: string | undefined,
  targetEndpointId: string | undefined,
): PendingEndpointUrlSync | null {
  if (targetEndpointId === currentUrlEndpointId) {
    return null;
  }
  const priorEndpointIds =
    currentPending !== null
      ? [
          ...currentPending.priorEndpointIds,
          currentPending.targetEndpointId,
          currentUrlEndpointId,
        ]
      : [currentUrlEndpointId];
  return {
    targetEndpointId,
    priorEndpointIds,
  };
}

export function EventsListPage() {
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

  const endpointParam = parseCanonicalUuidSearchParam(
    searchParams,
    "endpoint_id",
  );
  const urlEndpointId = endpointParam.value;

  const scopeKey = `${activeOrganizationId ?? ""}:${sessionEpoch}`;

  const [scopedState, setScopedState] = useState<ScopedEventFilterState>(() =>
    buildInitialEventScopedState(scopeKey, activeOrganizationId, urlEndpointId),
  );

  // Derive effective filter state synchronously from (scopeKey, urlEndpointId)
  // so the first render after an organization, session, or external URL change
  // never passes stale tenant filters to useEventsListQuery or pagination.
  const { effectiveState, needsPersist, isScopeChange } =
    deriveEffectiveEventFilterState(
      scopedState,
      scopeKey,
      activeOrganizationId,
      urlEndpointId,
    );
  const { formValues, appliedFilters, appliedPageSize, filterError } =
    effectiveState;

  useEffect(() => {
    if (isScopeChange && searchParams.has("endpoint_id")) {
      const nextParams = new URLSearchParams(searchParams);
      nextParams.delete("endpoint_id");
      setSearchParams(nextParams, { replace: true });
    }
    if (needsPersist) {
      setScopedState(
        (prev) =>
          deriveEffectiveEventFilterState(
            prev,
            scopeKey,
            activeOrganizationId,
            urlEndpointId,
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
    urlEndpointId,
  ]);

  const pagination = useEventsPagination({
    ...appliedFilters,
    pageSize: appliedPageSize,
  });

  const listQuery = useEventsListQuery(
    activeOrganizationId,
    {
      ...appliedFilters,
      cursor: pagination.cursor,
      pageSize: appliedPageSize,
    },
    { enabled: capabilities.canReadEvents },
  );

  if (activeOrganizationId === undefined) {
    return null;
  }

  const events = listQuery.data?.events ?? [];
  const nextCursor = listQuery.data?.next_cursor;
  const hasNextPage = nextCursor !== undefined && nextCursor !== "";
  const filtersApplied = hasActiveFilters(appliedFilters, appliedPageSize);
  const canManualRefresh =
    capabilities.canReadEvents &&
    canQueryOrganization(activeOrganizationId) &&
    !isTransitioning &&
    !listQuery.isFetching;

  const typeInvalid = filterError?.field === "type";
  const endpointIdInvalid = filterError?.field === "endpointId";
  const receivedFromInvalid =
    filterError?.field === "receivedFrom" || filterError?.field === "dateRange";
  const receivedToInvalid =
    filterError?.field === "receivedTo" || filterError?.field === "dateRange";
  const pageSizeInvalid = filterError?.field === "pageSize";

  const updateFormValues = (
    updater: (prev: EventFilterFormValues) => EventFilterFormValues,
  ) => {
    setScopedState((prev) => {
      const base = deriveEffectiveEventFilterState(
        prev,
        scopeKey,
        activeOrganizationId,
        urlEndpointId,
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
    const result = validateAndBuildEventFilters(formValues);
    if (
      result.error !== undefined ||
      result.filters === undefined ||
      result.pageSize === undefined
    ) {
      const nextError: FilterValidationError = result.error ?? {
        field: "type",
        message: "Invalid filter values.",
      };
      setScopedState((prev) => {
        const base = deriveEffectiveEventFilterState(
          prev,
          scopeKey,
          activeOrganizationId,
          urlEndpointId,
        ).effectiveState;
        return {
          ...base,
          filterError: nextError,
        };
      });
      return;
    }
    const nextFilters = result.filters;
    const nextPageSize = result.pageSize;
    const desiredRawEndpointId = nextFilters.endpointId ?? null;
    const shouldUpdateUrl =
      (endpointParam.hasParam &&
        (endpointParam.isDuplicate ||
          endpointParam.rawFirst !== desiredRawEndpointId)) ||
      effectiveState.pendingUrlSync !== null;

    if (shouldUpdateUrl) {
      const nextParams = new URLSearchParams(searchParams);
      if (nextFilters.endpointId !== undefined) {
        nextParams.set("endpoint_id", nextFilters.endpointId);
      } else {
        nextParams.delete("endpoint_id");
      }
      setSearchParams(nextParams, { replace: true });
    }

    setScopedState((prev) => {
      const base = deriveEffectiveEventFilterState(
        prev,
        scopeKey,
        activeOrganizationId,
        urlEndpointId,
      ).effectiveState;
      const pendingUrlSync = shouldUpdateUrl
        ? buildPendingEndpointUrlSync(
            base.pendingUrlSync,
            urlEndpointId,
            nextFilters.endpointId,
          )
        : base.pendingUrlSync;
      return {
        ...base,
        syncedUrlEndpointId: shouldUpdateUrl
          ? pendingUrlSync === null
            ? nextFilters.endpointId
            : urlEndpointId
          : base.syncedUrlEndpointId,
        pendingUrlSync,
        appliedFilters: nextFilters,
        appliedPageSize: nextPageSize,
        filterError: null,
      };
    });
  };

  const handleClearFilters = () => {
    if (isTransitioning) {
      return;
    }
    const shouldUpdateUrl =
      searchParams.has("endpoint_id") || effectiveState.pendingUrlSync !== null;
    if (shouldUpdateUrl) {
      const nextParams = new URLSearchParams(searchParams);
      nextParams.delete("endpoint_id");
      setSearchParams(nextParams, { replace: true });
    }
    setScopedState((prev) => {
      const base = deriveEffectiveEventFilterState(
        prev,
        scopeKey,
        activeOrganizationId,
        urlEndpointId,
      ).effectiveState;
      const pendingUrlSync = shouldUpdateUrl
        ? buildPendingEndpointUrlSync(
            base.pendingUrlSync,
            urlEndpointId,
            undefined,
          )
        : null;
      return {
        scopeKey,
        organizationId: activeOrganizationId,
        syncedUrlEndpointId: pendingUrlSync === null ? undefined : urlEndpointId,
        pendingUrlSync,
        formValues: INITIAL_FORM_VALUES,
        appliedFilters: EMPTY_FILTERS,
        appliedPageSize: DEFAULT_EVENTS_PAGE_SIZE,
        filterError: null,
      };
    });
  };

  return (
    <section aria-label="Organization events">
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
        <h1 style={{ margin: 0 }}>Events</h1>

        {capabilities.canReadEvents ? (
          <button
            type="button"
            disabled={!canManualRefresh}
            onClick={() => void listQuery.refetch()}
          >
            {listQuery.isFetching ? "Refreshing…" : "Refresh"}
          </button>
        ) : null}
      </div>

      {!capabilities.canReadEvents ? (
        <div
          role="alert"
          data-testid="events-forbidden"
          style={{
            padding: "0.85rem 1rem",
            border: "1px solid #d32f2f",
            backgroundColor: "#fdecea",
            borderRadius: "4px",
          }}
        >
          You do not have permission to view events in this organization.
        </div>
      ) : (
        <>
          <form
            aria-label="Filter events"
            onSubmit={handleApplyFilters}
            noValidate
            style={{
              display: "grid",
              gridTemplateColumns: "repeat(auto-fit, minmax(12rem, 1fr))",
              gap: "0.75rem",
              padding: "1rem",
              border: "1px solid #e5e5e5",
              borderRadius: "6px",
              backgroundColor: "#fafafa",
              marginBottom: "1rem",
            }}
          >
            <label
              style={{
                display: "flex",
                flexDirection: "column",
                gap: "0.25rem",
              }}
            >
              <span>Event type</span>
              <input
                type="text"
                name="type"
                value={formValues.type}
                placeholder="e.g. order.created"
                disabled={isTransitioning}
                aria-invalid={typeInvalid ? "true" : undefined}
                aria-describedby={
                  typeInvalid ? FILTER_ERROR_ELEMENT_ID : undefined
                }
                onChange={(e) => {
                  const nextType = e.target.value;
                  updateFormValues((prev) => ({ ...prev, type: nextType }));
                }}
              />
            </label>

            <label
              style={{
                display: "flex",
                flexDirection: "column",
                gap: "0.25rem",
              }}
            >
              <span>Endpoint ID (UUID)</span>
              <input
                type="text"
                name="endpoint_id"
                value={formValues.endpointId}
                placeholder="Canonical lowercase UUID"
                disabled={isTransitioning}
                aria-invalid={endpointIdInvalid ? "true" : undefined}
                aria-describedby={
                  endpointIdInvalid ? FILTER_ERROR_ELEMENT_ID : undefined
                }
                onChange={(e) => {
                  const nextEndpointId = e.target.value;
                  updateFormValues((prev) => ({
                    ...prev,
                    endpointId: nextEndpointId,
                  }));
                }}
              />
            </label>

            <label
              style={{
                display: "flex",
                flexDirection: "column",
                gap: "0.25rem",
              }}
            >
              <span>Received from (inclusive)</span>
              <input
                type="datetime-local"
                name="received_from"
                value={formValues.receivedFrom}
                disabled={isTransitioning}
                aria-invalid={receivedFromInvalid ? "true" : undefined}
                aria-describedby={
                  receivedFromInvalid ? FILTER_ERROR_ELEMENT_ID : undefined
                }
                onChange={(e) => {
                  const nextFrom = e.target.value;
                  updateFormValues((prev) => ({
                    ...prev,
                    receivedFrom: nextFrom,
                  }));
                }}
              />
            </label>

            <label
              style={{
                display: "flex",
                flexDirection: "column",
                gap: "0.25rem",
              }}
            >
              <span>Received to (exclusive)</span>
              <input
                type="datetime-local"
                name="received_to"
                value={formValues.receivedTo}
                disabled={isTransitioning}
                aria-invalid={receivedToInvalid ? "true" : undefined}
                aria-describedby={
                  receivedToInvalid ? FILTER_ERROR_ELEMENT_ID : undefined
                }
                onChange={(e) => {
                  const nextTo = e.target.value;
                  updateFormValues((prev) => ({
                    ...prev,
                    receivedTo: nextTo,
                  }));
                }}
              />
            </label>

            <label
              style={{
                display: "flex",
                flexDirection: "column",
                gap: "0.25rem",
              }}
            >
              <span>Page size</span>
              <select
                name="page_size"
                value={String(formValues.pageSize)}
                disabled={isTransitioning}
                aria-invalid={pageSizeInvalid ? "true" : undefined}
                aria-describedby={
                  pageSizeInvalid ? FILTER_ERROR_ELEMENT_ID : undefined
                }
                onChange={(e) => {
                  const nextSize = Number(e.target.value);
                  updateFormValues((prev) => ({
                    ...prev,
                    pageSize: nextSize,
                  }));
                }}
              >
                {PAGE_SIZE_OPTIONS.map((size) => (
                  <option key={size} value={String(size)}>
                    {size} per page
                  </option>
                ))}
              </select>
            </label>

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
                disabled={isTransitioning}
                onClick={handleClearFilters}
              >
                Clear filters
              </button>
            </div>
          </form>

          {filterError !== null ? (
            <div
              id={FILTER_ERROR_ELEMENT_ID}
              role="alert"
              data-testid="events-filter-error"
              style={{
                padding: "0.65rem 0.9rem",
                border: "1px solid #d32f2f",
                backgroundColor: "#fdecea",
                borderRadius: "4px",
                marginBottom: "1rem",
              }}
            >
              {filterError.message}
            </div>
          ) : null}

          {listQuery.isPending ? (
            <p role="status" data-testid="events-loading">
              Loading events…
            </p>
          ) : listQuery.isError ? (
            isApiError(listQuery.error) && listQuery.error.status === 403 ? (
              <div
                role="alert"
                data-testid="events-forbidden"
                style={{
                  padding: "0.85rem 1rem",
                  border: "1px solid #d32f2f",
                  backgroundColor: "#fdecea",
                  borderRadius: "4px",
                }}
              >
                You do not have permission to view events in this organization.
              </div>
            ) : (
              <ApiErrorAlert
                error={listQuery.error}
                title="Unable to load events"
                onRetry={() => void listQuery.refetch()}
              />
            )
          ) : events.length === 0 ? (
            <div
              data-testid="events-empty"
              style={{
                padding: "1.25rem",
                border: "1px dashed #ccc",
                borderRadius: "6px",
                color: "#555",
              }}
            >
              <p style={{ margin: 0 }}>
                {filtersApplied
                  ? "No events match the current filters."
                  : "No events have been ingested for this organization yet."}
              </p>
            </div>
          ) : (
            <>
              <div style={{ overflowX: "auto" }}>
                <table
                  data-testid="events-table"
                  style={{
                    width: "100%",
                    borderCollapse: "collapse",
                    fontSize: "0.9rem",
                  }}
                >
                  <thead>
                    <tr
                      style={{
                        borderBottom: "2px solid #e0e0e0",
                        textAlign: "left",
                      }}
                    >
                      <th style={{ padding: "0.6rem 0.5rem" }}>Event ID</th>
                      <th style={{ padding: "0.6rem 0.5rem" }}>Type</th>
                      <th style={{ padding: "0.6rem 0.5rem" }}>Received</th>
                      <th style={{ padding: "0.6rem 0.5rem" }}>Deliveries</th>
                    </tr>
                  </thead>
                  <tbody>
                    {events.map((ev) => (
                      <tr
                        key={ev.id}
                        data-testid={`event-row-${ev.id}`}
                        style={{ borderBottom: "1px solid #eee" }}
                      >
                        <td
                          style={{
                            padding: "0.6rem 0.5rem",
                            fontFamily: "monospace",
                          }}
                        >
                          <Link
                            to={`/orgs/${encodeURIComponent(activeOrganizationId)}/events/${encodeURIComponent(ev.id)}`}
                          >
                            <code>{ev.id}</code>
                          </Link>
                        </td>
                        <td
                          style={{
                            padding: "0.6rem 0.5rem",
                            fontFamily: "monospace",
                          }}
                        >
                          <code>{ev.type}</code>
                        </td>
                        <td style={{ padding: "0.6rem 0.5rem" }}>
                          {ev.received_at}
                        </td>
                        <td style={{ padding: "0.6rem 0.5rem" }}>
                          {formatDeliverySummaryCell(ev)}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>

              <nav
                aria-label="Events pagination"
                style={{
                  display: "flex",
                  alignItems: "center",
                  gap: "0.5rem",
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
                  data-testid="events-page-indicator"
                  style={{ fontSize: "0.9rem", color: "#555" }}
                >
                  Page {pagination.previousCursors.length + 1}
                </span>
                <button
                  type="button"
                  disabled={
                    !hasNextPage || listQuery.isFetching || isTransitioning
                  }
                  onClick={() => pagination.goToNextPage(nextCursor)}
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
