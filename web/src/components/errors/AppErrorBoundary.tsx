import { Component, type ErrorInfo, type ReactNode } from "react";

export interface AppErrorBoundaryProps {
  readonly children: ReactNode;
  /**
   * Optional error observer (e.g., for telemetry or tests). The boundary
   * never renders raw exception details, stack traces, or credentials in the UI.
   */
  readonly onError?: (error: Error, errorInfo: ErrorInfo) => void;
  /**
   * Optional reload callback (defaults to `window.location.reload()`).
   */
  readonly onReload?: () => void;
}

interface AppErrorBoundaryState {
  readonly hasError: boolean;
}

/**
 * Top-level React error boundary protecting the HookFlow application tree.
 *
 * - Captures unexpected render/lifecycle errors without silently swallowing them.
 * - Renders a minimal, accessible fallback with explicit recovery actions.
 * - Never exposes exception messages, stack traces, tokens, or internal state
 *   in the DOM.
 */
export class AppErrorBoundary extends Component<
  AppErrorBoundaryProps,
  AppErrorBoundaryState
> {
  override state: AppErrorBoundaryState = { hasError: false };

  static getDerivedStateFromError(): AppErrorBoundaryState {
    return { hasError: true };
  }

  override componentDidCatch(error: Error, errorInfo: ErrorInfo): void {
    // Log only the non-sensitive error class name so unexpected errors are not
    // silently swallowed while avoiding leaking secrets/PII from error messages.
    console.error(
      "HookFlow UI error boundary caught an unexpected render error:",
      error.name || "Error",
    );
    this.props.onError?.(error, errorInfo);
  }

  private readonly handleReload = (): void => {
    if (this.props.onReload !== undefined) {
      this.props.onReload();
      return;
    }
    window.location.reload();
  };

  private readonly handleReset = (): void => {
    this.setState({ hasError: false });
  };

  override render(): ReactNode {
    if (!this.state.hasError) {
      return this.props.children;
    }

    return (
      <main
        id="main-content"
        tabIndex={-1}
        role="alert"
        aria-live="assertive"
        data-testid="app-error-boundary-fallback"
        style={{
          fontFamily: "system-ui, sans-serif",
          maxWidth: "36rem",
          margin: "3rem auto",
          padding: "1.5rem",
          border: "1px solid #d32f2f",
          borderRadius: "6px",
          backgroundColor: "#fdecea",
          color: "#1f2937",
        }}
      >
        <h1 style={{ marginTop: 0, fontSize: "1.4rem", color: "#991b1b" }}>
          Something went wrong
        </h1>
        <p style={{ marginBottom: "1.25rem", lineHeight: 1.5 }}>
          HookFlow encountered an unexpected display error. Reload the page to
          recover.
        </p>
        <div style={{ display: "flex", gap: "0.75rem", flexWrap: "wrap" }}>
          <button
            type="button"
            onClick={this.handleReload}
            style={{
              backgroundColor: "#0b57d0",
              color: "#ffffff",
              border: "none",
              padding: "0.5rem 1rem",
              borderRadius: "4px",
              cursor: "pointer",
              fontWeight: 600,
            }}
          >
            Reload application
          </button>
          <button
            type="button"
            onClick={this.handleReset}
            style={{
              backgroundColor: "#ffffff",
              color: "#1f2937",
              border: "1px solid #9ca3af",
              padding: "0.5rem 1rem",
              borderRadius: "4px",
              cursor: "pointer",
            }}
          >
            Try again
          </button>
        </div>
      </main>
    );
  }
}
