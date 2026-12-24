import {
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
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
import {
  DEFAULT_API_KEY_STATUS_FILTER,
  getApiKeyLifecycleState,
  isApiKeyRevocable,
  type ApiKey,
  type ApiKeyLifecycleState,
  type ApiKeyStatusFilter,
} from "../../lib/api/apiKeys.ts";
import { isApiError } from "../../lib/api/index.ts";
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import { useOrgKeysetPagination } from "../../lib/pagination/useKeysetPagination.ts";
import { CreateApiKeyForm } from "./CreateApiKeyForm.tsx";
import { RevokeApiKeyDialog } from "./RevokeApiKeyDialog.tsx";
import {
  DEFAULT_API_KEYS_PAGE_SIZE,
  useApiKeysListQuery,
  useCreateApiKeyMutation,
  useRevokeApiKeyMutation,
} from "./useApiKeys.ts";

interface LastCreatedApiKeySummary {
  readonly id: string;
  readonly name: string;
  readonly keyPrefix: string;
  readonly organizationId: string;
  readonly sessionEpoch: number;
}

interface RevokeTarget {
  readonly id: string;
  readonly name: string;
  readonly keyPrefix: string;
}

function lifecycleBadgeStyle(state: ApiKeyLifecycleState) {
  switch (state) {
    case "active":
      return {
        backgroundColor: "#e8f5e9",
        color: "#1b5e20",
      };
    case "expired":
      return {
        backgroundColor: "#fff8e1",
        color: "#7a4f01",
      };
    case "revoked":
      return {
        backgroundColor: "#ffebee",
        color: "#b71c1c",
      };
  }
}

export function ApiKeysListPage() {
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

  const [statusFilter, setStatusFilter] = useState<ApiKeyStatusFilter>(
    DEFAULT_API_KEY_STATUS_FILTER,
  );
  const [isCreateOpen, setIsCreateOpen] = useState(false);
  const [lastCreated, setLastCreated] =
    useState<LastCreatedApiKeySummary | null>(null);
  const [revokeTarget, setRevokeTarget] = useState<RevokeTarget | null>(null);
  const [revokeNotice, setRevokeNotice] = useState<string | null>(null);

  const pagination = useOrgKeysetPagination({
    status: statusFilter,
    pageSize: DEFAULT_API_KEYS_PAGE_SIZE,
  });

  const listQuery = useApiKeysListQuery(
    activeOrganizationId,
    {
      status: statusFilter,
      cursor: pagination.cursor,
      pageSize: DEFAULT_API_KEYS_PAGE_SIZE,
    },
    { enabled: capabilities.canReadApiKeys },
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

  // Reset transient page state when organization or session epoch changes.
  useEffect(() => {
    setStatusFilter(DEFAULT_API_KEY_STATUS_FILTER);
    setIsCreateOpen(false);
    setLastCreated(null);
    setRevokeTarget(null);
    setRevokeNotice(null);
  }, [activeOrganizationId, sessionEpoch]);

  const createMutation = useCreateApiKeyMutation(activeOrganizationId, {
    hasActiveDisclosure: () => hasActiveSecretRef.current,
    onSecretCreated: (rawApiKey) => {
      if (!hasActiveSecretRef.current && revealSecret(rawApiKey)) {
        hasActiveSecretRef.current = true;
      }
    },
    onCreated: (created: ApiKey) => {
      if (activeOrganizationId !== undefined) {
        setLastCreated({
          id: created.id,
          name: created.name,
          keyPrefix: created.key_prefix,
          organizationId: activeOrganizationId,
          sessionEpoch,
        });
      }
      setIsCreateOpen(false);
      setRevokeNotice(null);
      pagination.goToFirstPage();
    },
  });

  const revokeMutation = useRevokeApiKeyMutation(activeOrganizationId, {
    onRevoked: (revoked) => {
      setRevokeTarget(null);
      setRevokeNotice(
        `API key "${revoked.name}" (${revoked.key_prefix}…) has been revoked.`,
      );
    },
  });

  if (activeOrganizationId === undefined) {
    return null;
  }

  const apiKeys = listQuery.data?.api_keys ?? [];
  const nextCursor = listQuery.data?.next_cursor;
  const hasNextPage = nextCursor !== undefined && nextCursor !== "";
  const referenceNow = Date.now();
  const encodedOrgId = encodeURIComponent(activeOrganizationId);
  const canManualRefresh =
    capabilities.canReadApiKeys &&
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
    <section aria-label="Organization API keys">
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
        <h1 style={{ margin: 0 }}>API Keys</h1>

        <div style={{ display: "flex", alignItems: "center", gap: "0.5rem" }}>
          {capabilities.canReadApiKeys ? (
            <button
              type="button"
              disabled={!canManualRefresh}
              onClick={() => void listQuery.refetch()}
            >
              {listQuery.isFetching ? "Refreshing…" : "Refresh"}
            </button>
          ) : null}

          {capabilities.canCreateApiKey ? (
            <button
              type="button"
              disabled={
                secret !== null || createMutation.isPending || isTransitioning
              }
              aria-expanded={isCreateOpen}
              onClick={() => {
                if (
                  createMutation.isPending ||
                  secret !== null ||
                  isTransitioning
                ) {
                  return;
                }
                createMutation.reset();
                setLastCreated(null);
                setRevokeNotice(null);
                setIsCreateOpen((prev) => !prev);
              }}
            >
              {isCreateOpen ? "Close create form" : "New API key"}
            </button>
          ) : null}
        </div>
      </div>

      <OneTimeSecretDisclosure
        secret={secret}
        onDismiss={clearSecret}
        title="API key created"
        label="Bearer API key"
        warningMessage="This API key is displayed only once and cannot be retrieved again after you dismiss this notice. Store it securely and send it as Authorization: Bearer <token>."
      />

      {!capabilities.canReadApiKeys ? (
        <div
          role="alert"
          data-testid="api-keys-forbidden-notice"
          style={{
            padding: "0.85rem 1rem",
            border: "1px solid #d32f2f",
            backgroundColor: "#fdecea",
            borderRadius: "4px",
          }}
        >
          You do not have permission to view API keys in this organization.
        </div>
      ) : (
        <>
          {capabilities.isSuspendedOrganization ? (
            <div
              role="status"
              data-testid="api-keys-suspended-notice"
              style={{
                padding: "0.65rem 0.9rem",
                border: "1px solid #ed6c02",
                backgroundColor: "#fff8e1",
                borderRadius: "4px",
                marginBottom: "1rem",
              }}
            >
              This organization is <strong>suspended</strong>. Creating new API
              keys is disabled
              {capabilities.canRevokeApiKey
                ? ", while revoking existing keys remains available."
                : "."}
            </div>
          ) : capabilities.isReadOnlyOrganization ? (
            <div
              role="status"
              data-testid="api-keys-archived-notice"
              style={{
                padding: "0.65rem 0.9rem",
                border: "1px solid #9e9e9e",
                backgroundColor: "#f5f5f5",
                borderRadius: "4px",
                marginBottom: "1rem",
              }}
            >
              This organization is <strong>archived</strong> and read-only. API
              keys cannot be created or revoked.
            </div>
          ) : null}

          {visibleCreatedSummary !== null ? (
            <div
              role="status"
              data-testid="api-key-created-banner"
              style={{
                padding: "0.75rem 1rem",
                border: "1px solid #2e7d32",
                backgroundColor: "#f1f8e9",
                borderRadius: "4px",
                marginBottom: "1rem",
              }}
            >
              API key <strong>{visibleCreatedSummary.name}</strong> (
              <code>{visibleCreatedSummary.keyPrefix}…</code>) was created.{" "}
              <Link
                to={`/orgs/${encodedOrgId}/api-keys/${encodeURIComponent(visibleCreatedSummary.id)}`}
              >
                View API key details
              </Link>
            </div>
          ) : null}

      {revokeNotice !== null ? (
        <div
          role="status"
          data-testid="api-key-revoked-banner"
          style={{
            padding: "0.75rem 1rem",
            border: "1px solid #1565c0",
            backgroundColor: "#e3f2fd",
            borderRadius: "4px",
            marginBottom: "1rem",
          }}
        >
          {revokeNotice}
        </div>
      ) : null}

      {isCreateOpen && capabilities.canCreateApiKey ? (
        <div
          data-testid="create-api-key-panel"
          style={{
            border: "1px solid #d0d7de",
            borderRadius: "6px",
            padding: "1rem",
            marginBottom: "1.25rem",
            backgroundColor: "#fafafa",
          }}
        >
          <h2 style={{ marginTop: 0 }}>Create API key</h2>
          <CreateApiKeyForm
            isSubmitting={createMutation.isPending}
            error={createMutation.error}
            onSubmit={(payload) => {
              if (
                createMutation.isPending ||
                secret !== null ||
                isTransitioning
              ) {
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

      <div
        style={{
          display: "flex",
          flexWrap: "wrap",
          alignItems: "center",
          justifyContent: "space-between",
          gap: "0.75rem",
          marginBottom: "0.75rem",
        }}
      >
        <div style={{ display: "flex", alignItems: "center", gap: "0.5rem" }}>
          <label htmlFor="api-keys-status-filter" style={{ fontWeight: 600 }}>
            Status filter:
          </label>
          <select
            id="api-keys-status-filter"
            aria-label="Status filter"
            value={statusFilter}
            disabled={isTransitioning}
            onChange={(e) => {
              setRevokeNotice(null);
              setStatusFilter(e.target.value as ApiKeyStatusFilter);
            }}
            style={{ padding: "0.35rem 0.5rem" }}
          >
            <option value="all">All</option>
            <option value="active">Active</option>
            <option value="revoked">Revoked</option>
          </select>
        </div>
        <p
          data-testid="api-keys-expiry-hint"
          style={{ margin: 0, fontSize: "0.875rem", color: "#555" }}
        >
          Expired keys that have not been revoked appear under{" "}
          <strong>All</strong> (not Active or Revoked) and can still be revoked.
        </p>
      </div>

      {!canQueryOrganization(activeOrganizationId) || listQuery.isPending ? (
        <p role="status" data-testid="api-keys-loading">
          Loading API keys…
        </p>
      ) : listQuery.isError ? (
        isApiError(listQuery.error) && listQuery.error.status === 403 ? (
          <div
            role="alert"
            data-testid="api-keys-forbidden-notice"
            style={{
              padding: "0.85rem 1rem",
              border: "1px solid #d32f2f",
              backgroundColor: "#fdecea",
              borderRadius: "4px",
            }}
          >
            <p style={{ margin: 0 }}>
              You do not have permission to view API keys in this organization.
            </p>
            <RequestIdBadge requestId={listQuery.error.headers.requestId} />
          </div>
        ) : (
          <ApiErrorAlert
            error={listQuery.error}
            title="Unable to load API keys"
            onRetry={() => void listQuery.refetch()}
          />
        )
      ) : apiKeys.length === 0 ? (
        <div
          data-testid="api-keys-empty"
          style={{
            padding: "1.5rem",
            border: "1px solid #e5e5e5",
            borderRadius: "6px",
            color: "#555",
          }}
        >
          <p style={{ margin: 0 }}>
            {statusFilter === "all"
              ? "No API keys found in this organization."
              : `No ${statusFilter} API keys found in this organization.`}
          </p>
        </div>
      ) : (
        <>
          <div style={{ overflowX: "auto" }}>
            <table
              data-testid="api-keys-table"
              style={{
                width: "100%",
                borderCollapse: "collapse",
                textAlign: "left",
              }}
            >
              <thead>
                <tr style={{ borderBottom: "2px solid #e5e5e5" }}>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Name</th>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Prefix</th>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Status</th>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Scopes</th>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Created</th>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Expires</th>
                  <th style={{ padding: "0.6rem 0.75rem" }}>Last used</th>
                  {capabilities.canRevokeApiKey ? (
                    <th style={{ padding: "0.6rem 0.75rem" }}>Actions</th>
                  ) : null}
                </tr>
              </thead>
              <tbody>
                {apiKeys.map((apiKey) => {
                  const lifecycleState = getApiKeyLifecycleState(
                    apiKey,
                    referenceNow,
                  );
                  const revocable = isApiKeyRevocable(apiKey);
                  const badgeColors = lifecycleBadgeStyle(lifecycleState);

                  return (
                    <tr
                      key={apiKey.id}
                      style={{ borderBottom: "1px solid #eee" }}
                    >
                      <td
                        style={{ padding: "0.65rem 0.75rem", fontWeight: 600 }}
                      >
                        <Link
                          to={`/orgs/${encodedOrgId}/api-keys/${encodeURIComponent(apiKey.id)}`}
                        >
                          {apiKey.name}
                        </Link>
                      </td>
                      <td
                        style={{
                          padding: "0.65rem 0.75rem",
                          fontFamily: "monospace",
                        }}
                      >
                        <code>{apiKey.key_prefix}…</code>
                      </td>
                      <td style={{ padding: "0.65rem 0.75rem" }}>
                        <span
                          data-testid={`api-key-status-${apiKey.id}`}
                          style={{
                            display: "inline-block",
                            padding: "0.15rem 0.5rem",
                            borderRadius: "999px",
                            fontSize: "0.85rem",
                            ...badgeColors,
                          }}
                        >
                          {lifecycleState}
                        </span>
                      </td>
                      <td
                        style={{
                          padding: "0.65rem 0.75rem",
                          fontSize: "0.85rem",
                        }}
                      >
                        {apiKey.scopes.length > 0
                          ? apiKey.scopes.join(", ")
                          : "—"}
                      </td>
                      <td
                        style={{
                          padding: "0.65rem 0.75rem",
                          fontSize: "0.85rem",
                          whiteSpace: "nowrap",
                        }}
                      >
                        <time dateTime={apiKey.created_at}>
                          {apiKey.created_at}
                        </time>
                      </td>
                      <td
                        style={{
                          padding: "0.65rem 0.75rem",
                          fontSize: "0.85rem",
                          whiteSpace: "nowrap",
                        }}
                      >
                        {apiKey.expires_at !== null ? (
                          <time dateTime={apiKey.expires_at}>
                            {apiKey.expires_at}
                          </time>
                        ) : (
                          "Never"
                        )}
                      </td>
                      <td
                        style={{
                          padding: "0.65rem 0.75rem",
                          fontSize: "0.85rem",
                          whiteSpace: "nowrap",
                        }}
                      >
                        {apiKey.last_used_at !== null ? (
                          <time dateTime={apiKey.last_used_at}>
                            {apiKey.last_used_at}
                          </time>
                        ) : (
                          "Never"
                        )}
                      </td>
                      {capabilities.canRevokeApiKey ? (
                        <td style={{ padding: "0.65rem 0.75rem" }}>
                          {revocable ? (
                            <button
                              type="button"
                              aria-label={`Revoke ${apiKey.name}`}
                              disabled={
                                revokeMutation.isPending || isTransitioning
                              }
                              onClick={() => {
                                if (!revokeMutation.isPending) {
                                  revokeMutation.reset();
                                  setRevokeNotice(null);
                                  setRevokeTarget({
                                    id: apiKey.id,
                                    name: apiKey.name,
                                    keyPrefix: apiKey.key_prefix,
                                  });
                                }
                              }}
                            >
                              Revoke
                            </button>
                          ) : (
                            <span
                              style={{ color: "#777", fontSize: "0.85rem" }}
                            >
                              Revoked
                            </span>
                          )}
                        </td>
                      ) : null}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>

          <nav
            aria-label="API keys pagination"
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
            {listQuery.isFetching ? (
              <span style={{ fontSize: "0.875rem", color: "#555" }}>
                Updating…
              </span>
            ) : null}
          </nav>
        </>
      )}
        </>
      )}

      <RevokeApiKeyDialog
        open={revokeTarget !== null}
        apiKeyName={revokeTarget?.name ?? ""}
        keyPrefix={revokeTarget?.keyPrefix ?? ""}
        isRevoking={revokeMutation.isPending}
        error={revokeMutation.error}
        onCancel={() => {
          if (!revokeMutation.isPending) {
            revokeMutation.reset();
            setRevokeTarget(null);
          }
        }}
        onConfirm={() => {
          if (revokeTarget !== null && !revokeMutation.isPending) {
            revokeMutation.mutate({ apiKeyId: revokeTarget.id });
          }
        }}
      />
    </section>
  );
}
