import { useEffect, useMemo, useState, type ChangeEvent } from "react";
import { Link, NavLink, Outlet, useNavigate } from "react-router";

import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import { isApiError } from "../../lib/api/index.ts";
import {
  getOrganizationCapabilities,
  type OrganizationCapabilities,
} from "../../lib/auth/capabilities.ts";

interface DashboardNavItem {
  readonly segment: string;
  readonly label: string;
  readonly end?: boolean;
  readonly isVisible: (capabilities: OrganizationCapabilities) => boolean;
}

interface ScopedSwitchError {
  readonly scopeKey: string;
  readonly message: string;
  readonly requestId: string | undefined;
}

const DASHBOARD_NAV_ITEMS: readonly DashboardNavItem[] = [
  {
    segment: "",
    label: "Overview",
    end: true,
    isVisible: () => true,
  },
  {
    segment: "endpoints",
    label: "Endpoints",
    isVisible: (caps) => caps.canReadEndpoints,
  },
  {
    segment: "api-keys",
    label: "API Keys",
    isVisible: (caps) => caps.canReadApiKeys,
  },
  {
    segment: "events",
    label: "Events",
    isVisible: (caps) => caps.canReadEvents,
  },
  {
    segment: "deliveries",
    label: "Deliveries",
    isVisible: (caps) => caps.canReadDeliveries,
  },
];

