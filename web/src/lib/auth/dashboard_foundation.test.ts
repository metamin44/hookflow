import { describe, expect, it } from "vitest";

import { createAppQueryClient } from "../../app/queryClient.ts";
import {
  getOrganizationCapabilities,
  getRoleCapabilities,
  type OrganizationCapabilities,
  type OrganizationRole,
  type OrganizationStatus,
} from "./capabilities.ts";
import {
  authKeys,
  isAuthQueryKey,
  isOrgQueryKey,
  orgKeys,
} from "./queryKeys.ts";

describe("Hierarchical organization query keys (Phase 16F-3A-1)", () => {
  const ORG_A = "0194f474-7f65-7b4d-a9a7-6f59e0d3a001";
  const ORG_B = "0194f474-7f65-7b4d-a9a7-6f59e0d3a002";
  const EP_1 = "0194f474-7f65-7b4d-a9a7-6f59e0d3e001";
  const EP_2 = "0194f474-7f65-7b4d-a9a7-6f59e0d3e002";
  const EV_1 = "0194f474-7f65-7b4d-a9a7-6f59e0d3f001";
  const DEL_1 = "0194f474-7f65-7b4d-a9a7-6f59e0d3d001";
  const DEL_2 = "0194f474-7f65-7b4d-a9a7-6f59e0d3d002";
  const KEY_1 = "00000000-0000-7000-8000-000000000006";

  it("places every organization feature key under orgKeys.scope(orgId) and matches isOrgQueryKey", () => {
    const keys = [
      orgKeys.scope(ORG_A),
      orgKeys.endpoints(ORG_A),
      orgKeys.endpoints(ORG_A, { cursor: "cur_1", pageSize: 25 }),
      orgKeys.endpointDetail(ORG_A, EP_1),
      orgKeys.endpointSubscriptions(ORG_A, EP_1),
      orgKeys.endpointSubscriptions(ORG_A, EP_1, { cursor: "sub_1" }),
      orgKeys.apiKeys(ORG_A),
      orgKeys.apiKeys(ORG_A, { status: "active", pageSize: 50 }),
      orgKeys.apiKeyDetail(ORG_A, KEY_1),
      orgKeys.events(ORG_A),
      orgKeys.events(ORG_A, { type: "order.created", endpointId: EP_1 }),
      orgKeys.eventDetail(ORG_A, EV_1),
      orgKeys.deliveries(ORG_A),
      orgKeys.deliveries(ORG_A, { state: "failed", eventId: EV_1 }),
      orgKeys.deliveryDetail(ORG_A, DEL_1),
      orgKeys.deliveryAttempts(ORG_A, DEL_1),
      orgKeys.deliveryAttempts(ORG_A, DEL_1, { cursor: "att_1" }),
      orgKeys.auditLogs(ORG_A),
      orgKeys.auditLogs(ORG_A, {
        actorType: "user",
        targetType: "endpoint",
        targetId: EP_1,
      }),
    ];

    for (const key of keys) {
      expect(key[0]).toBe("org");
      expect(key[1]).toBe(ORG_A);
      expect(isOrgQueryKey(key)).toBe(true);
      expect(isAuthQueryKey(key)).toBe(false);
    }

    expect(isAuthQueryKey(authKeys.me)).toBe(true);
    expect(isOrgQueryKey(authKeys.me)).toBe(false);
  });

  it("produces unique keys across orgs, resources, IDs, and filters while normalizing equivalent params", () => {
    expect(orgKeys.endpoints(ORG_A)).not.toEqual(orgKeys.endpoints(ORG_B));
    expect(orgKeys.endpoints(ORG_A, { cursor: "c1" })).not.toEqual(
      orgKeys.endpoints(ORG_A, { cursor: "c2" }),
    );
    expect(orgKeys.endpointDetail(ORG_A, EP_1)).not.toEqual(
      orgKeys.endpointDetail(ORG_A, EP_2),
    );
    expect(orgKeys.deliveryDetail(ORG_A, DEL_1)).not.toEqual(
      orgKeys.deliveryAttempts(ORG_A, DEL_1),
    );

    // Omitted/undefined/empty values normalize identically regardless of property order
    expect(
      orgKeys.deliveries(ORG_A, {
        state: "failed",
        endpointId: EP_1,
        cursor: undefined,
      }),
    ).toEqual(
      orgKeys.deliveries(ORG_A, {
        endpointId: EP_1,
        state: "failed",
        eventId: "",
      }),
    );

    expect(
      orgKeys.auditLogs(ORG_A, { action: "endpoint.created", pageSize: 50 }),
    ).toEqual(
      orgKeys.auditLogs(ORG_A, { pageSize: 50, action: "endpoint.created" }),
    );
  });

  it("drops non-finite numeric params and sorts keys deterministically by code unit (F16F3A1-07)", () => {
    expect(
      orgKeys.endpoints(ORG_A, { pageSize: Number.NaN, cursor: "c1" }),
    ).toEqual(orgKeys.endpoints(ORG_A, { cursor: "c1" }));
    expect(
      orgKeys.endpoints(ORG_A, {
        pageSize: Number.POSITIVE_INFINITY,
        cursor: "c1",
      }),
    ).toEqual(orgKeys.endpoints(ORG_A, { cursor: "c1" }));
    expect(
      orgKeys.endpoints(ORG_A, {
        pageSize: Number.NEGATIVE_INFINITY,
        cursor: "c1",
      }),
    ).toEqual(orgKeys.endpoints(ORG_A, { cursor: "c1" }));

    const key = orgKeys.deliveries(ORG_A, {
      state: "failed",
      createdTo: "2026-01-02T00:00:00Z",
      createdFrom: "2026-01-01T00:00:00Z",
      endpointId: EP_1,
    });
    const normalizedObj = key[4];
    expect(normalizedObj).toBeDefined();
    expect(Object.keys(normalizedObj ?? {})).toEqual([
      "createdFrom",
      "createdTo",
      "endpointId",
      "state",
    ]);
  });

  it("supports hierarchical prefix invalidation without leaking across orgs or sibling resources", async () => {
    const qc = createAppQueryClient();

    qc.setQueryData(authKeys.me, { session_id: "s1" });
    qc.setQueryData(orgKeys.endpoints(ORG_A, {}), { endpoints: ["a"] });
    qc.setQueryData(orgKeys.endpointDetail(ORG_A, EP_1), { id: EP_1 });
    qc.setQueryData(orgKeys.endpointSubscriptions(ORG_A, EP_1, {}), {
      subscriptions: [],
    });
    qc.setQueryData(orgKeys.endpointDetail(ORG_A, EP_2), { id: EP_2 });
    qc.setQueryData(orgKeys.apiKeys(ORG_A, { status: "all" }), {
      api_keys: [],
    });
    qc.setQueryData(orgKeys.deliveryDetail(ORG_A, DEL_1), { id: DEL_1 });
    qc.setQueryData(orgKeys.deliveryAttempts(ORG_A, DEL_1, {}), {
      attempts: [],
    });
    qc.setQueryData(orgKeys.deliveryDetail(ORG_A, DEL_2), { id: DEL_2 });
    qc.setQueryData(orgKeys.endpoints(ORG_B, {}), { endpoints: ["b"] });

    // Removing one endpoint detail prefix removes that endpoint + its subscriptions only
    qc.removeQueries({ queryKey: orgKeys.endpointDetail(ORG_A, EP_1) });
    expect(qc.getQueryData(orgKeys.endpointDetail(ORG_A, EP_1))).toBeUndefined();
    expect(
      qc.getQueryData(orgKeys.endpointSubscriptions(ORG_A, EP_1, {})),
    ).toBeUndefined();
    expect(qc.getQueryData(orgKeys.endpointDetail(ORG_A, EP_2))).toEqual({
      id: EP_2,
    });
    expect(qc.getQueryData(orgKeys.endpoints(ORG_A, {}))).toEqual({
      endpoints: ["a"],
    });

    // Removing one delivery detail prefix removes that delivery + its attempts only
    qc.removeQueries({ queryKey: orgKeys.deliveryDetail(ORG_A, DEL_1) });
    expect(qc.getQueryData(orgKeys.deliveryDetail(ORG_A, DEL_1))).toBeUndefined();
    expect(
      qc.getQueryData(orgKeys.deliveryAttempts(ORG_A, DEL_1, {})),
    ).toBeUndefined();
    expect(qc.getQueryData(orgKeys.deliveryDetail(ORG_A, DEL_2))).toEqual({
      id: DEL_2,
    });

    // Removing ORG_A endpoints prefix leaves ORG_A apiKeys and ORG_B endpoints intact
    qc.removeQueries({ queryKey: orgKeys.endpoints(ORG_A) });
    expect(qc.getQueryData(orgKeys.endpoints(ORG_A, {}))).toBeUndefined();
    expect(qc.getQueryData(orgKeys.endpointDetail(ORG_A, EP_2))).toBeUndefined();
    expect(qc.getQueryData(orgKeys.apiKeys(ORG_A, { status: "all" }))).toEqual({
      api_keys: [],
    });
    expect(qc.getQueryData(orgKeys.endpoints(ORG_B, {}))).toEqual({
      endpoints: ["b"],
    });

    // Removing ORG_A scope clears remaining ORG_A entries without touching ORG_B or authKeys.me
    qc.removeQueries({ queryKey: orgKeys.scope(ORG_A) });
    expect(
      qc.getQueryData(orgKeys.apiKeys(ORG_A, { status: "all" })),
    ).toBeUndefined();
    expect(qc.getQueryData(orgKeys.deliveryDetail(ORG_A, DEL_2))).toBeUndefined();
    expect(qc.getQueryData(orgKeys.endpoints(ORG_B, {}))).toEqual({
      endpoints: ["b"],
    });
    expect(qc.getQueryData(authKeys.me)).toEqual({ session_id: "s1" });
  });
});

