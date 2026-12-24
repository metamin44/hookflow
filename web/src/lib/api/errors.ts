import type { components } from "./generated/schema.d.ts";
import type { ApiResponseHeaders } from "./headers.ts";

export type ProblemDetails = components["schemas"]["ProblemDetails"];

export type ApiErrorKind = "http" | "network" | "invalid_response";

export interface ApiErrorInit {
  readonly kind: ApiErrorKind;
  readonly status: number;
  readonly code: string;
  readonly title: string;
  readonly detail: string;
  readonly type: string;
  readonly field?: string;
  readonly headers: ApiResponseHeaders;
  readonly isProblemDetails: boolean;
  readonly problem?: ProblemDetails;
}

export class ApiError extends Error {
  readonly kind: ApiErrorKind;
  readonly status: number;
  readonly code: string;
  readonly title: string;
  readonly detail: string;
  readonly type: string;
  readonly field?: string;
  readonly headers: ApiResponseHeaders;
  readonly isProblemDetails: boolean;
  readonly problem?: ProblemDetails;

  constructor(init: ApiErrorInit) {
    super(init.detail || init.title || `API request failed (${init.status})`);
    this.name = "ApiError";
    this.kind = init.kind;
    this.status = init.status;
    this.code = init.code;
    this.title = init.title;
    this.detail = init.detail;
    this.type = init.type;
    this.headers = init.headers;
    this.isProblemDetails = init.isProblemDetails;
    if (init.field !== undefined) {
      this.field = init.field;
    }
    if (init.problem !== undefined) {
      this.problem = init.problem;
    }
  }
}

export function isApiError(error: unknown): error is ApiError {
  return error instanceof ApiError;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/**
 * Safely narrows an unknown decoded JSON payload into an RFC 9457 ProblemDetails
 * document matching HookFlow's OpenAPI ProblemDetails schema.
 */
export function parseProblemDetails(value: unknown): ProblemDetails | undefined {
  if (!isRecord(value)) {
    return undefined;
  }
  const type = value["type"];
  const title = value["title"];
  const status = value["status"];
  const detail = value["detail"];
  const code = value["code"];
  const field = value["field"];

  if (
    type !== "about:blank" ||
    typeof title !== "string" ||
    typeof status !== "number" ||
    !Number.isInteger(status) ||
    typeof detail !== "string" ||
    typeof code !== "string"
  ) {
    return undefined;
  }

  if (field !== undefined && typeof field !== "string") {
    return undefined;
  }

  return {
    type,
    title,
    status,
    detail,
    code,
    ...(field !== undefined ? { field } : {}),
  };
}
