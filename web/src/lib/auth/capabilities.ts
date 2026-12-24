import type { UserOrganization } from "../api/auth.ts";

export type OrganizationRole = UserOrganization["role"];
export type OrganizationStatus = UserOrganization["organization_status"];

/**
 * Mirrors backend RolePolicy routeScopes in internal/app/management/rbac.go.
 * Strictly for frontend UX visibility/enablement; backend authorization is
 * always authoritative and revalidated inside organization-locked transactions.
 */
export interface RoleCapabilities {
  readonly endpointsRead: boolean;
  readonly endpointsWrite: boolean;
  readonly endpointSecretsRotate: boolean;
  readonly deliveriesRead: boolean;
  readonly deliveriesRetry: boolean;
  readonly apiKeysRead: boolean;
  readonly apiKeysWrite: boolean;
  readonly auditRead: boolean;
  readonly operationsRead: boolean;
  readonly billingRead: boolean;
  readonly billingWrite: boolean;
}

/**
 * Effective dashboard capabilities combining human RBAC role scopes with
 * backend organization-status restrictions (active, suspended, archived).
 */
export interface OrganizationCapabilities {
  readonly role: RoleCapabilities;
  readonly isReadOnlyOrganization: boolean;
  readonly isSuspendedOrganization: boolean;

  // Read capabilities (permitted across active, suspended, and archived orgs)
  readonly canReadEndpoints: boolean;
  readonly canReadApiKeys: boolean;
  readonly canReadEvents: boolean;
  readonly canReadDeliveries: boolean;
  readonly canReadAuditLogs: boolean;

  // Endpoint write & operational capabilities
  readonly canCreateEndpoint: boolean;
  readonly canEditEndpointMetadata: boolean;
  readonly canEditEndpointDeliveryConfig: boolean;
  readonly canPauseEndpoint: boolean;
  readonly canActivateEndpoint: boolean;
  readonly canDeleteEndpoint: boolean;
  readonly canRotateEndpointSecret: boolean;
  readonly canTestEndpoint: boolean;
  readonly canCreateEndpointSubscription: boolean;
  readonly canDeactivateEndpointSubscription: boolean;

  // API key write capabilities
  readonly canCreateApiKey: boolean;
  readonly canRevokeApiKey: boolean;

  // Delivery retry capabilities (single and bulk)
  readonly canRetryDeliveries: boolean;
}

const EMPTY_ROLE_CAPABILITIES: RoleCapabilities = {
  endpointsRead: false,
  endpointsWrite: false,
  endpointSecretsRotate: false,
  deliveriesRead: false,
  deliveriesRetry: false,
  apiKeysRead: false,
  apiKeysWrite: false,
  auditRead: false,
  operationsRead: false,
  billingRead: false,
  billingWrite: false,
};

const ROLE_CAPABILITY_MATRIX: Readonly<
  Record<OrganizationRole, RoleCapabilities>
> = {
  owner: {
    endpointsRead: true,
    endpointsWrite: true,
    endpointSecretsRotate: true,
    deliveriesRead: true,
    deliveriesRetry: true,
    apiKeysRead: true,
    apiKeysWrite: true,
    auditRead: true,
    operationsRead: true,
    billingRead: true,
    billingWrite: true,
  },
  admin: {
    endpointsRead: true,
    endpointsWrite: true,
    endpointSecretsRotate: true,
    deliveriesRead: true,
    deliveriesRetry: true,
    apiKeysRead: true,
    apiKeysWrite: true,
    auditRead: true,
    operationsRead: true,
    billingRead: true,
    billingWrite: true,
  },
  member: {
    endpointsRead: true,
    endpointsWrite: true,
    endpointSecretsRotate: false,
    deliveriesRead: true,
    deliveriesRetry: true,
    apiKeysRead: true,
    apiKeysWrite: false,
    auditRead: false,
    operationsRead: true,
    billingRead: true,
    billingWrite: false,
  },
  viewer: {
    endpointsRead: true,
    endpointsWrite: false,
    endpointSecretsRotate: false,
    deliveriesRead: true,
    deliveriesRetry: false,
    apiKeysRead: true,
    apiKeysWrite: false,
    auditRead: false,
    operationsRead: true,
    billingRead: true,
    billingWrite: false,
  },
};

