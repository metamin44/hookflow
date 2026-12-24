import {
  apiClient,
  type ApiClient,
  type ApiResponse,
  type components,
} from "./index.ts";

export type UserProfile = components["schemas"]["UserProfile"];
export type UserOrganization = components["schemas"]["UserOrganization"];
export type LoginRequest = components["schemas"]["LoginRequest"];
export type LoginResponse = components["schemas"]["LoginResponse"];
export type AuthMeResponse = components["schemas"]["AuthMeResponse"];
export type SwitchOrganizationRequest =
  components["schemas"]["SwitchOrganizationRequest"];
export type SwitchOrganizationResponse =
  components["schemas"]["SwitchOrganizationResponse"];
export type SessionMetadata = components["schemas"]["SessionMetadata"];
export type SessionListResponse = components["schemas"]["SessionListResponse"];
export type ChangePasswordRequest =
  components["schemas"]["ChangePasswordRequest"];

export function fetchAuthMe(
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<AuthMeResponse>> {
  return client.get<AuthMeResponse>("/auth/me", {
    ...(signal !== undefined ? { signal } : {}),
  });
}

export function postAuthLogin(
  payload: LoginRequest,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<LoginResponse>> {
  return client.post<LoginResponse>("/auth/login", {
    body: payload,
    ...(signal !== undefined ? { signal } : {}),
  });
}

export function postAuthLogout(
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<void>> {
  return client.post<void>("/auth/logout", {
    ...(signal !== undefined ? { signal } : {}),
  });
}

export function postAuthLogoutAll(
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<void>> {
  return client.post<void>("/auth/logout-all", {
    ...(signal !== undefined ? { signal } : {}),
  });
}

export function postSwitchActiveOrganization(
  organizationId: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<SwitchOrganizationResponse>> {
  const body: SwitchOrganizationRequest = {
    organization_id: organizationId,
  };
  return client.post<SwitchOrganizationResponse>(
    "/auth/sessions/current/organization",
    {
      body,
      ...(signal !== undefined ? { signal } : {}),
    },
  );
}

export function postChangePassword(
  payload: ChangePasswordRequest,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<void>> {
  return client.post<void>("/auth/password", {
    body: payload,
    ...(signal !== undefined ? { signal } : {}),
  });
}

export function fetchAuthSessions(
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<SessionListResponse>> {
  return client.get<SessionListResponse>("/auth/sessions", {
    ...(signal !== undefined ? { signal } : {}),
  });
}

export function deleteAuthSession(
  sessionId: string,
  client: ApiClient = apiClient,
  signal?: AbortSignal,
): Promise<ApiResponse<void>> {
  return client.delete<void>(
    `/auth/sessions/${encodeURIComponent(sessionId)}`,
    {
      ...(signal !== undefined ? { signal } : {}),
    },
  );
}
