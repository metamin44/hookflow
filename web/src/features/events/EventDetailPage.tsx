import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
} from "react";
import { Link, useParams } from "react-router";

import { ApiErrorAlert } from "../../components/errors/ApiErrorPrimitives.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import type { DeliveryState } from "../../lib/api/deliveries.ts";
import { isCanonicalUuid } from "../../lib/api/events.ts";
import { isApiError } from "../../lib/api/index.ts";
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import { useEventDetailQuery } from "./useEvents.ts";

export const PAYLOAD_PREVIEW_MAX_CHARS = 2000;
export const PAYLOAD_PREVIEW_MAX_LINES = 40;
const COPY_STATUS_RESET_MS = 2500;

type CopyStatus = "idle" | "copied" | "failed";

interface ScopedPayloadViewState {
  readonly scopeKey: string;
  readonly isRevealed: boolean;
  readonly isExpanded: boolean;
  readonly copyStatus: CopyStatus;
}

const INITIAL_PAYLOAD_VIEW: Omit<ScopedPayloadViewState, "scopeKey"> = {
  isRevealed: false,
  isExpanded: false,
  copyStatus: "idle",
};

/**
 * Safely serializes an arbitrary JSON payload for read-only display and copy
 * without logging or throwing uncaught errors.
 */
export function formatEventPayloadJson(payload: unknown): string | null {
  if (payload === undefined) {
    return null;
  }
  try {
    const serialized = JSON.stringify(payload, null, 2);
    return typeof serialized === "string" ? serialized : null;
  } catch {
    return null;
  }
}

/**
 * Builds a bounded plain-text preview for large formatted JSON payloads so the
 * initial reveal remains responsive until the user explicitly expands it.
 */
export function buildBoundedPayloadPreview(formatted: string): {
  readonly preview: string;
  readonly isTruncated: boolean;
} {
  const lines = formatted.split("\n");
  let candidate = formatted;
  let truncated = false;

  if (lines.length > PAYLOAD_PREVIEW_MAX_LINES) {
    candidate = lines.slice(0, PAYLOAD_PREVIEW_MAX_LINES).join("\n");
    truncated = true;
  }

  if (candidate.length > PAYLOAD_PREVIEW_MAX_CHARS) {
    candidate = candidate.slice(0, PAYLOAD_PREVIEW_MAX_CHARS);
    truncated = true;
  }

  return {
    preview: truncated ? `${candidate}\n…` : candidate,
    isTruncated: truncated,
  };
}

function deliveryStateBadgeStyle(state: DeliveryState): CSSProperties {
  switch (state) {
    case "succeeded":
      return { backgroundColor: "#e8f5e9", color: "#1b5e20" };
    case "failed":
      return { backgroundColor: "#ffebee", color: "#b71c1c" };
    case "retrying":
      return { backgroundColor: "#fff8e1", color: "#7a4f01" };
    case "pending":
      return { backgroundColor: "#e3f2fd", color: "#0d47a1" };
    case "expired":
      return { backgroundColor: "#f5f5f5", color: "#424242" };
  }
}

function isClipboardWriteAvailable(): boolean {
  return (
    typeof navigator !== "undefined" &&
    navigator.clipboard !== undefined &&
    typeof navigator.clipboard.writeText === "function"
  );
}

