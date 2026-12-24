import { isApiError, type ApiError } from "../../lib/api/index.ts";

export function BootstrapLoadingScreen() {
  return (
    <main
      role="status"
      aria-live="polite"
      style={{ fontFamily: "system-ui, sans-serif", padding: "2rem" }}
    >
      <h1>HookFlow</h1>
      <p>Checking session…</p>
    </main>
  );
}

export interface BootstrapErrorScreenProps {
  readonly error: ApiError | unknown;
  readonly onRetry: () => void;
}

export function BootstrapErrorScreen({
  error,
  onRetry,
}: BootstrapErrorScreenProps) {
  const apiError = isApiError(error) ? error : undefined;
  const detail =
    apiError?.detail ||
    "The HookFlow API is currently unreachable. Your session was not signed out.";
  const requestId = apiError?.headers?.requestId;

  return (
    <main
      role="alert"
      style={{
        fontFamily: "system-ui, sans-serif",
        padding: "2rem",
        maxWidth: "34rem",
      }}
    >
      <h1>HookFlow</h1>
      <h2>Unable to verify session</h2>
      <p>{detail}</p>
      {requestId !== undefined ? <p>Request ID: {requestId}</p> : null}
      <button type="button" onClick={onRetry}>
        Retry
      </button>
    </main>
  );
}
