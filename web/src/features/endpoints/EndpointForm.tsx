import { useId, useMemo, useRef, useState, type FormEvent } from "react";

import {
  ApiErrorAlert,
  FieldErrorText,
  getFieldErrorMessage,
} from "../../components/errors/ApiErrorPrimitives.tsx";
import {
  isStrongETag,
  type AllowedCustomHeaders,
  type CreateEndpointRequest,
  type Endpoint,
  type PatchEndpointRequest,
} from "../../lib/api/endpoints.ts";

export const MAX_ENDPOINT_NAME_RUNES = 120;
export const MAX_ENDPOINT_DESCRIPTION_RUNES = 500;
export const MAX_ENDPOINT_URL_BYTES = 2048;
export const MAX_CUSTOM_HEADER_COUNT = 32;
export const MAX_CUSTOM_HEADER_NAME_BYTES = 256;
export const MAX_CUSTOM_HEADER_VALUE_BYTES = 4096;
export const MAX_CUSTOM_HEADERS_TOTAL_BYTES = 16 * 1024;

const RFC7230_TOKEN_PATTERN = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$/;

export interface HeaderRow {
  readonly id: number;
  readonly name: string;
  readonly value: string;
}

export interface EndpointFormValues {
  readonly name: string;
  readonly description: string;
  readonly url: string;
  readonly headers: readonly HeaderRow[];
}

export interface EndpointFormValidationErrors {
  readonly name?: string | undefined;
  readonly description?: string | undefined;
  readonly url?: string | undefined;
  readonly http_headers?: string | undefined;
}

function byteLength(value: string): number {
  return new TextEncoder().encode(value).byteLength;
}

function runeLength(value: string): number {
  return Array.from(value).length;
}

function hasControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      return true;
    }
  }
  return false;
}

function hasWhitespaceOrControls(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code <= 0x20 || code === 0x7f) {
      return true;
    }
  }
  return false;
}

export function headersToRows(
  headers: AllowedCustomHeaders | undefined,
): HeaderRow[] {
  if (headers === undefined) {
    return [];
  }
  return Object.entries(headers)
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
    .map(([name, value], index) => ({
      id: index + 1,
      name,
      value,
    }));
}

export function rowsToCanonicalHeaders(
  rows: readonly HeaderRow[],
): AllowedCustomHeaders {
  const result: Record<string, string> = {};
  for (const row of rows) {
    const lower = row.name.trim().toLowerCase();
    if (lower !== "") {
      result[lower] = row.value;
    }
  }
  return result;
}

function areHeaderMapsEqual(
  left: AllowedCustomHeaders,
  right: AllowedCustomHeaders,
): boolean {
  const leftKeys = Object.keys(left);
  const rightKeys = Object.keys(right);
  if (leftKeys.length !== rightKeys.length) {
    return false;
  }
  for (const key of leftKeys) {
    if (
      !Object.prototype.hasOwnProperty.call(right, key) ||
      left[key] !== right[key]
    ) {
      return false;
    }
  }
  return true;
}

/**
 * Performs lightweight client-side validation aligned with backend limits.
 * Backend validation (including DNS/SSRF preflight and segment-aware
 * credential/reserved header policies) remains authoritative.
 */