export function EventDetailPage() {
  const { eventId } = useParams<{ eventId?: string }>();
  const { status, sessionEpoch, isLoggingOut } = useAuth();
  const {
    activeOrganizationId,
    activeRole,
    activeStatus,
    canQueryOrganization,
    isTransitioning,
  } = useOrganization();

  const capabilities = useMemo(
    () => getOrganizationCapabilities(activeRole, activeStatus),
    [activeRole, activeStatus],
  );

  const validEventId = isCanonicalUuid(eventId) ? eventId : undefined;
  const scopeKey = `${activeOrganizationId ?? ""}:${sessionEpoch}:${validEventId ?? ""}`;
  const isSessionUnsafe =
    status !== "authenticated" || isTransitioning || isLoggingOut;

  const [payloadView, setPayloadView] = useState<ScopedPayloadViewState>(
    () => ({
      scopeKey,
      ...INITIAL_PAYLOAD_VIEW,
    }),
  );

  // Synchronously collapse payload and clear copy feedback on the very first
  // render of an event, organization, sessionEpoch, logout, or transition
  // change — independent of whether AppShell unmounts the route outlet.
  const isCurrentScope = payloadView.scopeKey === scopeKey && !isSessionUnsafe;
  const isPayloadRevealed = isCurrentScope ? payloadView.isRevealed : false;
  const isPayloadExpanded = isCurrentScope ? payloadView.isExpanded : false;
  const copyStatus: CopyStatus = isCurrentScope
    ? payloadView.copyStatus
    : "idle";

  const copyGenerationRef = useRef(0);
  const isMountedRef = useRef(true);
  const canCommitCopyRef = useRef(!isSessionUnsafe);
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const invalidatePendingCopy = useCallback(() => {
    copyGenerationRef.current += 1;
    if (copyTimerRef.current !== null) {
      clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
  }, []);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    canCommitCopyRef.current = !isSessionUnsafe;
    invalidatePendingCopy();
    return () => {
      isMountedRef.current = false;
      canCommitCopyRef.current = false;
      invalidatePendingCopy();
    };
  }, [invalidatePendingCopy, isSessionUnsafe, scopeKey]);

  useEffect(() => {
    setPayloadView((prev) => {
      if (isSessionUnsafe) {
        if (
          prev.scopeKey === scopeKey &&
          !prev.isRevealed &&
          !prev.isExpanded &&
          prev.copyStatus === "idle"
        ) {
          return prev;
        }
        return { scopeKey, ...INITIAL_PAYLOAD_VIEW };
      }
      return prev.scopeKey === scopeKey
        ? prev
        : { scopeKey, ...INITIAL_PAYLOAD_VIEW };
    });
  }, [isSessionUnsafe, scopeKey]);

  const detailQuery = useEventDetailQuery(activeOrganizationId, validEventId, {
    enabled: capabilities.canReadEvents,
  });

  const formattedPayload = useMemo(
    () =>
      isPayloadRevealed && detailQuery.data !== undefined
        ? formatEventPayloadJson(detailQuery.data.payload)
        : null,
    [detailQuery.data, isPayloadRevealed],
  );

  const boundedPreview = useMemo(
    () =>
      formattedPayload !== null
        ? buildBoundedPayloadPreview(formattedPayload)
        : null,
    [formattedPayload],
  );

  if (activeOrganizationId === undefined) {
    return null;
  }

  const eventsListPath = `/orgs/${encodeURIComponent(activeOrganizationId)}/events`;

  if (!capabilities.canReadEvents) {
    return (
      <section aria-label="Event details">
        <p>
          <Link to={eventsListPath}>← Back to events</Link>
        </p>
        <div
          role="alert"
          data-testid="event-detail-forbidden"
          style={{
            padding: "0.85rem 1rem",
            border: "1px solid #d32f2f",
            backgroundColor: "#fdecea",
            borderRadius: "4px",
          }}
        >
          You do not have permission to view events in this organization.
        </div>
      </section>
    );
  }

  if (validEventId === undefined) {
    return (
      <section aria-label="Event details">
        <p>
          <Link to={eventsListPath}>← Back to events</Link>
        </p>
        <div
          role="alert"
          data-testid="event-not-found"
          style={{
            padding: "0.85rem 1rem",
            border: "1px solid #d32f2f",
            backgroundColor: "#fdecea",
            borderRadius: "4px",
          }}
        >
          Event not found.
        </div>
      </section>
    );
  }

  if (detailQuery.isPending) {
    return (
      <section aria-label="Event details">
        <p>
          <Link to={eventsListPath}>← Back to events</Link>
        </p>
        <p role="status" data-testid="event-detail-loading">
          Loading event…
        </p>
      </section>
    );
  }

  if (detailQuery.isError) {
    if (isApiError(detailQuery.error) && detailQuery.error.status === 404) {
      return (
        <section aria-label="Event details">
          <p>
            <Link to={eventsListPath}>← Back to events</Link>
          </p>
          <div
            role="alert"
            data-testid="event-not-found"
            style={{
              padding: "0.85rem 1rem",
              border: "1px solid #d32f2f",
              backgroundColor: "#fdecea",
              borderRadius: "4px",
            }}
          >
            Event not found in this organization.
          </div>
        </section>
      );
    }

    if (isApiError(detailQuery.error) && detailQuery.error.status === 403) {
      return (
        <section aria-label="Event details">
          <p>
            <Link to={eventsListPath}>← Back to events</Link>
          </p>
          <div
            role="alert"
            data-testid="event-detail-forbidden"
            style={{
              padding: "0.85rem 1rem",
              border: "1px solid #d32f2f",
              backgroundColor: "#fdecea",
              borderRadius: "4px",
            }}
          >
            You do not have permission to view this event.
          </div>
        </section>
      );
    }

    return (
      <section aria-label="Event details">
        <p>
          <Link to={eventsListPath}>← Back to events</Link>
        </p>
        <ApiErrorAlert
          error={detailQuery.error}
          title="Unable to load event"
          onRetry={() => void detailQuery.refetch()}
        />
      </section>
    );
  }

  const event = detailQuery.data;
  const deliveriesDeepLink = `/orgs/${encodeURIComponent(activeOrganizationId)}/deliveries?event_id=${encodeURIComponent(event.id)}`;
  const canManualRefresh =
    canQueryOrganization(activeOrganizationId) &&
    !isTransitioning &&
    !detailQuery.isFetching;

  const canCopyPayload =
    isPayloadRevealed &&
    formattedPayload !== null &&
    !isSessionUnsafe &&
    isClipboardWriteAvailable();

  const handleTogglePayloadReveal = () => {
    if (isSessionUnsafe) {
      return;
    }
    invalidatePendingCopy();
    setPayloadView((prev) => {
      const currentlyRevealed =
        prev.scopeKey === scopeKey ? prev.isRevealed : false;
      return {
        scopeKey,
        isRevealed: !currentlyRevealed,
        isExpanded: false,
        copyStatus: "idle",
      };
    });
  };

  const handleTogglePayloadExpand = () => {
    if (isSessionUnsafe) {
      return;
    }
    setPayloadView((prev) => {
      const base =
        prev.scopeKey === scopeKey
          ? prev
          : { scopeKey, ...INITIAL_PAYLOAD_VIEW };
      return {
        ...base,
        isExpanded: !base.isExpanded,
      };
    });
  };

  const handleCopyPayload = async () => {
    if (!canCopyPayload || formattedPayload === null) {
      return;
    }
    invalidatePendingCopy();
    const generation = copyGenerationRef.current;
    const invokedScope = scopeKey;

    try {
      await navigator.clipboard.writeText(formattedPayload);
      if (
        !isMountedRef.current ||
        !canCommitCopyRef.current ||
        copyGenerationRef.current !== generation
      ) {
        return;
      }
      setPayloadView((prev) =>
        prev.scopeKey === invokedScope
          ? { ...prev, copyStatus: "copied" }
          : prev,
      );
      copyTimerRef.current = setTimeout(() => {
        if (
          !isMountedRef.current ||
          !canCommitCopyRef.current ||
          copyGenerationRef.current !== generation
        ) {
          return;
        }
        setPayloadView((prev) =>
          prev.scopeKey === invokedScope
            ? { ...prev, copyStatus: "idle" }
            : prev,
        );
      }, COPY_STATUS_RESET_MS);
    } catch {
      if (
        !isMountedRef.current ||
        !canCommitCopyRef.current ||
        copyGenerationRef.current !== generation
      ) {
        return;
      }
      setPayloadView((prev) =>
        prev.scopeKey === invokedScope
          ? { ...prev, copyStatus: "failed" }
          : prev,
      );
    }
  };

  const displayedPayload =
    formattedPayload !== null && boundedPreview !== null
      ? isPayloadExpanded
        ? formattedPayload
        : boundedPreview.preview
      : null;

  const summary = event.delivery_summary;

  return (
    <section aria-label="Event details">
      <p>
        <Link to={eventsListPath}>← Back to events</Link>
      </p>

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
        <div style={{ display: "flex", alignItems: "center", gap: "0.75rem" }}>
          <h1 style={{ margin: 0 }}>Event</h1>
          <code style={{ fontSize: "0.95rem" }}>{event.type}</code>
        </div>

        <button
          type="button"
          disabled={!canManualRefresh}
          onClick={() => void detailQuery.refetch()}
        >
          {detailQuery.isFetching ? "Refreshing…" : "Refresh"}
        </button>
      </div>

      <dl
        data-testid="event-canonical-details"
        style={{
          display: "grid",
          gridTemplateColumns: "minmax(10rem, 14rem) 1fr",
          gap: "0.6rem 1rem",
          border: "1px solid #e5e5e5",
          borderRadius: "6px",
          padding: "1rem",
          backgroundColor: "#fafafa",
          marginBottom: "1.5rem",
        }}
      >
        <dt style={{ fontWeight: 600 }}>Event ID</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          <code>{event.id}</code>
        </dd>

        <dt style={{ fontWeight: 600 }}>Event type</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          <code>{event.type}</code>
        </dd>

        <dt style={{ fontWeight: 600 }}>Received at</dt>
        <dd style={{ margin: 0 }}>{event.received_at}</dd>

        <dt style={{ fontWeight: 600 }}>Created at</dt>
        <dd style={{ margin: 0 }}>{event.created_at}</dd>

        <dt style={{ fontWeight: 600 }}>Destination count</dt>
        <dd style={{ margin: 0 }}>{event.destination_count}</dd>

        <dt style={{ fontWeight: 600 }}>Delivery summary</dt>
        <dd style={{ margin: 0 }}>
          {summary.total} total ({summary.initial_total} initial,{" "}
          {summary.retry_total} retries) — {summary.succeeded} succeeded,{" "}
          {summary.failed} failed, {summary.retrying} retrying,{" "}
          {summary.pending} pending, {summary.expired} expired
        </dd>
      </dl>

      <section
        aria-label="Event payload"
        data-testid="event-payload-section"
        style={{
          border: "1px solid #e5e5e5",
          borderRadius: "6px",
          padding: "1rem",
          marginBottom: "1.5rem",
        }}
      >
        <div
          style={{
            display: "flex",
            justifyContent: "space-between",
            alignItems: "center",
            flexWrap: "wrap",
            gap: "0.5rem",
            marginBottom: isPayloadRevealed ? "0.75rem" : "0.25rem",
          }}
        >
          <h2 style={{ margin: 0, fontSize: "1.1rem" }}>Payload</h2>
          <div style={{ display: "flex", alignItems: "center", gap: "0.5rem" }}>
            <button
              type="button"
              data-testid="event-payload-toggle"
              aria-expanded={isPayloadRevealed}
              disabled={isSessionUnsafe}
              onClick={handleTogglePayloadReveal}
            >
              {isPayloadRevealed ? "Hide payload" : "Show payload"}
            </button>

            {isPayloadRevealed && boundedPreview?.isTruncated ? (
              <button
                type="button"
                data-testid="event-payload-expand-toggle"
                onClick={handleTogglePayloadExpand}
              >
                {isPayloadExpanded
                  ? "Show bounded preview"
                  : "Show full payload"}
              </button>
            ) : null}

            {isPayloadRevealed && formattedPayload !== null ? (
              <button
                type="button"
                data-testid="event-payload-copy"
                disabled={!canCopyPayload}
                onClick={() => void handleCopyPayload()}
              >
                {copyStatus === "copied" ? "Copied JSON" : "Copy JSON"}
              </button>
            ) : null}
          </div>
        </div>

        {!isPayloadRevealed ? (
          <p
            data-testid="event-payload-hidden-notice"
            style={{ margin: "0.35rem 0 0", color: "#555", fontSize: "0.9rem" }}
          >
            Event payload is hidden by default to prevent accidental shoulder
            surfing or exposure. Select <strong>Show payload</strong> to inspect
            the stored JSON body.
          </p>
        ) : displayedPayload === null ? (
          <p
            role="alert"
            data-testid="event-payload-unavailable"
            style={{ margin: 0, color: "#b71c1c" }}
          >
            Event payload is unavailable or could not be formatted safely.
          </p>
        ) : (
          <>
            {copyStatus === "copied" ? (
              <p
                role="status"
                data-testid="event-payload-copy-status"
                style={{
                  margin: "0 0 0.5rem",
                  color: "#1b5e20",
                  fontSize: "0.875rem",
                }}
              >
                Payload JSON copied to clipboard.
              </p>
            ) : copyStatus === "failed" ? (
              <p
                role="alert"
                data-testid="event-payload-copy-status"
                style={{
                  margin: "0 0 0.5rem",
                  color: "#b71c1c",
                  fontSize: "0.875rem",
                }}
              >
                Unable to copy payload to clipboard.
              </p>
            ) : null}

            {boundedPreview?.isTruncated && !isPayloadExpanded ? (
              <p
                data-testid="event-payload-truncated-notice"
                style={{
                  margin: "0 0 0.5rem",
                  color: "#555",
                  fontSize: "0.875rem",
                }}
              >
                Showing bounded preview of {formattedPayload?.length ?? 0}{" "}
                characters. Select <strong>Show full payload</strong> to view
                the entire JSON body.
              </p>
            ) : null}

            <pre
              data-testid="event-payload-content"
              style={{
                margin: 0,
                padding: "0.75rem",
                backgroundColor: "#f7f7f7",
                border: "1px solid #e0e0e0",
                borderRadius: "4px",
                overflowX: "auto",
                maxHeight: isPayloadExpanded ? "32rem" : "18rem",
                fontSize: "0.85rem",
                lineHeight: 1.45,
                whiteSpace: "pre",
              }}
            >
              <code>{displayedPayload}</code>
            </pre>
          </>
        )}
      </section>

      <section
        aria-label="Event deliveries"
        data-testid="event-deliveries-section"
      >
        <div
          style={{
            display: "flex",
            justifyContent: "space-between",
            alignItems: "center",
            flexWrap: "wrap",
            gap: "0.5rem",
            marginBottom: "0.75rem",
          }}
        >
          <h2 style={{ margin: 0, fontSize: "1.1rem" }}>Deliveries</h2>

          {capabilities.canReadDeliveries &&
          (event.deliveries.length > 0 ||
            summary.total > 0 ||
            event.deliveries_truncated === true) ? (
            <Link
              to={deliveriesDeepLink}
              data-testid="event-view-deliveries-link"
            >
              View in Deliveries
            </Link>
          ) : null}
        </div>

        {event.deliveries_truncated === true ? (
          <div
            role="status"
            data-testid="event-deliveries-truncated-notice"
            style={{
              padding: "0.65rem 0.9rem",
              border: "1px solid #d97706",
              backgroundColor: "#fffbeb",
              borderRadius: "4px",
              marginBottom: "0.75rem",
              fontSize: "0.9rem",
            }}
          >
            Showing the 100 most recent deliveries inline.{" "}
            {capabilities.canReadDeliveries ? (
              <Link to={deliveriesDeepLink}>
                Open the Deliveries view filtered to this event
              </Link>
            ) : (
              "Additional deliveries exist for this event."
            )}
            .
          </div>
        ) : null}

        {event.deliveries.length === 0 ? (
          <p
            data-testid="event-deliveries-empty"
            style={{ color: "#555", margin: 0 }}
          >
            No deliveries were created for this event.
          </p>
        ) : (
          <div style={{ overflowX: "auto" }}>
            <table
              data-testid="event-deliveries-table"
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
                  <th style={{ padding: "0.55rem 0.5rem" }}>Delivery ID</th>
                  <th style={{ padding: "0.55rem 0.5rem" }}>Endpoint ID</th>
                  <th style={{ padding: "0.55rem 0.5rem" }}>State</th>
                  <th style={{ padding: "0.55rem 0.5rem" }}>Gen</th>
                  <th style={{ padding: "0.55rem 0.5rem" }}>Attempts</th>
                  <th style={{ padding: "0.55rem 0.5rem" }}>Last status</th>
                  <th style={{ padding: "0.55rem 0.5rem" }}>Created</th>
                </tr>
              </thead>
              <tbody>
                {event.deliveries.map((delivery) => {
                  const badgeStyle = deliveryStateBadgeStyle(delivery.state);
                  return (
                    <tr
                      key={delivery.id}
                      data-testid={`event-delivery-row-${delivery.id}`}
                      style={{ borderBottom: "1px solid #eee" }}
                    >
                      <td
                        style={{
                          padding: "0.55rem 0.5rem",
                          fontFamily: "monospace",
                        }}
                      >
                        {capabilities.canReadDeliveries &&
                        isCanonicalUuid(delivery.id) ? (
                          <Link
                            to={`/orgs/${encodeURIComponent(activeOrganizationId)}/deliveries/${encodeURIComponent(delivery.id)}`}
                          >
                            <code>{delivery.id}</code>
                          </Link>
                        ) : (
                          <code>{delivery.id}</code>
                        )}
                      </td>
                      <td
                        style={{
                          padding: "0.55rem 0.5rem",
                          fontFamily: "monospace",
                        }}
                      >
                        {capabilities.canReadEndpoints &&
                        isCanonicalUuid(delivery.endpoint_id) ? (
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
                      <td style={{ padding: "0.55rem 0.5rem" }}>
                        <span
                          style={{
                            ...badgeStyle,
                            display: "inline-block",
                            padding: "0.15rem 0.45rem",
                            borderRadius: "4px",
                            fontSize: "0.8rem",
                            fontWeight: 600,
                          }}
                        >
                          {delivery.state}
                          {delivery.in_progress ? " (in progress)" : ""}
                        </span>
                      </td>
                      <td style={{ padding: "0.55rem 0.5rem" }}>
                        {delivery.generation}
                      </td>
                      <td style={{ padding: "0.55rem 0.5rem" }}>
                        {delivery.attempt_count}
                      </td>
                      <td style={{ padding: "0.55rem 0.5rem" }}>
                        {delivery.last_response_status !== null
                          ? String(delivery.last_response_status)
                          : "—"}
                      </td>
                      <td style={{ padding: "0.55rem 0.5rem" }}>
                        {delivery.created_at}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </section>
  );
}
