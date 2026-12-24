import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, useNavigate, useParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";

import {
  ApiErrorAlert,
  RequestIdBadge,
} from "../../components/errors/ApiErrorPrimitives.tsx";
import {
  OneTimeSecretDisclosure,
  useTransientSecret,
} from "../../components/security/OneTimeSecretDisclosure.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import { isApiError } from "../../lib/api/index.ts";
import {
  isStrongETag,
  type EndpointTestResult,
} from "../../lib/api/endpoints.ts";
import { isCanonicalUuid } from "../../lib/api/events.ts";
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import { DeleteEndpointDialog } from "./DeleteEndpointDialog.tsx";
import { EndpointForm } from "./EndpointForm.tsx";
import { EndpointSubscriptionsSection } from "./EndpointSubscriptionsSection.tsx";
import { RotateSecretDialog } from "./RotateSecretDialog.tsx";
import {
  isAmbiguousSecretRotationError,
  isSecretProviderUnavailableError,
  isUncertainTestPingOutcome,
  useDeleteEndpointMutation,
  useEndpointDetailQuery,
  usePatchEndpointMutation,
  useRotateEndpointSecretMutation,
  useTestEndpointMutation,
} from "./useEndpoints.ts";

interface ScopedTestPingFeedback {
  readonly scopeKey: string;
  readonly result: EndpointTestResult | null;
  readonly error: unknown;
}

interface ScopedRotateFeedback {
  readonly scopeKey: string;
  readonly statusMessage: string | null;
  readonly error: unknown;
}

function isPreconditionRecoveryError(error: unknown): boolean {
  if (!isApiError(error)) {
    return false;
  }
  return (
    error.status === 428 ||
    (error.status === 400 && error.code === "invalid_if_match")
  );
}

