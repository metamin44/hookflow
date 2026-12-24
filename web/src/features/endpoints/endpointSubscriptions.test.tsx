// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import {
  act,
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { QueryClient } from "@tanstack/react-query";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../../app/AppProviders.tsx";
import { AppRoutes } from "../../app/router.tsx";
import type { AuthMeResponse, UserOrganization } from "../../lib/api/auth.ts";
import type {
  Endpoint,
  EndpointSubscription,
} from "../../lib/api/endpoints.ts";
import { createApiClient } from "../../lib/api/index.ts";
import type {
  AuthBroadcastCoordinator,
  AuthBroadcastMessage,
} from "../../lib/auth/broadcast.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import { EndpointDetailPage } from "./EndpointDetailPage.tsx";
import {
  useCreateEndpointSubscriptionMutation,
  useDeactivateEndpointSubscriptionMutation,
} from "./useEndpoints.ts";

const ORG_ACTIVE_OWNER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a001",
  organization_name: "Acme Active Owner",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
  role: "owner",
};

const ORG_ACTIVE_MEMBER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a002",
  organization_name: "Acme Active Member",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b002",
  role: "member",
};

const ORG_ACTIVE_VIEWER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a003",
  organization_name: "Acme Active Viewer",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b003",
  role: "viewer",
};

const ORG_SUSPENDED_OWNER: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a004",
  organization_name: "Acme Suspended Owner",
  organization_status: "suspended",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b004",
  role: "owner",
};

const ORG_ARCHIVED_ADMIN: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a005",
  organization_name: "Acme Archived Admin",
  organization_status: "archived",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b005",
  role: "admin",
};

const EP_A: Endpoint = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e001",
  name: "Orders Webhook",
  description: "Primary orders receiver",
  url: "https://hooks.example.com/orders",
  status: "active",
  signing_scheme: "hmac_sha256",
  http_headers: {},
};

const EP_B: Endpoint = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3e002",
  name: "Billing Webhook",
  description: null,
  url: "https://hooks.example.com/billing",
  status: "paused",
  signing_scheme: "hmac_sha256",
  http_headers: {},
};

const SUB_ACTIVE: EndpointSubscription = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f001",
  endpoint_id: EP_A.id,
  event_type: "order.created",
  is_active: true,
};

const SUB_INACTIVE: EndpointSubscription = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f002",
  endpoint_id: EP_A.id,
  event_type: "order.refunded",
  is_active: false,
};

const SUB_B_ACTIVE: EndpointSubscription = {
  id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f010",
  endpoint_id: EP_B.id,
  event_type: "invoice.paid",
  is_active: true,
};

function jsonResp(
  body: unknown,
  status = 200,
  extraHeaders: Record<string, string> = {},
): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      "Content-Type": "application/json",
      ...extraHeaders,
    },
  });
}

function problemResp(
  problem: {
    readonly status: number;
    readonly code: string;
    readonly title: string;
    readonly detail: string;
    readonly field?: string;
  },
  extraHeaders: Record<string, string> = {},
): Response {
  return new Response(
    JSON.stringify({
      type: "about:blank",
      ...problem,
    }),
    {
      status: problem.status,
      headers: {
        "Content-Type": "application/problem+json",
        ...extraHeaders,
      },
    },
  );
}

function makeMe(
  orgs: readonly UserOrganization[],
  activeOrgId: string,
  sessionId = "0194f474-7f65-7b4d-a9a7-6f59e0d3c001",
): AuthMeResponse {
  return {
    user: {
      id: "0194f474-7f65-7b4d-a9a7-6f59e0d3d001",
      email: "alice@example.test",
      name: "Alice Operator",
      status: "active",
      mfa_enabled: false,
      created_at: "2026-01-01T00:00:00Z",
    },
    session_id: sessionId,
    active_organization_id: activeOrgId,
    organizations: [...orgs],
  };
}

