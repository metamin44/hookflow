import { useLayoutEffect, useRef } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";

import type { SessionMutationContext } from "../../app/queryClient.ts";
import { useApiClient } from "../../context/ApiClientContext.tsx";
import { useAuth } from "../../context/AuthContext.tsx";
import { useOrganization } from "../../context/OrganizationContext.tsx";
import {
  createApiKey,
  getApiKey,
  listApiKeys,
  normalizeApiKeyPageSize,
  normalizeApiKeyStatusFilter,
  revokeApiKey,
  type ApiKey,
  type ApiKeyListQueryParams,
  type ApiKeyListResponse,
  type CreateApiKeyRequest,
} from "../../lib/api/apiKeys.ts";
import { ApiError } from "../../lib/api/index.ts";
import { orgKeys } from "../../lib/auth/queryKeys.ts";
import { useSessionMutation } from "../../lib/auth/useSessionMutation.ts";

export const DEFAULT_API_KEYS_PAGE_SIZE = 50;

function isNonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value !== "";
}

function isNullOrString(value: unknown): value is string | null {
  return value === null || typeof value === "string";
}

function isValidApiKeyMetadata(value: Record<string, unknown>): boolean {
  return (
    isNonEmptyString(value["id"]) &&
    isNonEmptyString(value["organization_id"]) &&
    isNonEmptyString(value["name"]) &&
    isNonEmptyString(value["key_prefix"]) &&
    isNonEmptyString(value["created_at"]) &&
    Array.isArray(value["scopes"]) &&
    value["scopes"].every((scope) => typeof scope === "string") &&
    isNullOrString(value["revoked_at"]) &&
    isNullOrString(value["expires_at"])
  );
}

export function useApiKeysListQuery(
  organizationId: string | undefined,
  params: ApiKeyListQueryParams = {},
  options: { readonly enabled?: boolean } = {},
) {
  const client = useApiClient();
  const { canQueryOrganization } = useOrganization();
  const status = normalizeApiKeyStatusFilter(params.status);
  const pageSize = normalizeApiKeyPageSize(params.pageSize);
  const cursor = params.cursor !== "" ? params.cursor : undefined;

  const isEnabled =
    (options.enabled ?? true) &&
    organizationId !== undefined &&
    organizationId !== "" &&
    canQueryOrganization(organizationId);

  return useQuery<ApiKeyListResponse, Error>({
    queryKey: orgKeys.apiKeys(organizationId ?? "", {
      status,
      cursor,
      pageSize,
    }),
    enabled: isEnabled,
    queryFn: async ({ signal }) => {
      const response = await listApiKeys(
        organizationId as string,
        {
          status,
          cursor,
          pageSize,
        },
        client,
        signal,
      );
      return response.data;
    },
  });
}

export function useApiKeyDetailQuery(
  organizationId: string | undefined,
  apiKeyId: string | undefined,
  options: { readonly enabled?: boolean } = {},
) {
  const client = useApiClient();
  const { canQueryOrganization } = useOrganization();
  const isEnabled =
    (options.enabled ?? true) &&
    organizationId !== undefined &&
    organizationId !== "" &&
    apiKeyId !== undefined &&
    apiKeyId !== "" &&
    canQueryOrganization(organizationId);

  return useQuery<ApiKey, Error>({
    queryKey: orgKeys.apiKeyDetail(organizationId ?? "", apiKeyId ?? ""),
    enabled: isEnabled,
    queryFn: async ({ signal }): Promise<ApiKey> => {
      const response = await getApiKey(
        organizationId as string,
        apiKeyId as string,
        client,
        signal,
      );
      return response.data;
    },
  });
}

export interface UseCreateApiKeyMutationOptions {
  /**
   * Transient disclosure callback receiving the one-time raw `api_key` token.
   * Invoked only if the host component remains mounted, the captured
   * session/organization context remains active, no organization/session
   * transition is underway, this invocation is still the latest create
   * request, and no disclosure is already open.
   */
  readonly onSecretCreated?: (rawApiKey: string) => void;
  readonly onCreated?: (created: ApiKey) => void;
  /**
   * Optional predicate checked before starting a create request and before
   * delivering a newly created secret so a late completion cannot overwrite an
   * already-open secret disclosure or mint an unrecoverable key.
   */
  readonly hasActiveDisclosure?: () => boolean;
}

