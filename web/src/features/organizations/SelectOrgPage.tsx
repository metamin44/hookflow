import { useState } from "react";
import { useNavigate } from "react-router";

import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import { isApiError } from "../../lib/api/index.ts";

export function SelectOrgPage() {
  const { session, logout, globalNotice, clearGlobalNotice } = useAuth();
  const { organizations, activeOrganizationId, isSwitching, switchOrganization } =
    useOrganization();
  const navigate = useNavigate();

  const [errorMessage, setErrorMessage] = useState<string | undefined>(
    undefined,
  );
  const [requestId, setRequestId] = useState<string | undefined>(undefined);
  const [loggingOut, setLoggingOut] = useState(false);

  const handleSelect = async (organizationId: string) => {
    if (isSwitching) {
      return;
    }
    setErrorMessage(undefined);
    setRequestId(undefined);
    clearGlobalNotice();

    if (organizationId === activeOrganizationId) {
      void navigate(`/orgs/${organizationId}`);
      return;
    }

    try {
      const switched = await switchOrganization(organizationId);
      void navigate(`/orgs/${switched.active_organization_id}`);
    } catch (error: unknown) {
      if (isApiError(error)) {
        setErrorMessage(
          error.status === 404
            ? "You no longer have access to that organization."
            : error.detail || "Unable to switch organization.",
        );
        setRequestId(error.headers.requestId);
      } else {
        setErrorMessage("Unable to switch organization. Please try again.");
      }
    }
  };

  const handleLogout = async () => {
    if (loggingOut) {
      return;
    }
    setLoggingOut(true);
    try {
      await logout();
      void navigate("/login", { replace: true });
    } finally {
      setLoggingOut(false);
    }
  };

  return (
    <main
      style={{
        fontFamily: "system-ui, sans-serif",
        padding: "2rem",
        maxWidth: "40rem",
        margin: "0 auto",
      }}
    >
      <header
        style={{
          display: "flex",
          justifyContent: "space-between",
          alignItems: "center",
          marginBottom: "1.5rem",
        }}
      >
        <div>
          <h1 style={{ margin: 0 }}>HookFlow</h1>
          {session !== undefined ? (
            <p style={{ margin: "0.25rem 0 0" }}>
              Signed in as {session.user.name} ({session.user.email})
            </p>
          ) : null}
        </div>
        <button
          type="button"
          onClick={() => void handleLogout()}
          disabled={loggingOut || isSwitching}
        >
          {loggingOut ? "Signing out…" : "Sign out"}
        </button>
      </header>

      <h2>Select an organization</h2>

      {globalNotice !== undefined ? (
        <div
          role="alert"
          style={{ marginBottom: "1rem", padding: "0.75rem", border: "1px solid #c90" }}
        >
          <p style={{ margin: 0 }}>{globalNotice.message}</p>
          {globalNotice.requestId !== undefined ? (
            <p style={{ margin: "0.25rem 0 0", fontSize: "0.85rem" }}>
              Request ID: {globalNotice.requestId}
            </p>
          ) : null}
        </div>
      ) : null}

      {errorMessage !== undefined ? (
        <div
          role="alert"
          style={{ marginBottom: "1rem", padding: "0.75rem", border: "1px solid #c00" }}
        >
          <p style={{ margin: 0 }}>{errorMessage}</p>
          {requestId !== undefined ? (
            <p style={{ margin: "0.25rem 0 0", fontSize: "0.85rem" }}>
              Request ID: {requestId}
            </p>
          ) : null}
        </div>
      ) : null}

      {organizations.length === 0 ? (
        <section
          aria-label="No organizations"
          style={{ padding: "1rem", border: "1px solid #ccc" }}
        >
          <p style={{ margin: 0 }}>
            You do not currently belong to any organization. Contact an
            organization owner for an invitation.
          </p>
        </section>
      ) : (
        <ul style={{ listStyle: "none", padding: 0, display: "grid", gap: "0.75rem" }}>
          {organizations.map((org) => {
            const isCurrent = org.organization_id === activeOrganizationId;
            return (
              <li
                key={org.organization_id}
                style={{
                  padding: "0.75rem 1rem",
                  border: "1px solid #ccc",
                  display: "flex",
                  justifyContent: "space-between",
                  alignItems: "center",
                }}
              >
                <div>
                  <strong>{org.organization_name}</strong>
                  <div style={{ fontSize: "0.9rem" }}>
                    Role: <span>{org.role}</span> · Status:{" "}
                    <span>{org.organization_status}</span>
                    {isCurrent ? " · Active session" : ""}
                  </div>
                </div>
                <button
                  type="button"
                  disabled={isSwitching}
                  onClick={() => void handleSelect(org.organization_id)}
                >
                  {isSwitching
                    ? "Switching…"
                    : isCurrent
                      ? "Open"
                      : "Select"}
                </button>
              </li>
            );
          })}
        </ul>
      )}
    </main>
  );
}
