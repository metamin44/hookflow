import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router";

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
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import { useOrgKeysetPagination } from "../../lib/pagination/useKeysetPagination.ts";
import { EndpointForm } from "./EndpointForm.tsx";
import {
  DEFAULT_ENDPOINTS_PAGE_SIZE,
  useCreateEndpointMutation,
  useEndpointsListQuery,
} from "./useEndpoints.ts";

interface LastCreatedSummary {
  readonly id: string;
  readonly name: string;
  readonly organizationId: string;
  readonly sessionEpoch: number;
}

export function EndpointsListPage() {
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

  const pagination = useOrgKeysetPagination({
    pageSize: DEFAULT_ENDPOINTS_PAGE_SIZE,
  });

  const listQuery = useEndpointsListQuery(
    activeOrganizationId,
    {
      cursor: pagination.cursor,
      pageSize: DEFAULT_ENDPOINTS_PAGE_SIZE,
    },
    { enabled: capabilities.canReadEndpoints },
  );

  const { secret, revealSecret, clearSecret } = useTransientSecret();
  const hasActiveSecretRef = useRef(secret !== null);
  useLayoutEffect(() => {
    hasActiveSecretRef.current = secret !== null;
  }, [
    secret,
    activeOrganizationId,
    sessionEpoch,
    isTransitioning,
    isLoggingOut,
    status,
  ]);

  const [isCreateOpen, setIsCreateOpen] = useState(false);
  const [lastCreated, setLastCreated] = useState<LastCreatedSummary | null>(
    null,
  );

  // Close transient create UI and clear previous creation banner whenever
  // organization or session epoch changes.
  useEffect(() => {
    setIsCreateOpen(false);
    setLastCreated(null);
  }, [activeOrganizationId, sessionEpoch]);

  const createMutation = useCreateEndpointMutation(activeOrganizationId, {
    hasActiveDisclosure: () => hasActiveSecretRef.current,
    onSecretCreated: (plaintextSecret) => {
      if (!hasActiveSecretRef.current && revealSecret(plaintextSecret)) {
        hasActiveSecretRef.current = true;
      }
    },
    onCreated: (created) => {
      if (activeOrganizationId !== undefined) {
        setLastCreated({
          id: created.endpoint.id,
          name: created.endpoint.name,
          organizationId: activeOrganizationId,
          sessionEpoch,
        });
      }
      setIsCreateOpen(false);
      pagination.goToFirstPage();
    },
  });

  if (activeOrganizationId === undefined) {
    return null;
  }

  const endpoints = listQuery.data?.endpoints ?? [];
  const nextCursor = listQuery.data?.next_cursor;
  const hasNextPage = nextCursor !== undefined && nextCursor !== "";
  const encodedOrgId = encodeURIComponent(activeOrganizationId);
  const canManualRefresh =
    capabilities.canReadEndpoints &&
    canQueryOrganization(activeOrganizationId) &&
    !isTransitioning &&
    !listQuery.isFetching;

  const visibleCreatedSummary =
    lastCreated !== null &&
    secret === null &&
    lastCreated.organizationId === activeOrganizationId &&
    lastCreated.sessionEpoch === sessionEpoch
      ? lastCreated
      : null;

  return (
    <section aria-label="Webhook endpoints">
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
        <h1 style={{ margin: 0 }}>Endpoints</h1>

        <div style={{ display: "flex", alignItems: "center", gap: "0.5rem" }}>
          {capabilities.canReadEndpoints ? (
            <button
              type="button"
              disabled={!canManualRefresh}
              onClick={() => void listQuery.refetch()}
            >
              {listQuery.isFetching ? "Refreshing…" : "Refresh"}
            </button>
          ) : null}

          {capabilities.canCreateEndpoint ? (
            <button
              type="button"
              disabled={secret !== null || createMutation.isPending}
              aria-expanded={isCreateOpen}
              onClick={() => {
                if (createMutation.isPending || secret !== null) {
                  return;
                }
                createMutation.reset();
                setLastCreated(null);
                setIsCreateOpen((prev) => !prev);
              }}
            >
              {isCreateOpen ? "Close create form" : "New endpoint"}
            </button>
          ) : null}
        </div>
      </div>

      <OneTimeSecretDisclosure
        secret={secret}
        onDismiss={clearSecret}
        title="Endpoint signing secret created"
        label="Webhook signing secret"
      />

      {!capabilities.canReadEndpoints ? (
        <div
          role="alert"
          data-testid="endpoints-forbidden-notice"
          style={{
            padding: "0.85rem 1rem",
            border: "1px solid #d32f2f",
            backgroundColor: "#fdecea",
            borderRadius: "4px",
          }}
        >
          You do not have permission to view endpoints in this organization.
        </div>
      ) : (
        <>
          {visibleCreatedSummary !== null ? (
            <div
              role="status"
              data-testid="endpoint-created-banner"
              style={{
                padding: "0.75rem 1rem",
                border: "1px solid #2e7d32",
                backgroundColor: "#f1f8e9",
                borderRadius: "4px",
                marginBottom: "1rem",
              }}
            >
              Endpoint <strong>{visibleCreatedSummary.name}</strong> was
              created.{" "}
              <Link
                to={`/orgs/${encodedOrgId}/endpoints/${encodeURIComponent(visibleCreatedSummary.id)}`}
              >
                View endpoint details
              </Link>
            </div>
          ) : null}

          {isCreateOpen && capabilities.canCreateEndpoint ? (
            <div
              data-testid="create-endpoint-panel"
              style={{
                border: "1px solid #d0d7de",
                borderRadius: "6px",
                padding: "1rem",
                marginBottom: "1.25rem",
                backgroundColor: "#fafafa",
              }}
            >
              <h2 style={{ marginTop: 0 }}>Create webhook endpoint</h2>
              <EndpointForm
                mode="create"
                isSubmitting={createMutation.isPending}
                error={createMutation.error}
                onSubmit={(payload) => {
                  if (createMutation.isPending || secret !== null) {
                    return;
                  }
                  createMutation.mutate(payload);
                }}
                onCancel={() => {
                  if (createMutation.isPending) {
                    return;
                  }
                  createMutation.reset();
                  setIsCreateOpen(false);
                }}
                onDismissError={() => {
                  if (!createMutation.isPending) {
                    createMutation.reset();
                  }
                }}
              />
            </div>
          ) : null}

          {!canQueryOrganization(activeOrganizationId) ||
          listQuery.isPending ? (
            <p role="status" data-testid="endpoints-loading">
              Loading endpoints…
            </p>
          ) : listQuery.isError ? (
            isApiError(listQuery.error) && listQuery.error.status === 403 ? (
              <div
                role="alert"
                data-testid="endpoints-forbidden-notice"
                style={{
                  padding: "0.85rem 1rem",
                  border: "1px solid #d32f2f",
                  backgroundColor: "#fdecea",
                  borderRadius: "4px",
                }}
              >
                <p style={{ margin: 0 }}>
                  You do not have permission to view endpoints in this
                  organization.
                </p>
                <RequestIdBadge requestId={listQuery.error.headers.requestId} />
              </div>
            ) : (
              <ApiErrorAlert
                error={listQuery.error}
                title="Unable to load endpoints"
                onRetry={() => void listQuery.refetch()}
              />
            )
          ) : endpoints.length === 0 ? (
        <div
          data-testid="endpoints-empty"
          style={{
            padding: "1.5rem",
            border: "1px solid #e5e5e5",
            borderRadius: "6px",
            color: "#555",
          }}
        >
          <p style={{ margin: 0 }}>
            No webhook endpoints found in this organization.
          </p>
        </div>
      ) : (
        <>
          <div style={{ overflowX: "auto" }}>
            <table
              data-testid="endpoints-table"
              style={{
                width: "100%",
                borderCollapse: "collapse",
                textAlign: "left",
              }}
            >
              <thead>
                <tr style={{ borderBottom: "2px solid #e5e5e5" }}>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Name</th>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Status</th>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Destination URL</th>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Description</th>
                </tr>
              </thead>
              <tbody>
                {endpoints.map((endpoint) => (
                  <tr
                    key={endpoint.id}
                    style={{ borderBottom: "1px solid #eee" }}
                  >
                    <td style={{ padding: "0.65rem 0.75rem", fontWeight: 600 }}>
                      <Link
                        to={`/orgs/${encodedOrgId}/endpoints/${encodeURIComponent(endpoint.id)}`}
                      >
                        {endpoint.name}
                      </Link>
                    </td>
                    <td style={{ padding: "0.65rem 0.75rem" }}>
                      <span
                        data-testid={`endpoint-status-${endpoint.id}`}
                        style={{
                          display: "inline-block",
                          padding: "0.15rem 0.5rem",
                          borderRadius: "999px",
                          fontSize: "0.85rem",
                          backgroundColor:
                            endpoint.status === "active"
                              ? "#e8f5e9"
                              : "#fff3e0",
                          color:
                            endpoint.status === "active"
                              ? "#1b5e20"
                              : "#e65100",
                        }}
                      >
                        {endpoint.status}
                      </span>
                    </td>
                    <td
                      style={{
                        padding: "0.65rem 0.75rem",
                        fontFamily: "monospace",
                        wordBreak: "break-all",
                      }}
                    >
                      {endpoint.url}
                    </td>
                    <td style={{ padding: "0.65rem 0.75rem", color: "#444" }}>
                      {endpoint.description ?? "—"}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>

          <nav
            aria-label="Endpoints pagination"
            style={{
              display: "flex",
              gap: "0.5rem",
              alignItems: "center",
              marginTop: "1rem",
            }}
          >
            <button
              type="button"
              disabled={pagination.isFirstPage || listQuery.isFetching}
              onClick={() => pagination.goToFirstPage()}
            >
              First
            </button>
            <button
              type="button"
              disabled={!pagination.canGoPrevious || listQuery.isFetching}
              onClick={() => pagination.goToPreviousPage()}
            >
              Previous
            </button>
            <button
              type="button"
              disabled={!hasNextPage || listQuery.isFetching}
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
