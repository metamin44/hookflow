import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type FormEvent,
} from "react";

import {
  ApiErrorAlert,
  FieldErrorText,
  RequestIdBadge,
} from "../../components/errors/ApiErrorPrimitives.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import {
  isValidEventType,
  type EndpointSubscription,
} from "../../lib/api/endpoints.ts";
import { isApiError } from "../../lib/api/index.ts";
import type {
  OrganizationCapabilities,
  OrganizationStatus,
} from "../../lib/auth/capabilities.ts";
import {
  DEFAULT_ENDPOINT_SUBSCRIPTIONS_PAGE_SIZE,
  useCreateEndpointSubscriptionMutation,
  useDeactivateEndpointSubscriptionMutation,
  useEndpointSubscriptionsPagination,
  useEndpointSubscriptionsQuery,
} from "./useEndpoints.ts";

export interface EndpointSubscriptionsSectionProps {
  readonly organizationId: string;
  readonly endpointId: string;
  readonly capabilities: OrganizationCapabilities;
  readonly activeStatus: OrganizationStatus | undefined;
  readonly enabled: boolean;
}

type PendingSubscriptionAction =
  | { readonly kind: "create"; readonly eventType: string }
  | { readonly kind: "reactivate"; readonly eventType: string }
  | { readonly kind: "deactivate"; readonly subscriptionId: string };

interface ScopedMutationError {
  readonly error: unknown;
  readonly action: "create" | "reactivate" | "deactivate";
  readonly eventType?: string | undefined;
}

interface ScopedSubscriptionsUiState {
  readonly scopeKey: string;
  readonly eventTypeInput: string;
  readonly validationError: string | null;
  readonly statusMessage: string | null;
  readonly mutationError: ScopedMutationError | null;
}

function createEmptyUiState(scopeKey: string): ScopedSubscriptionsUiState {
  return {
    scopeKey,
    eventTypeInput: "",
    validationError: null,
    statusMessage: null,
    mutationError: null,
  };
}

function validateEventTypeInput(raw: string): string | null {
  if (raw === "") {
    return "Event type is required.";
  }
  if (!isValidEventType(raw)) {
    return "Event type must be 1 to 160 lowercase characters using a-z, 0-9, '_', '.', or '-' (no spaces or wildcards).";
  }
  return null;
}

