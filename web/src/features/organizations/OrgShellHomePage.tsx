import { useMemo } from "react";
import { Link } from "react-router";

import { useOrganization } from "../../context/OrganizationContext.tsx";
import {
  getOrganizationCapabilities,
  type OrganizationCapabilities,
} from "../../lib/auth/capabilities.ts";

interface OverviewFeatureCard {
  readonly segment: string;
  readonly title: string;
  readonly description: string;
  readonly testId: string;
  readonly isVisible: (capabilities: OrganizationCapabilities) => boolean;
}

const OVERVIEW_FEATURE_CARDS: readonly OverviewFeatureCard[] = [
  {
    segment: "endpoints",
    title: "Endpoints",
    description:
      "Manage webhook destination endpoints, delivery configuration, and status.",
    testId: "overview-card-endpoints",
    isVisible: (caps) => caps.canReadEndpoints,
  },
  {
    segment: "api-keys",
    title: "API Keys",
    description:
      "Inspect organization Bearer API keys and manage key creation or revocation.",
    testId: "overview-card-api-keys",
    isVisible: (caps) => caps.canReadApiKeys,
  },
  {
    segment: "events",
    title: "Events",
    description:
      "Browse ingested webhook events and inspect stored payloads and delivery summaries.",
    testId: "overview-card-events",
    isVisible: (caps) => caps.canReadEvents,
  },
  {
    segment: "deliveries",
    title: "Deliveries",
    description:
      "Track webhook delivery attempts, outcomes, and manual delivery retries.",
    testId: "overview-card-deliveries",
    isVisible: (caps) => caps.canReadDeliveries,
  },
];

export function OrgShellHomePage() {
  const { activeOrganization, activeOrganizationId, activeRole, activeStatus } =
    useOrganization();

  const capabilities = useMemo(
    () => getOrganizationCapabilities(activeRole, activeStatus),
    [activeRole, activeStatus],
  );

  const visibleCards = useMemo(
    () => OVERVIEW_FEATURE_CARDS.filter((card) => card.isVisible(capabilities)),
    [capabilities],
  );

  if (activeOrganization === undefined || activeOrganizationId === undefined) {
    return null;
  }

  const encodedOrgId = encodeURIComponent(activeOrganizationId);

  return (
    <section
      aria-label="Organization overview"
      data-testid="org-overview-page"
    >
      <div style={{ marginBottom: "1.25rem" }}>
        <h1 style={{ margin: "0 0 0.5rem" }}>
          {activeOrganization.organization_name}
        </h1>
        <dl
          data-testid="org-overview-metadata"
          style={{
            display: "flex",
            flexWrap: "wrap",
            gap: "0.75rem 1.5rem",
            margin: 0,
            fontSize: "0.95rem",
            color: "#333",
          }}
        >
          <div style={{ display: "flex", gap: "0.35rem" }}>
            <dt style={{ fontWeight: 600 }}>Organization ID:</dt>
            <dd style={{ margin: 0, fontFamily: "monospace" }}>
              <code>{activeOrganization.organization_id}</code>
            </dd>
          </div>
          <div style={{ display: "flex", gap: "0.35rem" }}>
            <dt style={{ fontWeight: 600 }}>Role:</dt>
            <dd style={{ margin: 0 }} data-testid="org-overview-role">
              {activeOrganization.role}
            </dd>
          </div>
          <div style={{ display: "flex", gap: "0.35rem" }}>
            <dt style={{ fontWeight: 600 }}>Status:</dt>
            <dd style={{ margin: 0 }} data-testid="org-overview-status">
              {activeOrganization.organization_status}
            </dd>
          </div>
        </dl>
      </div>

      {capabilities.isReadOnlyOrganization ? (
        <p
          role="status"
          data-testid="org-overview-status-note"
          style={{
            margin: "0 0 1.25rem",
            padding: "0.75rem 1rem",
            border: "1px solid #9e9e9e",
            backgroundColor: "#f5f5f5",
            borderRadius: "4px",
          }}
        >
          This organization is <strong>archived</strong>. Existing records remain
          readable where permitted, and write operations are disabled.
        </p>
      ) : capabilities.isSuspendedOrganization ? (
        <p
          role="status"
          data-testid="org-overview-status-note"
          style={{
            margin: "0 0 1.25rem",
            padding: "0.75rem 1rem",
            border: "1px solid #e0c36c",
            backgroundColor: "#fff8e1",
            borderRadius: "4px",
          }}
        >
          This organization is <strong>suspended</strong>. Read access remains
          available, while new creations, activations, and delivery retries are
          restricted.
        </p>
      ) : null}

      {visibleCards.length === 0 ? (
        <div
          role="status"
          data-testid="org-overview-no-features"
          style={{
            padding: "1rem",
            border: "1px solid #d0d7de",
            borderRadius: "6px",
            backgroundColor: "#fafafa",
          }}
        >
          No dashboard sections are available for your current role in this
          organization.
        </div>
      ) : (
        <div
          data-testid="org-overview-cards"
          style={{
            display: "grid",
            gridTemplateColumns: "repeat(auto-fit, minmax(15rem, 1fr))",
            gap: "1rem",
          }}
        >
          {visibleCards.map((card) => (
            <article
              key={card.segment}
              data-testid={card.testId}
              style={{
                border: "1px solid #d0d7de",
                borderRadius: "6px",
                padding: "1rem",
                backgroundColor: "#fafafa",
                display: "flex",
                flexDirection: "column",
                justifyContent: "space-between",
                gap: "0.75rem",
              }}
            >
              <div>
                <h2 style={{ margin: "0 0 0.4rem", fontSize: "1.05rem" }}>
                  {card.title}
                </h2>
                <p style={{ margin: 0, color: "#444", fontSize: "0.9rem" }}>
                  {card.description}
                </p>
              </div>
              <p style={{ margin: 0 }}>
                <Link to={`/orgs/${encodedOrgId}/${card.segment}`}>
                  Open {card.title}
                </Link>
              </p>
            </article>
          ))}
        </div>
      )}
    </section>
  );
}
