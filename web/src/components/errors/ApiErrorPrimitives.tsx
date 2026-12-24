import { isApiError, parseRetryAfterSeconds } from "../../lib/api/index.ts";

export interface RequestIdBadgeProps {
  readonly requestId: string | undefined;
}

/**
 * Displays the correlated X-Request-Id returned by the HookFlow API when present.
 */
export function RequestIdBadge({ requestId }: RequestIdBadgeProps) {
  if (requestId === undefined || requestId.trim() === "") {
    return null;
  }
  return (
    <p
      data-testid="api-request-id"
      style={{ margin: "0.35rem 0 0", fontSize: "0.85rem", color: "#555" }}
    >
      Request ID: <code>{requestId}</code>
    </p>
  );
}

/**
 * Extracts a field-level RFC 9457 validation error message when the ApiError
 * targets fieldName.
 */
export function getFieldErrorMessage(
  error: unknown,
  fieldName: string,
): string | undefined {
  if (!isApiError(error)) {
    return undefined;
  }
  if (error.field !== fieldName) {
    return undefined;
  }
  const detail = error.detail.trim();
  return detail === "" ? undefined : detail;
}

export interface FieldErrorTextProps {
  readonly id?: string;
  readonly error?: unknown;
  readonly field?: string;
  readonly message?: string;
}

/**
 * Accessible inline validation message for form fields. Pair its `id` with
 * `aria-describedby` and `aria-invalid` on the corresponding input control.
 */
export function FieldErrorText({
  id,
  error,
  field,
  message,
}: FieldErrorTextProps) {
  const resolved =
    message !== undefined && message.trim() !== ""
      ? message
      : field !== undefined
        ? getFieldErrorMessage(error, field)
        : undefined;

  if (resolved === undefined) {
    return null;
  }

  return (
    <p
      id={id}
      role="alert"
      data-field-error={field}
      style={{
        color: "#b71c1c",
        fontSize: "0.875rem",
        margin: "0.25rem 0 0",
      }}
    >
      {resolved}
    </p>
  );
}

export interface RateLimitNoticeProps {
  readonly retryAfterSeconds?: number;
  readonly retryAfter?: string;
  readonly detail?: string;
  readonly requestId?: string;
  readonly onDismiss?: () => void;
}

function formatRetryWaitMessage(
  retryAfterSeconds: number | undefined,
  retryAfter: string | undefined,
): string {
  if (retryAfterSeconds !== undefined && Number.isFinite(retryAfterSeconds)) {
    if (retryAfterSeconds > 0) {
      const unit = retryAfterSeconds === 1 ? "second" : "seconds";
      return `Wait ${retryAfterSeconds} ${unit} before trying again.`;
    }
    return "Wait briefly before trying again.";
  }

  const trimmedRaw = retryAfter?.trim();
  if (trimmedRaw !== undefined && trimmedRaw !== "") {
    if (/^\d+$/.test(trimmedRaw)) {
      const parsedSeconds = parseRetryAfterSeconds(trimmedRaw);
      if (parsedSeconds !== undefined && parsedSeconds > 0) {
        const unit = parsedSeconds === 1 ? "second" : "seconds";
        return `Wait ${parsedSeconds} ${unit} before trying again.`;
      }
      return "Wait briefly before trying again.";
    }
    if (!Number.isNaN(Date.parse(trimmedRaw))) {
      const parsedSeconds = parseRetryAfterSeconds(trimmedRaw);
      if (parsedSeconds !== undefined && parsedSeconds > 0) {
        return `Wait until ${trimmedRaw} before trying again.`;
      }
      return "Wait briefly before trying again.";
    }
  }

  return "Wait briefly before trying again.";
}

/**
 * Displays HTTP 429 rate-limit feedback using the parsed Retry-After header.
 * Never triggers automatic retries.
 */