afterEach(() => {
  cleanup();
});

describe("Endpoint Event Subscriptions UI & Hooks (Phase 16F-4 Batch 1)", () => {
  it("renders loading, error with manual retry, empty state, and active/inactive rows with query-key scoping", async () => {
    const user = userEvent.setup();
    let capturedQC: QueryClient | undefined;
    let subCalls = 0;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`
      ) {
        return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-v1"' }));
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}/subscriptions?page_size=25`
      ) {
        subCalls += 1;
        if (subCalls === 1) {
          return Promise.resolve(
            problemResp(
              {
                status: 429,
                code: "rate_limited",
                title: "Too Many Requests",
                detail: "Too many subscription reads.",
              },
              { "Retry-After": "12", "X-Request-Id": "req-sub-429" },
            ),
          );
        }
        if (subCalls === 2) {
          return Promise.resolve(jsonResp({ subscriptions: [] }));
        }
        return Promise.resolve(
          jsonResp({ subscriptions: [SUB_ACTIVE, SUB_INACTIVE] }),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders
          client={client}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("endpoint-canonical-details");

    // 1. Rate-limit error renders inside subscriptions section without breaking detail view
    const section = screen.getByTestId("endpoint-subscriptions-section");
    await within(section).findByTestId("rate-limit-notice");
    expect(within(section).getByTestId("rate-limit-notice")).toHaveTextContent(
      "Wait 12 seconds",
    );

    // 2. Manual refresh loads empty state
    await user.click(
      within(section).getByRole("button", { name: "Refresh subscriptions" }),
    );
    await within(section).findByTestId("endpoint-subscriptions-empty");
    expect(
      within(section).getByTestId("endpoint-subscriptions-empty"),
    ).toHaveTextContent("No event subscriptions configured");

    // 3. Manual refresh loads active & inactive rows
    await user.click(
      within(section).getByRole("button", { name: "Refresh subscriptions" }),
    );
    const table = await within(section).findByTestId(
      "endpoint-subscriptions-table",
    );
    expect(
      within(table).getByTestId(`subscription-status-${SUB_ACTIVE.id}`),
    ).toHaveTextContent("Active");
    expect(
      within(table).getByTestId(`subscription-status-${SUB_INACTIVE.id}`),
    ).toHaveTextContent("Inactive");
    expect(
      within(table).getByRole("button", {
        name: "Deactivate subscription order.created",
      }),
    ).toBeEnabled();
    expect(
      within(table).getByRole("button", {
        name: "Reactivate subscription order.refunded",
      }),
    ).toBeEnabled();

    // 4. Verify exact org- and endpoint-scoped query key in QueryCache
    const cached = capturedQC?.getQueryData(
      orgKeys.endpointSubscriptions(ORG_ACTIVE_OWNER.organization_id, EP_A.id, {
        pageSize: 25,
      }),
    );
    expect(cached).toEqual({ subscriptions: [SUB_ACTIVE, SUB_INACTIVE] });
  });

  it("handles validation, 201 creation, 200 reactivation (form and row), 409 duplicate-active, and DELETE deactivation distinctly", async () => {
    const user = userEvent.setup();
    let rows: EndpointSubscription[] = [SUB_ACTIVE, SUB_INACTIVE];
    const postPayloads: unknown[] = [];
    const deleteCalls: string[] = [];

    const mockFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(
              makeMe([ORG_ACTIVE_MEMBER], ORG_ACTIVE_MEMBER.organization_id),
            ),
          );
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_MEMBER.organization_id}/endpoints/${EP_A.id}` &&
          method === "GET"
        ) {
          return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-v1"' }));
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_MEMBER.organization_id}/endpoints/${EP_A.id}/subscriptions?page_size=25` &&
          method === "GET"
        ) {
          const sorted = [...rows].sort((a, b) =>
            a.event_type.localeCompare(b.event_type),
          );
          return Promise.resolve(jsonResp({ subscriptions: sorted }));
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_MEMBER.organization_id}/endpoints/${EP_A.id}/subscriptions` &&
          method === "POST"
        ) {
          const body = JSON.parse(String(init?.body)) as {
            event_type: string;
          };
          postPayloads.push(body);
          const existing = rows.find((r) => r.event_type === body.event_type);
          if (existing !== undefined) {
            if (existing.is_active) {
              return Promise.resolve(
                problemResp(
                  {
                    status: 409,
                    code: "subscription_exists",
                    title: "Conflict",
                    detail:
                      "the endpoint already subscribes to this event type",
                  },
                  { "X-Request-Id": "req-dup-409" },
                ),
              );
            }
            const reactivated: EndpointSubscription = {
              ...existing,
              is_active: true,
            };
            rows = rows.map((r) => (r.id === existing.id ? reactivated : r));
            return Promise.resolve(jsonResp(reactivated, 200));
          }
          const created: EndpointSubscription = {
            id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f003",
            endpoint_id: EP_A.id,
            event_type: body.event_type,
            is_active: true,
          };
          rows = [...rows, created];
          return Promise.resolve(
            jsonResp(created, 201, {
              Location: `/v1/organizations/${ORG_ACTIVE_MEMBER.organization_id}/endpoints/${EP_A.id}/subscriptions/${created.id}`,
            }),
          );
        }
        const deletePrefix = `/v1/organizations/${ORG_ACTIVE_MEMBER.organization_id}/endpoints/${EP_A.id}/subscriptions/`;
        if (url.startsWith(deletePrefix) && method === "DELETE") {
          const subId = url.slice(deletePrefix.length);
          deleteCalls.push(subId);
          const existing = rows.find((r) => r.id === subId);
          if (existing === undefined) {
            return Promise.resolve(new Response(null, { status: 404 }));
          }
          const deactivated: EndpointSubscription = {
            ...existing,
            is_active: false,
          };
          rows = rows.map((r) => (r.id === subId ? deactivated : r));
          return Promise.resolve(jsonResp(deactivated, 200));
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });

    const client = createApiClient({ fetchImpl: mockFetch });
    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_MEMBER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders client={client}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    const section = await screen.findByTestId("endpoint-subscriptions-section");
    await within(section).findByTestId("endpoint-subscriptions-table");

    const input = within(section).getByLabelText("Event type");
    const submitBtn = within(section).getByRole("button", {
      name: "Add subscription",
    });

    // 1. Client-side validation rejects wildcards & uppercase before any POST
    await user.type(input, "Order.*");
    await user.click(submitBtn);
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(postPayloads).toHaveLength(0);

    // 2. 409 subscription_exists on duplicate active event_type
    await user.clear(input);
    await user.type(input, "order.created");
    await user.click(submitBtn);
    const dupAlert = await within(section).findByTestId(
      "subscription-duplicate-error",
    );
    expect(dupAlert).toHaveTextContent(
      "This endpoint already has an active subscription for order.created.",
    );
    expect(dupAlert).toHaveTextContent("req-dup-409");

    // 3. 201 Created for a brand-new event_type
    await user.clear(input);
    await user.type(input, "payment.captured");
    await user.click(submitBtn);
    await waitFor(() => {
      expect(
        within(section).getByTestId("subscription-status-banner"),
      ).toHaveTextContent("Subscribed to payment.captured.");
    });
    expect(input).toHaveValue("");
    await waitFor(() => {
      expect(within(section).getByText("payment.captured")).toBeInTheDocument();
    });

    // 4. DELETE deactivation updates row to Inactive
    await user.click(
      within(section).getByRole("button", {
        name: "Deactivate subscription order.created",
      }),
    );
    await waitFor(() => {
      expect(
        within(section).getByTestId("subscription-status-banner"),
      ).toHaveTextContent("Deactivated subscription for order.created.");
    });
    expect(deleteCalls).toEqual([SUB_ACTIVE.id]);
    await waitFor(() => {
      expect(
        within(section).getByTestId(`subscription-status-${SUB_ACTIVE.id}`),
      ).toHaveTextContent("Inactive");
    });

    // 5. 200 OK reactivation via row button
    await user.click(
      within(section).getByRole("button", {
        name: "Reactivate subscription order.refunded",
      }),
    );
    await waitFor(() => {
      expect(
        within(section).getByTestId("subscription-status-banner"),
      ).toHaveTextContent("Reactivated subscription for order.refunded.");
    });
    await waitFor(() => {
      expect(
        within(section).getByTestId(`subscription-status-${SUB_INACTIVE.id}`),
      ).toHaveTextContent("Active");
    });

    // 6. 200 OK reactivation via form submission
    await user.type(input, "order.created");
    await user.click(submitBtn);
    await waitFor(() => {
      expect(
        within(section).getByTestId("subscription-status-banner"),
      ).toHaveTextContent("Reactivated subscription for order.created.");
    });
  });

  it("enforces viewer, suspended, and archived authorization gates while keeping list reads visible", async () => {
    const user = userEvent.setup();

    async function renderForOrg(org: UserOrganization) {
      let rows: EndpointSubscription[] = [SUB_ACTIVE, SUB_INACTIVE];
      const mockFetch = vi
        .fn<typeof fetch>()
        .mockImplementation((input, init) => {
          const url = String(input);
          const method = init?.method ?? "GET";
          if (url === "/v1/auth/me") {
            return Promise.resolve(jsonResp(makeMe([org], org.organization_id)));
          }
          if (
            url ===
              `/v1/organizations/${org.organization_id}/endpoints/${EP_A.id}` &&
            method === "GET"
          ) {
            return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-v1"' }));
          }
          if (
            url ===
              `/v1/organizations/${org.organization_id}/endpoints/${EP_A.id}/subscriptions?page_size=25` &&
            method === "GET"
          ) {
            return Promise.resolve(jsonResp({ subscriptions: rows }));
          }
          if (
            url ===
              `/v1/organizations/${org.organization_id}/endpoints/${EP_A.id}/subscriptions/${SUB_ACTIVE.id}` &&
            method === "DELETE"
          ) {
            const deactivated: EndpointSubscription = {
              ...SUB_ACTIVE,
              is_active: false,
            };
            rows = [deactivated, SUB_INACTIVE];
            return Promise.resolve(jsonResp(deactivated, 200));
          }
          return Promise.resolve(new Response(null, { status: 404 }));
        });

      const view = render(
        <MemoryRouter
          initialEntries={[
            `/orgs/${org.organization_id}/endpoints/${EP_A.id}`,
          ]}
        >
          <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
            <AppRoutes />
          </AppProviders>
        </MemoryRouter>,
      );

      const section = await screen.findByTestId(
        "endpoint-subscriptions-section",
      );
      await within(section).findByTestId("endpoint-subscriptions-table");
      return { view, section };
    }

    // 1. Viewer in active org: list visible, NO form, NO mutation controls
    const viewerCase = await renderForOrg(ORG_ACTIVE_VIEWER);
    expect(
      within(viewerCase.section).queryByTestId("create-subscription-form"),
    ).not.toBeInTheDocument();
    expect(
      within(viewerCase.section).queryByRole("button", { name: /Deactivate/i }),
    ).not.toBeInTheDocument();
    expect(
      within(viewerCase.section).queryByRole("button", { name: /Reactivate/i }),
    ).not.toBeInTheDocument();
    expect(
      within(viewerCase.section).getByText("order.created"),
    ).toBeInTheDocument();
    expect(
      within(viewerCase.section).getByText("order.refunded"),
    ).toBeInTheDocument();
    viewerCase.view.unmount();

    // 2. Owner in suspended org: list visible, suspended notice, NO add/reactivate, CAN deactivate
    const suspendedCase = await renderForOrg(ORG_SUSPENDED_OWNER);
    expect(
      within(suspendedCase.section).getByTestId("subscriptions-suspended-notice"),
    ).toBeInTheDocument();
    expect(
      within(suspendedCase.section).queryByTestId("create-subscription-form"),
    ).not.toBeInTheDocument();
    expect(
      within(suspendedCase.section).queryByRole("button", {
        name: /Reactivate/i,
      }),
    ).not.toBeInTheDocument();
    await user.click(
      within(suspendedCase.section).getByRole("button", {
        name: "Deactivate subscription order.created",
      }),
    );
    await waitFor(() => {
      expect(
        within(suspendedCase.section).getByTestId("subscription-status-banner"),
      ).toHaveTextContent("Deactivated subscription for order.created.");
    });
    suspendedCase.view.unmount();

    // 3. Admin in archived org: list visible, NO form, NO mutation controls
    const archivedCase = await renderForOrg(ORG_ARCHIVED_ADMIN);
    expect(
      within(archivedCase.section).queryByTestId("create-subscription-form"),
    ).not.toBeInTheDocument();
    expect(
      within(archivedCase.section).queryByRole("button", {
        name: /Deactivate/i,
      }),
    ).not.toBeInTheDocument();
    expect(
      within(archivedCase.section).queryByRole("button", {
        name: /Reactivate/i,
      }),
    ).not.toBeInTheDocument();
    archivedCase.view.unmount();
  });

  it("supports keyset cursor pagination without duplicate rows and recovers from invalid_cursor", async () => {
    const user = userEvent.setup();
    const page1: EndpointSubscription[] = [SUB_ACTIVE];
    const page2: EndpointSubscription[] = [SUB_INACTIVE];

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`
      ) {
        return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-v1"' }));
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}/subscriptions?page_size=25`
      ) {
        return Promise.resolve(
          jsonResp({ subscriptions: page1, next_cursor: "sub_cur_2" }),
        );
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}/subscriptions?cursor=sub_cur_2&page_size=25`
      ) {
        return Promise.resolve(
          jsonResp({ subscriptions: page2, next_cursor: "sub_cur_expired" }),
        );
      }
      if (
        url ===
        `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}/subscriptions?cursor=sub_cur_expired&page_size=25`
      ) {
        return Promise.resolve(
          problemResp({
            status: 400,
            code: "invalid_cursor",
            title: "Bad Request",
            detail: "cursor is invalid or expired",
          }),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    const section = await screen.findByTestId("endpoint-subscriptions-section");
    await within(section).findByText("order.created");
    expect(within(section).queryByText("order.refunded")).not.toBeInTheDocument();

    const nav = within(section).getByTestId("endpoint-subscriptions-pagination");
    expect(within(nav).getByRole("button", { name: "First" })).toBeDisabled();
    expect(
      within(nav).getByRole("button", { name: "Previous" }),
    ).toBeDisabled();
    expect(within(nav).getByRole("button", { name: "Next" })).toBeEnabled();

    // Advance to page 2 (no duplicate rows from page 1)
    await user.click(within(nav).getByRole("button", { name: "Next" }));
    await within(section).findByText("order.refunded");
    expect(within(section).queryByText("order.created")).not.toBeInTheDocument();
    const page2Nav = within(section).getByTestId(
      "endpoint-subscriptions-pagination",
    );
    expect(within(page2Nav).getByRole("button", { name: "First" })).toBeEnabled();
    expect(
      within(page2Nav).getByRole("button", { name: "Previous" }),
    ).toBeEnabled();
    expect(within(page2Nav).getByRole("button", { name: "Next" })).toBeEnabled();

    // Go back to page 1 via Previous
    await user.click(within(page2Nav).getByRole("button", { name: "Previous" }));
    await within(section).findByText("order.created");

    // Advance to page 2 and then onto expired cursor -> recover to first page
    const page1Nav = within(section).getByTestId(
      "endpoint-subscriptions-pagination",
    );
    await user.click(within(page1Nav).getByRole("button", { name: "Next" }));
    await within(section).findByText("order.refunded");
    const page2NavAgain = within(section).getByTestId(
      "endpoint-subscriptions-pagination",
    );
    await user.click(within(page2NavAgain).getByRole("button", { name: "Next" }));
    const resetButton = await within(section).findByRole("button", {
      name: "Return to first page",
    });
    await user.click(resetButton);
    await within(section).findByText("order.created");
  });

  it("isolates Endpoint A -> Endpoint B navigation and prevents repeated clicks during pending mutations", async () => {
    const user = userEvent.setup();
    let resolveCreateA!: (resp: Response) => void;
    let createACalls = 0;

    const mockFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(
              makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id),
            ),
          );
        }
        if (
          url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`
        ) {
          return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-a"' }));
        }
        if (
          url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_B.id}`
        ) {
          return Promise.resolve(jsonResp(EP_B, 200, { ETag: '"hf1-b"' }));
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}/subscriptions?page_size=25` &&
          method === "GET"
        ) {
          return Promise.resolve(jsonResp({ subscriptions: [SUB_ACTIVE] }));
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_B.id}/subscriptions?page_size=25` &&
          method === "GET"
        ) {
          return Promise.resolve(jsonResp({ subscriptions: [SUB_B_ACTIVE] }));
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}/subscriptions` &&
          method === "POST"
        ) {
          createACalls += 1;
          return new Promise<Response>((resolve) => {
            resolveCreateA = resolve;
          });
        }
        return Promise.resolve(new Response(null, { status: 404 }));
      });

    render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <div>
            <Link
              to={`/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_B.id}`}
            >
              Jump to Endpoint B
            </Link>
            <Routes>
              <Route
                path="/orgs/:orgId/endpoints/:endpointId"
                element={<EndpointDetailPage />}
              />
            </Routes>
          </div>
        </AppProviders>
      </MemoryRouter>,
    );

    const section = await screen.findByTestId("endpoint-subscriptions-section");
    await within(section).findByText("order.created");

    const input = within(section).getByLabelText("Event type");
    const submitBtn = within(section).getByRole("button", {
      name: "Add subscription",
    });
    await user.type(input, "shipment.dispatched");

    // Rapid repeated clicks submit only once and disable controls while pending
    await user.click(submitBtn);
    await user.click(submitBtn);
    expect(createACalls).toBe(1);
    expect(
      within(section).getByRole("button", { name: "Adding…" }),
    ).toBeDisabled();
    expect(
      within(section).getByRole("button", {
        name: "Deactivate subscription order.created",
      }),
    ).toBeDisabled();

    // Navigate to Endpoint B while Endpoint A's POST is still in flight
    await user.click(screen.getByRole("link", { name: "Jump to Endpoint B" }));
    await screen.findByText("invoice.paid");
    const sectionB = screen.getByTestId("endpoint-subscriptions-section");
    expect(
      within(sectionB).queryByText("order.created"),
    ).not.toBeInTheDocument();
    // Endpoint B's form is empty and enabled (not blocked by Endpoint A's mutation)
    expect(within(sectionB).getByLabelText("Event type")).toHaveValue("");
    expect(
      within(sectionB).getByRole("button", { name: "Add subscription" }),
    ).toBeEnabled();

    // Resolve Endpoint A's POST -> must NOT flash Endpoint A's banner onto Endpoint B
    await act(async () => {
      resolveCreateA(
        jsonResp(
          {
            id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f099",
            endpoint_id: EP_A.id,
            event_type: "shipment.dispatched",
            is_active: true,
          },
          201,
        ),
      );
    });
    expect(
      within(sectionB).queryByTestId("subscription-status-banner"),
    ).not.toBeInTheDocument();
  });

  it("drops stale subscription reads and mutations across organization switch and suppresses callbacks after unmount", async () => {
    const user = userEvent.setup();
    let activeOrg = ORG_ACTIVE_OWNER.organization_id;
    let resolveOrgASubList!: (resp: Response) => void;
    let resolveOrgACreate!: (resp: Response) => void;
    let capturedQC: QueryClient | undefined;

    const mockFetch = vi
      .fn<typeof fetch>()
      .mockImplementation((input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        if (url === "/v1/auth/me") {
          return Promise.resolve(
            jsonResp(
              makeMe(
                [ORG_ACTIVE_OWNER, ORG_ACTIVE_MEMBER],
                activeOrg,
                `sess-${activeOrg}`,
              ),
            ),
          );
        }
        if (url === "/v1/auth/sessions/current/organization") {
          activeOrg = ORG_ACTIVE_MEMBER.organization_id;
          return Promise.resolve(
            jsonResp({
              session_id: `sess-${ORG_ACTIVE_MEMBER.organization_id}`,
              active_organization_id: ORG_ACTIVE_MEMBER.organization_id,
              role: "member",
            }),
          );
        }
        if (
          url ===
          `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`
        ) {
          return Promise.resolve(jsonResp(EP_A, 200, { ETag: '"hf1-orgA"' }));
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}/subscriptions?page_size=25` &&
          method === "GET"
        ) {
          return new Promise<Response>((resolve) => {
            resolveOrgASubList = resolve;
          });
        }
        if (
          url ===
            `/v1/organizations/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}/subscriptions` &&
          method === "POST"
        ) {
          return new Promise<Response>((resolve) => {
            resolveOrgACreate = resolve;
          });
        }
        return Promise.resolve(jsonResp({ endpoints: [] }));
      });

    const view = render(
      <MemoryRouter
        initialEntries={[
          `/orgs/${ORG_ACTIVE_OWNER.organization_id}/endpoints/${EP_A.id}`,
        ]}
      >
        <AppProviders
          client={createApiClient({ fetchImpl: mockFetch })}
          onQueryClientReady={(qc) => {
            capturedQC = qc;
          }}
        >
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    const section = await screen.findByTestId("endpoint-subscriptions-section");
    expect(
      within(section).getByTestId("endpoint-subscriptions-loading"),
    ).toBeInTheDocument();

    // Start a create mutation in Org A while Org A list fetch is still pending
    await user.type(
      within(section).getByLabelText("Event type"),
      "order.archived",
    );
    await user.click(
      within(section).getByRole("button", { name: "Add subscription" }),
    );

    // Switch active organization to Org B while both Org A requests are in flight
    await user.selectOptions(
      screen.getByLabelText("Active organization"),
      ORG_ACTIVE_MEMBER.organization_id,
    );
    await waitFor(() => {
      expect(screen.getByTestId("active-role-badge")).toHaveTextContent(
        "member",
      );
    });

    // Resolve both stale Org A responses after switching to Org B
    await act(async () => {
      resolveOrgASubList(jsonResp({ subscriptions: [SUB_ACTIVE] }));
      resolveOrgACreate(
        jsonResp(
          {
            id: "0194f474-7f65-7b4d-a9a7-6f59e0d3f088",
            endpoint_id: EP_A.id,
            event_type: "order.archived",
            is_active: true,
          },
          201,
        ),
      );
    });

    // Org A subscriptions cache must remain absent after org switch
    expect(
      capturedQC?.getQueryData(
        orgKeys.endpointSubscriptions(
          ORG_ACTIVE_OWNER.organization_id,
          EP_A.id,
          { pageSize: 25 },
        ),
      ),
    ).toBeUndefined();
    view.unmount();

    // Unmount callback suppression + cross-tab transition preflight rejection
    let resolveUnmountedDeactivate!: (resp: Response) => void;
    let deactivateHttpCalls = 0;
    const onDeactivatedSpy = vi.fn();
    const onSubscribedSpy = vi.fn();
    const listeners = new Set<(message: AuthBroadcastMessage) => void>();
    const broadcastCoordinator: AuthBroadcastCoordinator = {
      tabId: "local-tab",
      available: true,
      publish: () => {},
      subscribe: (listener) => {
        listeners.add(listener);
        return () => {
          listeners.delete(listener);
        };
      },
      close: () => {
        listeners.clear();
      },
    };

    const hookFetch = vi.fn<typeof fetch>().mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url === "/v1/auth/me") {
        return Promise.resolve(
          jsonResp(makeMe([ORG_ACTIVE_OWNER], ORG_ACTIVE_OWNER.organization_id)),
        );
      }
      if (method === "DELETE") {
        deactivateHttpCalls += 1;
        return new Promise<Response>((resolve) => {
          resolveUnmountedDeactivate = resolve;
        });
      }
      return Promise.resolve(jsonResp({ subscriptions: [] }));
    });

    let triggerCreate!: () => Promise<unknown>;
    let triggerDeactivate!: () => void;

    function HookHarness() {
      const createMut = useCreateEndpointSubscriptionMutation(
        ORG_ACTIVE_OWNER.organization_id,
        { onSubscribed: onSubscribedSpy },
      );
      const deactivateMut = useDeactivateEndpointSubscriptionMutation(
        ORG_ACTIVE_OWNER.organization_id,
        { onDeactivated: onDeactivatedSpy },
      );
      triggerCreate = () =>
        createMut.mutateAsync({
          organizationId: ORG_ACTIVE_OWNER.organization_id,
          endpointId: EP_A.id,
          eventType: "order.created",
        });
      triggerDeactivate = () =>
        deactivateMut.mutate({
          organizationId: ORG_ACTIVE_OWNER.organization_id,
          endpointId: EP_A.id,
          subscriptionId: SUB_ACTIVE.id,
        });
      return <div data-testid="hook-harness-ready">ready</div>;
    }

    const harnessView = render(
      <MemoryRouter>
        <AppProviders
          client={createApiClient({ fetchImpl: hookFetch })}
          broadcastCoordinator={broadcastCoordinator}
        >
          <HookHarness />
        </AppProviders>
      </MemoryRouter>,
    );

    await screen.findByTestId("hook-harness-ready");
    await waitFor(() => {
      expect(hookFetch).toHaveBeenCalledWith(
        "/v1/auth/me",
        expect.anything(),
      );
    });

    // 1. Trigger deactivate, then unmount BEFORE server responds -> callback suppressed
    act(() => {
      triggerDeactivate();
    });
    await waitFor(() => {
      expect(deactivateHttpCalls).toBe(1);
    });
    harnessView.unmount();

    await act(async () => {
      resolveUnmountedDeactivate(
        jsonResp({ ...SUB_ACTIVE, is_active: false }, 200),
      );
    });
    expect(onDeactivatedSpy).not.toHaveBeenCalled();

    // 2. Remount and trigger cross-tab org switch -> create preflight rejects BEFORE POST
    const transitionView = render(
      <MemoryRouter>
        <AppProviders
          client={createApiClient({ fetchImpl: hookFetch })}
          broadcastCoordinator={broadcastCoordinator}
        >
          <HookHarness />
        </AppProviders>
      </MemoryRouter>,
    );
    await screen.findByTestId("hook-harness-ready");
    act(() => {
      for (const listener of listeners) {
        listener({
          type: "auth:org_switch_started",
          sourceTabId: "other-tab",
          timestamp: Date.now(),
        });
      }
    });
    await expect(triggerCreate()).rejects.toThrow(/context changed/i);
    expect(onSubscribedSpy).not.toHaveBeenCalled();
    transitionView.unmount();
  });
});