export function validateEndpointFormValues(
  values: EndpointFormValues,
  options: { readonly validateDeliveryConfig: boolean },
): EndpointFormValidationErrors {
  const errors: {
    name?: string;
    description?: string;
    url?: string;
    http_headers?: string;
  } = {};

  const nameRunes = runeLength(values.name);
  if (nameRunes < 1 || nameRunes > MAX_ENDPOINT_NAME_RUNES) {
    errors.name = `Name must contain 1 to ${MAX_ENDPOINT_NAME_RUNES} characters.`;
  } else if (hasControlChars(values.name)) {
    errors.name = "Name must not contain control characters.";
  }

  if (values.description !== "") {
    if (runeLength(values.description) > MAX_ENDPOINT_DESCRIPTION_RUNES) {
      errors.description = `Description must be at most ${MAX_ENDPOINT_DESCRIPTION_RUNES} characters.`;
    } else if (hasControlChars(values.description)) {
      errors.description = "Description must not contain control characters.";
    }
  }

  if (options.validateDeliveryConfig) {
    const urlBytes = byteLength(values.url);
    if (values.url === "" || urlBytes > MAX_ENDPOINT_URL_BYTES) {
      errors.url = `URL must be 1 to ${MAX_ENDPOINT_URL_BYTES} bytes.`;
    } else if (hasWhitespaceOrControls(values.url)) {
      errors.url = "URL must not contain whitespace or control characters.";
    } else {
      let parsed: URL | undefined;
      try {
        parsed = new URL(values.url);
      } catch {
        parsed = undefined;
      }
      if (parsed === undefined || parsed.protocol !== "https:" || parsed.hostname === "") {
        errors.url = "URL must be an absolute https:// URL.";
      } else if (parsed.username !== "" || parsed.password !== "") {
        errors.url = "URL must not contain user information.";
      } else if (values.url.includes("#")) {
        errors.url = "URL must not contain a fragment.";
      } else if (parsed.port !== "" && parsed.port !== "443") {
        errors.url = "URL must use port 443.";
      }
    }

    if (values.headers.length > MAX_CUSTOM_HEADER_COUNT) {
      errors.http_headers = `At most ${MAX_CUSTOM_HEADER_COUNT} custom headers are allowed.`;
    } else {
      const seen = new Set<string>();
      let totalBytes = 0;
      for (const row of values.headers) {
        const trimmedName = row.name.trim();
        if (trimmedName === "") {
          errors.http_headers =
            "Every custom header row must have a header name starting with X-.";
          break;
        }
        if (byteLength(trimmedName) > MAX_CUSTOM_HEADER_NAME_BYTES) {
          errors.http_headers = `Header names must be at most ${MAX_CUSTOM_HEADER_NAME_BYTES} bytes.`;
          break;
        }
        if (!RFC7230_TOKEN_PATTERN.test(trimmedName)) {
          errors.http_headers = "Header names must be valid RFC 7230 tokens.";
          break;
        }
        const lower = trimmedName.toLowerCase();
        if (!lower.startsWith("x-") || lower.length <= 2) {
          errors.http_headers =
            "Custom header names must start with X- (e.g. X-Tenant-Env).";
          break;
        }
        if (seen.has(lower)) {
          errors.http_headers = `Duplicate custom header name "${trimmedName}" (names are compared case-insensitively).`;
          break;
        }
        seen.add(lower);

        if (byteLength(row.value) > MAX_CUSTOM_HEADER_VALUE_BYTES) {
          errors.http_headers = `Header values must be at most ${MAX_CUSTOM_HEADER_VALUE_BYTES} bytes.`;
          break;
        }
        if (hasControlChars(trimmedName) || hasControlChars(row.value)) {
          errors.http_headers = "Headers must not contain control characters.";
          break;
        }
        totalBytes += byteLength(trimmedName) + byteLength(row.value);
        if (totalBytes > MAX_CUSTOM_HEADERS_TOTAL_BYTES) {
          errors.http_headers = "Custom headers must total at most 16 KiB.";
          break;
        }
      }
    }
  }

  return errors;
}

export function buildCreateEndpointPayload(
  values: EndpointFormValues,
): CreateEndpointRequest {
  const headers = rowsToCanonicalHeaders(values.headers);
  return {
    name: values.name,
    url: values.url,
    ...(values.description !== "" ? { description: values.description } : {}),
    ...(Object.keys(headers).length > 0 ? { http_headers: headers } : {}),
  };
}

/**
 * Computes a minimal changed-field PATCH payload.
 *
 * When `canEditDeliveryConfig` is false (e.g., suspended organizations), `url`
 * and `http_headers` are never included in the PATCH document so backend
 * suspended-organization policy is always respected.
 *
 * Returns `null` when no writable field changed (preventing `400 empty_patch`).
 */
export function buildPatchEndpointPayload(
  initial: Endpoint,
  values: EndpointFormValues,
  options: { readonly canEditDeliveryConfig: boolean },
): PatchEndpointRequest | null {
  const patch: PatchEndpointRequest = {};

  if (values.name !== initial.name) {
    patch.name = values.name;
  }

  const nextDescription: string | null =
    values.description === "" ? null : values.description;
  const initialDescription: string | null = initial.description ?? null;
  if (nextDescription !== initialDescription) {
    patch.description = nextDescription;
  }

  if (options.canEditDeliveryConfig) {
    if (values.url !== initial.url) {
      patch.url = values.url;
    }

    const nextHeaders = rowsToCanonicalHeaders(values.headers);
    const initialHeaders = initial.http_headers ?? {};
    if (!areHeaderMapsEqual(initialHeaders, nextHeaders)) {
      patch.http_headers = nextHeaders;
    }
  }

  return Object.keys(patch).length > 0 ? patch : null;
}