export function RateLimitNotice({
  retryAfterSeconds,
  retryAfter,
  detail,
  requestId,
  onDismiss,
}: RateLimitNoticeProps) {
  const waitMessage = formatRetryWaitMessage(retryAfterSeconds, retryAfter);

  return (
    <div
      role="alert"
      aria-live="assertive"
      data-testid="rate-limit-notice"
      style={{
        padding: "0.85rem 1rem",
        border: "1px solid #d97706",
        backgroundColor: "#fffbeb",
        borderRadius: "4px",
        marginBlock: "0.75rem",
      }}
    >
      <div
        style={{
          display: "flex",
          justifyContent: "space-between",
          alignItems: "flex-start",
          gap: "0.75rem",
        }}
      >
        <div>
          <strong>Too many requests</strong>
          <p style={{ margin: "0.35rem 0 0" }}>
            {detail !== undefined && detail.trim() !== ""
              ? `${detail} ${waitMessage}`
              : `Rate limit reached. ${waitMessage}`}
          </p>
          <RequestIdBadge requestId={requestId} />
        </div>
        {onDismiss !== undefined ? (
          <button
            type="button"
            onClick={onDismiss}
            aria-label="Dismiss rate limit notice"
          >
            Dismiss
          </button>
        ) : null}
      </div>
    </div>
  );
}

export interface PreconditionConflictBannerProps {
  readonly detail?: string;
  readonly requestId?: string;
  readonly onReload?: () => void;
  readonly reloadLabel?: string;
  readonly isReloading?: boolean;
  readonly onDismiss?: () => void;
}

/**
 * Displays HTTP 412 Precondition Failed feedback when a resource's strong ETag
 * has changed concurrently. Offers an explicit manual reload action rather than
 * silently overwriting or auto-retrying.
 */
export function PreconditionConflictBanner({
  detail,
  requestId,
  onReload,
  reloadLabel = "Reload latest version",
  isReloading = false,
  onDismiss,
}: PreconditionConflictBannerProps) {
  return (
    <div
      role="alert"
      aria-live="assertive"
      data-testid="precondition-conflict-banner"
      style={{
        padding: "0.85rem 1rem",
        border: "1px solid #c2410c",
        backgroundColor: "#fff7ed",
        borderRadius: "4px",
        marginBlock: "0.75rem",
      }}
    >
      <div
        style={{
          display: "flex",
          justifyContent: "space-between",
          alignItems: "flex-start",
          gap: "0.75rem",
        }}
      >
        <div>
          <strong>Resource was modified</strong>
          <p style={{ margin: "0.35rem 0 0" }}>
            {detail !== undefined && detail.trim() !== ""
              ? detail
              : "This resource changed since you loaded it. Reload the latest version before applying your changes."}
          </p>
          <RequestIdBadge requestId={requestId} />
          {onReload !== undefined ? (
            <div style={{ marginTop: "0.65rem" }}>
              <button
                type="button"
                disabled={isReloading}
                onClick={onReload}
              >
                {isReloading ? "Reloading…" : reloadLabel}
              </button>
            </div>
          ) : null}
        </div>
        {onDismiss !== undefined ? (
          <button
            type="button"
            onClick={onDismiss}
            aria-label="Dismiss conflict notice"
          >
            Dismiss
          </button>
        ) : null}
      </div>
    </div>
  );
}

export interface ApiErrorAlertProps {
  readonly error: unknown;
  readonly title?: string;
  readonly fallbackMessage?: string;
  readonly onReloadConflict?: () => void;
  readonly isReloadingConflict?: boolean;
  readonly onRetry?: () => void;
  readonly retryLabel?: string;
  readonly onDismiss?: () => void;
}

const DEFAULT_FALLBACK_MESSAGE =
  "Unable to complete the request. Please try again.";

/**
 * Shared RFC 9457 Problem Details error banner. Automatically routes HTTP 429
 * to RateLimitNotice and HTTP 412 to PreconditionConflictBanner, displays
 * field-level context and X-Request-Id when available, and never leaks raw
 * unexpected error payloads or performs automatic retries.
 */