/**
 * Returns the backend-aligned role scope grants (fail-closed when undefined,
 * unrecognized, or a prototype property name).
 */
export function getRoleCapabilities(
  role: OrganizationRole | undefined,
): RoleCapabilities {
  switch (role) {
    case "owner":
      return ROLE_CAPABILITY_MATRIX.owner;
    case "admin":
      return ROLE_CAPABILITY_MATRIX.admin;
    case "member":
      return ROLE_CAPABILITY_MATRIX.member;
    case "viewer":
      return ROLE_CAPABILITY_MATRIX.viewer;
    default:
      return EMPTY_ROLE_CAPABILITIES;
  }
}

/**
 * Combines human role capabilities with backend organization-status rules:
 * - Reads remain available in active, suspended, and archived organizations.
 * - Archived organizations reject all management writes and retries.
 * - Suspended organizations allow endpoint metadata edits (name/description/pause),
 *   endpoint delete, endpoint secret rotation, subscription deactivation, and API
 *   key revocation, while blocking endpoint creation, URL/header changes,
 *   endpoint activation, test pings, subscription creation, API key creation, and
 *   delivery retries.
 */
export function getOrganizationCapabilities(
  role: OrganizationRole | undefined,
  status: OrganizationStatus | undefined,
): OrganizationCapabilities {
  const roleCaps = getRoleCapabilities(role);
  const isKnownStatus =
    status === "active" || status === "suspended" || status === "archived";

  if (!isKnownStatus) {
    return {
      role: EMPTY_ROLE_CAPABILITIES,
      isReadOnlyOrganization: true,
      isSuspendedOrganization: false,
      canReadEndpoints: false,
      canReadApiKeys: false,
      canReadEvents: false,
      canReadDeliveries: false,
      canReadAuditLogs: false,
      canCreateEndpoint: false,
      canEditEndpointMetadata: false,
      canEditEndpointDeliveryConfig: false,
      canPauseEndpoint: false,
      canActivateEndpoint: false,
      canDeleteEndpoint: false,
      canRotateEndpointSecret: false,
      canTestEndpoint: false,
      canCreateEndpointSubscription: false,
      canDeactivateEndpointSubscription: false,
      canCreateApiKey: false,
      canRevokeApiKey: false,
      canRetryDeliveries: false,
    };
  }

  const isActive = status === "active";
  const isSuspended = status === "suspended";
  const isArchived = status === "archived";
  const allowsNonArchivedWrite = isActive || isSuspended;

  return {
    role: roleCaps,
    isReadOnlyOrganization: isArchived,
    isSuspendedOrganization: isSuspended,

    canReadEndpoints: roleCaps.endpointsRead,
    canReadApiKeys: roleCaps.apiKeysRead,
    canReadEvents: roleCaps.deliveriesRead,
    canReadDeliveries: roleCaps.deliveriesRead,
    canReadAuditLogs: roleCaps.auditRead,

    canCreateEndpoint: roleCaps.endpointsWrite && isActive,
    canEditEndpointMetadata: roleCaps.endpointsWrite && allowsNonArchivedWrite,
    canEditEndpointDeliveryConfig: roleCaps.endpointsWrite && isActive,
    canPauseEndpoint: roleCaps.endpointsWrite && allowsNonArchivedWrite,
    canActivateEndpoint: roleCaps.endpointsWrite && isActive,
    canDeleteEndpoint: roleCaps.endpointsWrite && allowsNonArchivedWrite,
    canRotateEndpointSecret:
      roleCaps.endpointSecretsRotate && allowsNonArchivedWrite,
    canTestEndpoint: roleCaps.endpointsWrite && isActive,
    canCreateEndpointSubscription: roleCaps.endpointsWrite && isActive,
    canDeactivateEndpointSubscription:
      roleCaps.endpointsWrite && allowsNonArchivedWrite,

    canCreateApiKey: roleCaps.apiKeysWrite && isActive,
    canRevokeApiKey: roleCaps.apiKeysWrite && allowsNonArchivedWrite,

    canRetryDeliveries: roleCaps.deliveriesRetry && isActive,
  };
}
