import {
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
import {
  isDeliveryManuallyRetryable,
  isStrictNonEmptyIdentifier,
  type AttemptOutcome,
  type DeliveryState,
  type RetryDeliveryMutationResult,
} from "../../lib/api/deliveries.ts";
import { isApiError } from "../../lib/api/index.ts";
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import {
  DEFAULT_DELIVERIES_PAGE_SIZE,
  useDeliveryAttemptsPagination,
  useDeliveryAttemptsQuery,
  useDeliveryDetailQuery,
  useRetryDeliveryMutation,
} from "./useDeliveries.ts";

const CANONICAL_UUID_PATTERN =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

interface ScopedRetryFeedbackState {
  readonly scopeKey: string;
  readonly result: RetryDeliveryMutationResult | null;
  readonly error: unknown;
}

export function isValidDeliveryRouteId(
  value: string | undefined,
): value is string {
  return (
    isStrictNonEmptyIdentifier(value) && CANONICAL_UUID_PATTERN.test(value)
  );
}

/**
 * Validates the backend retry response identity and optional Location header
 * against the active organization before building the internal SPA link to the
 * newly created delivery generation.
 */
export function resolveRetryGenerationLink(
  organizationId: string,
  result: RetryDeliveryMutationResult,
): {
  readonly to: string;
  readonly locationVerified: boolean;
} | null {
  if (
    !isStrictNonEmptyIdentifier(organizationId) ||
    !isValidDeliveryRouteId(result.newDeliveryId)
  ) {
    return null;
  }

  const expectedApiLocation = `/v1/organizations/${encodeURIComponent(organizationId)}/deliveries/${encodeURIComponent(result.newDeliveryId)}`;
  const locationVerified =
    result.location === undefined || result.location === expectedApiLocation;

  if (!locationVerified) {
    return null;
  }

  return {
    to: `/orgs/${encodeURIComponent(organizationId)}/deliveries/${encodeURIComponent(result.newDeliveryId)}`,
    locationVerified: true,
  };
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

function attemptOutcomeBadgeStyle(outcome: AttemptOutcome): CSSProperties {
  switch (outcome) {
    case "success":
      return {
        backgroundColor: "#e8f5e9",
        color: "#1b5e20",
      };
    case "retryable_failure":
      return {
        backgroundColor: "#fff8e1",
        color: "#7a4f01",
      };
    case "terminal_failure":
      return {
        backgroundColor: "#ffebee",
        color: "#b71c1c",
      };
  }
}

export function DeliveryDetailPage() {
  const { deliveryId } = useParams<{ deliveryId: string }>();
  const { sessionEpoch } = useAuth();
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

  const validDeliveryId = isValidDeliveryRouteId(deliveryId)
    ? deliveryId
    : undefined;
  const scopeKey = `${activeOrganizationId ?? ""}:${sessionEpoch}:${validDeliveryId ?? ""}`;

  const currentScopeKeyRef = useRef(scopeKey);
  const currentDeliveryIdRef = useRef(validDeliveryId);
  useLayoutEffect(() => {
    currentScopeKeyRef.current = scopeKey;
    currentDeliveryIdRef.current = validDeliveryId;
  }, [scopeKey, validDeliveryId]);

  const [retryFeedback, setRetryFeedback] = useState<ScopedRetryFeedbackState>(
    () => ({
      scopeKey,
      result: null,
      error: null,
    }),
  );

  // Synchronously derive effective retry UI state from (orgId, sessionEpoch, deliveryId)
  // so navigating Delivery A -> Delivery B or switching orgs/sessions never
  // flashes stale retry banners or errors from another scope.
  const isCurrentScope = retryFeedback.scopeKey === scopeKey;
  const visibleRetryResult = isCurrentScope ? retryFeedback.result : null;
  const visibleRetryError = isCurrentScope ? retryFeedback.error : null;

  useEffect(() => {
    setRetryFeedback((prev) =>
      prev.scopeKey === scopeKey
        ? prev
        : { scopeKey, result: null, error: null },
    );
  }, [scopeKey]);

  const detailQuery = useDeliveryDetailQuery(
    activeOrganizationId,
    validDeliveryId,
    {
      enabled: capabilities.canReadDeliveries && validDeliveryId !== undefined,
    },
  );

  const attemptsPagination = useDeliveryAttemptsPagination(
    validDeliveryId,
    DEFAULT_DELIVERIES_PAGE_SIZE,
  );

  const attemptsQuery = useDeliveryAttemptsQuery(
    activeOrganizationId,
    validDeliveryId,
    {
      cursor: attemptsPagination.cursor,
      pageSize: DEFAULT_DELIVERIES_PAGE_SIZE,
    },
    {
      enabled:
        capabilities.canReadDeliveries &&
        validDeliveryId !== undefined &&
        detailQuery.isSuccess,
    },
  );

  const retryMutation = useRetryDeliveryMutation(activeOrganizationId, {
    onRetried: (result) => {
      if (result.sourceDeliveryId !== currentDeliveryIdRef.current) {
        return;
      }
      const activeScope = currentScopeKeyRef.current;
      setRetryFeedback({
        scopeKey: activeScope,
        result,
        error: null,
      });
    },
  });

  if (activeOrganizationId === undefined) {
    return null;
  }

  const listPath = `/orgs/${encodeURIComponent(activeOrganizationId)}/deliveries`;

  if (!capabilities.canReadDeliveries) {
    return (
      <section aria-label="Delivery details">
        <p>
          <Link to={listPath}>← Back to deliveries</Link>
        </p>
        <div
          role="status"
          data-testid="delivery-detail-forbidden"
          style={{
            padding: "1rem",
            border: "1px solid #d0d7de",
            borderRadius: "6px",
            backgroundColor: "#fafafa",
          }}
        >
          You do not have permission to view deliveries in this organization.
        </div>
      </section>
    );
  }

  if (validDeliveryId === undefined) {
    return (
      <section aria-label="Delivery details" data-testid="delivery-not-found">
        <p>
          <Link to={listPath}>← Back to deliveries</Link>
        </p>
        <h1>Delivery not found</h1>
        <p>
          The requested delivery identifier is invalid or does not exist in the
          active organization.
        </p>
        <p>
          <Link to={listPath}>Return to deliveries</Link>
        </p>
      </section>
    );
  }

  if (!canQueryOrganization(activeOrganizationId) || detailQuery.isPending) {
    return (
      <section aria-label="Delivery details">
        <p>
          <Link to={listPath}>← Back to deliveries</Link>
        </p>
        <p role="status" data-testid="delivery-detail-loading">
          Loading delivery…
        </p>
      </section>
    );
  }

  if (detailQuery.isError) {
    if (isApiError(detailQuery.error) && detailQuery.error.status === 404) {
      return (
        <section aria-label="Delivery details" data-testid="delivery-not-found">
          <p>
            <Link to={listPath}>← Back to deliveries</Link>
          </p>
          <h1>Delivery not found</h1>
          <p>
            This delivery does not exist or is not available in the active
            organization.
          </p>
          <p>
            <Link to={listPath}>Return to deliveries</Link>
          </p>
        </section>
      );
    }

    if (isApiError(detailQuery.error) && detailQuery.error.status === 403) {
      return (
        <section aria-label="Delivery details">
          <p>
            <Link to={listPath}>← Back to deliveries</Link>
          </p>
          <div
            role="alert"
            data-testid="delivery-detail-forbidden"
            style={{
              padding: "1rem",
              border: "1px solid #d32f2f",
              backgroundColor: "#fdecea",
              borderRadius: "6px",
            }}
          >
            <strong>Access denied</strong>
            <p style={{ margin: "0.35rem 0 0" }}>
              You do not have permission to view this delivery.
            </p>
          </div>
        </section>
      );
    }

    return (
      <section aria-label="Delivery details">
        <p>
          <Link to={listPath}>← Back to deliveries</Link>
        </p>
        <ApiErrorAlert
          error={detailQuery.error}
          title="Unable to load delivery"
          onRetry={() => void detailQuery.refetch()}
        />
      </section>
    );
  }

  const delivery = detailQuery.data;
  const badgeColors = deliveryStateBadgeStyle(delivery.state);
  const retryKeyState = retryMutation.getRetryKeyState(delivery.id);
  const isRetryInProgress =
    retryMutation.isPending || retryKeyState === "pending";
  const isLocallyEligibleForRetry = isDeliveryManuallyRetryable(delivery);

  const isRefreshing = detailQuery.isFetching || attemptsQuery.isFetching;
  const canManualRefresh =
    canQueryOrganization(activeOrganizationId) &&
    !isTransitioning &&
    !isRefreshing;

  const handleManualRefresh = () => {
    if (!canManualRefresh) {
      return;
    }
    void detailQuery.refetch();
    void attemptsQuery.refetch();
  };

  const handleSingleRetry = () => {
    if (
      !capabilities.canRetryDeliveries ||
      !isLocallyEligibleForRetry ||
      isRetryInProgress ||
      isTransitioning ||
      !canQueryOrganization(activeOrganizationId)
    ) {
      return;
    }
    const invokedScope = scopeKey;
    setRetryFeedback({
      scopeKey: invokedScope,
      result: null,
      error: null,
    });
    retryMutation.mutate(
      { delivery },
      {
        onError: (error) => {
          if (currentScopeKeyRef.current !== invokedScope) {
            return;
          }
          setRetryFeedback({
            scopeKey: invokedScope,
            result: null,
            error,
          });
        },
      },
    );
  };

  const retryLink =
    visibleRetryResult !== null
      ? resolveRetryGenerationLink(activeOrganizationId, visibleRetryResult)
      : null;

  const attempts = attemptsQuery.data?.attempts ?? [];
  const nextAttemptsCursor = attemptsQuery.data?.next_cursor;
  const hasNextAttemptsPage =
    nextAttemptsCursor !== undefined && nextAttemptsCursor !== "";

  return (
    <section aria-label="Delivery details">
      <p>
        <Link to={listPath}>← Back to deliveries</Link>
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
        <div
          style={{
            display: "flex",
            alignItems: "center",
            gap: "0.75rem",
            flexWrap: "wrap",
          }}
        >
          <h1 style={{ margin: 0 }}>Delivery details</h1>
          <span
            data-testid="delivery-detail-state"
            style={{
              display: "inline-block",
              padding: "0.2rem 0.6rem",
              borderRadius: "999px",
              fontSize: "0.875rem",
              ...badgeColors,
            }}
          >
            {delivery.state}
          </span>
          {delivery.in_progress ? (
            <span
              data-testid="delivery-detail-in-progress"
              style={{ fontSize: "0.875rem", color: "#555" }}
            >
              (in progress)
            </span>
          ) : null}
        </div>

        <div style={{ display: "flex", gap: "0.5rem", alignItems: "center" }}>
          <button
            type="button"
            disabled={!canManualRefresh}
            onClick={handleManualRefresh}
          >
            {isRefreshing ? "Refreshing…" : "Refresh"}
          </button>

          {capabilities.canRetryDeliveries ? (
            <button
              type="button"
              data-testid="delivery-retry-button"
              disabled={
                !isLocallyEligibleForRetry ||
                isRetryInProgress ||
                isTransitioning ||
                !canQueryOrganization(activeOrganizationId)
              }
              onClick={handleSingleRetry}
            >
              {isRetryInProgress ? "Retrying…" : "Retry delivery"}
            </button>
          ) : null}
        </div>
      </div>

      {capabilities.isSuspendedOrganization ? (
        <div
          role="status"
          data-testid="delivery-suspended-notice"
          style={{
            padding: "0.65rem 0.9rem",
            border: "1px solid #ed6c02",
            backgroundColor: "#fff8e1",
            borderRadius: "4px",
            marginBottom: "1rem",
          }}
        >
          This organization is <strong>suspended</strong>. Manual delivery
          retries are disabled.
        </div>
      ) : capabilities.isReadOnlyOrganization ? (
        <div
          role="status"
          data-testid="delivery-archived-notice"
          style={{
            padding: "0.65rem 0.9rem",
            border: "1px solid #9e9e9e",
            backgroundColor: "#f5f5f5",
            borderRadius: "4px",
            marginBottom: "1rem",
          }}
        >
          This organization is <strong>archived</strong> and read-only. Manual
          delivery retries are disabled.
        </div>
      ) : null}

      {capabilities.canRetryDeliveries && !isLocallyEligibleForRetry ? (
        <p
          data-testid="delivery-retry-ineligible-hint"
          style={{ margin: "0 0 1rem", fontSize: "0.9rem", color: "#555" }}
        >
          Manual retry is available only for terminal <code>failed</code>{" "}
          deliveries that are not currently in progress. Backend eligibility
          rules remain authoritative.
        </p>
      ) : null}

      {capabilities.canRetryDeliveries && retryKeyState === "uncertain" ? (
        <div
          role="status"
          data-testid="delivery-retry-uncertain-notice"
          style={{
            padding: "0.75rem 1rem",
            border: "1px solid #d97706",
            backgroundColor: "#fffbeb",
            borderRadius: "4px",
            marginBottom: "1rem",
          }}
        >
          The previous retry request did not confirm a result. Clicking{" "}
          <strong>Retry delivery</strong> again will reuse the same idempotency
          key to avoid creating duplicate generations.
        </div>
      ) : null}

      {visibleRetryError !== null ? (
        <ApiErrorAlert
          error={visibleRetryError}
          title="Unable to retry delivery"
          onDismiss={() => {
            setRetryFeedback((prev) =>
              prev.scopeKey === scopeKey ? { ...prev, error: null } : prev,
            );
          }}
        />
      ) : null}

      {visibleRetryResult !== null ? (
        <div
          role="status"
          data-testid="delivery-retry-success-banner"
          style={{
            padding: "0.85rem 1rem",
            border: "1px solid #2e7d32",
            backgroundColor: "#f1f8e9",
            borderRadius: "4px",
            marginBottom: "1rem",
          }}
        >
          <p style={{ margin: 0 }}>
            <strong>
              {visibleRetryResult.idempotentReplay
                ? "Idempotent retry replay confirmed."
                : "New retry generation queued."}
            </strong>{" "}
            Generation {visibleRetryResult.delivery.generation} (
            <code>{visibleRetryResult.newDeliveryId}</code>) is{" "}
            <code>{visibleRetryResult.delivery.state}</code>.
          </p>
          {retryLink !== null ? (
            <p style={{ margin: "0.45rem 0 0" }}>
              <Link
                to={retryLink.to}
                data-testid="delivery-retry-new-generation-link"
              >
                View new delivery generation ({visibleRetryResult.newDeliveryId}
                )
              </Link>
            </p>
          ) : (
            <p
              data-testid="delivery-retry-location-warning"
              style={{ margin: "0.45rem 0 0", color: "#7a4f01" }}
            >
              The retry succeeded, but the returned location header did not
              match the active organization context.
            </p>
          )}
          {visibleRetryResult.requestId !== undefined ? (
            <p
              style={{
                margin: "0.35rem 0 0",
                fontSize: "0.85rem",
                color: "#555",
              }}
            >
              Request ID: <code>{visibleRetryResult.requestId}</code>
            </p>
          ) : null}
        </div>
      ) : null}

      <dl
        data-testid="delivery-canonical-details"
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
        <dt style={{ fontWeight: 600 }}>Delivery ID</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          <code>{delivery.id}</code>
        </dd>

        <dt style={{ fontWeight: 600 }}>Event ID</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          {capabilities.canReadEvents &&
          isValidDeliveryRouteId(delivery.event_id) ? (
            <Link
              to={`/orgs/${encodeURIComponent(activeOrganizationId)}/events/${encodeURIComponent(delivery.event_id)}`}
              data-testid="delivery-event-link"
            >
              <code>{delivery.event_id}</code>
            </Link>
          ) : (
            <code>{delivery.event_id || "—"}</code>
          )}
        </dd>

        <dt style={{ fontWeight: 600 }}>Event type</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          <code>{delivery.event_type}</code>
        </dd>

        <dt style={{ fontWeight: 600 }}>Endpoint ID</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          {capabilities.canReadEndpoints &&
          isValidDeliveryRouteId(delivery.endpoint_id) ? (
            <Link
              to={`/orgs/${encodeURIComponent(activeOrganizationId)}/endpoints/${encodeURIComponent(delivery.endpoint_id)}`}
              data-testid="delivery-endpoint-link"
            >
              <code>{delivery.endpoint_id}</code>
            </Link>
          ) : (
            <code>{delivery.endpoint_id || "—"}</code>
          )}
        </dd>

        <dt style={{ fontWeight: 600 }}>State</dt>
        <dd style={{ margin: 0 }}>
          {delivery.state}
          {delivery.in_progress ? " (in progress)" : ""}
        </dd>

        <dt style={{ fontWeight: 600 }}>Generation</dt>
        <dd style={{ margin: 0 }}>{delivery.generation}</dd>

        <dt style={{ fontWeight: 600 }}>Parent delivery</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          {delivery.parent_delivery_id !== null &&
          isValidDeliveryRouteId(delivery.parent_delivery_id) ? (
            <Link
              to={`/orgs/${encodeURIComponent(activeOrganizationId)}/deliveries/${encodeURIComponent(delivery.parent_delivery_id)}`}
            >
              <code>{delivery.parent_delivery_id}</code>
            </Link>
          ) : (
            "—"
          )}
        </dd>

        <dt style={{ fontWeight: 600 }}>Attempt count</dt>
        <dd style={{ margin: 0 }}>{delivery.attempt_count}</dd>

        <dt style={{ fontWeight: 600 }}>Last response status</dt>
        <dd style={{ margin: 0 }}>
          {delivery.last_response_status !== null
            ? String(delivery.last_response_status)
            : "—"}
        </dd>

        <dt style={{ fontWeight: 600 }}>Created at</dt>
        <dd style={{ margin: 0 }}>
          <time dateTime={delivery.created_at}>{delivery.created_at}</time>
        </dd>

        <dt style={{ fontWeight: 600 }}>Updated at</dt>
        <dd style={{ margin: 0 }}>
          <time dateTime={delivery.updated_at}>{delivery.updated_at}</time>
        </dd>

        <dt style={{ fontWeight: 600 }}>Next attempt at</dt>
        <dd style={{ margin: 0 }}>
          {delivery.next_attempt_at !== null ? (
            <time dateTime={delivery.next_attempt_at}>
              {delivery.next_attempt_at}
            </time>
          ) : (
            "—"
          )}
        </dd>

        <dt style={{ fontWeight: 600 }}>Last attempt at</dt>
        <dd style={{ margin: 0 }}>
          {delivery.last_attempt_at !== null ? (
            <time dateTime={delivery.last_attempt_at}>
              {delivery.last_attempt_at}
            </time>
          ) : (
            "—"
          )}
        </dd>

        <dt style={{ fontWeight: 600 }}>Completed at</dt>
        <dd style={{ margin: 0 }}>
          {delivery.completed_at !== null ? (
            <time dateTime={delivery.completed_at}>
              {delivery.completed_at}
            </time>
          ) : (
            "—"
          )}
        </dd>

        <dt style={{ fontWeight: 600 }}>Lease expires at</dt>
        <dd style={{ margin: 0 }}>
          {delivery.lease_expires_at !== undefined &&
          delivery.lease_expires_at !== null ? (
            <time dateTime={delivery.lease_expires_at}>
              {delivery.lease_expires_at}
            </time>
          ) : (
            "—"
          )}
        </dd>
      </dl>

      <section aria-label="Delivery attempts">
        <h2 style={{ marginTop: 0 }}>Attempts</h2>

        {attemptsQuery.isPending ? (
          <p role="status" data-testid="delivery-attempts-loading">
            Loading attempts…
          </p>
        ) : attemptsQuery.isError ? (
          isApiError(attemptsQuery.error) &&
          attemptsQuery.error.status === 404 ? (
            <div
              role="status"
              data-testid="delivery-attempts-not-found"
              style={{
                padding: "1rem",
                border: "1px solid #e5e5e5",
                borderRadius: "6px",
                color: "#555",
              }}
            >
              Attempts are unavailable because this delivery was not found.
            </div>
          ) : isApiError(attemptsQuery.error) &&
            attemptsQuery.error.status === 403 ? (
            <div
              role="alert"
              data-testid="delivery-attempts-forbidden"
              style={{
                padding: "1rem",
                border: "1px solid #d32f2f",
                backgroundColor: "#fdecea",
                borderRadius: "6px",
              }}
            >
              You do not have permission to view delivery attempts.
            </div>
          ) : (
            <ApiErrorAlert
              error={attemptsQuery.error}
              title="Unable to load delivery attempts"
              onRetry={() => void attemptsQuery.refetch()}
            />
          )
        ) : attempts.length === 0 ? (
          <div
            data-testid="delivery-attempts-empty"
            style={{
              padding: "1.25rem",
              border: "1px solid #e5e5e5",
              borderRadius: "6px",
              color: "#555",
            }}
          >
            No completed HTTP delivery attempts have been recorded yet.
          </div>
        ) : (
          <>
            <div style={{ overflowX: "auto" }}>
              <table
                data-testid="delivery-attempts-table"
                style={{
                  width: "100%",
                  borderCollapse: "collapse",
                  textAlign: "left",
                }}
              >
                <thead>
                  <tr style={{ borderBottom: "2px solid #e5e5e5" }}>
                    <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                      Attempt #
                    </th>
                    <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                      Outcome
                    </th>
                    <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                      HTTP status
                    </th>
                    <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                      Error class
                    </th>
                    <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                      Duration
                    </th>
                    <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                      Started
                    </th>
                    <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                      Finished
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {attempts.map((attempt) => {
                    const outcomeColors = attemptOutcomeBadgeStyle(
                      attempt.outcome,
                    );
                    return (
                      <tr
                        key={attempt.attempt_number}
                        data-testid={`attempt-row-${attempt.attempt_number}`}
                        style={{ borderBottom: "1px solid #eee" }}
                      >
                        <td style={{ padding: "0.6rem 0.75rem" }}>
                          {attempt.attempt_number}
                        </td>
                        <td
                          style={{
                            padding: "0.6rem 0.75rem",
                            whiteSpace: "nowrap",
                          }}
                        >
                          <span
                            style={{
                              display: "inline-block",
                              padding: "0.15rem 0.5rem",
                              borderRadius: "999px",
                              fontSize: "0.85rem",
                              ...outcomeColors,
                            }}
                          >
                            {attempt.outcome}
                          </span>
                        </td>
                        <td style={{ padding: "0.6rem 0.75rem" }}>
                          {attempt.response_status !== null
                            ? String(attempt.response_status)
                            : "—"}
                        </td>
                        <td
                          style={{
                            padding: "0.6rem 0.75rem",
                            fontFamily: "monospace",
                            fontSize: "0.85rem",
                          }}
                        >
                          {attempt.error_class !== null ? (
                            <code>{attempt.error_class}</code>
                          ) : (
                            "—"
                          )}
                        </td>
                        <td
                          style={{
                            padding: "0.6rem 0.75rem",
                            whiteSpace: "nowrap",
                          }}
                        >
                          {attempt.duration_ms !== null
                            ? `${attempt.duration_ms} ms`
                            : "—"}
                        </td>
                        <td
                          style={{
                            padding: "0.6rem 0.75rem",
                            fontSize: "0.85rem",
                            whiteSpace: "nowrap",
                          }}
                        >
                          <time dateTime={attempt.started_at}>
                            {attempt.started_at}
                          </time>
                        </td>
                        <td
                          style={{
                            padding: "0.6rem 0.75rem",
                            fontSize: "0.85rem",
                            whiteSpace: "nowrap",
                          }}
                        >
                          <time dateTime={attempt.finished_at}>
                            {attempt.finished_at}
                          </time>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>

            <nav
              aria-label="Delivery attempts pagination"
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
                  attemptsPagination.isFirstPage ||
                  attemptsQuery.isFetching ||
                  isTransitioning
                }
                onClick={() => attemptsPagination.goToFirstPage()}
              >
                First
              </button>
              <button
                type="button"
                disabled={
                  !attemptsPagination.canGoPrevious ||
                  attemptsQuery.isFetching ||
                  isTransitioning
                }
                onClick={() => attemptsPagination.goToPreviousPage()}
              >
                Previous
              </button>
              <span
                data-testid="attempts-page-indicator"
                style={{ fontSize: "0.9rem", color: "#555" }}
              >
                Page {attemptsPagination.previousCursors.length + 1}
              </span>
              <button
                type="button"
                disabled={
                  !hasNextAttemptsPage ||
                  attemptsQuery.isFetching ||
                  isTransitioning
                }
                onClick={() => {
                  if (
                    nextAttemptsCursor !== undefined &&
                    nextAttemptsCursor !== ""
                  ) {
                    attemptsPagination.goToNextPage(nextAttemptsCursor);
                  }
                }}
              >
                Next
              </button>
            </nav>
          </>
        )}
      </section>
    </section>
  );
}
