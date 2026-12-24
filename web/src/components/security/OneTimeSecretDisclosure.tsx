import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";

interface TransientSecretRecord {
  readonly value: string;
  readonly sessionEpoch: number;
  readonly organizationId: string | undefined;
}

export interface TransientSecretHandle {
  readonly secret: string | null;
  readonly revealSecret: (value: string) => boolean;
  readonly clearSecret: () => void;
}

/**
 * Stores a one-time secret strictly in transient React state, automatically
 * wiping it on dismiss, unmount, logout, session rotation, or organization
 * transition. Never writes to QueryClient cache, URLs, or browser storage.
 */
export function useTransientSecret(): TransientSecretHandle {
  const { status, sessionEpoch, isLoggingOut } = useAuth();
  const { activeOrganizationId, isTransitioning } = useOrganization();

  const [record, setRecord] = useState<TransientSecretRecord | null>(null);

  const isSessionActive =
    status === "authenticated" && !isLoggingOut && !isTransitioning;

  const isRecordValid =
    record !== null &&
    isSessionActive &&
    record.sessionEpoch === sessionEpoch &&
    record.organizationId === activeOrganizationId;

  useEffect(() => {
    if (record !== null && !isRecordValid) {
      setRecord(null);
    }
  }, [isRecordValid, record]);

  useEffect(() => {
    return () => {
      setRecord(null);
    };
  }, []);

  const revealSecret = useCallback(
    (value: string): boolean => {
      if (value === "" || !isSessionActive) {
        setRecord(null);
        return false;
      }
      setRecord({
        value,
        sessionEpoch,
        organizationId: activeOrganizationId,
      });
      return true;
    },
    [activeOrganizationId, isSessionActive, sessionEpoch],
  );

  const clearSecret = useCallback(() => {
    setRecord(null);
  }, []);

  return {
    secret: isRecordValid ? record.value : null,
    revealSecret,
    clearSecret,
  };
}

export interface OneTimeSecretDisclosureProps {
  readonly secret: string | null | undefined;
  readonly onDismiss: () => void;
  readonly title?: string;
  readonly label?: string;
  readonly warningMessage?: string;
  readonly dismissLabel?: string;
}

/**
 * Non-secret session/organization binding metadata. Plaintext secret material
 * is never duplicated into internal component state (F16F3A1-01).
 */
interface DisclosureBinding {
  readonly boundEpoch: number;
  readonly boundOrganizationId: string | undefined;
}

const DEFAULT_TITLE = "Save your secret now";
const DEFAULT_LABEL = "One-time secret";
const DEFAULT_WARNING =
  "This secret is displayed only once and cannot be retrieved again after you dismiss this notice. Store it securely before closing.";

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

/**
 * Accessible modal dialog for displaying a newly created or rotated one-time
 * secret from transient React state only. Retains zero internal copy of the
 * secret after dismissal or context invalidation, guards asynchronous
 * clipboard promises against post-dismiss completion, and manages modal focus
 * entry, keyboard Tab containment, Escape dismissal, and focus restoration.
 */