export interface CreateEndpointFormProps {
  readonly mode: "create";
  readonly isSubmitting: boolean;
  readonly error?: unknown;
  readonly onSubmit: (payload: CreateEndpointRequest) => void;
  readonly onCancel?: () => void;
  readonly onDismissError?: () => void;
}

export interface EditEndpointFormProps {
  readonly mode: "edit";
  readonly initialEndpoint: Endpoint;
  readonly initialETag: string | undefined;
  readonly canEditMetadata: boolean;
  readonly canEditDeliveryConfig: boolean;
  readonly isSubmitting: boolean;
  readonly error?: unknown;
  readonly onReloadConflict?: () => void;
  readonly isReloadingConflict?: boolean;
  readonly onSubmit: (payload: PatchEndpointRequest, ifMatch: string) => void;
  readonly onDismissError?: () => void;
}

export type EndpointFormProps = CreateEndpointFormProps | EditEndpointFormProps;

export function EndpointForm(props: EndpointFormProps) {
  const isEdit = props.mode === "edit";
  // Snapshot initial representation and working ETag on mount/explicit reset so
  // background detail refetches never silently overwrite unsaved edits or swap
  // the If-Match validator underneath the operator (F16F3A2-03).
  const [baseEndpoint] = useState<Endpoint | undefined>(
    isEdit ? props.initialEndpoint : undefined,
  );
  const [workingETag] = useState<string | undefined>(
    isEdit ? props.initialETag : undefined,
  );
  const hasValidWorkingETag = isEdit ? isStrongETag(workingETag) : true;

  const canEditMetadata = isEdit ? props.canEditMetadata : true;
  const canEditDeliveryConfig = isEdit ? props.canEditDeliveryConfig : true;
  const isFormBlocked =
    props.isSubmitting ||
    !canEditMetadata ||
    (isEdit && !hasValidWorkingETag);

  const [name, setName] = useState<string>(baseEndpoint?.name ?? "");
  const [description, setDescription] = useState<string>(
    baseEndpoint?.description ?? "",
  );
  const [url, setUrl] = useState<string>(baseEndpoint?.url ?? "");
  const [headers, setHeaders] = useState<HeaderRow[]>(() =>
    headersToRows(baseEndpoint?.http_headers),
  );
  const nextRowIdRef = useRef(headers.length + 1);

  const [clientErrors, setClientErrors] =
    useState<EndpointFormValidationErrors>({});

  const nameId = useId();
  const nameErrId = useId();
  const descId = useId();
  const descErrId = useId();
  const urlId = useId();
  const urlErrId = useId();
  const headersErrId = useId();

  const currentValues: EndpointFormValues = useMemo(
    () => ({ name, description, url, headers }),
    [description, headers, name, url],
  );

  const pendingPatch = useMemo(() => {
    if (!isEdit || baseEndpoint === undefined) {
      return null;
    }
    return buildPatchEndpointPayload(baseEndpoint, currentValues, {
      canEditDeliveryConfig,
    });
  }, [baseEndpoint, canEditDeliveryConfig, currentValues, isEdit]);

  const hasChanges = isEdit ? pendingPatch !== null : true;

  const resolvedNameError =
    clientErrors.name ?? getFieldErrorMessage(props.error, "name");
  const resolvedDescError =
    clientErrors.description ?? getFieldErrorMessage(props.error, "description");
  const resolvedUrlError =
    clientErrors.url ?? getFieldErrorMessage(props.error, "url");
  const resolvedHeadersError =
    clientErrors.http_headers ??
    getFieldErrorMessage(props.error, "http_headers");

  const handleAddHeader = () => {
    if (headers.length >= MAX_CUSTOM_HEADER_COUNT || !canEditDeliveryConfig) {
      return;
    }
    const id = nextRowIdRef.current;
    nextRowIdRef.current += 1;
    setHeaders((prev) => [...prev, { id, name: "", value: "" }]);
    setClientErrors((prev) =>
      prev.http_headers !== undefined
        ? { ...prev, http_headers: undefined }
        : prev,
    );
  };

  const handleHeaderChange = (
    rowId: number,
    field: "name" | "value",
    nextValue: string,
  ) => {
    setHeaders((prev) =>
      prev.map((row) =>
        row.id === rowId ? { ...row, [field]: nextValue } : row,
      ),
    );
    setClientErrors((prev) =>
      prev.http_headers !== undefined
        ? { ...prev, http_headers: undefined }
        : prev,
    );
  };

  const handleRemoveHeader = (rowId: number) => {
    setHeaders((prev) => prev.filter((row) => row.id !== rowId));
    setClientErrors((prev) =>
      prev.http_headers !== undefined
        ? { ...prev, http_headers: undefined }
        : prev,
    );
  };

  const handleClearHeaders = () => {
    setHeaders([]);
    setClientErrors((prev) =>
      prev.http_headers !== undefined
        ? { ...prev, http_headers: undefined }
        : prev,
    );
  };

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (isFormBlocked) {
      return;
    }

    const validationErrors = validateEndpointFormValues(currentValues, {
      validateDeliveryConfig: canEditDeliveryConfig,
    });
    if (Object.keys(validationErrors).length > 0) {
      setClientErrors(validationErrors);
      return;
    }
    setClientErrors({});

    if (props.mode === "create") {
      props.onSubmit(buildCreateEndpointPayload(currentValues));
      return;
    }

    if (baseEndpoint === undefined || !isStrongETag(workingETag)) {
      return;
    }

    const patch = buildPatchEndpointPayload(
      baseEndpoint,
      currentValues,
      { canEditDeliveryConfig },
    );
    if (patch === null) {
      return;
    }
    props.onSubmit(patch, workingETag);
  };

  return (
    <form
      onSubmit={handleSubmit}
      noValidate
      data-testid={isEdit ? "edit-endpoint-form" : "create-endpoint-form"}
    >
      <ApiErrorAlert
        error={props.error}
        {...(isEdit && props.onReloadConflict !== undefined
          ? { onReloadConflict: props.onReloadConflict }
          : {})}
        {...(isEdit && props.isReloadingConflict !== undefined
          ? { isReloadingConflict: props.isReloadingConflict }
          : {})}
        {...(props.onDismissError !== undefined
          ? { onDismiss: props.onDismissError }
          : {})}
      />

      <div style={{ marginBottom: "0.85rem" }}>
        <label
          htmlFor={nameId}
          style={{ display: "block", fontWeight: 600, marginBottom: "0.25rem" }}
        >
          Name
        </label>
        <input
          id={nameId}
          name="name"
          type="text"
          value={name}
          disabled={!canEditMetadata || props.isSubmitting}
          maxLength={MAX_ENDPOINT_NAME_RUNES}
          required
          aria-invalid={resolvedNameError !== undefined ? true : undefined}
          aria-describedby={resolvedNameError !== undefined ? nameErrId : undefined}
          onChange={(event) => {
            setName(event.target.value);
            if (clientErrors.name !== undefined) {
              setClientErrors((prev) => ({ ...prev, name: undefined }));
            }
          }}
          style={{ width: "100%", maxWidth: "32rem", padding: "0.45rem" }}
        />
        <FieldErrorText
          id={nameErrId}
          field="name"
          error={props.error}
          {...(clientErrors.name !== undefined
            ? { message: clientErrors.name }
            : {})}
        />
      </div>

      <div style={{ marginBottom: "0.85rem" }}>
        <label
          htmlFor={descId}
          style={{ display: "block", fontWeight: 600, marginBottom: "0.25rem" }}
        >
          Description (optional)
        </label>
        <textarea
          id={descId}
          name="description"
          rows={3}
          value={description}
          disabled={!canEditMetadata || props.isSubmitting}
          maxLength={MAX_ENDPOINT_DESCRIPTION_RUNES}
          aria-invalid={resolvedDescError !== undefined ? true : undefined}
          aria-describedby={resolvedDescError !== undefined ? descErrId : undefined}
          onChange={(event) => {
            setDescription(event.target.value);
            if (clientErrors.description !== undefined) {
              setClientErrors((prev) => ({ ...prev, description: undefined }));
            }
          }}
          style={{ width: "100%", maxWidth: "32rem", padding: "0.45rem" }}
        />
        <FieldErrorText
          id={descErrId}
          field="description"
          error={props.error}
          {...(clientErrors.description !== undefined
            ? { message: clientErrors.description }
            : {})}
        />
      </div>

      <div style={{ marginBottom: "0.85rem" }}>
        <label
          htmlFor={urlId}
          style={{ display: "block", fontWeight: 600, marginBottom: "0.25rem" }}
        >
          Destination URL (HTTPS)
        </label>
        <input
          id={urlId}
          name="url"
          type="url"
          value={url}
          disabled={!canEditDeliveryConfig || props.isSubmitting}
          placeholder="https://hooks.example.com/webhooks"
          required
          aria-invalid={resolvedUrlError !== undefined ? true : undefined}
          aria-describedby={resolvedUrlError !== undefined ? urlErrId : undefined}
          onChange={(event) => {
            setUrl(event.target.value);
            if (clientErrors.url !== undefined) {
              setClientErrors((prev) => ({ ...prev, url: undefined }));
            }
          }}
          style={{
            width: "100%",
            maxWidth: "36rem",
            padding: "0.45rem",
            fontFamily: "monospace",
          }}
        />
        {isEdit && canEditMetadata && !canEditDeliveryConfig ? (
          <p
            style={{
              margin: "0.25rem 0 0",
              fontSize: "0.85rem",
              color: "#666",
            }}
          >
            Destination URL and custom headers cannot be changed while the
            organization is suspended.
          </p>
        ) : null}
        <FieldErrorText
          id={urlErrId}
          field="url"
          error={props.error}
          {...(clientErrors.url !== undefined
            ? { message: clientErrors.url }
            : {})}
        />
      </div>

      <fieldset
        disabled={!canEditDeliveryConfig || props.isSubmitting}
        aria-invalid={resolvedHeadersError !== undefined ? true : undefined}
        aria-describedby={
          resolvedHeadersError !== undefined ? headersErrId : undefined
        }
        style={{
          border: "1px solid #ddd",
          borderRadius: "4px",
          padding: "0.75rem",
          marginBottom: "1rem",
          maxWidth: "38rem",
        }}
      >
        <legend style={{ fontWeight: 600, paddingInline: "0.25rem" }}>
          Custom HTTP Headers (optional, X-* only)
        </legend>
        {headers.length === 0 ? (
          <p style={{ margin: "0 0 0.5rem", fontSize: "0.9rem", color: "#555" }}>
            No custom headers configured.
          </p>
        ) : (
          <div style={{ display: "flex", flexDirection: "column", gap: "0.5rem", marginBottom: "0.65rem" }}>
            {headers.map((row, index) => (
              <div
                key={row.id}
                style={{ display: "flex", gap: "0.5rem", alignItems: "center", flexWrap: "wrap" }}
              >
                <input
                  type="text"
                  aria-label={`Header ${index + 1} name`}
                  placeholder="X-Custom-Header"
                  value={row.name}
                  onChange={(event) =>
                    handleHeaderChange(row.id, "name", event.target.value)
                  }
                  style={{ flex: "1 1 11rem", padding: "0.35rem", fontFamily: "monospace" }}
                />
                <input
                  type="text"
                  aria-label={`Header ${index + 1} value`}
                  placeholder="value"
                  value={row.value}
                  onChange={(event) =>
                    handleHeaderChange(row.id, "value", event.target.value)
                  }
                  style={{ flex: "1 1 13rem", padding: "0.35rem", fontFamily: "monospace" }}
                />
                <button
                  type="button"
                  onClick={() => handleRemoveHeader(row.id)}
                  aria-label={`Remove header ${index + 1}`}
                >
                  Remove
                </button>
              </div>
            ))}
          </div>
        )}
        <div style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
          <button
            type="button"
            disabled={
              !canEditDeliveryConfig ||
              props.isSubmitting ||
              headers.length >= MAX_CUSTOM_HEADER_COUNT
            }
            onClick={handleAddHeader}
          >
            Add header
          </button>
          {headers.length > 0 ? (
            <button
              type="button"
              disabled={!canEditDeliveryConfig || props.isSubmitting}
              onClick={handleClearHeaders}
            >
              Clear all headers
            </button>
          ) : null}
        </div>
        <FieldErrorText
          id={headersErrId}
          field="http_headers"
          error={props.error}
          {...(clientErrors.http_headers !== undefined
            ? { message: clientErrors.http_headers }
            : {})}
        />
      </fieldset>

      <div style={{ display: "flex", gap: "0.75rem", alignItems: "center" }}>
        <button
          type="submit"
          disabled={isFormBlocked || (isEdit && !hasChanges)}
        >
          {isEdit
            ? props.isSubmitting
              ? "Saving…"
              : "Save changes"
            : props.isSubmitting
              ? "Creating…"
              : "Create endpoint"}
        </button>
        {props.mode === "create" && props.onCancel !== undefined ? (
          <button
            type="button"
            disabled={props.isSubmitting}
            onClick={props.onCancel}
          >
            Cancel
          </button>
        ) : null}
      </div>
    </form>
  );
}
