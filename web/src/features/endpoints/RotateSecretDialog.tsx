import { useCallback, useEffect, useId, useRef } from "react";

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

export interface RotateSecretDialogProps {
  readonly open: boolean;
  readonly endpointName: string;
  readonly isRotating: boolean;
  readonly onCancel: () => void;
  readonly onConfirm: () => void;
}

/**
 * Accessible explicit-confirmation modal required before rotating an endpoint's
 * signing secret. Explains immediate replacement semantics, existing-delivery
 * snapshot preservation, and one-time plaintext disclosure.
 */
export function RotateSecretDialog({
  open,
  endpointName,
  isRotating,
  onCancel,
  onConfirm,
}: RotateSecretDialogProps) {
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
        if (!isRotating) {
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
  }, [isRotating, onCancel, open, restorePreviousFocus]);

  if (!open) {
    return null;
  }

  return (
    <div
      data-testid="rotate-secret-backdrop"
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
        data-testid="rotate-secret-dialog"
        style={{
          backgroundColor: "#fff",
          border: "2px solid #c2410c",
          borderRadius: "6px",
          padding: "1.25rem",
          width: "100%",
          maxWidth: "34rem",
          boxShadow: "0 8px 24px rgba(0, 0, 0, 0.2)",
        }}
      >
        <h2 id={titleId} style={{ marginTop: 0 }}>
          Rotate signing secret?
        </h2>
        <div id={descriptionId}>
          <p style={{ marginTop: 0 }}>
            You are about to rotate the webhook signing secret for{" "}
            <strong>{endpointName}</strong>:
          </p>
          <ul style={{ paddingLeft: "1.25rem", marginBottom: "0.75rem" }}>
            <li>
              <strong>Immediate cutover:</strong> New deliveries will be signed
              with the new secret immediately.
            </li>
            <li>
              <strong>Existing deliveries preserved:</strong> Already-created
              deliveries retain their previously snapshotted signing secret.
            </li>
            <li>
              <strong>One-time disclosure:</strong> The new plaintext secret is
              shown only once and cannot be retrieved again after dismissal.
            </li>
          </ul>
        </div>

        <div
          style={{
            display: "flex",
            gap: "0.75rem",
            justifyContent: "flex-end",
            marginTop: "1rem",
          }}
        >
          <button type="button" disabled={isRotating} onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            disabled={isRotating}
            onClick={onConfirm}
            style={{
              backgroundColor: "#c2410c",
              color: "#fff",
              border: "none",
              padding: "0.45rem 0.9rem",
              borderRadius: "4px",
              cursor: isRotating ? "not-allowed" : "pointer",
            }}
          >
            {isRotating ? "Rotating…" : "Confirm rotation"}
          </button>
        </div>
      </div>
    </div>
  );
}
