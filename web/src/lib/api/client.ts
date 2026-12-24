import { ApiError, parseProblemDetails } from "./errors.ts";
import {
  extractResponseHeaders,
  validateIdempotencyKey,
  validateIfMatch,
  type ApiResponseHeaders,
} from "./headers.ts";

export const DEFAULT_API_BASE_PATH = "/v1";

export type HttpMethod = "GET" | "POST" | "PUT" | "PATCH" | "DELETE";

export type QueryParamValue = string | number | boolean | undefined;

export interface ApiClientConfig {
  readonly basePath?: string;
  readonly fetchImpl?: typeof fetch;
}

export interface ApiRequestOptions {
  readonly method?: HttpMethod;
  readonly body?: unknown;
  readonly query?: Readonly<Record<string, QueryParamValue>>;
  readonly headers?: Readonly<Record<string, string>>;
  readonly ifMatch?: string;
  readonly idempotencyKey?: string;
  readonly signal?: AbortSignal;
}

export interface ApiResponse<T> {
  readonly status: number;
  readonly data: T;
  readonly headers: ApiResponseHeaders;
}

const FORBIDDEN_REQUEST_HEADERS = new Set([
  "authorization",
  "cookie",
  "proxy-authorization",
]);

function hasUnsafePathChars(value: string): boolean {
  if (value.includes("\\")) {
    return true;
  }
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f || (code >= 0x80 && code <= 0x9f)) {
      return true;
    }
  }
  return false;
}

function hasDotSegments(pathname: string): boolean {
  for (const segment of pathname.split("/")) {
    if (segment === "") {
      continue;
    }
    if (segment === "." || segment === "..") {
      return true;
    }
    let decoded: string;
    try {
      decoded = decodeURIComponent(segment);
    } catch {
      return true;
    }
    if (
      decoded === "." ||
      decoded === ".." ||
      decoded.includes("/") ||
      decoded.includes("\\")
    ) {
      return true;
    }
  }
  return false;
}

function normalizeBasePath(rawBasePath: string): string {
  const trimmed = rawBasePath.trim();
  if (
    trimmed === "" ||
    !trimmed.startsWith("/") ||
    trimmed.startsWith("//") ||
    trimmed.includes("://") ||
    trimmed.includes("?") ||
    trimmed.includes("#") ||
    hasUnsafePathChars(trimmed) ||
    hasDotSegments(trimmed)
  ) {
    throw new Error(
      "API basePath must be a safe same-origin root-relative path (e.g. /v1)",
    );
  }
  return trimmed.length > 1 && trimmed.endsWith("/")
    ? trimmed.slice(0, -1)
    : trimmed;
}

export function buildApiUrl(
  basePath: string,
  path: string,
  query?: Readonly<Record<string, QueryParamValue>>,
): string {
  const normalizedBase = normalizeBasePath(basePath);
  const trimmedPath = path.trim();
  if (trimmedPath === "") {
    throw new Error("API request path must not be empty");
  }
  if (
    trimmedPath.startsWith("//") ||
    /^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(trimmedPath) ||
    trimmedPath.includes("#") ||
    hasUnsafePathChars(trimmedPath)
  ) {
    throw new Error("API request path must be a relative same-origin path");
  }

  let pathnamePart = trimmedPath;
  let existingQuery = "";
  const queryIndex = trimmedPath.indexOf("?");
  if (queryIndex !== -1) {
    pathnamePart = trimmedPath.slice(0, queryIndex);
    existingQuery = trimmedPath.slice(queryIndex + 1);
  }

  if (hasDotSegments(pathnamePart)) {
    throw new Error("API request path must not contain dot segments");
  }

  const leadingSlashPath = pathnamePart.startsWith("/")
    ? pathnamePart
    : `/${pathnamePart}`;

  const fullPath =
    leadingSlashPath === normalizedBase ||
    leadingSlashPath.startsWith(`${normalizedBase}/`)
      ? leadingSlashPath
      : `${normalizedBase}${leadingSlashPath}`;

  const searchParams = new URLSearchParams(existingQuery);
  if (query !== undefined) {
    for (const [key, value] of Object.entries(query)) {
      if (value === undefined) {
        continue;
      }
      searchParams.set(key, String(value));
    }
  }

  const serializedQuery = searchParams.toString();
  return serializedQuery === "" ? fullPath : `${fullPath}?${serializedQuery}`;
}

