// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";

import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProviders } from "../app/AppProviders.tsx";
import { AppRoutes } from "../app/router.tsx";
import type { AuthMeResponse } from "../lib/api/auth.ts";
import { createApiClient } from "../lib/api/index.ts";
import { AppErrorBoundary } from "./errors/AppErrorBoundary.tsx";

const ORG_ID = "0194f474-7f65-7b4d-a9a7-6f59e0d3a001";

const SAMPLE_ME: AuthMeResponse = {
  user: {
    id: "0194f474-7f65-7b4d-a9a7-6f59e0d3d001",
    email: "alice@example.test",
    name: "Alice Operator",
    status: "active",
    mfa_enabled: false,
    created_at: "2026-01-01T00:00:00Z",
  },
  session_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3c001",
  active_organization_id: ORG_ID,
  organizations: [
    {
      organization_id: ORG_ID,
      organization_name: "Acme Corp",
      organization_status: "active",
      member_id: "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
      role: "owner",
    },
  ],
};

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("AppErrorBoundary (Phase 16F-4 Batch 3)", () => {
  it("renders children normally, isolates render faults, hides sensitive exception details, reports errors, and supports reload & reset recovery", async () => {
    const user = userEvent.setup();
    const consoleErrorSpy = vi
      .spyOn(console, "error")
      .mockImplementation(() => {});
    const onErrorSpy = vi.fn();
    const onReloadSpy = vi.fn();

    const SENSITIVE_SECRET = "whsec_SHOULD_NEVER_RENDER_OR_LOG_12345";
    let shouldThrow = true;

    function FaultyChild() {
      if (shouldThrow) {
        throw new RangeError(
          `Internal failure with secret ${SENSITIVE_SECRET}`,
        );
      }
      return <div data-testid="healthy-child">Recovered content</div>;
    }

    render(
      <div>
        <div data-testid="isolated-sibling">Sibling stays mounted</div>
        <AppErrorBoundary onError={onErrorSpy} onReload={onReloadSpy}>
          <FaultyChild />
        </AppErrorBoundary>
      </div>,
    );

    // Sibling subtree remains isolated and unaffected
    expect(screen.getByTestId("isolated-sibling")).toHaveTextContent(
      "Sibling stays mounted",
    );

    // Accessible fallback renders with safe copy and ZERO exception/stack/secret leakage
    const fallback = screen.getByTestId("app-error-boundary-fallback");
    expect(fallback).toHaveAttribute("role", "alert");
    expect(fallback).toHaveAttribute("id", "main-content");
    expect(fallback).toHaveAttribute("tabindex", "-1");
    expect(fallback).toHaveTextContent("Something went wrong");
    expect(fallback.textContent ?? "").not.toContain(SENSITIVE_SECRET);
    expect(fallback.textContent ?? "").not.toContain("Internal failure");
    expect(fallback.textContent ?? "").not.toContain("RangeError");
    expect(fallback.textContent ?? "").not.toContain("FaultyChild");

    // Error was reported, not silently swallowed, and our boundary log does not echo the secret
    expect(onErrorSpy).toHaveBeenCalledTimes(1);
    const boundaryLogCalls = consoleErrorSpy.mock.calls.filter(
      (args) =>
        typeof args[0] === "string" &&
        args[0].includes("HookFlow UI error boundary"),
    );
    expect(boundaryLogCalls).toHaveLength(1);
    expect(JSON.stringify(boundaryLogCalls)).not.toContain(SENSITIVE_SECRET);
    expect(boundaryLogCalls[0]?.[1]).toBe("RangeError");

    // Reload action invokes reload callback
    await user.click(
      screen.getByRole("button", { name: "Reload application" }),
    );
    expect(onReloadSpy).toHaveBeenCalledTimes(1);

    // Reset recovery ("Try again") clears error state once fault resolves
    shouldThrow = false;
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(screen.getByTestId("healthy-child")).toHaveTextContent(
      "Recovered content",
    );
    expect(
      screen.queryByTestId("app-error-boundary-fallback"),
    ).not.toBeInTheDocument();
  });
});

describe("Skip to Content & Base CSS (Phase 16F-4 Batch 3)", () => {
  it("provides keyboard-focusable Skip to main content targeting a single #main-content landmark without changing route", async () => {
    const user = userEvent.setup();
    const mockFetch = vi.fn<typeof fetch>().mockImplementation((input) => {
      const url = String(input);
      if (url === "/v1/auth/me") {
        return Promise.resolve(jsonResp(SAMPLE_ME));
      }
      return Promise.resolve(jsonResp({ endpoints: [] }));
    });

    function LocationProbe() {
      const location = useLocation();
      return (
        <span data-testid="location-probe">
          {location.pathname}
          {location.hash}
        </span>
      );
    }

    render(
      <MemoryRouter initialEntries={[`/orgs/${ORG_ID}`]}>
        <AppProviders client={createApiClient({ fetchImpl: mockFetch })}>
          <LocationProbe />
          <AppRoutes />
        </AppProviders>
      </MemoryRouter>,
    );

    // Wait for authenticated AppShell + Org overview to mount
    const mains = await waitFor(() => {
      const found = screen.getAllByRole("main");
      expect(found).toHaveLength(1);
      return found;
    });
    const mainLandmark = mains[0] as HTMLElement;
    expect(mainLandmark).toHaveAttribute("id", "main-content");
    expect(mainLandmark).toHaveAttribute("tabindex", "-1");

    const skipLink = screen.getByRole("link", {
      name: "Skip to main content",
    });
    expect(skipLink).toHaveAttribute("href", "#main-content");
    expect(skipLink).toHaveClass("skip-to-content");

    // First Tab from document body focuses Skip to main content
    await user.tab();
    expect(skipLink).toHaveFocus();

    // Activating the skip link focuses #main-content directly without changing SPA route
    await user.keyboard("{Enter}");
    expect(mainLandmark).toHaveFocus();
    expect(screen.getByTestId("location-probe")).toHaveTextContent(
      `/orgs/${ORG_ID}`,
    );
  });

  it("includes minimal global base CSS rules and imports them from main.tsx", () => {
    const baseCssPath = resolve(process.cwd(), "src/styles/base.css");
    const mainTsxPath = resolve(process.cwd(), "src/main.tsx");
    const css = readFileSync(baseCssPath, "utf8");
    const mainSrc = readFileSync(mainTsxPath, "utf8");

    expect(css).toContain("box-sizing: border-box");
    expect(css).toMatch(/body\s*\{[^}]*margin:\s*0/s);
    expect(css).toContain(":focus-visible");
    expect(css).toContain(".skip-to-content");
    expect(css).toContain(".skip-to-content:focus");
    expect(mainSrc).toContain('import "./styles/base.css";');
  });
});