export function ApiErrorAlert({
  error,
  title,
  fallbackMessage = DEFAULT_FALLBACK_MESSAGE,
  onReloadConflict,
  isReloadingConflict = false,
  onRetry,
  retryLabel = "Try again",
  onDismiss,
}: ApiErrorAlertProps) {
  if (error === null || error === undefined) {
    return null;
  }

  if (isApiError(error)) {
    if (error.status === 429) {
      return (
        <RateLimitNotice
          {...(error.headers.retryAfterSeconds !== undefined
            ? { retryAfterSeconds: error.headers.retryAfterSeconds }
            : {})}
          {...(error.headers.retryAfter !== undefined
            ? { retryAfter: error.headers.retryAfter }
            : {})}
          {...(error.isProblemDetails ? { detail: error.detail } : {})}
          {...(error.headers.requestId !== undefined
            ? { requestId: error.headers.requestId }
            : {})}
          {...(onDismiss !== undefined ? { onDismiss } : {})}
        />
      );
    }

    if (error.status === 412) {
      return (
        <PreconditionConflictBanner
          {...(error.isProblemDetails ? { detail: error.detail } : {})}
          {...(error.headers.requestId !== undefined
            ? { requestId: error.headers.requestId }
            : {})}
          {...(onReloadConflict !== undefined
            ? { onReload: onReloadConflict }
            : {})}
          isReloading={isReloadingConflict}
          {...(onDismiss !== undefined ? { onDismiss } : {})}
        />
      );
    }

    const safeHeading =
      title ??
      (error.isProblemDetails && error.title.trim() !== ""
        ? error.title
        : error.kind === "network"
          ? "Network error"
          : "Request failed");

    const safeDetail =
      error.isProblemDetails ||
      error.kind === "network" ||
      error.kind === "invalid_response"
        ? error.detail || fallbackMessage
        : fallbackMessage;

    return (
      <div
        role="alert"
        aria-live="assertive"
        data-testid="api-error-alert"
        style={{
          padding: "0.85rem 1rem",
          border: "1px solid #d32f2f",
          backgroundColor: "#fdecea",
          borderRadius: "4px",
          marginBlock: "0.75rem",
        }}
      >
        <div
          style={{
            display: "flex",
            justifyContent: "space-between",
            alignItems: "flex-start",
            gap: "0.75rem",
          }}
        >
          <div>
            <strong>{safeHeading}</strong>
            <p style={{ margin: "0.35rem 0 0" }}>{safeDetail}</p>
            {error.field !== undefined ? (
              <p
                data-testid="api-error-field"
                style={{ margin: "0.25rem 0 0", fontSize: "0.875rem" }}
              >
                Field: <code>{error.field}</code>
              </p>
            ) : null}
            <RequestIdBadge requestId={error.headers.requestId} />
            {onRetry !== undefined ? (
              <div style={{ marginTop: "0.65rem" }}>
                <button type="button" onClick={onRetry}>
                  {retryLabel}
                </button>
              </div>
            ) : null}
          </div>
          {onDismiss !== undefined ? (
            <button
              type="button"
              onClick={onDismiss}
              aria-label="Dismiss error"
            >
              Dismiss
            </button>
          ) : null}
        </div>
      </div>
    );
  }

  // Non-ApiError unknown exceptions: render static fallback without leaking raw internals.
  return (
    <div
      role="alert"
      aria-live="assertive"
      data-testid="api-error-alert"
      style={{
        padding: "0.85rem 1rem",
        border: "1px solid #d32f2f",
        backgroundColor: "#fdecea",
        borderRadius: "4px",
        marginBlock: "0.75rem",
      }}
    >
      <div
        style={{
          display: "flex",
          justifyContent: "space-between",
          alignItems: "flex-start",
          gap: "0.75rem",
        }}
      >
        <div>
          <strong>{title ?? "Unexpected error"}</strong>
          <p style={{ margin: "0.35rem 0 0" }}>{fallbackMessage}</p>
          {onRetry !== undefined ? (
            <div style={{ marginTop: "0.65rem" }}>
              <button type="button" onClick={onRetry}>
                {retryLabel}
              </button>
            </div>
          ) : null}
        </div>
        {onDismiss !== undefined ? (
          <button type="button" onClick={onDismiss} aria-label="Dismiss error">
            Dismiss
          </button>
        ) : null}
      </div>
    </div>
  );
}
