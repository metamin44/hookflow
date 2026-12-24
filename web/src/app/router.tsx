import { useState } from "react";
import {
  Link,
  Navigate,
  Outlet,
  Route,
  Routes,
  useLocation,
  useNavigate,
  useParams,
} from "react-router";

import { AppShell } from "../components/layout/AppShell.tsx";
import {
  BootstrapErrorScreen,
  BootstrapLoadingScreen,
} from "../components/layout/BootstrapState.tsx";
import { useAuth } from "../context/AuthContext.tsx";
import { useOrganization } from "../context/OrganizationContext.tsx";
import { ApiKeyDetailPage } from "../features/api-keys/ApiKeyDetailPage.tsx";
import { ApiKeysListPage } from "../features/api-keys/ApiKeysListPage.tsx";
import { LoginPage } from "../features/auth/LoginPage.tsx";
import { DeliveriesListPage } from "../features/deliveries/DeliveriesListPage.tsx";
import { DeliveryDetailPage } from "../features/deliveries/DeliveryDetailPage.tsx";
import { EndpointDetailPage } from "../features/endpoints/EndpointDetailPage.tsx";
import { EndpointsListPage } from "../features/endpoints/EndpointsListPage.tsx";
import { EventDetailPage } from "../features/events/EventDetailPage.tsx";
import { EventsListPage } from "../features/events/EventsListPage.tsx";
import { OrgNotFoundPage } from "../features/organizations/OrgNotFoundPage.tsx";
import { OrgShellHomePage } from "../features/organizations/OrgShellHomePage.tsx";
import { SelectOrgPage } from "../features/organizations/SelectOrgPage.tsx";
import { isApiError } from "../lib/api/index.ts";
import { buildLoginRedirectPath, sanitizeReturnTo } from "../lib/auth/returnTo.ts";

export function PublicOnlyRoute() {
  const { status, session, bootstrapError, retryBootstrap } = useAuth();
  const location = useLocation();

  if (status === "loading") {
    return <BootstrapLoadingScreen />;
  }
  if (status === "error") {
    return (
      <BootstrapErrorScreen
        error={bootstrapError}
        onRetry={() => void retryBootstrap()}
      />
    );
  }
  if (status === "authenticated" && session !== undefined) {
    const params = new URLSearchParams(location.search);
    const returnTo = sanitizeReturnTo(params.get("returnTo"));
    if (returnTo !== undefined) {
      return <Navigate to={returnTo} replace />;
    }
    if (session.active_organization_id !== undefined) {
      return (
        <Navigate
          to={`/orgs/${encodeURIComponent(session.active_organization_id)}`}
          replace
        />
      );
    }
    return <Navigate to="/select-org" replace />;
  }

  return <Outlet />;
}

export function RequireAuthRoute() {
  const { status, bootstrapError, retryBootstrap } = useAuth();
  const location = useLocation();

  if (status === "loading") {
    return <BootstrapLoadingScreen />;
  }
  if (status === "error") {
    return (
      <BootstrapErrorScreen
        error={bootstrapError}
        onRetry={() => void retryBootstrap()}
      />
    );
  }
  if (status === "unauthenticated") {
    const target = buildLoginRedirectPath(location.pathname, location.search);
    return <Navigate to={target} replace />;
  }

  return <Outlet />;
}

/**
 * Enforces explicit organization alignment between URL :orgId and backend
 * active_organization_id. Never silently switches organizations (OD-16F2-03).
 */
