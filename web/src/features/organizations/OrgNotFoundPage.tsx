import { Link } from "react-router";

import { useOrganization } from "../../context/OrganizationContext.tsx";

/**
 * Explicit organization-scoped Not Found screen rendered inside AppShell for
 * unknown /orgs/:orgId/* paths instead of silently falling back to Overview.
 */
export function OrgNotFoundPage() {
  const { activeOrganization, activeOrganizationId } = useOrganization();

  if (activeOrganizationId === undefined) {
    return null;
  }

  const overviewPath = `/orgs/${encodeURIComponent(activeOrganizationId)}`;

  return (
    <section
      aria-label="Page not found"
      data-testid="org-not-found"
      style={{ maxWidth: "38rem" }}
    >
      <h1 style={{ marginTop: 0 }}>Page not found</h1>
      <p style={{ color: "#444" }}>
        The requested page does not exist in{" "}
        <strong>
          {activeOrganization?.organization_name ?? "the active organization"}
        </strong>
        .
      </p>
      <p>
        <Link to={overviewPath}>Return to organization overview</Link>
      </p>
    </section>
  );
}
