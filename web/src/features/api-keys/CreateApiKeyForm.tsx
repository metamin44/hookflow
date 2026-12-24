import { useId, useState, type FormEvent } from "react";

import {
  ApiErrorAlert,
  FieldErrorText,
} from "../../components/errors/ApiErrorPrimitives.tsx";
import {
  API_KEY_SCOPE_DEFINITIONS,
  isSupportedApiKeyScope,
  type ApiKeyScope,
  type CreateApiKeyRequest,
} from "../../lib/api/apiKeys.ts";
import { isApiError } from "../../lib/api/index.ts";

export type ApiKeyExpiryPreset = "never" | "30d" | "90d" | "1y" | "custom";

export interface CreateApiKeyFormValues {
  readonly name: string;
  readonly scopes: readonly ApiKeyScope[];
  readonly expiryPreset: ApiKeyExpiryPreset;
  readonly customExpiresAt: string;
}

export interface CreateApiKeyValidationErrors {
  readonly name?: string | undefined;
  readonly scopes?: string | undefined;
  readonly expires_at?: string | undefined;
}

const MS_PER_DAY = 86_400_000;
const DATETIME_LOCAL_PATTERN =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?$/;

function hasAsciiControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      return true;
    }
  }
  return false;
}

/**
 * Resolves the selected expiry preset or `datetime-local` input into a UTC
 * RFC 3339 timestamp string (or `undefined` when "never" is selected).
 */
export function resolveApiKeyExpiresAt(
  preset: ApiKeyExpiryPreset,
  customDateTimeLocal: string,
  referenceTime: Date | number,
): { readonly expiresAt?: string; readonly error?: string } {
  const refMs =
    typeof referenceTime === "number" ? referenceTime : referenceTime.getTime();
  if (!Number.isFinite(refMs)) {
    return { error: "Unable to validate expiration time." };
  }

  switch (preset) {
    case "never":
      return {};
    case "30d":
      return { expiresAt: new Date(refMs + 30 * MS_PER_DAY).toISOString() };
    case "90d":
      return { expiresAt: new Date(refMs + 90 * MS_PER_DAY).toISOString() };
    case "1y":
      return { expiresAt: new Date(refMs + 365 * MS_PER_DAY).toISOString() };
    case "custom": {
      const trimmed = customDateTimeLocal.trim();
      if (trimmed === "") {
        return {
          error: "Enter a future expiration date and time, or choose a preset.",
        };
      }
      const match = DATETIME_LOCAL_PATTERN.exec(trimmed);
      if (match === null) {
        return { error: "Enter a valid expiration date and time." };
      }
      const year = Number(match[1]);
      const month = Number(match[2]);
      const day = Number(match[3]);
      const hour = Number(match[4]);
      const minute = Number(match[5]);
      const second = match[6] !== undefined ? Number(match[6]) : 0;

      if (
        month < 1 ||
        month > 12 ||
        day < 1 ||
        day > 31 ||
        hour > 23 ||
        minute > 59 ||
        second > 59
      ) {
        return { error: "Enter a valid expiration date and time." };
      }

      const localDate = new Date(
        year,
        month - 1,
        day,
        hour,
        minute,
        second,
        0,
      );
      const parsedMs = localDate.getTime();
      if (
        !Number.isFinite(parsedMs) ||
        localDate.getFullYear() !== year ||
        localDate.getMonth() !== month - 1 ||
        localDate.getDate() !== day ||
        localDate.getHours() !== hour ||
        localDate.getMinutes() !== minute ||
        localDate.getSeconds() !== second
      ) {
        return { error: "Enter a valid expiration date and time." };
      }
      if (parsedMs <= refMs) {
        return { error: "Expiration must be in the future." };
      }
      return { expiresAt: localDate.toISOString() };
    }
  }
}

/**
 * Client-side UX validation mirroring backend rules without replacing
 * authoritative backend enforcement.
 */
export function validateCreateApiKeyForm(
  values: CreateApiKeyFormValues,
  referenceTime: Date | number,
): {
  readonly errors: CreateApiKeyValidationErrors;
  readonly payload?: CreateApiKeyRequest;
} {
  const errors: {
    name?: string;
    scopes?: string;
    expires_at?: string;
  } = {};

  const trimmedName = values.name.trim();
  const runeCount = Array.from(trimmedName).length;
  if (runeCount < 1 || runeCount > 80) {
    errors.name = "Name must be between 1 and 80 characters.";
  } else if (hasAsciiControlChars(trimmedName)) {
    errors.name = "Name must not contain control characters.";
  }

  const validScopes = values.scopes.filter((scope) =>
    isSupportedApiKeyScope(scope),
  );
  if (validScopes.length === 0) {
    errors.scopes = "Select at least one API key scope.";
  }

  const expiryResult = resolveApiKeyExpiresAt(
    values.expiryPreset,
    values.customExpiresAt,
    referenceTime,
  );
  if (expiryResult.error !== undefined) {
    errors.expires_at = expiryResult.error;
  }

  if (
    errors.name !== undefined ||
    errors.scopes !== undefined ||
    errors.expires_at !== undefined
  ) {
    return { errors };
  }

  const payload: CreateApiKeyRequest = {
    name: trimmedName,
    scopes: [...validScopes],
    ...(expiryResult.expiresAt !== undefined
      ? { expires_at: expiryResult.expiresAt }
      : {}),
  };

  return { errors: {}, payload };
}

