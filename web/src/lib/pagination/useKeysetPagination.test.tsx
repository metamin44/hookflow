// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../../app/AppProviders.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import type { AuthMeResponse, UserOrganization } from "../api/auth.ts";
import { createApiClient } from "../api/index.ts";
import {
  buildPaginationScopeKey,
  serializePaginationFilters,
  useKeysetPagination,
  useOrgKeysetPagination,
  type KeysetPaginationOptions,
  type KeysetPaginationState,
} from "./useKeysetPagination.ts";

afterEach(() => {
  cleanup();
});

const ORG_A: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a001",
  organization_name: "Acme Alpha",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
  role: "owner",
};

const ORG_B: UserOrganization = {
  organization_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3a002",
  organization_name: "Acme Beta",
  organization_status: "active",
  member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b002",
  role: "admin",
};

describe("Keyset pagination helpers & hook (Phase 16F-3A-1)", () => {
  it("serializes filters canonically without delimiter collisions", () => {
    expect(serializePaginationFilters(undefined)).toBe("");
    expect(serializePaginationFilters({})).toBe("");
    expect(
      serializePaginationFilters({ state: "failed", endpointId: undefined, q: "" }),
    ).toBe(serializePaginationFilters({ state: "failed" }));

    expect(
      serializePaginationFilters({ state: "failed", eventId: "ev-1" }),
    ).toBe(serializePaginationFilters({ eventId: "ev-1", state: "failed" }));

    // Length-prefixing prevents delimiter collision between values containing '=' or '|'
    expect(serializePaginationFilters({ a: "1|b=2" })).not.toBe(
      serializePaginationFilters({ a: "1", b: "2" }),
    );

    expect(buildPaginationScopeKey("org-1", 1, "f1")).not.toBe(
      buildPaginationScopeKey("org-1", 2, "f1"),
    );
    expect(buildPaginationScopeKey("org-1", 1, "f1")).not.toBe(
      buildPaginationScopeKey("org-2", 1, "f1"),
    );

    // Non-finite numbers are omitted and ordering is locale-independent code-unit order (F16F3A1-07)
    expect(
      serializePaginationFilters({
        a: Number.NaN,
        b: Number.POSITIVE_INFINITY,
        c: Number.NEGATIVE_INFINITY,
        state: "failed",
      }),
    ).toBe(serializePaginationFilters({ state: "failed" }));
    expect(serializePaginationFilters({ b: "1", A: "2", a: "3" })).toBe(
      "1:A=1:2|1:a=1:3|1:b=1:1",
    );
  });

  it("navigates first, next, and previous pages with opaque cursors and ignores empty/duplicate cursors", async () => {
    const user = userEvent.setup();
    let latest!: KeysetPaginationState;

    function Harness(props: KeysetPaginationOptions) {
      latest = useKeysetPagination(props);
      return (
        <div>
          <span data-testid="cursor">{latest.cursor ?? "FIRST"}</span>
          <span data-testid="stack-len">{latest.previousCursors.length}</span>
          <span data-testid="can-prev">{String(latest.canGoPrevious)}</span>
          <span data-testid="is-first">{String(latest.isFirstPage)}</span>
          <button
            type="button"
            onClick={() => latest.goToNextPage("opaque_cursor_page_2")}
          >
            Next 2
          </button>
          <button
            type="button"
            onClick={() => latest.goToNextPage("opaque_cursor_page_3")}
          >
            Next 3
          </button>
          <button type="button" onClick={() => latest.goToNextPage(undefined)}>
            Next empty
          </button>
          <button type="button" onClick={() => latest.goToPreviousPage()}>
            Prev
          </button>
          <button type="button" onClick={() => latest.goToFirstPage()}>
            First
          </button>
        </div>
      );
    }

    render(
      <Harness organizationId={ORG_A.organization_id} sessionEpoch={1} />,
    );

    expect(screen.getByTestId("cursor")).toHaveTextContent("FIRST");
    expect(screen.getByTestId("can-prev")).toHaveTextContent("false");
    expect(screen.getByTestId("is-first")).toHaveTextContent("true");

    // Empty cursor is a no-op
    await user.click(screen.getByRole("button", { name: "Next empty" }));
    expect(screen.getByTestId("cursor")).toHaveTextContent("FIRST");

    // Advance to page 2
    await user.click(screen.getByRole("button", { name: "Next 2" }));
    expect(screen.getByTestId("cursor")).toHaveTextContent(
      "opaque_cursor_page_2",
    );
    expect(screen.getByTestId("stack-len")).toHaveTextContent("1");
    expect(screen.getByTestId("can-prev")).toHaveTextContent("true");
    expect(screen.getByTestId("is-first")).toHaveTextContent("false");
    expect(latest.previousCursors).toEqual([undefined]);

    // Duplicate cursor is a no-op
    await user.click(screen.getByRole("button", { name: "Next 2" }));
    expect(screen.getByTestId("stack-len")).toHaveTextContent("1");

    // Advance to page 3
    await user.click(screen.getByRole("button", { name: "Next 3" }));
    expect(screen.getByTestId("cursor")).toHaveTextContent(
      "opaque_cursor_page_3",
    );
    expect(latest.previousCursors).toEqual([undefined, "opaque_cursor_page_2"]);

    // Navigate backward to page 2, then back to page 1
    await user.click(screen.getByRole("button", { name: "Prev" }));
    expect(screen.getByTestId("cursor")).toHaveTextContent(
      "opaque_cursor_page_2",
    );
    expect(latest.previousCursors).toEqual([undefined]);

    await user.click(screen.getByRole("button", { name: "Prev" }));
    expect(screen.getByTestId("cursor")).toHaveTextContent("FIRST");
    expect(screen.getByTestId("can-prev")).toHaveTextContent("false");
    expect(screen.getByTestId("is-first")).toHaveTextContent("true");

    // Advance twice then jump straight to first page
    await user.click(screen.getByRole("button", { name: "Next 2" }));
    await user.click(screen.getByRole("button", { name: "Next 3" }));
    await user.click(screen.getByRole("button", { name: "First" }));
    expect(screen.getByTestId("cursor")).toHaveTextContent("FIRST");
    expect(screen.getByTestId("stack-len")).toHaveTextContent("0");
  });

  it("synchronously resets cursor with zero stale-cursor render frames on filter, organizationId, and sessionEpoch changes", async () => {
    const user = userEvent.setup();
    const observedRenders: Array<{
      readonly org: string | undefined;
      readonly epoch: number;
      readonly filter: string | undefined;
      readonly cursor: string | undefined;
    }> = [];

    function Harness({
      organizationId,
      sessionEpoch,
      stateFilter,
    }: {
      readonly organizationId: string | undefined;
      readonly sessionEpoch: number;
      readonly stateFilter?: string;
    }) {
      const pagination = useKeysetPagination({
        organizationId,
        sessionEpoch,
        filters: { state: stateFilter },
      });
      observedRenders.push({
        org: organizationId,
        epoch: sessionEpoch,
        filter: stateFilter,
        cursor: pagination.cursor,
      });
      return (
        <div>
          <span data-testid="cursor">{pagination.cursor ?? "FIRST"}</span>
          <button
            type="button"
            onClick={() => pagination.goToNextPage("cursor_secret_hmac_v1")}
          >
            Next
          </button>
        </div>
      );
    }

    const { rerender } = render(
      <Harness
        organizationId={ORG_A.organization_id}
        sessionEpoch={1}
        stateFilter="failed"
      />,
    );

    await user.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByTestId("cursor")).toHaveTextContent(
      "cursor_secret_hmac_v1",
    );

    // 1. Change filter: first render with new filter must already expose undefined cursor
    observedRenders.length = 0;
    rerender(
      <Harness
        organizationId={ORG_A.organization_id}
        sessionEpoch={1}
        stateFilter="succeeded"
      />,
    );
    expect(screen.getByTestId("cursor")).toHaveTextContent("FIRST");
    expect(observedRenders.every((r) => r.cursor === undefined)).toBe(true);

    // Advance again, then change organizationId
    await user.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByTestId("cursor")).toHaveTextContent(
      "cursor_secret_hmac_v1",
    );

    observedRenders.length = 0;
    rerender(
      <Harness
        organizationId={ORG_B.organization_id}
        sessionEpoch={1}
        stateFilter="succeeded"
      />,
    );
    expect(screen.getByTestId("cursor")).toHaveTextContent("FIRST");
    expect(observedRenders.every((r) => r.cursor === undefined)).toBe(true);

    // Advance again, then increment sessionEpoch
    await user.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByTestId("cursor")).toHaveTextContent(
      "cursor_secret_hmac_v1",
    );

    observedRenders.length = 0;
    rerender(
      <Harness
        organizationId={ORG_B.organization_id}
        sessionEpoch={2}
        stateFilter="succeeded"
      />,
    );
    expect(screen.getByTestId("cursor")).toHaveTextContent("FIRST");
    expect(observedRenders.every((r) => r.cursor === undefined)).toBe(true);
  });

  it("useOrgKeysetPagination resets automatically when active organization switches in AppProviders", async () => {
    const user = userEvent.setup();
    let activeOrg = ORG_A.organization_id;

    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        const payload: AuthMeResponse = {
          user: {
            id: "0194f474-7f65-7b4d-a9a7-6f59e0d3d001",
            email: "alice@example.test",
            name: "Alice",
            status: "active",
            mfa_enabled: false,
            created_at: "2026-01-01T00:00:00Z",
          },
          session_id: `sess-${activeOrg}`,
          active_organization_id: activeOrg,
          organizations: [ORG_A, ORG_B],
        };
        return Promise.resolve(
          new Response(JSON.stringify(payload), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      if (url === "/v1/auth/sessions/current/organization") {
        activeOrg = ORG_B.organization_id;
        return Promise.resolve(
          new Response(
            JSON.stringify({
              session_id: `sess-${ORG_B.organization_id}`,
              active_organization_id: ORG_B.organization_id,
              role: "admin",
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          ),
        );
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });

    const client = createApiClient({ fetchImpl: mockFetch });
    let authApi!: ReturnType<typeof useAuth>;

    function OrgPaginationHarness() {
      authApi = useAuth();
      const pagination = useOrgKeysetPagination({ status: "all" });
      return (
        <div>
          <span data-testid="auth-status">{authApi.status}</span>
          <span data-testid="cursor">{pagination.cursor ?? "FIRST"}</span>
          <button
            type="button"
            onClick={() => pagination.goToNextPage("org_a_cursor")}
          >
            Advance
          </button>
        </div>
      );
    }

    render(
      <MemoryRouter>
        <AppProviders client={client}>
          <OrgPaginationHarness />
        </AppProviders>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(screen.getByTestId("auth-status")).toHaveTextContent(
        "authenticated",
      ),
    );

    await user.click(screen.getByRole("button", { name: "Advance" }));
    expect(screen.getByTestId("cursor")).toHaveTextContent("org_a_cursor");

    await act(async () => {
      await authApi.switchOrganization(ORG_B.organization_id);
    });

    expect(screen.getByTestId("cursor")).toHaveTextContent("FIRST");
  });

  it("ignores stale callbacks from scope A after switching A -> B -> A so superseded cursors never resurrect (F16F3A1-02)", async () => {
    let latest!: KeysetPaginationState;

    function Harness({
      stateFilter,
    }: {
      readonly stateFilter: string;
    }) {
      latest = useKeysetPagination({
        organizationId: ORG_A.organization_id,
        sessionEpoch: 1,
        filters: { state: stateFilter },
      });
      return <span data-testid="cursor">{latest.cursor ?? "FIRST"}</span>;
    }

    const { rerender } = render(<Harness stateFilter="failed" />);

    // Capture callbacks created under Scope A
    const staleGoToNextA = latest.goToNextPage;
    const staleGoToPrevA = latest.goToPreviousPage;
    const staleResetA = latest.reset;

    // Advance under Scope A while active
    act(() => {
      staleGoToNextA("cursor_a_p2");
    });
    expect(screen.getByTestId("cursor")).toHaveTextContent("cursor_a_p2");

    // Switch to Scope B -> resets synchronously to FIRST
    rerender(<Harness stateFilter="succeeded" />);
    expect(screen.getByTestId("cursor")).toHaveTextContent("FIRST");

    // Advance Scope B legitimately, then invoke stale Scope A callbacks
    act(() => {
      latest.goToNextPage("cursor_b_p2");
    });
    expect(screen.getByTestId("cursor")).toHaveTextContent("cursor_b_p2");

    act(() => {
      staleGoToNextA("cursor_a_stale_poison");
      staleGoToPrevA();
      staleResetA();
    });
    // Scope B state must remain untouched by stale Scope A callbacks
    expect(screen.getByTestId("cursor")).toHaveTextContent("cursor_b_p2");

    // Return to Scope A: must start at FIRST, NEVER resurrecting cursor_a_p2 or cursor_a_stale_poison
    rerender(<Harness stateFilter="failed" />);
    expect(screen.getByTestId("cursor")).toHaveTextContent("FIRST");
    expect(latest.canGoPrevious).toBe(false);
    expect(latest.isFirstPage).toBe(true);
  });
});