export function RequireOrgRoute() {
  const { orgId } = useParams<{ orgId: string }>();
  const {
    organizations,
    activeOrganization,
    activeOrganizationId,
    isSwitching,
    switchOrganization,
  } = useOrganization();
  const navigate = useNavigate();

  const [switchError, setSwitchError] = useState<string | undefined>(undefined);

  if (orgId === undefined || orgId === "") {
    return <Navigate to="/select-org" replace />;
  }

  const targetMembership = organizations.find(
    (org) => org.organization_id === orgId,
  );

  if (targetMembership === undefined) {
    return (
      <main
        role="alert"
        style={{
          fontFamily: "system-ui, sans-serif",
          padding: "2rem",
          maxWidth: "36rem",
        }}
      >
        <h1>Organization unavailable</h1>
        <p>
          You do not have access to this organization, or it no longer exists.
        </p>
        <p>
          <Link to="/select-org">Choose an organization</Link>
        </p>
      </main>
    );
  }

  if (activeOrganizationId !== targetMembership.organization_id) {
    const handleExplicitSwitch = async () => {
      if (isSwitching) {
        return;
      }
      setSwitchError(undefined);
      try {
        await switchOrganization(targetMembership.organization_id);
      } catch (error: unknown) {
        setSwitchError(
          isApiError(error)
            ? error.detail || "Unable to switch organization."
            : "Unable to switch organization.",
        );
      }
    };

    return (
      <main
        aria-label="Organization switch confirmation"
        style={{
          fontFamily: "system-ui, sans-serif",
          padding: "2rem",
          maxWidth: "38rem",
        }}
      >
        <h1>Switch active organization?</h1>
        <p>
          This link belongs to{" "}
          <strong>{targetMembership.organization_name}</strong> (role:{" "}
          {targetMembership.role}, status:{" "}
          {targetMembership.organization_status}).
        </p>
        <p>
          {activeOrganization !== undefined
            ? `Your current session is active in ${activeOrganization.organization_name}.`
            : "Your current session does not have an active organization selected."}
        </p>
        {switchError !== undefined ? (
          <p role="alert" style={{ color: "#c00" }}>
            {switchError}
          </p>
        ) : null}
        <div style={{ display: "flex", gap: "0.75rem", marginTop: "1rem" }}>
          <button
            type="button"
            disabled={isSwitching}
            onClick={() => void handleExplicitSwitch()}
          >
            {isSwitching
              ? "Switching…"
              : `Switch to ${targetMembership.organization_name}`}
          </button>
          {activeOrganization !== undefined ? (
            <button
              type="button"
              disabled={isSwitching}
              onClick={() =>
                void navigate(
                  `/orgs/${encodeURIComponent(activeOrganization.organization_id)}`,
                )
              }
            >
              Stay in {activeOrganization.organization_name}
            </button>
          ) : null}
          <Link to="/select-org">All organizations</Link>
        </div>
      </main>
    );
  }

  return <Outlet />;
}

function RootRedirect() {
  const { status, session, bootstrapError, retryBootstrap } = useAuth();

  if (status === "loading") {
    return <BootstrapLoadingScreen />;
  }
  if (status === "error") {
    return (
      <BootstrapErrorScreen
        error={bootstrapError}
        onRetry={() => void retryBootstrap()}
      />
    );
  }
  if (status === "unauthenticated" || session === undefined) {
    return <Navigate to="/login" replace />;
  }
  if (session.active_organization_id !== undefined) {
    return (
      <Navigate
        to={`/orgs/${encodeURIComponent(session.active_organization_id)}`}
        replace
      />
    );
  }
  return <Navigate to="/select-org" replace />;
}

export function AppRoutes() {
  return (
    <Routes>
      <Route path="/" element={<RootRedirect />} />

      <Route element={<PublicOnlyRoute />}>
        <Route path="/login" element={<LoginPage />} />
      </Route>

      <Route element={<RequireAuthRoute />}>
        <Route path="/select-org" element={<SelectOrgPage />} />

        <Route path="/orgs/:orgId" element={<RequireOrgRoute />}>
          <Route element={<AppShell />}>
            <Route index element={<OrgShellHomePage />} />
            <Route path="endpoints" element={<EndpointsListPage />} />
            <Route
              path="endpoints/:endpointId"
              element={<EndpointDetailPage />}
            />
            <Route path="api-keys" element={<ApiKeysListPage />} />
            <Route path="api-keys/:apiKeyId" element={<ApiKeyDetailPage />} />
            <Route path="events" element={<EventsListPage />} />
            <Route path="events/:eventId" element={<EventDetailPage />} />
            <Route path="deliveries" element={<DeliveriesListPage />} />
            <Route
              path="deliveries/:deliveryId"
              element={<DeliveryDetailPage />}
            />
            <Route path="*" element={<OrgNotFoundPage />} />
          </Route>
        </Route>
      </Route>

      <Route path="*" element={<RootRedirect />} />
    </Routes>
  );
}