export function OneTimeSecretDisclosure({
  secret,
  onDismiss,
  title = DEFAULT_TITLE,
  label = DEFAULT_LABEL,
  warningMessage = DEFAULT_WARNING,
  dismissLabel = "I have saved this secret",
}: OneTimeSecretDisclosureProps) {
  const { status, sessionEpoch, isLoggingOut } = useAuth();
  const { activeOrganizationId, isTransitioning } = useOrganization();

  const titleId = useId();
  const warningId = useId();
  const inputId = useId();

  const normalizedProp =
    secret !== undefined && secret !== null && secret !== "" ? secret : null;
  const hasSecretProp = normalizedProp !== null;

  const isSessionActive =
    status === "authenticated" && !isLoggingOut && !isTransitioning;

  const [binding, setBinding] = useState<DisclosureBinding | null>(() =>
    hasSecretProp && isSessionActive
      ? {
          boundEpoch: sessionEpoch,
          boundOrganizationId: activeOrganizationId,
        }
      : null,
  );
  const [dismissed, setDismissed] = useState(false);
  const [copyStatus, setCopyStatus] = useState<"idle" | "copied" | "failed">(
    "idle",
  );
  const [isMasked, setIsMasked] = useState(false);

  const mountedRef = useRef(false);
  const copyGenerationRef = useRef(0);
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const onDismissRef = useRef(onDismiss);
  const dialogRef = useRef<HTMLDivElement | null>(null);
  const previousFocusRef = useRef<HTMLElement | null>(null);

  useLayoutEffect(() => {
    onDismissRef.current = onDismiss;
  }, [onDismiss]);

  const clearCopyTimer = useCallback(() => {
    if (copyTimerRef.current !== null) {
      clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
  }, []);

  const invalidatePendingCopy = useCallback(() => {
    copyGenerationRef.current += 1;
    clearCopyTimer();
  }, [clearCopyTimer]);

  const restorePreviousFocus = useCallback(() => {
    const previous = previousFocusRef.current;
    previousFocusRef.current = null;
    if (previous !== null && previous.isConnected) {
      previous.focus();
    }
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      copyGenerationRef.current += 1;
      clearCopyTimer();
      restorePreviousFocus();
    };
  }, [clearCopyTimer, restorePreviousFocus]);

  // Determine whether the current disclosure is valid for the active session
  // and organization without copying the secret into component state.
  const effectiveBinding: DisclosureBinding | null =
    !hasSecretProp || dismissed
      ? null
      : binding !== null
        ? binding
        : isSessionActive
          ? {
              boundEpoch: sessionEpoch,
              boundOrganizationId: activeOrganizationId,
            }
          : null;

  const isBoundContextCurrent =
    effectiveBinding !== null &&
    isSessionActive &&
    effectiveBinding.boundEpoch === sessionEpoch &&
    effectiveBinding.boundOrganizationId === activeOrganizationId;

  const activeSecret = isBoundContextCurrent ? normalizedProp : null;

  // Commit non-secret binding metadata when a fresh secret opens, synchronously
  // invalidate pending clipboard operations when context becomes invalid, and
  // reset dismissal state once the parent clears the secret prop.
  useLayoutEffect(() => {
    if (!hasSecretProp) {
      invalidatePendingCopy();
      setBinding(null);
      setDismissed(false);
      setCopyStatus("idle");
      setIsMasked(false);
      return;
    }
    if (!dismissed && !isBoundContextCurrent) {
      invalidatePendingCopy();
      return;
    }
    if (!dismissed && binding === null && isSessionActive) {
      setBinding({
        boundEpoch: sessionEpoch,
        boundOrganizationId: activeOrganizationId,
      });
      setCopyStatus("idle");
      setIsMasked(false);
    }
  }, [
    activeOrganizationId,
    binding,
    dismissed,
    hasSecretProp,
    invalidatePendingCopy,
    isBoundContextCurrent,
    isSessionActive,
    sessionEpoch,
  ]);

  // Automatically invalidate and notify parent if session/org transitions or
  // if a secret arrives while the session is inactive/transitioning.
  useEffect(() => {
    if (!hasSecretProp || dismissed) {
      return;
    }
    if (!isBoundContextCurrent) {
      invalidatePendingCopy();
      setBinding(null);
      setDismissed(true);
      setCopyStatus("idle");
      setIsMasked(false);
      onDismissRef.current();
    }
  }, [dismissed, hasSecretProp, invalidatePendingCopy, isBoundContextCurrent]);

  const handleDismiss = useCallback(() => {
    invalidatePendingCopy();
    setBinding(null);
    setDismissed(true);
    setCopyStatus("idle");
    setIsMasked(false);
    restorePreviousFocus();
    onDismissRef.current();
  }, [invalidatePendingCopy, restorePreviousFocus]);

  // Modal focus entry on open, Tab focus containment, Escape dismissal, and
  // focus restoration when closed.
  useEffect(() => {
    if (activeSecret === null) {
      restorePreviousFocus();
      return;
    }

    const activeElement = document.activeElement;
    if (
      activeElement instanceof HTMLElement &&
      dialogRef.current !== null &&
      !dialogRef.current.contains(activeElement)
    ) {
      previousFocusRef.current = activeElement;
    }
    dialogRef.current?.focus();

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        handleDismiss();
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
  }, [activeSecret, handleDismiss, restorePreviousFocus]);

  const handleCopy = async () => {
    const secretToCopy = activeSecret;
    if (secretToCopy === null) {
      return;
    }
    clearCopyTimer();
    const generation = copyGenerationRef.current + 1;
    copyGenerationRef.current = generation;

    const clipboard = globalThis.navigator?.clipboard;
    if (clipboard === undefined || typeof clipboard.writeText !== "function") {
      if (mountedRef.current && copyGenerationRef.current === generation) {
        setCopyStatus("failed");
      }
      return;
    }

    try {
      await clipboard.writeText(secretToCopy);
      if (!mountedRef.current || copyGenerationRef.current !== generation) {
        return;
      }
      setCopyStatus("copied");
      copyTimerRef.current = setTimeout(() => {
        copyTimerRef.current = null;
        if (!mountedRef.current || copyGenerationRef.current !== generation) {
          return;
        }
        setCopyStatus("idle");
      }, 3000);
    } catch {
      if (!mountedRef.current || copyGenerationRef.current !== generation) {
        return;
      }
      setCopyStatus("failed");
    }
  };

  if (activeSecret === null) {
    return null;
  }

  return (
    <div
      data-testid="one-time-secret-backdrop"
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
        aria-describedby={warningId}
        tabIndex={-1}
        data-testid="one-time-secret-disclosure"
        style={{
          border: "2px solid #c58b00",
          backgroundColor: "#fffdf4",
          padding: "1.25rem",
          borderRadius: "6px",
          width: "100%",
          maxWidth: "42rem",
          boxShadow: "0 8px 24px rgba(0, 0, 0, 0.2)",
        }}
      >
        <h2 id={titleId} style={{ marginTop: 0 }}>
          {title}
        </h2>
        <p id={warningId} role="alert" style={{ color: "#7a4f01" }}>
          {warningMessage}
        </p>

        <div style={{ marginBlock: "0.75rem" }}>
          <label
            htmlFor={inputId}
            style={{ display: "block", fontWeight: 600 }}
          >
            {label}
          </label>
          <div
            style={{
              display: "flex",
              gap: "0.5rem",
              alignItems: "center",
              marginTop: "0.35rem",
              flexWrap: "wrap",
            }}
          >
            <input
              id={inputId}
              type={isMasked ? "password" : "text"}
              value={activeSecret}
              readOnly
              autoComplete="off"
              spellCheck={false}
              aria-label={label}
              data-testid="one-time-secret-value"
              style={{
                fontFamily: "monospace",
                flex: "1 1 20rem",
                padding: "0.45rem",
              }}
            />
            <button
              type="button"
              onClick={() => setIsMasked((prev) => !prev)}
              aria-pressed={isMasked}
            >
              {isMasked ? "Show secret" : "Hide secret"}
            </button>
            <button type="button" onClick={() => void handleCopy()}>
              Copy secret
            </button>
          </div>
        </div>

        {copyStatus === "copied" ? (
          <p role="status" aria-live="polite" style={{ color: "#1b5e20" }}>
            Secret copied to clipboard.
          </p>
        ) : null}
        {copyStatus === "failed" ? (
          <p role="alert" style={{ color: "#b71c1c" }}>
            Unable to copy automatically. Select the field and copy manually.
          </p>
        ) : null}

        <div style={{ marginTop: "1rem" }}>
          <button type="button" onClick={handleDismiss}>
            {dismissLabel}
          </button>
        </div>
      </div>
    </div>
  );
}