/**
 * Mints an organization API key while strictly isolating the one-time raw
 * `api_key` secret from TanStack Query caches.
 *
 * - Fails closed before sending POST if a transition is underway, the session
 *   or organization context is stale, or a disclosure is already active.
 * - Validates and strips `api_key` inside `mutationFn` before returning
 *   non-secret `ApiKey` metadata to MutationCache.
 * - Suppresses component-owned callbacks (`onSecretCreated`, `onCreated`) if
 *   the host unmounts before completion while preserving valid active-org
 *   QueryCache updates. Note: an HTTP POST already in flight before unmount
 *   may still succeed server-side; the raw secret is intentionally dropped
 *   rather than delivered to an unmounted view.
 * - Disables automatic retries because `POST /api-keys` is not idempotent.
 */
export function useCreateApiKeyMutation(
  organizationId: string | undefined,
  options: UseCreateApiKeyMutationOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getSessionEpoch, getActiveOrganizationId, isCurrentSessionContext } =
    useAuth();
  const { isTransitioning } = useOrganization();

  const isMountedRef = useRef(true);
  const onSecretCreatedRef = useRef(options.onSecretCreated);
  const onCreatedRef = useRef(options.onCreated);
  const hasActiveDisclosureRef = useRef(options.hasActiveDisclosure);
  const isTransitioningRef = useRef(isTransitioning);
  const latestInvocationIdRef = useRef(0);

  // Synchronous unmount cleanup (F16F3B1R-01) so commit-to-passive microtasks
  // cannot invoke component callbacks after detachment; compatible with
  // React StrictMode because the sync layout effect below restores refs on remount.
  useLayoutEffect(() => {
    isMountedRef.current = true;
    return () => {
      isMountedRef.current = false;
      onSecretCreatedRef.current = undefined;
      onCreatedRef.current = undefined;
      hasActiveDisclosureRef.current = undefined;
    };
  }, []);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    onSecretCreatedRef.current = options.onSecretCreated;
    onCreatedRef.current = options.onCreated;
    hasActiveDisclosureRef.current = options.hasActiveDisclosure;
    isTransitioningRef.current = isTransitioning;
  }, [
    isTransitioning,
    options.hasActiveDisclosure,
    options.onCreated,
    options.onSecretCreated,
  ]);

  return useSessionMutation<ApiKey, Error, CreateApiKeyRequest>({
    ...(organizationId !== undefined ? { organizationId } : {}),
    retry: false,
    mutationFn: async (payload: CreateApiKeyRequest): Promise<ApiKey> => {
      const targetOrgId = organizationId ?? getActiveOrganizationId();
      if (targetOrgId === undefined || targetOrgId === "") {
        throw new Error("No active organization selected");
      }

      const capturedContext: SessionMutationContext = {
        sessionEpoch: getSessionEpoch(),
        organizationId: targetOrgId,
      };

      // Preflight fail-closed checks (F16F3B1-02): refuse before sending POST
      // so we never mint an active key whose one-time secret would be discarded.
      if (isTransitioningRef.current) {
        throw new Error(
          "Cannot create an API key while an organization or session transition is in progress",
        );
      }
      if (!isCurrentSessionContext(capturedContext)) {
        throw new Error(
          "Cannot create an API key because the active session or organization context has changed",
        );
      }
      if (hasActiveDisclosureRef.current?.() ?? false) {
        throw new Error(
          "Dismiss the active one-time secret disclosure before creating another API key",
        );
      }

      const invocationId = latestInvocationIdRef.current + 1;
      latestInvocationIdRef.current = invocationId;

      const response = await createApiKey(targetOrgId, payload, client);
      const rawData: unknown = response.data;
      if (
        typeof rawData !== "object" ||
        rawData === null ||
        Array.isArray(rawData)
      ) {
        throw new ApiError({
          kind: "invalid_response",
          status: response.status,
          code: "invalid_response",
          title: "Invalid Response",
          detail: "API key creation returned a malformed response payload",
          type: "about:blank",
          headers: response.headers,
          isProblemDetails: false,
        });
      }

      const { api_key: rawApiKey, ...metadata } =
        rawData as Record<string, unknown>;
      if (!isNonEmptyString(rawApiKey) || !isValidApiKeyMetadata(metadata)) {
        throw new ApiError({
          kind: "invalid_response",
          status: response.status,
          code: "invalid_response",
          title: "Invalid Response",
          detail: "API key creation returned an incomplete or malformed payload",
          type: "about:blank",
          headers: response.headers,
          isProblemDetails: false,
        });
      }

      const isLatestInvocation = latestInvocationIdRef.current === invocationId;
      const disclosureAlreadyOpen =
        hasActiveDisclosureRef.current?.() ?? false;

      if (
        isMountedRef.current &&
        isLatestInvocation &&
        !disclosureAlreadyOpen &&
        !isTransitioningRef.current &&
        isCurrentSessionContext(capturedContext)
      ) {
        onSecretCreatedRef.current?.(rawApiKey);
      }

      return metadata as unknown as ApiKey;
    },
    onSuccess: (created, _variables, _context, sessionContext) => {
      const targetOrgId = sessionContext.organizationId ?? organizationId;
      if (targetOrgId === undefined || targetOrgId === "") {
        return;
      }
      queryClient.setQueryData<ApiKey>(
        orgKeys.apiKeyDetail(targetOrgId, created.id),
        created,
      );
      void queryClient.invalidateQueries({
        queryKey: [...orgKeys.apiKeys(targetOrgId), "list"],
      });
      if (isMountedRef.current) {
        onCreatedRef.current?.(created);
      }
    },
  });
}

