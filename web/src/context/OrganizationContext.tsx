import { createContext, useContext, useMemo, type ReactNode } from "react";

import type {
  SwitchOrganizationResponse,
  UserOrganization,
} from "../lib/api/auth.ts";
import { useAuth } from "./AuthContext.tsx";

export interface OrganizationContextValue {
  readonly organizations: readonly UserOrganization[];
  readonly activeOrganizationId: string | undefined;
  readonly activeOrganization: UserOrganization | undefined;
  readonly activeRole: UserOrganization["role"] | undefined;
  readonly activeStatus: UserOrganization["organization_status"] | undefined;
  readonly isSwitching: boolean;
  readonly isTransitioning: boolean;
  readonly canQueryOrganization: (organizationId: string | undefined) => boolean;
  readonly switchOrganization: (
    organizationId: string,
  ) => Promise<SwitchOrganizationResponse>;
}

const OrganizationContext = createContext<OrganizationContextValue | null>(null);

export function OrganizationProvider({ children }: { readonly children: ReactNode }) {
  const {
    status,
    session,
    isRotatingSession,
    isOrgTransitioning,
    switchOrganization,
  } = useAuth();

  const value = useMemo<OrganizationContextValue>(() => {
    const organizations = session?.organizations ?? [];
    const activeOrganizationId = session?.active_organization_id;
    const activeOrganization =
      activeOrganizationId !== undefined
        ? organizations.find(
            (org) => org.organization_id === activeOrganizationId,
          )
        : undefined;
    const resolvedActiveId = activeOrganization?.organization_id;
    const isTransitioning = isRotatingSession || isOrgTransitioning;

    return {
      organizations,
      activeOrganizationId: resolvedActiveId,
      activeOrganization,
      activeRole: activeOrganization?.role,
      activeStatus: activeOrganization?.organization_status,
      isSwitching: isRotatingSession,
      isTransitioning,
      canQueryOrganization: (organizationId: string | undefined) =>
        status === "authenticated" &&
        !isTransitioning &&
        organizationId !== undefined &&
        resolvedActiveId === organizationId,
      switchOrganization,
    };
  }, [isOrgTransitioning, isRotatingSession, session, status, switchOrganization]);

  return (
    <OrganizationContext.Provider value={value}>
      {children}
    </OrganizationContext.Provider>
  );
}

export function useOrganization(): OrganizationContextValue {
  const ctx = useContext(OrganizationContext);
  if (ctx === null) {
    throw new Error(
      "useOrganization must be used within an OrganizationProvider",
    );
  }
  return ctx;
}
