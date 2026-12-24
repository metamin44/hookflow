import { useCallback, useEffect, useId, useRef } from "react";

import { ApiErrorAlert } from "../../components/errors/ApiErrorPrimitives.tsx";

const FOCUSABLE_SELECTOR =
  'button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])';

function getFocusableElements(container: HTMLElement): HTMLElement[] {
  return Array.from(
    container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR),
  ).filter(
    (el) =>
      !el.hasAttribute("disabled") &&
      !el.hidden &&
      el.closest('[hidden], [aria-hidden="true"]') === null &&
      el.tabIndex >= 0,
  );
}

export interface RevokeApiKeyDialogProps {
  readonly open: boolean;
  readonly apiKeyName: string;
  readonly keyPrefix: string;
  readonly isRevoking: boolean;
  readonly error?: unknown;
  readonly onCancel: () => void;
  readonly onConfirm: () => void;
}

/**
 * Accessible confirmation modal for irreversibly revoking an organization API
 * key. Manages focus entry, Tab/Shift+Tab containment, Escape cancellation,
 * and focus restoration.
 */
export function RevokeApiKeyDialog({
  open,
  apiKeyName,
  keyPrefix,
  isRevoking,
  error,
  onCancel,
  onConfirm,
}: RevokeApiKeyDialogProps) {
  const titleId = useId();
  const descriptionId = useId();
  const dialogRef = useRef<HTMLDivElement | null>(null);
  const previousFocusRef = useRef<HTMLElement | null>(null);

  const restorePreviousFocus = useCallback(() => {
    const previous = previousFocusRef.current;
    previousFocusRef.current = null;
    if (previous !== null && previous.isConnected) {
      previous.focus();
    }
  }, []);

  useEffect(() => {
    return () => {
      restorePreviousFocus();
    };
  }, [restorePreviousFocus]);

  useEffect(() => {
    if (!open) {
      restorePreviousFocus();
      return;
    }

    const active = document.activeElement;
    if (
      active instanceof HTMLElement &&
      dialogRef.current !== null &&
      !dialogRef.current.contains(active)
    ) {
      previousFocusRef.current = active;
    }
    dialogRef.current?.focus();

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        if (!isRevoking) {
          event.preventDefault();
          onCancel();
        }
        return;
      }
      if (event.key === "Tab" && dialogRef.current !== null) {
        const focusables = getFocusableElements(dialogRef.current);
        if (focusables.length === 0) {
          event.preventDefault();
          dialogRef.current.focus();
          return;
        }
        const first = focusables[0];
        const last = focusables[focusables.length - 1];
        if (first === undefined || last === undefined) {
          return;
        }
        const current = document.activeElement;
        if (current === null || !dialogRef.current.contains(current)) {
          event.preventDefault();
          (event.shiftKey ? last : first).focus();
          return;
        }
        if (event.shiftKey) {
          if (current === first || current === dialogRef.current) {
            event.preventDefault();
            last.focus();
          }
        } else if (current === last) {
          event.preventDefault();
          first.focus();
        }
      }
    };

    window.addEventListener("keydown", handleKeyDown);
    return () => {
      window.removeEventListener("keydown", handleKeyDown);
    };
  }, [isRevoking, onCancel, open, restorePreviousFocus]);

  if (!open) {
    return null;
  }

  return (
    <div
      data-testid="revoke-api-key-backdrop"
      style={{
        position: "fixed",
        inset: 0,
        backgroundColor: "rgba(0, 0, 0, 0.45)",
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        padding: "1rem",
        zIndex: 1000,
      }}
    >
      <div
        ref={dialogRef}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        aria-describedby={descriptionId}
        tabIndex={-1}
        data-testid="revoke-api-key-dialog"
        style={{
          backgroundColor: "#fff",
          border: "2px solid #c62828",
          borderRadius: "6px",
          padding: "1.25rem",
          width: "100%",
          maxWidth: "32rem",
          boxShadow: "0 8px 24px rgba(0, 0, 0, 0.2)",
        }}
      >
        <h2 id={titleId} style={{ marginTop: 0 }}>
          Revoke API key
        </h2>
        <p id={descriptionId}>
          Revoke <strong>{apiKeyName}</strong> (<code>{keyPrefix}…</code>)?
          This action is <strong>irreversible</strong> and immediately
          invalidates any integrations authenticating with this key.
        </p>

        {error !== undefined && error !== null ? (
          <ApiErrorAlert error={error} title="Unable to revoke API key" />
        ) : null}

        <div
          style={{
            display: "flex",
            gap: "0.75rem",
            justifyContent: "flex-end",
            marginTop: "1rem",
          }}
        >
          <button type="button" disabled={isRevoking} onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            disabled={isRevoking}
            onClick={onConfirm}
            style={{
              backgroundColor: "#c62828",
              color: "#fff",
              border: "1px solid #b71c1c",
              padding: "0.45rem 0.9rem",
              borderRadius: "4px",
              cursor: isRevoking ? "not-allowed" : "pointer",
            }}
          >
            {isRevoking ? "Revoking…" : "Confirm revoke"}
          </button>
        </div>
      </div>
    </div>
  );
}