export function AppShell() {
  const {
    session,
    sessionEpoch,
    getSessionEpoch,
    getActiveOrganizationId,
    logout,
    isLoggingOut,
    globalNotice,
    clearGlobalNotice,
  } = useAuth();
  const {
    organizations,
    activeOrganization,
    activeOrganizationId,
    activeRole,
    activeStatus,
    isSwitching,
    isTransitioning,
    switchOrganization,
  } = useOrganization();
  const navigate = useNavigate();

  const switchErrorScopeKey = `${activeOrganizationId ?? ""}:${sessionEpoch}`;
  const [scopedSwitchError, setScopedSwitchError] =
    useState<ScopedSwitchError | null>(null);
  const [loggingOut, setLoggingOut] = useState(false);
  const isLogoutInProgress = loggingOut || isLoggingOut;

  // Synchronously suppress any switch error belonging to a prior organization
  // or sessionEpoch, and normalize stored state in an effect so returning to a
  // prior scope can never resurrect an obsolete error banner.
  const visibleSwitchError =
    scopedSwitchError !== null &&
    scopedSwitchError.scopeKey === switchErrorScopeKey
      ? scopedSwitchError
      : null;

  useEffect(() => {
    setScopedSwitchError((prev) =>
      prev !== null && prev.scopeKey === switchErrorScopeKey ? prev : null,
    );
  }, [switchErrorScopeKey]);

  const capabilities = useMemo(
    () => getOrganizationCapabilities(activeRole, activeStatus),
    [activeRole, activeStatus],
  );
  const visibleNavItems = useMemo(
    () => DASHBOARD_NAV_ITEMS.filter((item) => item.isVisible(capabilities)),
    [capabilities],
  );

  const encodedActiveOrgId =
    activeOrganizationId !== undefined
      ? encodeURIComponent(activeOrganizationId)
      : undefined;

  const handleOrgChange = async (event: ChangeEvent<HTMLSelectElement>) => {
    const targetOrgId = event.target.value;
    if (
      targetOrgId === "" ||
      targetOrgId === activeOrganizationId ||
      isSwitching ||
      isLogoutInProgress
    ) {
      return;
    }
    const capturedOrgId = activeOrganizationId;
    setScopedSwitchError(null);

    try {
      const switched = await switchOrganization(targetOrgId);
      setScopedSwitchError(null);
      void navigate(
        `/orgs/${encodeURIComponent(switched.active_organization_id)}`,
      );
    } catch (error: unknown) {
      // Drop stale errors if another tab already switched organizations or
      // signed out while this switch request was in flight. Use the current
      // post-attempt sessionEpoch because switchOrganization rotates the epoch
      // before sending the request.
      const currentOrgId = getActiveOrganizationId();
      if (currentOrgId === undefined || currentOrgId !== capturedOrgId) {
        return;
      }
      const postErrorScopeKey = `${currentOrgId}:${getSessionEpoch()}`;
      if (isApiError(error)) {
        setScopedSwitchError({
          scopeKey: postErrorScopeKey,
          message:
            error.status === 404
              ? "You no longer have access to the selected organization."
              : error.detail || "Unable to switch organization.",
          requestId: error.headers.requestId,
        });
      } else {
        setScopedSwitchError({
          scopeKey: postErrorScopeKey,
          message: "Unable to switch organization. Please try again.",
          requestId: undefined,
        });
      }
    }
  };

  const handleLogout = async () => {
    if (isLogoutInProgress) {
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
    <div style={{ fontFamily: "system-ui, sans-serif", minHeight: "100vh" }}>
      <a
        href="#main-content"
        className="skip-to-content"
        onClick={(event) => {
          const target = document.getElementById("main-content");
          if (target !== null) {
            event.preventDefault();
            target.focus();
          }
        }}
      >
        Skip to main content
      </a>
      <header
        style={{
          display: "flex",
          justifyContent: "space-between",
          alignItems: "center",
          padding: "1rem 1.5rem",
          borderBottom: "1px solid #ddd",
          gap: "1rem",
          flexWrap: "wrap",
        }}
      >
        <div style={{ display: "flex", alignItems: "center", gap: "1rem" }}>
          {encodedActiveOrgId !== undefined ? (
            <Link
              to={`/orgs/${encodedActiveOrgId}`}
              aria-disabled={isTransitioning || isLogoutInProgress || undefined}
              tabIndex={isTransitioning || isLogoutInProgress ? -1 : undefined}
              onClick={(event) => {
                if (isTransitioning || isLogoutInProgress) {
                  event.preventDefault();
                }
              }}
              style={{
                fontWeight: 700,
                textDecoration: "none",
                color: "inherit",
                pointerEvents:
                  isTransitioning || isLogoutInProgress ? "none" : "auto",
                opacity: isTransitioning || isLogoutInProgress ? 0.6 : 1,
              }}
            >
              HookFlow
            </Link>
          ) : (
            <strong>HookFlow</strong>
          )}
          <label htmlFor="active-org-switcher">
            Organization:
            <select
              id="active-org-switcher"
              aria-label="Active organization"
              value={activeOrganizationId ?? ""}
              disabled={
                isSwitching || isLogoutInProgress || organizations.length === 0
              }
              onChange={(e) => void handleOrgChange(e)}
              style={{ marginLeft: "0.5rem" }}
            >
              {organizations.map((org) => (
                <option key={org.organization_id} value={org.organization_id}>
                  {org.organization_name} ({org.role}
                  {org.organization_status !== "active"
                    ? ` - ${org.organization_status}`
                    : ""}
                  )
                </option>
              ))}
            </select>
          </label>
          {activeRole !== undefined ? (
            <span data-testid="active-role-badge">Role: {activeRole}</span>
          ) : null}
        </div>

        <div style={{ display: "flex", alignItems: "center", gap: "1rem" }}>
          {session !== undefined ? (
            <span data-testid="current-user-identity">
              {session.user.name} ({session.user.email})
            </span>
          ) : null}
          <Link to="/select-org">All organizations</Link>
          <button
            type="button"
            disabled={isLogoutInProgress || isSwitching}
            onClick={() => void handleLogout()}
          >
            {isLogoutInProgress ? "Signing out…" : "Sign out"}
          </button>
        </div>
      </header>

      {encodedActiveOrgId !== undefined && visibleNavItems.length > 0 ? (
        <nav
          aria-label="Dashboard navigation"
          style={{
            display: "flex",
            alignItems: "center",
            gap: "1rem",
            padding: "0.65rem 1.5rem",
            borderBottom: "1px solid #e5e5e5",
            backgroundColor: "#fafafa",
            flexWrap: "wrap",
          }}
        >
          {visibleNavItems.map((item) => (
            <NavLink
              key={item.segment === "" ? "overview" : item.segment}
              to={
                item.segment === ""
                  ? `/orgs/${encodedActiveOrgId}`
                  : `/orgs/${encodedActiveOrgId}/${item.segment}`
              }
              end={item.end === true}
              aria-disabled={isTransitioning || isLogoutInProgress || undefined}
              tabIndex={isTransitioning || isLogoutInProgress ? -1 : undefined}
              onClick={(event) => {
                if (isTransitioning || isLogoutInProgress) {
                  event.preventDefault();
                }
              }}
              style={({ isActive }) => ({
                textDecoration: "none",
                color: isActive ? "#0b57d0" : "#222",
                fontWeight: isActive ? 700 : 400,
                borderBottom: isActive
                  ? "2px solid #0b57d0"
                  : "2px solid transparent",
                paddingBottom: "0.2rem",
                pointerEvents:
                  isTransitioning || isLogoutInProgress ? "none" : "auto",
                opacity: isTransitioning || isLogoutInProgress ? 0.6 : 1,
              })}
            >
              {item.label}
            </NavLink>
          ))}
        </nav>
      ) : null}

      {activeStatus !== undefined && activeStatus !== "active" ? (
        <div
          role="status"
          data-testid="org-status-banner"
          style={{
            padding: "0.75rem 1.5rem",
            backgroundColor: "#fff8e1",
            borderBottom: "1px solid #e0c36c",
          }}
        >
          Organization <strong>{activeOrganization?.organization_name}</strong> is{" "}
          <strong>{activeStatus}</strong>.{" "}
          {activeStatus === "archived"
            ? "Write operations are disabled."
            : "Some write operations are restricted."}
        </div>
      ) : null}

      {globalNotice !== undefined ? (
        <div
          role="alert"
          data-testid="global-auth-notice"
          style={{
            padding: "0.75rem 1.5rem",
            backgroundColor: "#fdecea",
            borderBottom: "1px solid #e57373",
            display: "flex",
            justifyContent: "space-between",
            alignItems: "center",
            gap: "1rem",
          }}
        >
          <div>
            <span>{globalNotice.message}</span>
            {globalNotice.requestId !== undefined ? (
              <span style={{ marginLeft: "0.75rem", fontSize: "0.85rem" }}>
                (Request ID: {globalNotice.requestId})
              </span>
            ) : null}
            {globalNotice.kind === "no_active_organization" ? (
              <span style={{ marginLeft: "0.75rem" }}>
                <Link to="/select-org">Select organization</Link>
              </span>
            ) : null}
          </div>
          <button type="button" onClick={clearGlobalNotice}>
            Dismiss
          </button>
        </div>
      ) : null}

      {visibleSwitchError !== null ? (
        <div
          role="alert"
          data-testid="org-switch-error"
          style={{
            padding: "0.75rem 1.5rem",
            backgroundColor: "#fdecea",
            borderBottom: "1px solid #e57373",
            display: "flex",
            justifyContent: "space-between",
            alignItems: "center",
            gap: "1rem",
          }}
        >
          <div>
            <span>{visibleSwitchError.message}</span>
            {visibleSwitchError.requestId !== undefined ? (
              <span style={{ marginLeft: "0.75rem", fontSize: "0.85rem" }}>
                (Request ID: {visibleSwitchError.requestId})
              </span>
            ) : null}
          </div>
          <button
            type="button"
            aria-label="Dismiss organization switch error"
            onClick={() => setScopedSwitchError(null)}
          >
            Dismiss
          </button>
        </div>
      ) : null}

      <main id="main-content" tabIndex={-1} style={{ padding: "1.5rem" }}>
        {isTransitioning ? (
          <p role="status" aria-live="polite">
            Updating organization context…
          </p>
        ) : (
          <Outlet />
        )}
      </main>
    </div>
  );
}