export function EndpointDetailPage() {
  const { endpointId } = useParams<{ endpointId: string }>();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { status: authStatus, sessionEpoch, isLoggingOut } = useAuth();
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

  const pageScopeKey = `${activeOrganizationId ?? ""}:${sessionEpoch}:${endpointId ?? ""}`;
  const currentEndpointIdRef = useRef(endpointId);
  const currentScopeKeyRef = useRef(pageScopeKey);
  const testPingInFlightScopesRef = useRef(new Set<string>());
  const rotateInFlightScopesRef = useRef(new Set<string>());

  useLayoutEffect(() => {
    currentEndpointIdRef.current = endpointId;
    currentScopeKeyRef.current = pageScopeKey;
  }, [endpointId, pageScopeKey]);

  const {
    secret: rotatedSecret,
    revealSecret,
    clearSecret,
  } = useTransientSecret();
  const [disclosedSecretEndpointId, setDisclosedSecretEndpointId] = useState<
    string | null
  >(null);
  const hasActiveSecretRef = useRef(rotatedSecret !== null);
  useLayoutEffect(() => {
    hasActiveSecretRef.current = rotatedSecret !== null;
  }, [
    rotatedSecret,
    activeOrganizationId,
    sessionEpoch,
    isTransitioning,
    isLoggingOut,
    authStatus,
  ]);

  const [formResetCounter, setFormResetCounter] = useState(0);
  const [statusMessage, setStatusMessage] = useState<string | null>(null);
  const [isDeleteDialogOpen, setIsDeleteDialogOpen] = useState(false);
  const [isRotateDialogOpen, setIsRotateDialogOpen] = useState(false);
  const [alreadyDeletedEndpointId, setAlreadyDeletedEndpointId] = useState<
    string | null
  >(null);
  const [deletingEndpointId, setDeletingEndpointId] = useState<string | null>(
    null,
  );
  const [testPingFeedback, setTestPingFeedback] =
    useState<ScopedTestPingFeedback>(() => ({
      scopeKey: pageScopeKey,
      result: null,
      error: null,
    }));
  const [rotateFeedback, setRotateFeedback] = useState<ScopedRotateFeedback>(
    () => ({
      scopeKey: pageScopeKey,
      statusMessage: null,
      error: null,
    }),
  );

  const isCurrentEndpointDeleting =
    endpointId !== undefined && deletingEndpointId === endpointId;
  const isCurrentEndpointAlreadyDeleted =
    endpointId !== undefined && alreadyDeletedEndpointId === endpointId;

  const detailQuery = useEndpointDetailQuery(activeOrganizationId, endpointId, {
    enabled:
      capabilities.canReadEndpoints &&
      !isCurrentEndpointDeleting &&
      !isCurrentEndpointAlreadyDeleted,
  });

  useEffect(() => {
    setStatusMessage(null);
    setIsDeleteDialogOpen(false);
    setIsRotateDialogOpen(false);
    setDisclosedSecretEndpointId(null);
    clearSecret();
    setTestPingFeedback({
      scopeKey: pageScopeKey,
      result: null,
      error: null,
    });
    setRotateFeedback({
      scopeKey: pageScopeKey,
      statusMessage: null,
      error: null,
    });
  }, [activeOrganizationId, clearSecret, endpointId, pageScopeKey, sessionEpoch]);

  useEffect(() => {
    testPingInFlightScopesRef.current.clear();
    rotateInFlightScopesRef.current.clear();
  }, [activeOrganizationId, sessionEpoch]);

  const patchMutation = usePatchEndpointMutation(activeOrganizationId, {
    onUpdated: (updated, targetEndpointId) => {
      if (targetEndpointId !== currentEndpointIdRef.current) {
        return;
      }
      setStatusMessage(
        `Saved changes to ${updated.endpoint.name} (status: ${updated.endpoint.status}).`,
      );
      setFormResetCounter((prev) => prev + 1);
    },
  });

  const deleteMutation = useDeleteEndpointMutation(activeOrganizationId, {
    onDeleted: (targetEndpointId) => {
      if (targetEndpointId !== currentEndpointIdRef.current) {
        setDeletingEndpointId((prev) =>
          prev === targetEndpointId ? null : prev,
        );
        return;
      }
      setIsDeleteDialogOpen(false);
      if (activeOrganizationId !== undefined) {
        void navigate(
          `/orgs/${encodeURIComponent(activeOrganizationId)}/endpoints`,
          {
            replace: true,
          },
        );
      }
    },
  });

  const testPingMutation = useTestEndpointMutation(activeOrganizationId, {
    onTested: (result, targetEndpointId) => {
      if (targetEndpointId !== currentEndpointIdRef.current) {
        return;
      }
      setTestPingFeedback({
        scopeKey: currentScopeKeyRef.current,
        result,
        error: null,
      });
    },
  });

  const rotateSecretMutation = useRotateEndpointSecretMutation(
    activeOrganizationId,
    {
      hasActiveDisclosure: () => hasActiveSecretRef.current,
      onSecretRotated: (plaintextSecret, targetEndpointId) => {
        if (targetEndpointId !== currentEndpointIdRef.current) {
          return;
        }
        if (!hasActiveSecretRef.current && revealSecret(plaintextSecret)) {
          hasActiveSecretRef.current = true;
          setDisclosedSecretEndpointId(targetEndpointId);
        }
      },
      onRotated: (result, targetEndpointId) => {
        if (targetEndpointId !== currentEndpointIdRef.current) {
          return;
        }
        setIsRotateDialogOpen(false);
        if (isStrongETag(result.etag)) {
          setFormResetCounter((prev) => prev + 1);
        }
        setRotateFeedback({
          scopeKey: currentScopeKeyRef.current,
          statusMessage:
            "Endpoint signing secret rotated. New deliveries immediately use the new secret.",
          error: null,
        });
      },
    },
  );

  const handleReloadLatest = useCallback(async () => {
    if (!patchMutation.isPending) {
      patchMutation.reset();
    }
    setStatusMessage(null);
    await detailQuery.refetch();
    setFormResetCounter((prev) => prev + 1);
  }, [detailQuery, patchMutation]);

  if (activeOrganizationId === undefined) {
    return null;
  }

  const listPath = `/orgs/${encodeURIComponent(activeOrganizationId)}/endpoints`;

  if (!capabilities.canReadEndpoints) {
    return (
      <section aria-label="Endpoint details">
        <p>
          <Link to={listPath}>← Back to endpoints</Link>
        </p>
        <div
          role="alert"
          data-testid="endpoint-detail-forbidden"
          style={{
            padding: "0.85rem 1rem",
            border: "1px solid #d32f2f",
            backgroundColor: "#fdecea",
            borderRadius: "4px",
          }}
        >
          You do not have permission to view endpoints in this organization.
        </div>
      </section>
    );
  }

  if (isCurrentEndpointAlreadyDeleted) {
    return (
      <section aria-label="Endpoint details">
        <p>
          <Link to={listPath}>← Back to endpoints</Link>
        </p>
        <div role="status" data-testid="endpoint-already-deleted">
          <h1>Endpoint already deleted</h1>
          <p>This webhook endpoint was already deleted.</p>
          <p>
            <Link to={listPath}>Return to endpoints</Link>
          </p>
        </div>
      </section>
    );
  }

  if (detailQuery.isError) {
    const isNotFound =
      isApiError(detailQuery.error) && detailQuery.error.status === 404;
    if (isNotFound) {
      return (
        <section aria-label="Endpoint details" data-testid="endpoint-not-found">
          <p>
            <Link to={listPath}>← Back to endpoints</Link>
          </p>
          <h1>Endpoint not found</h1>
          <p>
            This endpoint does not exist, has been deleted, or is not available
            in the active organization.
          </p>
          <p>
            <Link to={listPath}>Return to endpoints</Link>
          </p>
        </section>
      );
    }

    if (isApiError(detailQuery.error) && detailQuery.error.status === 403) {
      return (
        <section aria-label="Endpoint details">
          <p>
            <Link to={listPath}>← Back to endpoints</Link>
          </p>
          <div
            role="alert"
            data-testid="endpoint-detail-forbidden"
            style={{
              padding: "0.85rem 1rem",
              border: "1px solid #d32f2f",
              backgroundColor: "#fdecea",
              borderRadius: "4px",
            }}
          >
            <p style={{ margin: 0 }}>
              You do not have permission to view this endpoint.
            </p>
            <RequestIdBadge requestId={detailQuery.error.headers.requestId} />
          </div>
        </section>
      );
    }

    return (
      <section aria-label="Endpoint details">
        <p>
          <Link to={listPath}>← Back to endpoints</Link>
        </p>
        <ApiErrorAlert
          error={detailQuery.error}
          title="Unable to load endpoint"
          onRetry={() => void detailQuery.refetch()}
        />
      </section>
    );
  }

  if (!canQueryOrganization(activeOrganizationId) || detailQuery.isPending) {
    return (
      <section aria-label="Endpoint details">
        <p>
          <Link to={listPath}>← Back to endpoints</Link>
        </p>
        <p role="status" data-testid="endpoint-detail-loading">
          Loading endpoint…
        </p>
      </section>
    );
  }

  const detail = detailQuery.data;
  if (detail === undefined) {
    return null;
  }

  const { endpoint, etag } = detail;
  const hasValidETag = isStrongETag(etag);
  const headerEntries = Object.entries(endpoint.http_headers ?? {}).sort(
    ([a], [b]) => (a < b ? -1 : a > b ? 1 : 0),
  );

  const isPatchForCurrent =
    endpointId !== undefined && patchMutation.variables?.endpointId === endpointId;
  const isDeleteForCurrent =
    endpointId !== undefined &&
    deleteMutation.variables?.endpointId === endpointId;

  const currentPatchError = isPatchForCurrent ? patchMutation.error : undefined;
  const currentPatchPending = isPatchForCurrent && patchMutation.isPending;
  const currentDeleteError = isDeleteForCurrent
    ? deleteMutation.error
    : undefined;
  const currentDeletePending = isDeleteForCurrent && deleteMutation.isPending;

  const testPingKeyState = testPingMutation.getTestPingKeyState(endpoint.id);
  const currentTestPingPending =
    testPingKeyState === "pending" ||
    (testPingMutation.isPending &&
      testPingMutation.variables?.endpointId === endpoint.id &&
      testPingMutation.variables?.organizationId === activeOrganizationId);
  const currentRotatePending =
    rotateSecretMutation.isPending &&
    rotateSecretMutation.variables?.endpointId === endpoint.id &&
    rotateSecretMutation.variables?.organizationId === activeOrganizationId;

  const visibleRotatedSecret =
    rotatedSecret !== null && disclosedSecretEndpointId === endpoint.id
      ? rotatedSecret
      : null;

  const isCurrentTestPingScope = testPingFeedback.scopeKey === pageScopeKey;
  const visibleTestPingResult = isCurrentTestPingScope
    ? testPingFeedback.result
    : null;
  const visibleTestPingError = isCurrentTestPingScope
    ? testPingFeedback.error
    : null;

  const isCurrentRotateScope = rotateFeedback.scopeKey === pageScopeKey;
  const visibleRotateStatus = isCurrentRotateScope
    ? rotateFeedback.statusMessage
    : null;
  const visibleRotateError = isCurrentRotateScope ? rotateFeedback.error : null;

  const isBusy =
    currentPatchPending || currentDeletePending || currentRotatePending;

  const handleToggleStatus = (nextStatus: "active" | "paused") => {
    if (endpointId === undefined || !hasValidETag || isBusy) {
      return;
    }
    setStatusMessage(null);
    patchMutation.mutate({
      endpointId,
      patch: { status: nextStatus },
      ifMatch: etag,
    });
  };

  const handleSendTestPing = () => {
    if (
      !capabilities.canTestEndpoint ||
      endpoint.status !== "active" ||
      isTransitioning ||
      isBusy ||
      currentTestPingPending ||
      testPingInFlightScopesRef.current.has(pageScopeKey)
    ) {
      return;
    }
    const capturedScope = pageScopeKey;
    testPingInFlightScopesRef.current.add(capturedScope);
    setTestPingFeedback({
      scopeKey: capturedScope,
      result: null,
      error: null,
    });

    testPingMutation.mutate(
      {
        organizationId: activeOrganizationId,
        endpointId: endpoint.id,
        endpointStatus: endpoint.status,
      },
      {
        onError: (error, variables) => {
          if (
            variables.endpointId !== currentEndpointIdRef.current ||
            capturedScope !== currentScopeKeyRef.current
          ) {
            return;
          }
          setTestPingFeedback({
            scopeKey: capturedScope,
            result: null,
            error,
          });
        },
        onSettled: () => {
          testPingInFlightScopesRef.current.delete(capturedScope);
        },
      },
    );
  };

  const handleConfirmRotateSecret = () => {
    if (
      !capabilities.canRotateEndpointSecret ||
      !hasValidETag ||
      isTransitioning ||
      isBusy ||
      currentRotatePending ||
      hasActiveSecretRef.current ||
      rotateInFlightScopesRef.current.has(pageScopeKey)
    ) {
      return;
    }

    const capturedScope = pageScopeKey;
    rotateInFlightScopesRef.current.add(capturedScope);
    setRotateFeedback({
      scopeKey: capturedScope,
      statusMessage: null,
      error: null,
    });

    rotateSecretMutation.mutate(
      {
        organizationId: activeOrganizationId,
        endpointId: endpoint.id,
        ifMatch: etag,
      },
      {
        onError: (error, variables) => {
          if (
            variables.endpointId !== currentEndpointIdRef.current ||
            capturedScope !== currentScopeKeyRef.current
          ) {
            return;
          }
          setIsRotateDialogOpen(false);
          setRotateFeedback({
            scopeKey: capturedScope,
            statusMessage: null,
            error,
          });
          if (
            (isApiError(error) && error.status === 412) ||
            isAmbiguousSecretRotationError(error)
          ) {
            void detailQuery.refetch();
          }
        },
        onSettled: () => {
          rotateInFlightScopesRef.current.delete(capturedScope);
        },
      },
    );
  };

  const handleConfirmDelete = () => {
    if (endpointId === undefined || isBusy) {
      return;
    }
    const targetEndpointId = endpointId;
    setDeletingEndpointId(targetEndpointId);
    deleteMutation.mutate(
      { endpointId: targetEndpointId },
      {
        onError: (error, variables) => {
          setDeletingEndpointId((prev) =>
            prev === variables.endpointId ? null : prev,
          );
          if (isApiError(error) && error.status === 404) {
            queryClient.removeQueries({
              queryKey: orgKeys.endpointDetail(
                activeOrganizationId,
                variables.endpointId,
              ),
            });
            void queryClient.invalidateQueries({
              queryKey: [...orgKeys.endpoints(activeOrganizationId), "list"],
            });
            if (variables.endpointId === currentEndpointIdRef.current) {
              setIsDeleteDialogOpen(false);
              setAlreadyDeletedEndpointId(variables.endpointId);
            }
          }
        },
      },
    );
  };

  const showPreconditionReloadBanner =
    isPreconditionRecoveryError(currentPatchError);
  const canManualRefresh =
    capabilities.canReadEndpoints &&
    canQueryOrganization(activeOrganizationId) &&
    !isTransitioning &&
    !detailQuery.isFetching &&
    !isBusy;

  return (
    <section aria-label="Endpoint details">
      <p style={{ marginTop: 0 }}>
        <Link to={listPath}>← Back to endpoints</Link>
      </p>

      <div
        style={{
          display: "flex",
          justifyContent: "space-between",
          alignItems: "flex-start",
          flexWrap: "wrap",
          gap: "1rem",
          marginBottom: "1rem",
        }}
      >
        <div>
          <h1 style={{ margin: "0 0 0.25rem" }}>{endpoint.name}</h1>
          <span
            data-testid="endpoint-detail-status"
            style={{
              display: "inline-block",
              padding: "0.2rem 0.6rem",
              borderRadius: "999px",
              fontSize: "0.85rem",
              backgroundColor:
                endpoint.status === "active" ? "#e8f5e9" : "#fff3e0",
              color: endpoint.status === "active" ? "#1b5e20" : "#e65100",
            }}
          >
            {endpoint.status}
          </span>
        </div>

        <div style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
          <button
            type="button"
            disabled={!canManualRefresh}
            onClick={() => void detailQuery.refetch()}
          >
            {detailQuery.isFetching ? "Refreshing…" : "Refresh"}
          </button>

          {capabilities.canTestEndpoint ? (
            <button
              type="button"
              data-testid="send-test-ping-button"
              disabled={
                endpoint.status !== "active" ||
                isBusy ||
                currentTestPingPending ||
                isTransitioning
              }
              title={
                endpoint.status !== "active"
                  ? "Paused endpoints cannot receive test pings. Activate the endpoint first."
                  : undefined
              }
              onClick={handleSendTestPing}
            >
              {currentTestPingPending
                ? "Sending test ping…"
                : testPingKeyState === "uncertain"
                  ? "Retry test ping"
                  : "Send test ping"}
            </button>
          ) : null}

          {capabilities.canRotateEndpointSecret ? (
            <button
              type="button"
              data-testid="rotate-secret-button"
              disabled={
                !hasValidETag ||
                isBusy ||
                currentRotatePending ||
                visibleRotatedSecret !== null ||
                isTransitioning
              }
              onClick={() => {
                if (
                  !hasValidETag ||
                  isBusy ||
                  currentRotatePending ||
                  visibleRotatedSecret !== null
                ) {
                  return;
                }
                setRotateFeedback({
                  scopeKey: pageScopeKey,
                  statusMessage: null,
                  error: null,
                });
                setIsRotateDialogOpen(true);
              }}
            >
              Rotate secret
            </button>
          ) : null}

          {endpoint.status === "active" && capabilities.canPauseEndpoint ? (
            <button
              type="button"
              disabled={!hasValidETag || isBusy}
              onClick={() => handleToggleStatus("paused")}
            >
              Pause endpoint
            </button>
          ) : null}

          {endpoint.status === "paused" && capabilities.canActivateEndpoint ? (
            <button
              type="button"
              disabled={!hasValidETag || isBusy}
              onClick={() => handleToggleStatus("active")}
            >
              Activate endpoint
            </button>
          ) : null}

          {endpoint.status === "paused" &&
          !capabilities.canActivateEndpoint &&
          capabilities.canEditEndpointMetadata ? (
            <button
              type="button"
              disabled
              title="Cannot activate endpoints while the organization is suspended."
            >
              Activate endpoint
            </button>
          ) : null}

          {capabilities.canDeleteEndpoint ? (
            <button
              type="button"
              disabled={isBusy}
              onClick={() => {
                if (!deleteMutation.isPending) {
                  deleteMutation.reset();
                }
                setIsDeleteDialogOpen(true);
              }}
              style={{
                borderColor: "#c62828",
                color: "#c62828",
              }}
            >
              Delete endpoint
            </button>
          ) : null}
        </div>
      </div>

      {statusMessage !== null ? (
        <p
          role="status"
          data-testid="endpoint-save-status"
          style={{
            padding: "0.65rem 0.85rem",
            border: "1px solid #2e7d32",
            backgroundColor: "#f1f8e9",
            borderRadius: "4px",
          }}
        >
          {statusMessage}
        </p>
      ) : null}

      {!hasValidETag &&
      (capabilities.canEditEndpointMetadata ||
        capabilities.canRotateEndpointSecret) ? (
        <div
          role="alert"
          data-testid="endpoint-missing-etag"
          style={{
            padding: "0.75rem 1rem",
            border: "1px solid #c2410c",
            backgroundColor: "#fff7ed",
            borderRadius: "4px",
            marginBottom: "1rem",
          }}
        >
          <p style={{ margin: "0 0 0.5rem" }}>
            A valid concurrency validator (ETag) is unavailable for this
            endpoint. Reload the latest version before making changes.
          </p>
          <button
            type="button"
            disabled={detailQuery.isFetching}
            onClick={() => void handleReloadLatest()}
          >
            {detailQuery.isFetching ? "Reloading…" : "Reload latest version"}
          </button>
        </div>
      ) : null}

      {showPreconditionReloadBanner ? (
        <div style={{ marginBottom: "1rem" }}>
          <ApiErrorAlert
            error={currentPatchError}
            title="Concurrency validator required"
            onRetry={() => void handleReloadLatest()}
            retryLabel="Reload latest version"
            onDismiss={() => patchMutation.reset()}
          />
        </div>
      ) : null}

      {visibleTestPingResult !== null ? (
        <div
          role="status"
          data-testid="endpoint-test-ping-result"
          style={{
            padding: "0.75rem 1rem",
            border: "1px solid #2e7d32",
            backgroundColor: "#f1f8e9",
            borderRadius: "4px",
            marginBottom: "1rem",
          }}
        >
          <p style={{ margin: "0 0 0.35rem", fontWeight: 600 }}>
            {visibleTestPingResult.idempotentReplay
              ? "Replayed previously queued test ping (idempotent replay)."
              : "Test ping accepted and queued for asynchronous delivery."}
          </p>
          <p style={{ margin: "0 0 0.35rem", fontSize: "0.9rem" }}>
            Delivery ID:{" "}
            <code>{visibleTestPingResult.test.delivery_id}</code> · Event ID:{" "}
            <code>{visibleTestPingResult.test.event_id}</code> · Event type:{" "}
            <code>{visibleTestPingResult.test.event_type}</code>
          </p>
          <div style={{ display: "flex", gap: "0.75rem", alignItems: "center" }}>
            {capabilities.canReadDeliveries &&
            isCanonicalUuid(visibleTestPingResult.test.delivery_id) ? (
              <Link
                to={`/orgs/${encodeURIComponent(activeOrganizationId)}/deliveries/${encodeURIComponent(visibleTestPingResult.test.delivery_id)}`}
                data-testid="test-ping-delivery-link"
              >
                View test delivery
              </Link>
            ) : null}
            <button
              type="button"
              onClick={() =>
                setTestPingFeedback({
                  scopeKey: pageScopeKey,
                  result: null,
                  error: null,
                })
              }
            >
              Dismiss
            </button>
          </div>
        </div>
      ) : null}

      {visibleTestPingError !== null ? (
        <div
          data-testid="endpoint-test-ping-error"
          style={{ marginBottom: "1rem" }}
        >
          {isApiError(visibleTestPingError) &&
          visibleTestPingError.status === 409 &&
          visibleTestPingError.code === "endpoint_ineligible" ? (
            <div
              role="alert"
              data-testid="test-ping-ineligible-error"
              style={{
                padding: "0.75rem 1rem",
                border: "1px solid #d97706",
                backgroundColor: "#fffbeb",
                borderRadius: "4px",
              }}
            >
              <strong>Endpoint is ineligible for test pings</strong>
              <p style={{ margin: "0.25rem 0 0.5rem" }}>
                Paused endpoints cannot receive test pings. Activate this
                endpoint first and try again.
              </p>
              <RequestIdBadge
                requestId={visibleTestPingError.headers.requestId}
              />
              <button
                type="button"
                onClick={() =>
                  setTestPingFeedback({
                    scopeKey: pageScopeKey,
                    result: null,
                    error: null,
                  })
                }
              >
                Dismiss
              </button>
            </div>
          ) : isApiError(visibleTestPingError) &&
            visibleTestPingError.status === 409 &&
            visibleTestPingError.code === "idempotency_key_conflict" ? (
            <div
              role="alert"
              data-testid="test-ping-conflict-error"
              style={{
                padding: "0.75rem 1rem",
                border: "1px solid #d32f2f",
                backgroundColor: "#fdecea",
                borderRadius: "4px",
              }}
            >
              <strong>Idempotency key conflict</strong>
              <p style={{ margin: "0.25rem 0 0.5rem" }}>
                {visibleTestPingError.detail ||
                  "The test ping idempotency key conflicted with another request. Try sending a fresh test ping."}
              </p>
              <RequestIdBadge
                requestId={visibleTestPingError.headers.requestId}
              />
              <button
                type="button"
                onClick={() =>
                  setTestPingFeedback({
                    scopeKey: pageScopeKey,
                    result: null,
                    error: null,
                  })
                }
              >
                Dismiss
              </button>
            </div>
          ) : (
            <>
              <ApiErrorAlert
                error={visibleTestPingError}
                title="Unable to send test ping"
                onDismiss={() =>
                  setTestPingFeedback({
                    scopeKey: pageScopeKey,
                    result: null,
                    error: null,
                  })
                }
              />
              {isUncertainTestPingOutcome(visibleTestPingError) ? (
                <p
                  role="status"
                  data-testid="test-ping-uncertain-note"
                  style={{
                    margin: "0.35rem 0 0",
                    fontSize: "0.9rem",
                    color: "#92400e",
                  }}
                >
                  The server outcome was uncertain. Click{" "}
                  <strong>Retry test ping</strong> to safely reuse the same
                  Idempotency-Key without creating a duplicate delivery.
                </p>
              ) : null}
            </>
          )}
        </div>
      ) : null}

      {visibleRotateStatus !== null && visibleRotatedSecret === null ? (
        <p
          role="status"
          data-testid="rotate-secret-status"
          style={{
            padding: "0.65rem 0.85rem",
            border: "1px solid #2e7d32",
            backgroundColor: "#f1f8e9",
            borderRadius: "4px",
            marginBottom: "1rem",
          }}
        >
          {visibleRotateStatus}
        </p>
      ) : null}

      {visibleRotateError !== null ? (
        <div
          data-testid="rotate-secret-error-container"
          style={{ marginBottom: "1rem" }}
        >
          {isApiError(visibleRotateError) &&
          visibleRotateError.status === 412 ? (
            <div
              role="alert"
              data-testid="rotate-secret-conflict-error"
              style={{
                padding: "0.85rem 1rem",
                border: "1px solid #d97706",
                backgroundColor: "#fffbeb",
                borderRadius: "4px",
              }}
            >
              <strong>Endpoint changed before secret rotation</strong>
              <p style={{ margin: "0.25rem 0 0.5rem" }}>
                This endpoint was modified by another request. The latest
                endpoint version and ETag are being reloaded. Review the updated
                endpoint and explicitly start rotation again if still needed.
              </p>
              <RequestIdBadge
                requestId={visibleRotateError.headers.requestId}
              />
              <button
                type="button"
                onClick={() =>
                  setRotateFeedback({
                    scopeKey: pageScopeKey,
                    statusMessage: null,
                    error: null,
                  })
                }
              >
                Dismiss
              </button>
            </div>
          ) : isPreconditionRecoveryError(visibleRotateError) ? (
            <div data-testid="rotate-secret-precondition-error">
              <ApiErrorAlert
                error={visibleRotateError}
                title="Missing or invalid concurrency precondition for secret rotation"
                onRetry={() => void handleReloadLatest()}
                retryLabel="Reload latest version"
                onDismiss={() =>
                  setRotateFeedback({
                    scopeKey: pageScopeKey,
                    statusMessage: null,
                    error: null,
                  })
                }
              />
            </div>
          ) : isSecretProviderUnavailableError(visibleRotateError) ? (
            <div
              role="alert"
              data-testid="rotate-secret-provider-unavailable"
              style={{
                padding: "0.85rem 1rem",
                border: "1px solid #d32f2f",
                backgroundColor: "#fdecea",
                borderRadius: "4px",
              }}
            >
              <strong>Secret rotation failed before commit</strong>
              <p style={{ margin: "0.25rem 0 0.5rem" }}>
                The secret provider is temporarily unavailable. Your existing
                signing secret was not changed. Wait briefly and try again.
              </p>
              <RequestIdBadge
                requestId={visibleRotateError.headers.requestId}
              />
              <button
                type="button"
                onClick={() =>
                  setRotateFeedback({
                    scopeKey: pageScopeKey,
                    statusMessage: null,
                    error: null,
                  })
                }
              >
                Dismiss
              </button>
            </div>
          ) : isAmbiguousSecretRotationError(visibleRotateError) ? (
            <div
              role="alert"
              data-testid="rotate-secret-ambiguous-error"
              style={{
                padding: "0.85rem 1rem",
                border: "2px solid #b71c1c",
                backgroundColor: "#fdecea",
                borderRadius: "4px",
              }}
            >
              <strong>Secret rotation outcome is unknown</strong>
              <p style={{ margin: "0.25rem 0 0.5rem" }}>
                The connection failed or timed out before a plaintext secret
                response was received. The server may have committed a new
                signing secret, so your previous plaintext secret may no longer
                be valid for new deliveries. Rotation was not retried
                automatically; the endpoint is being refreshed so you can
                inspect its current state before deciding whether to rotate
                again.
              </p>
              {isApiError(visibleRotateError) ? (
                <RequestIdBadge
                  requestId={visibleRotateError.headers.requestId}
                />
              ) : null}
              <div style={{ display: "flex", gap: "0.5rem", marginTop: "0.5rem" }}>
                <button
                  type="button"
                  disabled={detailQuery.isFetching}
                  onClick={() => void handleReloadLatest()}
                >
                  {detailQuery.isFetching
                    ? "Refreshing…"
                    : "Reload endpoint"}
                </button>
                <button
                  type="button"
                  onClick={() =>
                    setRotateFeedback({
                      scopeKey: pageScopeKey,
                      statusMessage: null,
                      error: null,
                    })
                  }
                >
                  Dismiss
                </button>
              </div>
            </div>
          ) : (
            <div data-testid="rotate-secret-error">
              <ApiErrorAlert
                error={visibleRotateError}
                title="Unable to rotate signing secret"
                onDismiss={() =>
                  setRotateFeedback({
                    scopeKey: pageScopeKey,
                    statusMessage: null,
                    error: null,
                  })
                }
              />
            </div>
          )}
        </div>
      ) : null}

      <OneTimeSecretDisclosure
        secret={visibleRotatedSecret}
        onDismiss={() => {
          clearSecret();
          setDisclosedSecretEndpointId(null);
        }}
        title="New endpoint signing secret"
        label="Rotated webhook signing secret"
        warningMessage="This new signing secret is displayed only once and cannot be retrieved again. New deliveries immediately use this secret; already-created deliveries retain their previous snapshotted secret."
      />

      <dl
        data-testid="endpoint-canonical-details"
        style={{
          display: "grid",
          gridTemplateColumns: "minmax(9rem, 12rem) 1fr",
          gap: "0.5rem 1rem",
          padding: "1rem",
          border: "1px solid #e5e5e5",
          borderRadius: "6px",
          marginBottom: "1.5rem",
        }}
      >
        <dt style={{ fontWeight: 600 }}>ID</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>{endpoint.id}</dd>

        <dt style={{ fontWeight: 600 }}>Name</dt>
        <dd style={{ margin: 0 }}>{endpoint.name}</dd>

        <dt style={{ fontWeight: 600 }}>Description</dt>
        <dd style={{ margin: 0 }}>{endpoint.description ?? "—"}</dd>

        <dt style={{ fontWeight: 600 }}>URL</dt>
        <dd
          style={{
            margin: 0,
            fontFamily: "monospace",
            wordBreak: "break-all",
          }}
        >
          {endpoint.url}
        </dd>

        <dt style={{ fontWeight: 600 }}>Status</dt>
        <dd style={{ margin: 0 }}>{endpoint.status}</dd>

        <dt style={{ fontWeight: 600 }}>Signing scheme</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          {endpoint.signing_scheme}
        </dd>

        <dt style={{ fontWeight: 600 }}>Custom HTTP headers</dt>
        <dd style={{ margin: 0 }}>
          {headerEntries.length === 0 ? (
            <span>None</span>
          ) : (
            <ul
              data-testid="endpoint-headers-list"
              style={{ margin: 0, paddingLeft: "1.1rem", fontFamily: "monospace" }}
            >
              {headerEntries.map(([headerName, headerValue]) => (
                <li key={headerName}>
                  {headerName}: {headerValue}
                </li>
              ))}
            </ul>
          )}
        </dd>
      </dl>

      {isCanonicalUuid(endpoint.id) &&
      (capabilities.canReadDeliveries || capabilities.canReadEvents) ? (
        <nav
          aria-label="Related endpoint activity"
          data-testid="endpoint-related-links"
          style={{
            display: "flex",
            flexWrap: "wrap",
            gap: "1rem",
            marginBottom: "1.5rem",
          }}
        >
          {capabilities.canReadDeliveries ? (
            <Link
              to={`/orgs/${encodeURIComponent(activeOrganizationId)}/deliveries?endpoint_id=${encodeURIComponent(endpoint.id)}`}
              data-testid="endpoint-view-deliveries-link"
            >
              View deliveries for this endpoint
            </Link>
          ) : null}
          {capabilities.canReadEvents ? (
            <Link
              to={`/orgs/${encodeURIComponent(activeOrganizationId)}/events?endpoint_id=${encodeURIComponent(endpoint.id)}`}
              data-testid="endpoint-view-events-link"
            >
              View events for this endpoint
            </Link>
          ) : null}
        </nav>
      ) : null}

      <EndpointSubscriptionsSection
        organizationId={activeOrganizationId}
        endpointId={endpoint.id}
        capabilities={capabilities}
        activeStatus={activeStatus}
        enabled={
          capabilities.canReadEndpoints &&
          detailQuery.isSuccess &&
          !isCurrentEndpointDeleting &&
          !isCurrentEndpointAlreadyDeleted
        }
      />

      {capabilities.canEditEndpointMetadata ? (
        <div
          style={{
            border: "1px solid #d0d7de",
            borderRadius: "6px",
            padding: "1rem",
          }}
        >
          <h2 style={{ marginTop: 0 }}>Edit endpoint</h2>
          <EndpointForm
            key={`${endpoint.id}:${formResetCounter}`}
            mode="edit"
            initialEndpoint={endpoint}
            initialETag={etag}
            canEditMetadata={capabilities.canEditEndpointMetadata}
            canEditDeliveryConfig={capabilities.canEditEndpointDeliveryConfig}
            isSubmitting={currentPatchPending}
            error={showPreconditionReloadBanner ? undefined : currentPatchError}
            onReloadConflict={() => void handleReloadLatest()}
            isReloadingConflict={detailQuery.isFetching}
            onDismissError={() => {
              if (!currentPatchPending) {
                patchMutation.reset();
              }
            }}
            onSubmit={(patch, workingIfMatch) => {
              if (endpointId === undefined) {
                return;
              }
              setStatusMessage(null);
              patchMutation.mutate({
                endpointId,
                patch,
                ifMatch: workingIfMatch,
              });
            }}
          />
        </div>
      ) : (
        <p data-testid="endpoint-readonly-notice" style={{ color: "#555" }}>
          This endpoint is read-only for your current role and organization
          status.
        </p>
      )}

      <RotateSecretDialog
        open={isRotateDialogOpen}
        endpointName={endpoint.name}
        isRotating={currentRotatePending}
        onCancel={() => {
          if (!currentRotatePending) {
            setIsRotateDialogOpen(false);
          }
        }}
        onConfirm={handleConfirmRotateSecret}
      />

      <DeleteEndpointDialog
        open={isDeleteDialogOpen}
        endpointName={endpoint.name}
        isDeleting={currentDeletePending}
        error={currentDeleteError}
        onCancel={() => {
          if (!currentDeletePending) {
            deleteMutation.reset();
            setIsDeleteDialogOpen(false);
          }
        }}
        onConfirm={handleConfirmDelete}
      />
    </section>
  );
}