export interface RevokeApiKeyVariables {
  readonly apiKeyId: string;
}

export interface UseRevokeApiKeyMutationOptions {
  readonly onRevoked?: (revoked: ApiKey, apiKeyId: string) => void;
}

/**
 * Idempotently revokes an organization API key (`DELETE` -> HTTP 200 with
 * updated `ApiKey` metadata). Updates the target key's detail cache and
 * invalidates only the affected organization's API key list queries.
 * Suppresses `onRevoked` if the host component has unmounted while keeping
 * valid active-org QueryCache updates intact.
 */
export function useRevokeApiKeyMutation(
  organizationId: string | undefined,
  options: UseRevokeApiKeyMutationOptions = {},
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const { getActiveOrganizationId } = useAuth();
  const isMountedRef = useRef(true);
  const onRevokedRef = useRef(options.onRevoked);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    return () => {
      isMountedRef.current = false;
      onRevokedRef.current = undefined;
    };
  }, []);

  useLayoutEffect(() => {
    isMountedRef.current = true;
    onRevokedRef.current = options.onRevoked;
  }, [options.onRevoked]);

  return useSessionMutation<ApiKey, Error, RevokeApiKeyVariables>({
    ...(organizationId !== undefined ? { organizationId } : {}),
    retry: false,
    mutationFn: async ({ apiKeyId }: RevokeApiKeyVariables): Promise<ApiKey> => {
      const targetOrgId = organizationId ?? getActiveOrganizationId();
      if (targetOrgId === undefined || targetOrgId === "" || apiKeyId === "") {
        throw new Error("Organization and API key identifiers are required");
      }
      const response = await revokeApiKey(targetOrgId, apiKeyId, client);
      return response.data;
    },
    onSuccess: (revoked, variables, _context, sessionContext) => {
      const targetOrgId = sessionContext.organizationId ?? organizationId;
      const targetKeyId = variables.apiKeyId;
      if (
        targetOrgId === undefined ||
        targetOrgId === "" ||
        targetKeyId === ""
      ) {
        return;
      }
      queryClient.setQueryData<ApiKey>(
        orgKeys.apiKeyDetail(targetOrgId, targetKeyId),
        revoked,
      );
      void queryClient.invalidateQueries({
        queryKey: [...orgKeys.apiKeys(targetOrgId), "list"],
      });
      if (isMountedRef.current) {
        onRevokedRef.current?.(revoked, targetKeyId);
      }
    },
  });
}
