import {
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, useParams } from "react-router";

import {
  ApiErrorAlert,
  RequestIdBadge,
} from "../../components/errors/ApiErrorPrimitives.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import {
  getApiKeyLifecycleState,
  isApiKeyRevocable,
  type ApiKeyLifecycleState,
} from "../../lib/api/apiKeys.ts";
import { isApiError } from "../../lib/api/index.ts";
import { getOrganizationCapabilities } from "../../lib/auth/capabilities.ts";
import { RevokeApiKeyDialog } from "./RevokeApiKeyDialog.tsx";
import {
  useApiKeyDetailQuery,
  useRevokeApiKeyMutation,
} from "./useApiKeys.ts";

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

export function ApiKeyDetailPage() {
  const { apiKeyId } = useParams<{ apiKeyId: string }>();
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

  const currentApiKeyIdRef = useRef(apiKeyId);
  useLayoutEffect(() => {
    currentApiKeyIdRef.current = apiKeyId;
  }, [apiKeyId]);

  const [isRevokeDialogOpen, setIsRevokeDialogOpen] = useState(false);
  const [statusMessage, setStatusMessage] = useState<string | null>(null);

  const detailQuery = useApiKeyDetailQuery(activeOrganizationId, apiKeyId, {
    enabled: capabilities.canReadApiKeys,
  });

  useEffect(() => {
    setIsRevokeDialogOpen(false);
    setStatusMessage(null);
  }, [activeOrganizationId, apiKeyId, sessionEpoch]);

  const revokeMutation = useRevokeApiKeyMutation(activeOrganizationId, {
    onRevoked: (revoked, targetApiKeyId) => {
      if (targetApiKeyId !== currentApiKeyIdRef.current) {
        return;
      }
      setIsRevokeDialogOpen(false);
      setStatusMessage(
        `API key "${revoked.name}" (${revoked.key_prefix}…) has been revoked.`,
      );
    },
  });

  if (activeOrganizationId === undefined) {
    return null;
  }

  const listPath = `/orgs/${encodeURIComponent(activeOrganizationId)}/api-keys`;

  if (!capabilities.canReadApiKeys) {
    return (
      <section aria-label="API key details">
        <p>
          <Link to={listPath}>← Back to API keys</Link>
        </p>
        <div
          role="alert"
          data-testid="api-key-detail-forbidden"
          style={{
            padding: "0.85rem 1rem",
            border: "1px solid #d32f2f",
            backgroundColor: "#fdecea",
            borderRadius: "4px",
          }}
        >
          You do not have permission to view API keys in this organization.
        </div>
      </section>
    );
  }

  if (!canQueryOrganization(activeOrganizationId) || detailQuery.isPending) {
    return (
      <section aria-label="API key details">
        <p>
          <Link to={listPath}>← Back to API keys</Link>
        </p>
        <p role="status" data-testid="api-key-detail-loading">
          Loading API key…
        </p>
      </section>
    );
  }

  if (detailQuery.isError) {
    const isNotFound =
      isApiError(detailQuery.error) && detailQuery.error.status === 404;
    if (isNotFound) {
      return (
        <section aria-label="API key details" data-testid="api-key-not-found">
          <p>
            <Link to={listPath}>← Back to API keys</Link>
          </p>
          <h1>API key not found</h1>
          <p>
            This API key does not exist or is not available in the active
            organization.
          </p>
          <p>
            <Link to={listPath}>Return to API keys</Link>
          </p>
        </section>
      );
    }

    if (isApiError(detailQuery.error) && detailQuery.error.status === 403) {
      return (
        <section aria-label="API key details">
          <p>
            <Link to={listPath}>← Back to API keys</Link>
          </p>
          <div
            role="alert"
            data-testid="api-key-detail-forbidden"
            style={{
              padding: "0.85rem 1rem",
              border: "1px solid #d32f2f",
              backgroundColor: "#fdecea",
              borderRadius: "4px",
            }}
          >
            <p style={{ margin: 0 }}>
              You do not have permission to view this API key.
            </p>
            <RequestIdBadge requestId={detailQuery.error.headers.requestId} />
          </div>
        </section>
      );
    }

    return (
      <section aria-label="API key details">
        <p>
          <Link to={listPath}>← Back to API keys</Link>
        </p>
        <ApiErrorAlert
          error={detailQuery.error}
          title="Unable to load API key"
          onRetry={() => void detailQuery.refetch()}
        />
      </section>
    );
  }

  const apiKey = detailQuery.data;
  const lifecycleState = getApiKeyLifecycleState(apiKey, Date.now());
  const revocable = isApiKeyRevocable(apiKey);
  const badgeColors = lifecycleBadgeStyle(lifecycleState);
  const canManualRefresh =
    capabilities.canReadApiKeys &&
    canQueryOrganization(activeOrganizationId) &&
    !isTransitioning &&
    !detailQuery.isFetching &&
    !revokeMutation.isPending;

  return (
    <section aria-label="API key details">
      <p>
        <Link to={listPath}>← Back to API keys</Link>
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
          <h1 style={{ margin: 0 }}>{apiKey.name}</h1>
          <span
            data-testid="api-key-detail-status"
            style={{
              display: "inline-block",
              padding: "0.2rem 0.6rem",
              borderRadius: "999px",
              fontSize: "0.875rem",
              ...badgeColors,
            }}
          >
            {lifecycleState}
          </span>
        </div>

        <div style={{ display: "flex", alignItems: "center", gap: "0.5rem" }}>
          <button
            type="button"
            disabled={!canManualRefresh}
            onClick={() => void detailQuery.refetch()}
          >
            {detailQuery.isFetching ? "Refreshing…" : "Refresh"}
          </button>

          {capabilities.canRevokeApiKey && revocable ? (
            <button
              type="button"
              disabled={revokeMutation.isPending || isTransitioning}
              onClick={() => {
                if (!revokeMutation.isPending) {
                  revokeMutation.reset();
                  setStatusMessage(null);
                  setIsRevokeDialogOpen(true);
                }
              }}
              style={{
                backgroundColor: "#c62828",
                color: "#fff",
                border: "1px solid #b71c1c",
                padding: "0.45rem 0.9rem",
                borderRadius: "4px",
                cursor: revokeMutation.isPending ? "not-allowed" : "pointer",
              }}
            >
              Revoke API key
            </button>
          ) : null}
        </div>
      </div>

      {statusMessage !== null ? (
        <div
          role="status"
          data-testid="api-key-detail-status-message"
          style={{
            padding: "0.75rem 1rem",
            border: "1px solid #1565c0",
            backgroundColor: "#e3f2fd",
            borderRadius: "4px",
            marginBottom: "1rem",
          }}
        >
          {statusMessage}
        </div>
      ) : null}

      <p
        style={{
          margin: "0 0 1rem",
          fontSize: "0.9rem",
          color: "#555",
        }}
      >
        API key metadata is read-only after creation. The raw Bearer token is
        only disclosed once when the key is created and cannot be retrieved
        again.
      </p>

      <dl
        data-testid="api-key-canonical-details"
        style={{
          display: "grid",
          gridTemplateColumns: "minmax(10rem, 14rem) 1fr",
          gap: "0.6rem 1rem",
          border: "1px solid #e5e5e5",
          borderRadius: "6px",
          padding: "1rem",
          backgroundColor: "#fafafa",
        }}
      >
        <dt style={{ fontWeight: 600 }}>ID</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>{apiKey.id}</dd>

        <dt style={{ fontWeight: 600 }}>Key prefix</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          <code>{apiKey.key_prefix}…</code>
        </dd>

        <dt style={{ fontWeight: 600 }}>Lifecycle status</dt>
        <dd style={{ margin: 0 }}>{lifecycleState}</dd>

        <dt style={{ fontWeight: 600 }}>Hash algorithm</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          {apiKey.hash_algorithm}
        </dd>

        <dt style={{ fontWeight: 600 }}>Scopes</dt>
        <dd style={{ margin: 0 }}>
          {apiKey.scopes.length > 0 ? (
            <ul style={{ margin: 0, paddingLeft: "1.25rem" }}>
              {apiKey.scopes.map((scope) => (
                <li key={scope}>
                  <code>{scope}</code>
                </li>
              ))}
            </ul>
          ) : (
            "—"
          )}
        </dd>

        <dt style={{ fontWeight: 600 }}>Created at</dt>
        <dd style={{ margin: 0 }}>
          <time dateTime={apiKey.created_at}>{apiKey.created_at}</time>
        </dd>

        <dt style={{ fontWeight: 600 }}>Expires at</dt>
        <dd style={{ margin: 0 }}>
          {apiKey.expires_at !== null ? (
            <time dateTime={apiKey.expires_at}>{apiKey.expires_at}</time>
          ) : (
            "Never"
          )}
        </dd>

        <dt style={{ fontWeight: 600 }}>Last used at</dt>
        <dd style={{ margin: 0 }}>
          {apiKey.last_used_at !== null ? (
            <time dateTime={apiKey.last_used_at}>{apiKey.last_used_at}</time>
          ) : (
            "Never"
          )}
          <span
            style={{
              display: "block",
              fontSize: "0.8rem",
              color: "#666",
            }}
          >
            Best-effort timestamp (throttled on the server; not a request
            counter).
          </span>
        </dd>

        <dt style={{ fontWeight: 600 }}>Revoked at</dt>
        <dd style={{ margin: 0 }}>
          {apiKey.revoked_at !== null ? (
            <time dateTime={apiKey.revoked_at}>{apiKey.revoked_at}</time>
          ) : (
            "Not revoked"
          )}
        </dd>

        <dt style={{ fontWeight: 600 }}>Created by user ID</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          {apiKey.created_by_user_id ?? "Not recorded (CLI / service)"}
        </dd>

        <dt style={{ fontWeight: 600 }}>Revoked by user ID</dt>
        <dd style={{ margin: 0, fontFamily: "monospace" }}>
          {apiKey.revoked_by_user_id ?? "—"}
        </dd>
      </dl>

      <RevokeApiKeyDialog
        open={isRevokeDialogOpen}
        apiKeyName={apiKey.name}
        keyPrefix={apiKey.key_prefix}
        isRevoking={revokeMutation.isPending}
        error={revokeMutation.error}
        onCancel={() => {
          if (!revokeMutation.isPending) {
            revokeMutation.reset();
            setIsRevokeDialogOpen(false);
          }
        }}
        onConfirm={() => {
          if (!revokeMutation.isPending) {
            revokeMutation.mutate({ apiKeyId: apiKey.id });
          }
        }}
      />
    </section>
  );
}