export interface CreateApiKeyFormProps {
  readonly isSubmitting: boolean;
  readonly error?: unknown;
  readonly onSubmit: (payload: CreateApiKeyRequest) => void;
  readonly onCancel: () => void;
  readonly onDismissError?: () => void;
  /** Optional clock override for deterministic tests. */
  readonly now?: () => number;
}

export function CreateApiKeyForm({
  isSubmitting,
  error,
  onSubmit,
  onCancel,
  onDismissError,
  now = Date.now,
}: CreateApiKeyFormProps) {
  const nameInputId = useId();
  const nameErrorId = useId();
  const scopesErrorId = useId();
  const expiryPresetId = useId();
  const customExpiryId = useId();
  const expiryErrorId = useId();

  const [name, setName] = useState("");
  const [selectedScopes, setSelectedScopes] = useState<readonly ApiKeyScope[]>(
    [],
  );
  const [expiryPreset, setExpiryPreset] = useState<ApiKeyExpiryPreset>("never");
  const [customExpiresAt, setCustomExpiresAt] = useState("");
  const [clientErrors, setClientErrors] =
    useState<CreateApiKeyValidationErrors>({});

  const toggleScope = (scope: ApiKeyScope) => {
    setSelectedScopes((prev) =>
      prev.includes(scope)
        ? prev.filter((item) => item !== scope)
        : [...prev, scope],
    );
    setClientErrors((prev) =>
      prev.scopes !== undefined ? { ...prev, scopes: undefined } : prev,
    );
  };

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (isSubmitting) {
      return;
    }

    const result = validateCreateApiKeyForm(
      {
        name,
        scopes: selectedScopes,
        expiryPreset,
        customExpiresAt,
      },
      now(),
    );

    if (result.payload === undefined) {
      setClientErrors(result.errors);
      return;
    }

    setClientErrors({});
    onSubmit(result.payload);
  };

  const nameConflictMessage =
    isApiError(error) &&
    error.status === 409 &&
    error.code === "api_key_name_conflict"
      ? error.detail || "An active API key with this name already exists."
      : undefined;

  const hasNameError =
    clientErrors.name !== undefined ||
    nameConflictMessage !== undefined ||
    (isApiError(error) && error.field === "name");
  const hasScopesError =
    clientErrors.scopes !== undefined ||
    (isApiError(error) && error.field === "scopes");
  const hasExpiryError =
    clientErrors.expires_at !== undefined ||
    (isApiError(error) && error.field === "expires_at");

  const showTopLevelError =
    error !== undefined &&
    error !== null &&
    nameConflictMessage === undefined &&
    !(
      isApiError(error) &&
      (error.field === "name" ||
        error.field === "scopes" ||
        error.field === "expires_at")
    );

  return (
    <form
      onSubmit={handleSubmit}
      noValidate
      aria-label="Create API key form"
      data-testid="create-api-key-form"
    >
      {showTopLevelError ? (
        <ApiErrorAlert
          error={error}
          title="Unable to create API key"
          {...(onDismissError !== undefined
            ? { onDismiss: onDismissError }
            : {})}
        />
      ) : null}

      <div style={{ marginBottom: "1rem" }}>
        <label
          htmlFor={nameInputId}
          style={{ display: "block", fontWeight: 600, marginBottom: "0.25rem" }}
        >
          Key name
        </label>
        <input
          id={nameInputId}
          type="text"
          value={name}
          maxLength={80}
          disabled={isSubmitting}
          aria-invalid={hasNameError}
          aria-describedby={hasNameError ? nameErrorId : undefined}
          placeholder="e.g. Production ingest worker"
          onChange={(e) => {
            setName(e.target.value);
            setClientErrors((prev) =>
              prev.name !== undefined ? { ...prev, name: undefined } : prev,
            );
          }}
          style={{ width: "100%", maxWidth: "28rem", padding: "0.45rem" }}
        />
        <FieldErrorText
          id={nameErrorId}
          field="name"
          error={error}
          {...(clientErrors.name !== undefined
            ? { message: clientErrors.name }
            : nameConflictMessage !== undefined
              ? { message: nameConflictMessage }
              : {})}
        />
      </div>

      <fieldset
        disabled={isSubmitting}
        aria-describedby={hasScopesError ? scopesErrorId : undefined}
        style={{
          border: "1px solid #d0d7de",
          borderRadius: "4px",
          padding: "0.75rem 1rem",
          marginBottom: "1rem",
        }}
      >
        <legend style={{ fontWeight: 600 }}>Scopes</legend>
        <p style={{ margin: "0 0 0.6rem", fontSize: "0.875rem", color: "#555" }}>
          Select the minimal scopes required. Write scopes automatically include
          their corresponding read scope on the server.
        </p>
        <div
          style={{
            display: "grid",
            gridTemplateColumns: "repeat(auto-fit, minmax(17rem, 1fr))",
            gap: "0.5rem 1rem",
          }}
        >
          {API_KEY_SCOPE_DEFINITIONS.map((def) => {
            const checked = selectedScopes.includes(def.scope);
            return (
              <label
                key={def.scope}
                style={{
                  display: "flex",
                  alignItems: "flex-start",
                  gap: "0.5rem",
                  cursor: isSubmitting ? "not-allowed" : "pointer",
                }}
              >
                <input
                  type="checkbox"
                  checked={checked}
                  disabled={isSubmitting}
                  onChange={() => toggleScope(def.scope)}
                  style={{ marginTop: "0.2rem" }}
                />
                <span>
                  <strong>{def.label}</strong>{" "}
                  <code style={{ fontSize: "0.85em" }}>{def.scope}</code>
                  <span
                    style={{
                      display: "block",
                      fontSize: "0.85rem",
                      color: "#555",
                    }}
                  >
                    {def.description}
                    {def.implies !== undefined && def.implies.length > 0
                      ? ` (Implies ${def.implies.join(", ")})`
                      : ""}
                  </span>
                </span>
              </label>
            );
          })}
        </div>
        <FieldErrorText
          id={scopesErrorId}
          field="scopes"
          error={error}
          {...(clientErrors.scopes !== undefined
            ? { message: clientErrors.scopes }
            : {})}
        />
      </fieldset>

      <fieldset
        disabled={isSubmitting}
        style={{
          border: "1px solid #d0d7de",
          borderRadius: "4px",
          padding: "0.75rem 1rem",
          marginBottom: "1rem",
        }}
      >
        <legend style={{ fontWeight: 600 }}>Expiration</legend>
        <div
          style={{
            display: "flex",
            flexWrap: "wrap",
            gap: "0.75rem",
            alignItems: "flex-end",
          }}
        >
          <div>
            <label
              htmlFor={expiryPresetId}
              style={{
                display: "block",
                fontWeight: 500,
                marginBottom: "0.25rem",
              }}
            >
              Expiration preset
            </label>
            <select
              id={expiryPresetId}
              value={expiryPreset}
              disabled={isSubmitting}
              onChange={(e) => {
                setExpiryPreset(e.target.value as ApiKeyExpiryPreset);
                setClientErrors((prev) =>
                  prev.expires_at !== undefined
                    ? { ...prev, expires_at: undefined }
                    : prev,
                );
              }}
              style={{ padding: "0.45rem" }}
            >
              <option value="never">Never expires</option>
              <option value="30d">30 days</option>
              <option value="90d">90 days</option>
              <option value="1y">1 year</option>
              <option value="custom">Custom date &amp; time</option>
            </select>
          </div>

          {expiryPreset === "custom" ? (
            <div>
              <label
                htmlFor={customExpiryId}
                style={{
                  display: "block",
                  fontWeight: 500,
                  marginBottom: "0.25rem",
                }}
              >
                Custom expiration (local time)
              </label>
              <input
                id={customExpiryId}
                type="datetime-local"
                value={customExpiresAt}
                disabled={isSubmitting}
                aria-invalid={hasExpiryError}
                aria-describedby={hasExpiryError ? expiryErrorId : undefined}
                onChange={(e) => {
                  setCustomExpiresAt(e.target.value);
                  setClientErrors((prev) =>
                    prev.expires_at !== undefined
                      ? { ...prev, expires_at: undefined }
                      : prev,
                  );
                }}
                style={{ padding: "0.4rem" }}
              />
            </div>
          ) : null}
        </div>
        {expiryPreset === "custom" ? (
          <p
            style={{
              margin: "0.35rem 0 0",
              fontSize: "0.85rem",
              color: "#555",
            }}
          >
            Converted to UTC (RFC 3339) before submission.
          </p>
        ) : null}
        <FieldErrorText
          id={expiryErrorId}
          field="expires_at"
          error={error}
          {...(clientErrors.expires_at !== undefined
            ? { message: clientErrors.expires_at }
            : {})}
        />
      </fieldset>

      <div style={{ display: "flex", gap: "0.75rem", alignItems: "center" }}>
        <button type="submit" disabled={isSubmitting}>
          {isSubmitting ? "Creating API key…" : "Create API key"}
        </button>
        <button type="button" disabled={isSubmitting} onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  );
}
