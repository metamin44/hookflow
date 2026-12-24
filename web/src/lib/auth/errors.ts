import { isApiError, type ApiError } from "../api/index.ts";

export type GlobalAuthNoticeKind =
  | "permission_denied"
  | "csrf_error"
  | "no_active_organization"
  | "org_restricted";

export interface GlobalAuthNotice {
  readonly kind: GlobalAuthNoticeKind;
  readonly code: string;
  readonly message: string;
  readonly requestId?: string;
}

export function isInvalidCredentialsError(error: unknown): error is ApiError {
  return (
    isApiError(error) &&
    error.status === 401 &&
    error.code === "invalid_credentials"
  );
}

export function isUnauthorizedSessionError(error: unknown): error is ApiError {
  return (
    isApiError(error) &&
    error.status === 401 &&
    error.code !== "invalid_credentials"
  );
}

export function isNoActiveOrganizationError(error: unknown): error is ApiError {
  return (
    isApiError(error) &&
    error.status === 403 &&
    error.code === "no_active_organization"
  );
}

export function isPermissionDeniedError(error: unknown): error is ApiError {
  return (
    isApiError(error) &&
    error.status === 403 &&
    (error.code === "insufficient_scope" || error.code === "insufficient_role")
  );
}

export function isCsrfError(error: unknown): error is ApiError {
  return (
    isApiError(error) &&
    error.status === 403 &&
    (error.code === "csrf_origin_required" ||
      error.code === "csrf_origin_forbidden")
  );
}

export function isOrgRestrictedWriteError(error: unknown): error is ApiError {
  return (
    isApiError(error) &&
    error.status === 403 &&
    (error.code === "organization_archived" ||
      error.code === "organization_suspended")
  );
}

export function classifyForbiddenError(
  error: unknown,
): GlobalAuthNotice | undefined {
  if (!isApiError(error) || error.status !== 403) {
    return undefined;
  }
  const requestId = error.headers.requestId;

  switch (error.code) {
    case "no_active_organization":
      return {
        kind: "no_active_organization",
        code: error.code,
        message: "Select an active organization to continue.",
        ...(requestId !== undefined ? { requestId } : {}),
      };
    case "insufficient_scope":
    case "insufficient_role":
      return {
        kind: "permission_denied",
        code: error.code,
        message: "Your current organization role does not permit this action.",
        ...(requestId !== undefined ? { requestId } : {}),
      };
    case "csrf_origin_required":
    case "csrf_origin_forbidden":
      return {
        kind: "csrf_error",
        code: error.code,
        message:
          "Request was rejected by origin security verification. Reload the page and try again.",
        ...(requestId !== undefined ? { requestId } : {}),
      };
    case "organization_archived":
    case "organization_suspended":
      return {
        kind: "org_restricted",
        code: error.code,
        message:
          error.code === "organization_archived"
            ? "This organization is archived and does not allow write operations."
            : "This organization is suspended and restricts write operations.",
        ...(requestId !== undefined ? { requestId } : {}),
      };
    default:
      return undefined;
  }
}