function isJsonMediaType(contentType: string | null): boolean {
  if (contentType === null) {
    return false;
  }
  const mediaType = contentType.split(";", 1)[0]?.trim().toLowerCase() ?? "";
  return (
    mediaType === "application/json" ||
    mediaType === "application/problem+json" ||
    mediaType.endsWith("+json")
  );
}

function isProblemJsonMediaType(contentType: string | null): boolean {
  if (contentType === null) {
    return false;
  }
  const mediaType = contentType.split(";", 1)[0]?.trim().toLowerCase() ?? "";
  return mediaType === "application/problem+json";
}

function isAbortError(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    "name" in error &&
    (error as { readonly name: unknown }).name === "AbortError"
  );
}

function emptyHeaders(): ApiResponseHeaders {
  return { idempotentReplay: false };
}

function buildRequestHeaders(options: ApiRequestOptions): Headers {
  const headers = new Headers();
  headers.set("Accept", "application/json, application/problem+json");

  if (options.headers !== undefined) {
    for (const [rawName, value] of Object.entries(options.headers)) {
      const normalized = rawName.trim().toLowerCase();
      if (FORBIDDEN_REQUEST_HEADERS.has(normalized)) {
        throw new Error(
          `Header ${rawName} is forbidden; HookFlow web client uses HttpOnly session cookies only`,
        );
      }
      if (normalized === "if-match") {
        headers.set("If-Match", validateIfMatch(value));
        continue;
      }
      if (normalized === "idempotency-key") {
        headers.set("Idempotency-Key", validateIdempotencyKey(value));
        continue;
      }
      headers.set(rawName, value);
    }
  }

  if (options.body !== undefined) {
    headers.set("Content-Type", "application/json");
  }
  if (options.ifMatch !== undefined) {
    headers.set("If-Match", validateIfMatch(options.ifMatch));
  }
  if (options.idempotencyKey !== undefined) {
    headers.set("Idempotency-Key", validateIdempotencyKey(options.idempotencyKey));
  }

  return headers;
}

export class ApiClient {
  readonly basePath: string;
  private readonly fetchImpl: typeof fetch;

  constructor(config: ApiClientConfig = {}) {
    this.basePath = normalizeBasePath(config.basePath ?? DEFAULT_API_BASE_PATH);
    this.fetchImpl = config.fetchImpl ?? globalThis.fetch.bind(globalThis);
  }