export function EndpointSubscriptionsSection({
  organizationId,
  endpointId,
  capabilities,
  activeStatus,
  enabled,
}: EndpointSubscriptionsSectionProps) {
  const { sessionEpoch } = useAuth();
  const { canQueryOrganization, isTransitioning } = useOrganization();

  const scopeKey = `${organizationId}:${sessionEpoch}:${endpointId}`;
  const currentScopeKeyRef = useRef(scopeKey);
  const currentEndpointIdRef = useRef(endpointId);
  const inFlightScopesRef = useRef(new Set<string>());

  useLayoutEffect(() => {
    currentScopeKeyRef.current = scopeKey;
    currentEndpointIdRef.current = endpointId;
  }, [endpointId, scopeKey]);

  const [uiState, setUiState] = useState<ScopedSubscriptionsUiState>(() =>
    createEmptyUiState(scopeKey),
  );
  const [pendingByScope, setPendingByScope] = useState<
    Readonly<Record<string, PendingSubscriptionAction>>
  >({});

  // Synchronously drop stale UI state on org switch, sessionEpoch change, or
  // endpoint A -> endpoint B navigation so stale inputs/banners never flash.
  const effectiveState =
    uiState.scopeKey === scopeKey ? uiState : createEmptyUiState(scopeKey);
  const activePendingAction = pendingByScope[scopeKey] ?? null;

  useEffect(() => {
    setUiState((prev) =>
      prev.scopeKey === scopeKey ? prev : createEmptyUiState(scopeKey),
    );
  }, [scopeKey]);

  useEffect(() => {
    inFlightScopesRef.current.clear();
    setPendingByScope({});
  }, [organizationId, sessionEpoch]);

  const pagination = useEndpointSubscriptionsPagination(
    endpointId,
    DEFAULT_ENDPOINT_SUBSCRIPTIONS_PAGE_SIZE,
  );

  const subscriptionsQuery = useEndpointSubscriptionsQuery(
    organizationId,
    endpointId,
    {
      cursor: pagination.cursor,
      pageSize: DEFAULT_ENDPOINT_SUBSCRIPTIONS_PAGE_SIZE,
    },
    {
      enabled: enabled && capabilities.canReadEndpoints,
    },
  );

  const clearPendingForScope = (targetScope: string) => {
    inFlightScopesRef.current.delete(targetScope);
    setPendingByScope((prev) => {
      if (!(targetScope in prev)) {
        return prev;
      }
      const next = { ...prev };
      delete next[targetScope];
      return next;
    });
  };

  const setPendingForScope = (
    targetScope: string,
    action: PendingSubscriptionAction,
  ) => {
    inFlightScopesRef.current.add(targetScope);
    setPendingByScope((prev) => ({
      ...prev,
      [targetScope]: action,
    }));
  };

  const createMutation = useCreateEndpointSubscriptionMutation(organizationId, {
    onSubscribed: (result, targetEndpointId) => {
      if (targetEndpointId !== currentEndpointIdRef.current) {
        return;
      }
      const activeScope = currentScopeKeyRef.current;
      const message =
        result.outcome === "created"
          ? `Subscribed to ${result.subscription.event_type}.`
          : `Reactivated subscription for ${result.subscription.event_type}.`;
      setUiState((prev) => {
        const base =
          prev.scopeKey === activeScope
            ? prev
            : createEmptyUiState(activeScope);
        return {
          ...base,
          eventTypeInput:
            base.eventTypeInput === result.subscription.event_type
              ? ""
              : base.eventTypeInput,
          validationError: null,
          statusMessage: message,
          mutationError: null,
        };
      });
    },
  });

  const deactivateMutation = useDeactivateEndpointSubscriptionMutation(
    organizationId,
    {
      onDeactivated: (subscription, targetEndpointId) => {
        if (targetEndpointId !== currentEndpointIdRef.current) {
          return;
        }
        const activeScope = currentScopeKeyRef.current;
        setUiState((prev) => {
          const base =
            prev.scopeKey === activeScope
              ? prev
              : createEmptyUiState(activeScope);
          return {
            ...base,
            statusMessage: `Deactivated subscription for ${subscription.event_type}.`,
            mutationError: null,
          };
        });
      },
    },
  );

  if (!capabilities.canReadEndpoints) {
    return null;
  }

  const isMutationBusy = activePendingAction !== null;

  const showActionsColumn =
    capabilities.canCreateEndpointSubscription ||
    capabilities.canDeactivateEndpointSubscription;

  const canManualRefresh =
    canQueryOrganization(organizationId) &&
    !isTransitioning &&
    !subscriptionsQuery.isFetching &&
    !isMutationBusy;

  const updateCurrentScope = (
    updater: (
      prev: ScopedSubscriptionsUiState,
    ) => ScopedSubscriptionsUiState,
  ) => {
    setUiState((prev) => {
      const base =
        prev.scopeKey === scopeKey ? prev : createEmptyUiState(scopeKey);
      return updater(base);
    });
  };

  const handleSubmitCreate = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (
      !capabilities.canCreateEndpointSubscription ||
      isTransitioning ||
      isMutationBusy ||
      inFlightScopesRef.current.has(scopeKey)
    ) {
      return;
    }

    const candidate = effectiveState.eventTypeInput;
    const validationMessage = validateEventTypeInput(candidate);
    if (validationMessage !== null) {
      updateCurrentScope((prev) => ({
        ...prev,
        validationError: validationMessage,
        statusMessage: null,
        mutationError: null,
      }));
      return;
    }

    const capturedScope = scopeKey;
    setPendingForScope(capturedScope, { kind: "create", eventType: candidate });
    updateCurrentScope((prev) => ({
      ...prev,
      validationError: null,
      statusMessage: null,
      mutationError: null,
    }));

    createMutation.mutate(
      {
        organizationId,
        endpointId,
        eventType: candidate,
      },
      {
        onError: (error, variables) => {
          if (
            variables.endpointId !== currentEndpointIdRef.current ||
            capturedScope !== currentScopeKeyRef.current
          ) {
            return;
          }
          setUiState((prev) => {
            const base =
              prev.scopeKey === capturedScope
                ? prev
                : createEmptyUiState(capturedScope);
            return {
              ...base,
              statusMessage: null,
              mutationError: {
                error,
                action: "create",
                eventType: variables.eventType,
              },
            };
          });
        },
        onSettled: () => {
          clearPendingForScope(capturedScope);
        },
      },
    );
  };

  const handleReactivate = (subscription: EndpointSubscription) => {
    if (
      !capabilities.canCreateEndpointSubscription ||
      isTransitioning ||
      isMutationBusy ||
      inFlightScopesRef.current.has(scopeKey)
    ) {
      return;
    }

    const capturedScope = scopeKey;
    setPendingForScope(capturedScope, {
      kind: "reactivate",
      eventType: subscription.event_type,
    });
    updateCurrentScope((prev) => ({
      ...prev,
      statusMessage: null,
      mutationError: null,
    }));

    createMutation.mutate(
      {
        organizationId,
        endpointId,
        eventType: subscription.event_type,
      },
      {
        onError: (error, variables) => {
          if (
            variables.endpointId !== currentEndpointIdRef.current ||
            capturedScope !== currentScopeKeyRef.current
          ) {
            return;
          }
          setUiState((prev) => {
            const base =
              prev.scopeKey === capturedScope
                ? prev
                : createEmptyUiState(capturedScope);
            return {
              ...base,
              statusMessage: null,
              mutationError: {
                error,
                action: "reactivate",
                eventType: variables.eventType,
              },
            };
          });
        },
        onSettled: () => {
          clearPendingForScope(capturedScope);
        },
      },
    );
  };

  const handleDeactivate = (subscription: EndpointSubscription) => {
    if (
      !capabilities.canDeactivateEndpointSubscription ||
      isTransitioning ||
      isMutationBusy ||
      inFlightScopesRef.current.has(scopeKey)
    ) {
      return;
    }

    const capturedScope = scopeKey;
    setPendingForScope(capturedScope, {
      kind: "deactivate",
      subscriptionId: subscription.id,
    });
    updateCurrentScope((prev) => ({
      ...prev,
      statusMessage: null,
      mutationError: null,
    }));

    deactivateMutation.mutate(
      {
        organizationId,
        endpointId,
        subscriptionId: subscription.id,
      },
      {
        onError: (error, variables) => {
          if (
            variables.endpointId !== currentEndpointIdRef.current ||
            capturedScope !== currentScopeKeyRef.current
          ) {
            return;
          }
          setUiState((prev) => {
            const base =
              prev.scopeKey === capturedScope
                ? prev
                : createEmptyUiState(capturedScope);
            return {
              ...base,
              statusMessage: null,
              mutationError: {
                error,
                action: "deactivate",
              },
            };
          });
        },
        onSettled: () => {
          clearPendingForScope(capturedScope);
        },
      },
    );
  };

  const subscriptions = subscriptionsQuery.data?.subscriptions ?? [];
  const nextCursor = subscriptionsQuery.data?.next_cursor;
  const hasNextPage = nextCursor !== undefined && nextCursor !== "";

  const isInvalidCursorError =
    subscriptionsQuery.isError &&
    isApiError(subscriptionsQuery.error) &&
    subscriptionsQuery.error.status === 400 &&
    subscriptionsQuery.error.code === "invalid_cursor";

  const isDuplicateActiveError =
    effectiveState.mutationError !== null &&
    isApiError(effectiveState.mutationError.error) &&
    effectiveState.mutationError.error.status === 409 &&
    effectiveState.mutationError.error.code === "subscription_exists";

  const serverEventTypeFieldError =
    effectiveState.mutationError !== null &&
    effectiveState.mutationError.action === "create" &&
    isApiError(effectiveState.mutationError.error) &&
    effectiveState.mutationError.error.field === "event_type"
      ? effectiveState.mutationError.error
      : undefined;

  const hasEventTypeInputError =
    effectiveState.validationError !== null ||
    serverEventTypeFieldError !== undefined;

  const isSubmittingForm = activePendingAction?.kind === "create";

  const describedByIds = [
    "subscription-event-type-help",
    hasEventTypeInputError ? "subscription-event-type-error" : undefined,
  ]
    .filter((id): id is string => id !== undefined)
    .join(" ");

  return (
    <section
      aria-labelledby="endpoint-subscriptions-heading"
      data-testid="endpoint-subscriptions-section"
      style={{
        border: "1px solid #d0d7de",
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
          gap: "0.75rem",
          marginBottom: "0.75rem",
        }}
      >
        <div>
          <h2 id="endpoint-subscriptions-heading" style={{ margin: 0 }}>
            Event subscriptions
          </h2>
          <p style={{ margin: "0.25rem 0 0", fontSize: "0.9rem", color: "#555" }}>
            Exact event-type routing rules for this endpoint. Both active and
            inactive rules are shown.
          </p>
        </div>

        <button
          type="button"
          disabled={!canManualRefresh}
          onClick={() => void subscriptionsQuery.refetch()}
        >
          {subscriptionsQuery.isFetching
            ? "Refreshing subscriptions…"
            : "Refresh subscriptions"}
        </button>
      </div>

      {activeStatus === "suspended" &&
      capabilities.canDeactivateEndpointSubscription &&
      !capabilities.canCreateEndpointSubscription ? (
        <p
          role="status"
          data-testid="subscriptions-suspended-notice"
          style={{
            margin: "0 0 0.75rem",
            padding: "0.65rem 0.85rem",
            border: "1px solid #e0c36c",
            backgroundColor: "#fff8e1",
            borderRadius: "4px",
            fontSize: "0.9rem",
          }}
        >
          Organization is suspended. You can deactivate active subscriptions,
          but creating or reactivating subscriptions is disabled.
        </p>
      ) : null}

      {capabilities.canCreateEndpointSubscription ? (
        <form
          onSubmit={handleSubmitCreate}
          noValidate
          data-testid="create-subscription-form"
          style={{
            marginBottom: "1rem",
            padding: "0.85rem",
            border: "1px solid #e5e5e5",
            borderRadius: "4px",
            backgroundColor: "#fafafa",
          }}
        >
          <div
            style={{
              display: "flex",
              flexWrap: "wrap",
              alignItems: "flex-end",
              gap: "0.75rem",
            }}
          >
            <div style={{ flex: "1 1 16rem" }}>
              <label
                htmlFor="subscription-event-type"
                style={{
                  display: "block",
                  fontWeight: 600,
                  marginBottom: "0.25rem",
                }}
              >
                Event type
              </label>
              <input
                id="subscription-event-type"
                name="event_type"
                type="text"
                autoComplete="off"
                placeholder="e.g. order.created"
                maxLength={160}
                value={effectiveState.eventTypeInput}
                disabled={isMutationBusy || isTransitioning}
                aria-invalid={hasEventTypeInputError || undefined}
                aria-describedby={describedByIds}
                onChange={(event) => {
                  const nextValue = event.target.value;
                  updateCurrentScope((prev) => ({
                    ...prev,
                    eventTypeInput: nextValue,
                    validationError: null,
                    mutationError:
                      prev.mutationError?.action === "create"
                        ? null
                        : prev.mutationError,
                  }));
                }}
                style={{
                  width: "100%",
                  boxSizing: "border-box",
                  padding: "0.45rem 0.6rem",
                  fontFamily: "monospace",
                }}
              />
            </div>

            <button
              type="submit"
              disabled={isMutationBusy || isTransitioning}
            >
              {isSubmittingForm ? "Adding…" : "Add subscription"}
            </button>
          </div>

          <p
            id="subscription-event-type-help"
            style={{
              margin: "0.35rem 0 0",
              fontSize: "0.85rem",
              color: "#555",
            }}
          >
            Exact lowercase match only (1–160 characters: <code>a-z</code>,{" "}
            <code>0-9</code>, <code>_</code>, <code>.</code>, <code>-</code>).
            Wildcards are not supported. Submitting an inactive event type
            reactivates it.
          </p>

          <FieldErrorText
            id="subscription-event-type-error"
            field="event_type"
            {...(effectiveState.validationError !== null
              ? { message: effectiveState.validationError }
              : {})}
            {...(serverEventTypeFieldError !== undefined
              ? { error: serverEventTypeFieldError }
              : {})}
          />
        </form>
      ) : null}

      {effectiveState.statusMessage !== null ? (
        <p
          role="status"
          data-testid="subscription-status-banner"
          style={{
            margin: "0 0 0.75rem",
            padding: "0.65rem 0.85rem",
            border: "1px solid #2e7d32",
            backgroundColor: "#f1f8e9",
            borderRadius: "4px",
          }}
        >
          {effectiveState.statusMessage}
        </p>
      ) : null}

      {isDuplicateActiveError && effectiveState.mutationError !== null ? (
        <div
          role="alert"
          data-testid="subscription-duplicate-error"
          style={{
            margin: "0 0 0.75rem",
            padding: "0.75rem 1rem",
            border: "1px solid #d97706",
            backgroundColor: "#fffbeb",
            borderRadius: "4px",
            display: "flex",
            justifyContent: "space-between",
            alignItems: "flex-start",
            gap: "0.75rem",
          }}
        >
          <div>
            <strong>Subscription already active</strong>
            <p style={{ margin: "0.25rem 0 0" }}>
              This endpoint already has an active subscription for{" "}
              <code>{effectiveState.mutationError.eventType}</code>.
            </p>
            {isApiError(effectiveState.mutationError.error) ? (
              <RequestIdBadge
                requestId={
                  effectiveState.mutationError.error.headers.requestId
                }
              />
            ) : null}
          </div>
          <button
            type="button"
            onClick={() =>
              updateCurrentScope((prev) => ({ ...prev, mutationError: null }))
            }
          >
            Dismiss
          </button>
        </div>
      ) : null}

      {effectiveState.mutationError !== null &&
      !isDuplicateActiveError &&
      serverEventTypeFieldError === undefined ? (
        <div
          data-testid="subscription-mutation-error"
          style={{ marginBottom: "0.75rem" }}
        >
          <ApiErrorAlert
            error={effectiveState.mutationError.error}
            title={
              effectiveState.mutationError.action === "deactivate"
                ? "Unable to deactivate subscription"
                : effectiveState.mutationError.action === "reactivate"
                  ? "Unable to reactivate subscription"
                  : "Unable to add subscription"
            }
            onDismiss={() =>
              updateCurrentScope((prev) => ({ ...prev, mutationError: null }))
            }
          />
        </div>
      ) : null}

      {subscriptionsQuery.isError ? (
        isApiError(subscriptionsQuery.error) &&
        subscriptionsQuery.error.status === 403 ? (
          <div
            role="alert"
            data-testid="endpoint-subscriptions-forbidden"
            style={{
              padding: "0.85rem 1rem",
              border: "1px solid #d32f2f",
              backgroundColor: "#fdecea",
              borderRadius: "4px",
            }}
          >
            <p style={{ margin: 0 }}>
              You do not have permission to view subscriptions for this
              endpoint.
            </p>
            <RequestIdBadge
              requestId={subscriptionsQuery.error.headers.requestId}
            />
          </div>
        ) : isInvalidCursorError ? (
          <ApiErrorAlert
            error={subscriptionsQuery.error}
            title="Subscription pagination cursor expired"
            onRetry={() => pagination.reset()}
            retryLabel="Return to first page"
          />
        ) : (
          <ApiErrorAlert
            error={subscriptionsQuery.error}
            title="Unable to load event subscriptions"
            onRetry={() => void subscriptionsQuery.refetch()}
          />
        )
      ) : !canQueryOrganization(organizationId) ||
        subscriptionsQuery.isPending ? (
        <p role="status" data-testid="endpoint-subscriptions-loading">
          Loading event subscriptions…
        </p>
      ) : subscriptions.length === 0 ? (
        <div
          data-testid="endpoint-subscriptions-empty"
          style={{
            padding: "1rem",
            border: "1px solid #e5e5e5",
            borderRadius: "4px",
            color: "#555",
          }}
        >
          {pagination.isFirstPage
            ? "No event subscriptions configured for this endpoint yet."
            : "No subscriptions on this page."}
          {!pagination.isFirstPage ? (
            <p style={{ margin: "0.5rem 0 0" }}>
              <button
                type="button"
                disabled={subscriptionsQuery.isFetching || isTransitioning}
                onClick={() => pagination.goToFirstPage()}
              >
                Return to first page
              </button>
            </p>
          ) : null}
        </div>
      ) : (
        <>
          <div style={{ overflowX: "auto" }}>
            <table
              data-testid="endpoint-subscriptions-table"
              style={{
                width: "100%",
                borderCollapse: "collapse",
                textAlign: "left",
              }}
            >
              <thead>
                <tr style={{ borderBottom: "2px solid #e5e5e5" }}>
                  <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                    Event type
                  </th>
                  <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                    Status
                  </th>
                  {showActionsColumn ? (
                    <th scope="col" style={{ padding: "0.6rem 0.75rem" }}>
                      Actions
                    </th>
                  ) : null}
                </tr>
              </thead>
              <tbody>
                {subscriptions.map((sub) => {
                  const isRowDeactivating =
                    activePendingAction?.kind === "deactivate" &&
                    activePendingAction.subscriptionId === sub.id;
                  const isRowReactivating =
                    activePendingAction?.kind === "reactivate" &&
                    activePendingAction.eventType === sub.event_type;

                  return (
                    <tr
                      key={sub.id}
                      data-testid={`subscription-row-${sub.id}`}
                      style={{ borderBottom: "1px solid #eee" }}
                    >
                      <td
                        style={{
                          padding: "0.6rem 0.75rem",
                          fontFamily: "monospace",
                        }}
                      >
                        <code>{sub.event_type}</code>
                      </td>
                      <td style={{ padding: "0.6rem 0.75rem" }}>
                        <span
                          data-testid={`subscription-status-${sub.id}`}
                          style={{
                            display: "inline-block",
                            padding: "0.15rem 0.55rem",
                            borderRadius: "999px",
                            fontSize: "0.85rem",
                            fontWeight: 600,
                            backgroundColor: sub.is_active
                              ? "#e8f5e9"
                              : "#f3f4f6",
                            color: sub.is_active ? "#1b5e20" : "#4b5563",
                          }}
                        >
                          {sub.is_active ? "Active" : "Inactive"}
                        </span>
                      </td>
                      {showActionsColumn ? (
                        <td style={{ padding: "0.6rem 0.75rem" }}>
                          {sub.is_active ? (
                            capabilities.canDeactivateEndpointSubscription ? (
                              <button
                                type="button"
                                aria-label={`Deactivate subscription ${sub.event_type}`}
                                disabled={isMutationBusy || isTransitioning}
                                onClick={() => handleDeactivate(sub)}
                              >
                                {isRowDeactivating
                                  ? "Deactivating…"
                                  : "Deactivate"}
                              </button>
                            ) : (
                              <span>—</span>
                            )
                          ) : capabilities.canCreateEndpointSubscription ? (
                            <button
                              type="button"
                              aria-label={`Reactivate subscription ${sub.event_type}`}
                              disabled={isMutationBusy || isTransitioning}
                              onClick={() => handleReactivate(sub)}
                            >
                              {isRowReactivating
                                ? "Reactivating…"
                                : "Reactivate"}
                            </button>
                          ) : (
                            <span>—</span>
                          )}
                        </td>
                      ) : null}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>

          {!pagination.isFirstPage || hasNextPage ? (
            <nav
              aria-label="Endpoint subscriptions pagination"
              data-testid="endpoint-subscriptions-pagination"
              style={{
                display: "flex",
                justifyContent: "flex-end",
                gap: "0.5rem",
                marginTop: "0.75rem",
              }}
            >
              <button
                type="button"
                disabled={
                  pagination.isFirstPage ||
                  subscriptionsQuery.isFetching ||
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
                  subscriptionsQuery.isFetching ||
                  isTransitioning
                }
                onClick={() => pagination.goToPreviousPage()}
              >
                Previous
              </button>
              <button
                type="button"
                disabled={
                  !hasNextPage ||
                  subscriptionsQuery.isFetching ||
                  isTransitioning
                }
                onClick={() => pagination.goToNextPage(nextCursor)}
              >
                Next
              </button>
            </nav>
          ) : null}
        </>
      )}
    </section>
  );
}
