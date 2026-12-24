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

export interface DeleteEndpointDialogProps {
  readonly open: boolean;
  readonly endpointName: string;
  readonly isDeleting: boolean;
  readonly error?: unknown;
  readonly onCancel: () => void;
  readonly onConfirm: () => void;
}

/**
 * Accessible confirmation modal for soft-deleting a webhook endpoint.
 * Manages focus entry, Tab/Shift+Tab containment, Escape cancellation, and
 * focus restoration.
 */
export function DeleteEndpointDialog({
  open,
  endpointName,
  isDeleting,
  error,
  onCancel,
  onConfirm,
}: DeleteEndpointDialogProps) {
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
        if (!isDeleting) {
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
  }, [isDeleting, onCancel, open, restorePreviousFocus]);

  if (!open) {
    return null;
  }

  return (
    <div
      data-testid="delete-endpoint-backdrop"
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
        data-testid="delete-endpoint-dialog"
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
          Delete endpoint?
        </h2>
        <p id={descriptionId}>
          Are you sure you want to delete <strong>{endpointName}</strong>? This
          soft-deletes the endpoint so it stops receiving new events while
          preserving existing delivery history snapshots.
        </p>

        <ApiErrorAlert error={error} />

        <div
          style={{
            display: "flex",
            gap: "0.75rem",
            justifyContent: "flex-end",
            marginTop: "1rem",
          }}
        >
          <button type="button" disabled={isDeleting} onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            disabled={isDeleting}
            onClick={onConfirm}
            style={{
              backgroundColor: "#c62828",
              color: "#fff",
              border: "none",
              padding: "0.45rem 0.9rem",
              borderRadius: "4px",
              cursor: isDeleting ? "not-allowed" : "pointer",
            }}
          >
            {isDeleting ? "Deleting…" : "Confirm delete"}
          </button>
        </div>
      </div>
    </div>
  );
}