  async request<T = unknown>(
    path: string,
    options: ApiRequestOptions = {},
  ): Promise<ApiResponse<T>> {
    const method: HttpMethod = options.method ?? "GET";
    const url = buildApiUrl(this.basePath, path, options.query);
    const headers = buildRequestHeaders(options);

    const requestInit: RequestInit = {
      method,
      headers,
      credentials: "include",
      ...(options.signal !== undefined ? { signal: options.signal } : {}),
    };

    if (options.body !== undefined) {
      requestInit.body = JSON.stringify(options.body);
    }

    let response: Response;
    try {
      // Single attempt only: never automatically retry requests or mutate Idempotency-Key.
      response = await this.fetchImpl(url, requestInit);
    } catch (error: unknown) {
      if (options.signal?.aborted || isAbortError(error)) {
        throw error;
      }
      throw new ApiError({
        kind: "network",
        status: 0,
        code: "network_error",
        title: "Network Error",
        detail: "Unable to reach the HookFlow API server",
        type: "about:blank",
        headers: emptyHeaders(),
        isProblemDetails: false,
      });
    }

    const responseHeaders = extractResponseHeaders(response.headers);
    const contentType = response.headers.get("Content-Type");

    let rawBody = "";
    if (response.status !== 204 && response.status !== 205) {
      try {
        rawBody = await response.text();
      } catch {
        throw new ApiError({
          kind: "invalid_response",
          status: response.status,
          code: "invalid_response",
          title: response.statusText || "Invalid Response",
          detail: "Failed to read API response body",
          type: "about:blank",
          headers: responseHeaders,
          isProblemDetails: false,
        });
      }
    }

    if (!response.ok) {
      throw buildHttpError(response, responseHeaders, contentType, rawBody);
    }

    if (
      response.status === 204 ||
      response.status === 205 ||
      rawBody.trim() === ""
    ) {
      return {
        status: response.status,
        data: undefined as T,
        headers: responseHeaders,
      };
    }

    if (contentType !== null && !isJsonMediaType(contentType)) {
      throw new ApiError({
        kind: "invalid_response",
        status: response.status,
        code: "unexpected_content_type",
        title: "Unexpected Response",
        detail: "API returned a non-JSON response payload",
        type: "about:blank",
        headers: responseHeaders,
        isProblemDetails: false,
      });
    }

    let parsed: unknown;
    try {
      parsed = JSON.parse(rawBody);
    } catch {
      throw new ApiError({
        kind: "invalid_response",
        status: response.status,
        code: "malformed_json",
        title: "Invalid Response",
        detail: "API returned malformed JSON",
        type: "about:blank",
        headers: responseHeaders,
        isProblemDetails: false,
      });
    }

    return {
      status: response.status,
      data: parsed as T,
      headers: responseHeaders,
    };
  }

  get<T = unknown>(
    path: string,
    options: Omit<ApiRequestOptions, "method" | "body"> = {},
  ): Promise<ApiResponse<T>> {
    return this.request<T>(path, { ...options, method: "GET" });
  }

  post<T = unknown>(
    path: string,
    options: Omit<ApiRequestOptions, "method"> = {},
  ): Promise<ApiResponse<T>> {
    return this.request<T>(path, { ...options, method: "POST" });
  }

  put<T = unknown>(
    path: string,
    options: Omit<ApiRequestOptions, "method"> = {},
  ): Promise<ApiResponse<T>> {
    return this.request<T>(path, { ...options, method: "PUT" });
  }

  patch<T = unknown>(
    path: string,
    options: Omit<ApiRequestOptions, "method"> = {},
  ): Promise<ApiResponse<T>> {
    return this.request<T>(path, { ...options, method: "PATCH" });
  }

  delete<T = unknown>(
    path: string,
    options: Omit<ApiRequestOptions, "method"> = {},
  ): Promise<ApiResponse<T>> {
    return this.request<T>(path, { ...options, method: "DELETE" });
  }
}

function buildHttpError(
  response: Response,
  headers: ApiResponseHeaders,
  contentType: string | null,
  rawBody: string,
): ApiError {
  const defaultTitle = response.statusText || `HTTP ${response.status}`;
  const defaultDetail = `Request failed with status ${response.status}`;

  if (rawBody.trim() !== "" && isProblemJsonMediaType(contentType)) {
    try {
      const decoded: unknown = JSON.parse(rawBody);
      const problem = parseProblemDetails(decoded);
      if (problem !== undefined) {
        return new ApiError({
          kind: "http",
          status: response.status,
          code: problem.code,
          title: problem.title,
          detail: problem.detail,
          type: problem.type,
          ...(problem.field !== undefined ? { field: problem.field } : {}),
          headers,
          isProblemDetails: true,
          problem,
        });
      }
    } catch {
      // Fall through to safe generic error without echoing raw body content.
    }
  }

  return new ApiError({
    kind: "http",
    status: response.status,
    code: "http_error",
    title: defaultTitle,
    detail: defaultDetail,
    type: "about:blank",
    headers,
    isProblemDetails: false,
  });
}

export function createApiClient(config: ApiClientConfig = {}): ApiClient {
  return new ApiClient(config);
}

export const apiClient = createApiClient();