describe("RBAC and organization-status capability helpers (Phase 16F-3A-1)", () => {
  it("fails closed when role or organization status is undefined", () => {
    const emptyRole = getRoleCapabilities(undefined);
    expect(Object.values(emptyRole).every((value) => value === false)).toBe(true);

    const noOrg = getOrganizationCapabilities(undefined, undefined);
    expect(noOrg.canReadEndpoints).toBe(false);
    expect(noOrg.canReadAuditLogs).toBe(false);
    expect(noOrg.canCreateEndpoint).toBe(false);
    expect(noOrg.canCreateApiKey).toBe(false);
    expect(noOrg.canRetryDeliveries).toBe(false);

    const noStatus = getOrganizationCapabilities("owner", undefined);
    expect(noStatus.canReadEndpoints).toBe(false);
    expect(noStatus.canCreateEndpoint).toBe(false);
  });

  it("fails closed on unrecognized and prototype-key runtime role or status values (F16F3A1-04)", () => {
    const untrustedRoles = [
      "superadmin",
      "toString",
      "constructor",
      "__proto__",
      "valueOf",
      "hasOwnProperty",
      "",
    ];

    for (const rawRole of untrustedRoles) {
      const roleCaps = getRoleCapabilities(rawRole as OrganizationRole);
      expect(typeof roleCaps).toBe("object");
      expect(Object.values(roleCaps).every((value) => value === false)).toBe(
        true,
      );

      const orgCaps = getOrganizationCapabilities(
        rawRole as OrganizationRole,
        "active",
      );
      expect(orgCaps.canReadEndpoints).toBe(false);
      expect(orgCaps.canReadAuditLogs).toBe(false);
      expect(orgCaps.canCreateEndpoint).toBe(false);
      expect(orgCaps.canRotateEndpointSecret).toBe(false);
      expect(orgCaps.canCreateApiKey).toBe(false);
      expect(orgCaps.canRetryDeliveries).toBe(false);
    }

    const untrustedStatuses = ["deleted", "toString", "constructor", ""];
    for (const rawStatus of untrustedStatuses) {
      const orgCaps = getOrganizationCapabilities(
        "owner",
        rawStatus as OrganizationStatus,
      );
      expect(orgCaps.isReadOnlyOrganization).toBe(true);
      expect(orgCaps.canReadEndpoints).toBe(false);
      expect(orgCaps.canCreateEndpoint).toBe(false);
    }
  });

  type CapabilitySnapshot = Pick<
    OrganizationCapabilities,
    | "canReadEndpoints"
    | "canReadApiKeys"
    | "canReadEvents"
    | "canReadDeliveries"
    | "canReadAuditLogs"
    | "canCreateEndpoint"
    | "canEditEndpointMetadata"
    | "canEditEndpointDeliveryConfig"
    | "canPauseEndpoint"
    | "canActivateEndpoint"
    | "canDeleteEndpoint"
    | "canRotateEndpointSecret"
    | "canTestEndpoint"
    | "canCreateEndpointSubscription"
    | "canDeactivateEndpointSubscription"
    | "canCreateApiKey"
    | "canRevokeApiKey"
    | "canRetryDeliveries"
    | "isReadOnlyOrganization"
    | "isSuspendedOrganization"
  >;

  const matrixCases: ReadonlyArray<{
    readonly role: OrganizationRole;
    readonly status: OrganizationStatus;
    readonly expected: CapabilitySnapshot;
  }> = [
    // OWNER
    {
      role: "owner",
      status: "active",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
        canReadAuditLogs: true,
        canCreateEndpoint: true,
        canEditEndpointMetadata: true,
        canEditEndpointDeliveryConfig: true,
        canPauseEndpoint: true,
        canActivateEndpoint: true,
        canDeleteEndpoint: true,
        canRotateEndpointSecret: true,
        canTestEndpoint: true,
        canCreateEndpointSubscription: true,
        canDeactivateEndpointSubscription: true,
        canCreateApiKey: true,
        canRevokeApiKey: true,
        canRetryDeliveries: true,
        isReadOnlyOrganization: false,
        isSuspendedOrganization: false,
      },
    },
    {
      role: "owner",
      status: "suspended",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
        canReadAuditLogs: true,
        canCreateEndpoint: false,
        canEditEndpointMetadata: true,
        canEditEndpointDeliveryConfig: false,
        canPauseEndpoint: true,
        canActivateEndpoint: false,
        canDeleteEndpoint: true,
        canRotateEndpointSecret: true,
        canTestEndpoint: false,
        canCreateEndpointSubscription: false,
        canDeactivateEndpointSubscription: true,
        canCreateApiKey: false,
        canRevokeApiKey: true,
        canRetryDeliveries: false,
        isReadOnlyOrganization: false,
        isSuspendedOrganization: true,
      },
    },
    {
      role: "owner",
      status: "archived",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
        canReadAuditLogs: true,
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
        isReadOnlyOrganization: true,
        isSuspendedOrganization: false,
      },
    },
    // ADMIN (matches owner on dashboard resource scopes in rbac.go)
    {
      role: "admin",
      status: "active",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
        canReadAuditLogs: true,
        canCreateEndpoint: true,
        canEditEndpointMetadata: true,
        canEditEndpointDeliveryConfig: true,
        canPauseEndpoint: true,
        canActivateEndpoint: true,
        canDeleteEndpoint: true,
        canRotateEndpointSecret: true,
        canTestEndpoint: true,
        canCreateEndpointSubscription: true,
        canDeactivateEndpointSubscription: true,
        canCreateApiKey: true,
        canRevokeApiKey: true,
        canRetryDeliveries: true,
        isReadOnlyOrganization: false,
        isSuspendedOrganization: false,
      },
    },
    {
      role: "admin",
      status: "suspended",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
        canReadAuditLogs: true,
        canCreateEndpoint: false,
        canEditEndpointMetadata: true,
        canEditEndpointDeliveryConfig: false,
        canPauseEndpoint: true,
        canActivateEndpoint: false,
        canDeleteEndpoint: true,
        canRotateEndpointSecret: true,
        canTestEndpoint: false,
        canCreateEndpointSubscription: false,
        canDeactivateEndpointSubscription: true,
        canCreateApiKey: false,
        canRevokeApiKey: true,
        canRetryDeliveries: false,
        isReadOnlyOrganization: false,
        isSuspendedOrganization: true,
      },
    },
    {
      role: "admin",
      status: "archived",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
        canReadAuditLogs: true,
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
        isReadOnlyOrganization: true,
        isSuspendedOrganization: false,
      },
    },
    // MEMBER (developer-equivalent: no secret rotate, no api_keys:write, no audit:read)
    {
      role: "member",
      status: "active",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
        canReadAuditLogs: false,
        canCreateEndpoint: true,
        canEditEndpointMetadata: true,
        canEditEndpointDeliveryConfig: true,
        canPauseEndpoint: true,
        canActivateEndpoint: true,
        canDeleteEndpoint: true,
        canRotateEndpointSecret: false,
        canTestEndpoint: true,
        canCreateEndpointSubscription: true,
        canDeactivateEndpointSubscription: true,
        canCreateApiKey: false,
        canRevokeApiKey: false,
        canRetryDeliveries: true,
        isReadOnlyOrganization: false,
        isSuspendedOrganization: false,
      },
    },
    {
      role: "member",
      status: "suspended",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
        canReadAuditLogs: false,
        canCreateEndpoint: false,
        canEditEndpointMetadata: true,
        canEditEndpointDeliveryConfig: false,
        canPauseEndpoint: true,
        canActivateEndpoint: false,
        canDeleteEndpoint: true,
        canRotateEndpointSecret: false,
        canTestEndpoint: false,
        canCreateEndpointSubscription: false,
        canDeactivateEndpointSubscription: true,
        canCreateApiKey: false,
        canRevokeApiKey: false,
        canRetryDeliveries: false,
        isReadOnlyOrganization: false,
        isSuspendedOrganization: true,
      },
    },
    {
      role: "member",
      status: "archived",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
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
        isReadOnlyOrganization: true,
        isSuspendedOrganization: false,
      },
    },
    // VIEWER (read-only across endpoints/api-keys/events/deliveries; no audit:read, no writes/retries)
    {
      role: "viewer",
      status: "active",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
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
        isReadOnlyOrganization: false,
        isSuspendedOrganization: false,
      },
    },
    {
      role: "viewer",
      status: "suspended",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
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
        isReadOnlyOrganization: false,
        isSuspendedOrganization: true,
      },
    },
    {
      role: "viewer",
      status: "archived",
      expected: {
        canReadEndpoints: true,
        canReadApiKeys: true,
        canReadEvents: true,
        canReadDeliveries: true,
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
        isReadOnlyOrganization: true,
        isSuspendedOrganization: false,
      },
    },
  ];

  it.each(matrixCases)(
    "matches backend RBAC and org-status matrix for role=$role status=$status",
    ({ role, status, expected }) => {
      const actual = getOrganizationCapabilities(role, status);
      const { role: _roleCaps, ...snapshot } = actual;
      expect(snapshot).toEqual(expected);
    },
  );
});
