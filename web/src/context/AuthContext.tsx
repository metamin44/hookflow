import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import {
  CancelledError,
  useQuery,
  useQueryClient,
  type Query,
} from "@tanstack/react-query";

import type {
  GlobalErrorEventContext,
  GlobalErrorListener,
  SessionContextSnapshotProvider,
} from "../app/AppProviders.tsx";
import {
  cancelAndClearStaleOrganizationCaches,
  clearAllSessionCaches,
  clearOrganizationCaches,
  type SessionMutationContext,
} from "../app/queryClient.ts";
import {
  fetchAuthMe,
  postAuthLogin,
  postAuthLogout,
  postAuthLogoutAll,
  postChangePassword,
  postSwitchActiveOrganization,
  type AuthMeResponse,
  type ChangePasswordRequest,
  type LoginRequest,
  type LoginResponse,
  type SwitchOrganizationResponse,
} from "../lib/api/auth.ts";
import {
  apiClient,
  isApiError,
  type ApiClient,
  type ApiError,
} from "../lib/api/index.ts";
import {
  createAuthBroadcastCoordinator,
  type AuthBroadcastCoordinator,
  type AuthBroadcastMessage,
  type AuthBroadcastPayload,
} from "../lib/auth/broadcast.ts";
import {
  classifyForbiddenError,
  isInvalidCredentialsError,
  isNoActiveOrganizationError,
  isUnauthorizedSessionError,
  type GlobalAuthNotice,
} from "../lib/auth/errors.ts";
import { authKeys, isOrgQueryKey, orgKeys } from "../lib/auth/queryKeys.ts";

export const CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS = 15_000;

export type AuthBootstrapStatus =
  | "loading"
  | "authenticated"
  | "unauthenticated"
  | "error";

export interface AuthBanner {
  readonly tone: "info" | "warning";
  readonly message: string;
}

export interface LogoutOutcome {
  readonly serverLogoutSucceeded: boolean;
  readonly error?: ApiError;
}

export interface AuthContextValue {
  readonly status: AuthBootstrapStatus;
  readonly session: AuthMeResponse | undefined;
  readonly bootstrapError: ApiError | undefined;
  readonly sessionEpoch: number;
  readonly isRotatingSession: boolean;
  readonly isOrgTransitioning: boolean;
  readonly isLoggingOut: boolean;
  readonly globalNotice: GlobalAuthNotice | undefined;
  readonly authBanner: AuthBanner | undefined;
  readonly getSessionEpoch: () => number;
  readonly isCurrentSessionEpoch: (expectedEpoch: number) => boolean;
  readonly getActiveOrganizationId: () => string | undefined;
  readonly isCurrentSessionContext: (context: SessionMutationContext) => boolean;
  readonly clearGlobalNotice: () => void;
  readonly clearAuthBanner: () => void;
  readonly retryBootstrap: () => Promise<void>;
  readonly revalidateSession: () => Promise<AuthMeResponse | undefined>;
  readonly login: (credentials: LoginRequest) => Promise<LoginResponse>;
  readonly logout: () => Promise<LogoutOutcome>;
  readonly logoutAll: () => Promise<LogoutOutcome>;
  readonly switchOrganization: (
    organizationId: string,
  ) => Promise<SwitchOrganizationResponse>;
  readonly changePassword: (payload: ChangePasswordRequest) => Promise<void>;
  readonly handleApiError: (
    error: unknown,
    context?: GlobalErrorEventContext,
  ) => void;
}

const AuthContext = createContext<AuthContextValue | null>(null);

export interface AuthProviderProps {
  readonly children: ReactNode;
  readonly client?: ApiClient;
  readonly broadcastCoordinator?: AuthBroadcastCoordinator;
  readonly registerGlobalErrorHandler?: (
    handler: GlobalErrorListener,
    getSessionSnapshot: SessionContextSnapshotProvider,
  ) => () => void;
}

interface RevalidationEntry {
  readonly epoch: number;
  readonly allowWhenSignedOut: boolean;
  readonly promise: Promise<AuthMeResponse | undefined>;
}

/**
 * Concurrency and sessionEpoch semantics (F16F2-03, F16F2B-01..05):
 * - sessionEpochRef is incremented synchronously on every security-relevant
 *   session transition: logout/logout-all, confirmed 401 session invalidation,
 *   login commit, organization switch start, password change start, and
 *   cross-tab org-switch/password-change/logout notifications.
 * - Every async auth/rotation/revalidation operation captures its expected
 *   epoch synchronously BEFORE awaiting network I/O or other promises, and
 *   verifies isCurrentEpoch(expected) after every await and before mutating
 *   React state, QueryCache, or publishing broadcasts.
 * - hadAuthenticatedSessionRef tracks whether this tab has established an
 *   authenticated session in the current lifecycle so cold unauthenticated
 *   bootstrap 401s never display "session expired" or broadcast invalidation.
 * - isOrgTransitioningRef / isOrgTransitioning gate organization queries during
 *   local and cross-tab transitions so old-org observers unmount or disable
 *   before stale org cache entries are removed after committing new authKeys.me.
 */
export function AuthProvider({
  children,
  client = apiClient,
  broadcastCoordinator,
  registerGlobalErrorHandler,
}: AuthProviderProps) {
  const queryClient = useQueryClient();

  const [sessionEpoch, setSessionEpoch] = useState(0);
  const [isRotatingSession, setIsRotatingSession] = useState(false);
  const [isOrgTransitioning, setIsOrgTransitioning] = useState(false);
  const [isLoggingOut, setIsLoggingOut] = useState(false);
  const [globalNotice, setGlobalNotice] = useState<GlobalAuthNotice | undefined>(
    undefined,
  );
  const [authBanner, setAuthBanner] = useState<AuthBanner | undefined>(
    undefined,
  );
  const [forcedUnauthenticated, setForcedUnauthenticated] = useState(false);

  const sessionEpochRef = useRef(0);
  const forcedUnauthenticatedRef = useRef(false);
  const hadAuthenticatedSessionRef = useRef(false);
  const activeOrganizationIdRef = useRef<string | undefined>(undefined);
  const isRotatingRef = useRef(false);
  const isLoggingOutRef = useRef(false);
  const isOrgTransitioningRef = useRef(false);
  const orgTransitionTokenRef = useRef(0);
  const orgTransitionTimerRef = useRef<ReturnType<typeof setTimeout> | null>(
    null,
  );
  const crossTabRotationDeferralRef = useRef<{
    readonly token: number;
    deferredUnauthorized: boolean;
  } | null>(null);
  const rotationPromiseRef = useRef<Promise<unknown> | null>(null);
  const revalidationStateRef = useRef<RevalidationEntry | null>(null);
  const coordinatorRef = useRef<AuthBroadcastCoordinator | null>(null);
  const broadcastHandlerRef = useRef<(message: AuthBroadcastMessage) => void>(
    () => {},
  );

  const clearOrgTransitionTimer = useCallback(() => {
    if (orgTransitionTimerRef.current !== null) {
      clearTimeout(orgTransitionTimerRef.current);
      orgTransitionTimerRef.current = null;
    }
  }, []);

  const beginOrgTransition = useCallback((): number => {
    clearOrgTransitionTimer();
    crossTabRotationDeferralRef.current = null;
    const token = orgTransitionTokenRef.current + 1;
    orgTransitionTokenRef.current = token;
    isOrgTransitioningRef.current = true;
    setIsOrgTransitioning(true);
    return token;
  }, [clearOrgTransitionTimer]);

  const endOrgTransition = useCallback(
    (token: number): void => {
      if (orgTransitionTokenRef.current !== token) {
        return;
      }
      clearOrgTransitionTimer();
      crossTabRotationDeferralRef.current = null;
      isOrgTransitioningRef.current = false;
      setIsOrgTransitioning(false);
    },
    [clearOrgTransitionTimer],
  );

  const resetOrgTransition = useCallback((): void => {
    clearOrgTransitionTimer();
    crossTabRotationDeferralRef.current = null;
    orgTransitionTokenRef.current += 1;
    isOrgTransitioningRef.current = false;
    setIsOrgTransitioning(false);
  }, [clearOrgTransitionTimer]);

  const advanceSessionEpoch = useCallback((): number => {
    const next = sessionEpochRef.current + 1;
    sessionEpochRef.current = next;
    setSessionEpoch(next);
    return next;
  }, []);

  const getSessionEpoch = useCallback((): number => {
    return sessionEpochRef.current;
  }, []);

  const isCurrentEpoch = useCallback((expected: number): boolean => {
    return sessionEpochRef.current === expected;
  }, []);

  const getActiveOrganizationId = useCallback((): string | undefined => {
    return activeOrganizationIdRef.current;
  }, []);

  const isCurrentSessionContext = useCallback(
    (context: SessionMutationContext): boolean => {
      if (forcedUnauthenticatedRef.current) {
        return false;
      }
      if (sessionEpochRef.current !== context.sessionEpoch) {
        return false;
      }
      if (
        context.organizationId !== undefined &&
        activeOrganizationIdRef.current !== context.organizationId
      ) {
        return false;
      }
      return true;
    },
    [],
  );

  const getSessionSnapshot = useCallback((): SessionMutationContext => {
    const orgId = activeOrganizationIdRef.current;
    return {
      sessionEpoch: sessionEpochRef.current,
      ...(orgId !== undefined ? { organizationId: orgId } : {}),
    };
  }, []);

  const publishBroadcast = useCallback((payload: AuthBroadcastPayload) => {
    coordinatorRef.current?.publish(payload);
  }, []);

  const setSignedOutFlag = useCallback((signedOut: boolean) => {
    forcedUnauthenticatedRef.current = signedOut;
    setForcedUnauthenticated(signedOut);
  }, []);

  useEffect(() => {
    return () => {
      clearOrgTransitionTimer();
    };
  }, [clearOrgTransitionTimer]);

  // StrictMode-safe BroadcastChannel lifecycle (F16F2-02):
  // Owned coordinator is created and closed strictly within this effect so
  // React 19 StrictMode setup-cleanup-setup always leaves an open channel.
  useEffect(() => {
    const owned = broadcastCoordinator === undefined;
    const active = broadcastCoordinator ?? createAuthBroadcastCoordinator();
    coordinatorRef.current = active;

    const unsubscribe = active.subscribe((message) => {
      broadcastHandlerRef.current(message);
    });

    return () => {
      unsubscribe();
      if (coordinatorRef.current === active) {
        coordinatorRef.current = null;
      }
      if (owned) {
        active.close();
      }
    };
  }, [broadcastCoordinator]);

  const meQuery = useQuery<AuthMeResponse, ApiError>({
    queryKey: authKeys.me,
    queryFn: async ({ signal }) => {
      if (forcedUnauthenticatedRef.current) {
        throw new CancelledError({ silent: true });
      }
      const expectedEpoch = sessionEpochRef.current;
      try {
        const response = await fetchAuthMe(client, signal);
        if (
          signal.aborted ||
          forcedUnauthenticatedRef.current ||
          sessionEpochRef.current !== expectedEpoch
        ) {
          throw new CancelledError({ revert: true });
        }
        hadAuthenticatedSessionRef.current = true;
        activeOrganizationIdRef.current = response.data.active_organization_id;
        return response.data;
      } catch (error: unknown) {
        if (
          error instanceof CancelledError ||
          signal.aborted ||
          forcedUnauthenticatedRef.current ||
          sessionEpochRef.current !== expectedEpoch
        ) {
          throw new CancelledError({ revert: true });
        }
        throw error;
      }
    },
    staleTime: 30_000,
    refetchOnWindowFocus: () =>
      !isRotatingRef.current &&
      !isOrgTransitioningRef.current &&
      !forcedUnauthenticatedRef.current,
    retry: false,
    enabled: !forcedUnauthenticated,
  });

  const applyLocalSignedOut = useCallback(
    (banner?: AuthBanner) => {
      advanceSessionEpoch();
      hadAuthenticatedSessionRef.current = false;
      activeOrganizationIdRef.current = undefined;
      resetOrgTransition();
      setSignedOutFlag(true);
      setGlobalNotice(undefined);
      clearAllSessionCaches(queryClient);
      if (banner !== undefined) {
        setAuthBanner(banner);
      }
    },
    [advanceSessionEpoch, queryClient, resetOrgTransition, setSignedOutFlag],
  );

  // F16F2-01, F16F2B-04 & F16F2B-07: Authoritative 401 on ["auth", "me"] invalidates
  // previously established sessions with banner + broadcast, cold bootstrap 401s
  // transition silently, and intermediate 401s during a bounded cross-tab rotation
  // window are deferred until auth:org_switched or bounded safety timeout.
  const handleAuthoritativeMeUnauthorized = useCallback(() => {
    if (isRotatingRef.current || forcedUnauthenticatedRef.current) {
      return;
    }
    const deferral = crossTabRotationDeferralRef.current;
    if (
      deferral !== null &&
      deferral.token === orgTransitionTokenRef.current
    ) {
      deferral.deferredUnauthorized = true;
      return;
    }
    const wasAuthenticated =
      hadAuthenticatedSessionRef.current ||
      queryClient.getQueryData(authKeys.me) !== undefined;
    if (wasAuthenticated) {
      applyLocalSignedOut({
        tone: "info",
        message: "Your session has expired. Please sign in again.",
      });
      publishBroadcast({ type: "auth:session_invalidated" });
    } else {
      applyLocalSignedOut(undefined);
    }
  }, [applyLocalSignedOut, publishBroadcast, queryClient]);

  useEffect(() => {
    if (
      meQuery.error !== null &&
      isUnauthorizedSessionError(meQuery.error) &&
      !forcedUnauthenticatedRef.current &&
      !isRotatingRef.current
    ) {
      handleAuthoritativeMeUnauthorized();
    }
  }, [handleAuthoritativeMeUnauthorized, meQuery.error]);

  /**
   * Revalidates the server session via GET /v1/auth/me.
   *
   * Semantics of `allowWhenSignedOut` (F16F2B-02):
   * - When true (e.g., cross-tab `auth:org_switched` arriving while this tab
   *   is signed out), this request is permitted to run despite the tab being
   *   signed out *at invocation time* (`requestedEpoch`).
   * - It NEVER permits an earlier request to override a subsequent logout or
   *   invalidation, because any later logout advances `sessionEpochRef` and
   *   invalidates `isCurrentEpoch(requestedEpoch)` after every await.
   */
  const revalidateSession = useCallback(
    async (options?: {
      readonly allowWhenSignedOut?: boolean;
    }): Promise<AuthMeResponse | undefined> => {
      const requestedEpoch = sessionEpochRef.current;
      const allowWhenSignedOut = options?.allowWhenSignedOut === true;

      const inFlight = revalidationStateRef.current;
      if (
        inFlight !== null &&
        inFlight.epoch === requestedEpoch &&
        (!allowWhenSignedOut || inFlight.allowWhenSignedOut)
      ) {
        return inFlight.promise;
      }

      const run = (async (): Promise<AuthMeResponse | undefined> => {
        if (rotationPromiseRef.current !== null) {
          try {
            await rotationPromiseRef.current;
          } catch {
            // Rotation failed; re-check epoch before revalidating below.
          }
          if (!isCurrentEpoch(requestedEpoch)) {
            return undefined;
          }
        }

        if (!allowWhenSignedOut && forcedUnauthenticatedRef.current) {
          return undefined;
        }

        if (!isCurrentEpoch(requestedEpoch)) {
          return undefined;
        }

        try {
          const response = await fetchAuthMe(client);
          if (!isCurrentEpoch(requestedEpoch)) {
            return undefined;
          }
          await queryClient.cancelQueries({ queryKey: authKeys.me });
          if (!isCurrentEpoch(requestedEpoch)) {
            return undefined;
          }
          hadAuthenticatedSessionRef.current = true;
          activeOrganizationIdRef.current = response.data.active_organization_id;
          setSignedOutFlag(false);
          queryClient.setQueryData<AuthMeResponse>(authKeys.me, response.data);
          return response.data;
        } catch (error: unknown) {
          if (!isCurrentEpoch(requestedEpoch)) {
            return undefined;
          }
          if (isUnauthorizedSessionError(error)) {
            const wasAuthenticated =
              hadAuthenticatedSessionRef.current ||
              queryClient.getQueryData(authKeys.me) !== undefined;
            applyLocalSignedOut(
              wasAuthenticated
                ? {
                    tone: "info",
                    message: "Your session has expired. Please sign in again.",
                  }
                : undefined,
            );
            if (wasAuthenticated) {
              publishBroadcast({ type: "auth:session_invalidated" });
            }
            return undefined;
          }
          // Network or 5xx error must NOT be interpreted as logout (OD-16F2-01).
          return undefined;
        }
      })();

      const entry: RevalidationEntry = {
        epoch: requestedEpoch,
        allowWhenSignedOut,
        promise: run,
      };
      revalidationStateRef.current = entry;

      try {
        return await run;
      } finally {
        if (revalidationStateRef.current === entry) {
          revalidationStateRef.current = null;
        }
      }
    },
    [
      applyLocalSignedOut,
      client,
      isCurrentEpoch,
      publishBroadcast,
      queryClient,
      setSignedOutFlag,
    ],
  );

  const handleApiError = useCallback(
    (error: unknown, context?: GlobalErrorEventContext) => {
      if (error instanceof CancelledError) {
        return;
      }

      // Invalid login/password credentials are form errors, never global logout (OD-16F2-06).
      if (isInvalidCredentialsError(error)) {
        return;
      }

      const queryKey = context?.queryKey;
      const mutationContext = context?.mutationContext;

      // Authoritative ["auth", "me"] 401 invalidates local state directly without recursing.
      if (
        queryKey !== undefined &&
        queryKey[0] === authKeys.me[0] &&
        queryKey[1] === authKeys.me[1]
      ) {
        if (isUnauthorizedSessionError(error)) {
          handleAuthoritativeMeUnauthorized();
        }
        return;
      }

      // Drop errors belonging to superseded sessions or organizations (F16F2B-05).
      if (forcedUnauthenticatedRef.current) {
        return;
      }
      if (
        mutationContext !== undefined &&
        !isCurrentSessionContext(mutationContext)
      ) {
        return;
      }
      if (queryKey !== undefined && isOrgQueryKey(queryKey)) {
        const queryOrgId = queryKey[1];
        if (
          isOrgTransitioningRef.current ||
          (typeof queryOrgId === "string" &&
            activeOrganizationIdRef.current !== queryOrgId)
        ) {
          return;
        }
      }

      if (isUnauthorizedSessionError(error)) {
        const deferral = crossTabRotationDeferralRef.current;
        if (
          deferral !== null &&
          deferral.token === orgTransitionTokenRef.current
        ) {
          // Bounded deferral during cross-tab org rotation (F16F2B-07):
          // do not prematurely invalidate while peer tab commits rotated cookie;
          // auth:org_switched or the bounded safety timeout will revalidate and fail closed.
          deferral.deferredUnauthorized = true;
          return;
        }
        void revalidateSession();
        return;
      }

      const forbiddenNotice = classifyForbiddenError(error);
      if (forbiddenNotice !== undefined) {
        setGlobalNotice(forbiddenNotice);
        if (isNoActiveOrganizationError(error)) {
          void revalidateSession();
        }
      }
    },
    [
      handleAuthoritativeMeUnauthorized,
      isCurrentSessionContext,
      revalidateSession,
    ],
  );

  useEffect(() => {
    if (registerGlobalErrorHandler === undefined) {
      return undefined;
    }
    return registerGlobalErrorHandler(handleApiError, getSessionSnapshot);
  }, [getSessionSnapshot, handleApiError, registerGlobalErrorHandler]);

  const handleBroadcastMessage = useCallback(
    (message: AuthBroadcastMessage) => {
      switch (message.type) {
        case "auth:logout":
        case "auth:logout_all":
          void queryClient.cancelQueries();
          applyLocalSignedOut({
            tone: "info",
            message: "You were signed out in another tab.",
          });
          break;
        case "auth:session_invalidated":
          void queryClient.cancelQueries();
          applyLocalSignedOut({
            tone: "info",
            message: "Your session has expired. Please sign in again.",
          });
          break;
        case "auth:org_switch_started": {
          const token = beginOrgTransition();
          crossTabRotationDeferralRef.current = {
            token,
            deferredUnauthorized: false,
          };
          void queryClient.cancelQueries({ queryKey: authKeys.me });
          void queryClient.cancelQueries({ queryKey: orgKeys.all });
          orgTransitionTimerRef.current = setTimeout(() => {
            if (orgTransitionTokenRef.current === token) {
              // Bounded deferral expired without auth:org_switched: exit transition
              // and revalidate authoritatively so an expired/failed rotation fails closed.
              endOrgTransition(token);
              void revalidateSession();
            }
          }, CROSS_TAB_SWITCH_SAFETY_TIMEOUT_MS);
          break;
        }
        case "auth:org_switched": {
          const token = beginOrgTransition();
          const expectedEpoch = advanceSessionEpoch();
          const preTransitionOrgQueries = new Set(
            queryClient.getQueryCache().findAll({ queryKey: orgKeys.all }),
          );
          void queryClient.cancelQueries({ queryKey: authKeys.me });
          void queryClient.cancelQueries({ queryKey: orgKeys.all });
          void (async () => {
            try {
              const me = await revalidateSession({ allowWhenSignedOut: true });
              if (!isCurrentEpoch(expectedEpoch)) {
                return;
              }
              await cancelAndClearStaleOrganizationCaches(
                queryClient,
                me?.active_organization_id,
                preTransitionOrgQueries,
              );
            } finally {
              endOrgTransition(token);
            }
          })();
          break;
        }
        case "auth:password_changed": {
          const token = beginOrgTransition();
          const expectedEpoch = advanceSessionEpoch();
          const preTransitionOrgQueries = new Set(
            queryClient.getQueryCache().findAll({ queryKey: orgKeys.all }),
          );
          void queryClient.cancelQueries({ queryKey: authKeys.me });
          void queryClient.cancelQueries({ queryKey: orgKeys.all });
          void (async () => {
            try {
              const me = await revalidateSession();
              if (!isCurrentEpoch(expectedEpoch)) {
                return;
              }
              await cancelAndClearStaleOrganizationCaches(
                queryClient,
                me?.active_organization_id,
                preTransitionOrgQueries,
              );
              queryClient.removeQueries({ queryKey: authKeys.sessions });
            } finally {
              endOrgTransition(token);
            }
          })();
          break;
        }
      }
    },
    [
      advanceSessionEpoch,
      applyLocalSignedOut,
      beginOrgTransition,
      endOrgTransition,
      isCurrentEpoch,
      queryClient,
      revalidateSession,
    ],
  );

  // Lifecycle-safe handler sync (F16F2B-07): avoids render-time ref mutation while
  // keeping BroadcastChannel callbacks fresh across rerenders without reopening the channel.
  useLayoutEffect(() => {
    broadcastHandlerRef.current = handleBroadcastMessage;
  }, [handleBroadcastMessage]);

  const login = useCallback(
    async (credentials: LoginRequest): Promise<LoginResponse> => {
      // Advance epoch synchronously at login start (F16F2B-08) so any stale
      // pre-login background /auth/me or revalidateSession 401 is invalidated
      // and cannot abort this valid login, while a subsequent explicit logout
      // or cross-tab invalidation still advances the epoch and aborts login.
      const loginStartEpoch = advanceSessionEpoch();
      await queryClient.cancelQueries({ queryKey: authKeys.me });
      const response = await postAuthLogin(credentials, client);
      if (!isCurrentEpoch(loginStartEpoch)) {
        throw new Error(
          "Authentication state changed while signing in. Please try again.",
        );
      }
      const data = response.data;
      const committedEpoch = advanceSessionEpoch();
      await queryClient.cancelQueries({ queryKey: authKeys.me });
      if (!isCurrentEpoch(committedEpoch)) {
        throw new Error(
          "Authentication state changed while signing in. Please try again.",
        );
      }
      hadAuthenticatedSessionRef.current = true;
      activeOrganizationIdRef.current = data.active_organization_id;
      resetOrgTransition();
      setSignedOutFlag(false);
      setGlobalNotice(undefined);
      setAuthBanner(undefined);
      clearOrganizationCaches(queryClient);
      queryClient.setQueryData<AuthMeResponse>(authKeys.me, {
        user: data.user,
        session_id: data.session_id,
        ...(data.active_organization_id !== undefined
          ? { active_organization_id: data.active_organization_id }
          : {}),
        organizations: data.organizations,
      });
      return data;
    },
    [
      advanceSessionEpoch,
      client,
      isCurrentEpoch,
      queryClient,
      resetOrgTransition,
      setSignedOutFlag,
    ],
  );

  const performLogout = useCallback(
    async (allSessions: boolean): Promise<LogoutOutcome> => {
      // Advance epoch before awaiting network I/O so any in-flight rotation or
      // revalidation cannot commit stale authenticated state after logout starts.
      advanceSessionEpoch();
      isLoggingOutRef.current = true;
      setIsLoggingOut(true);
      let serverLogoutSucceeded = false;
      let serverError: ApiError | undefined;
      try {
        await queryClient.cancelQueries();
        if (allSessions) {
          await postAuthLogoutAll(client);
        } else {
          await postAuthLogout(client);
        }
        serverLogoutSucceeded = true;
      } catch (error: unknown) {
        if (isApiError(error)) {
          serverError = error;
        }
      } finally {
        isLoggingOutRef.current = false;
        setIsLoggingOut(false);
        const banner: AuthBanner = serverLogoutSucceeded
          ? {
              tone: "info",
              message: allSessions
                ? "Signed out of all sessions."
                : "You have been signed out.",
            }
          : {
              tone: "warning",
              message:
                "Local session data was cleared, but server-side sign-out could not be confirmed.",
            };
        applyLocalSignedOut(banner);
        publishBroadcast({
          type: allSessions ? "auth:logout_all" : "auth:logout",
        });
      }

      if (!serverLogoutSucceeded) {
        return {
          serverLogoutSucceeded: false,
          ...(serverError !== undefined ? { error: serverError } : {}),
        };
      }
      return { serverLogoutSucceeded: true };
    },
    [
      advanceSessionEpoch,
      applyLocalSignedOut,
      client,
      publishBroadcast,
      queryClient,
    ],
  );

  const logout = useCallback(() => performLogout(false), [performLogout]);
  const logoutAll = useCallback(() => performLogout(true), [performLogout]);

  const switchOrganization = useCallback(
    async (organizationId: string): Promise<SwitchOrganizationResponse> => {
      if (isLoggingOutRef.current) {
        throw new Error("Cannot switch organizations while signing out.");
      }
      if (rotationPromiseRef.current !== null || isRotatingRef.current) {
        throw new Error(
          "A session update is already in progress. Please wait for it to finish.",
        );
      }

      const expectedEpoch = advanceSessionEpoch();
      let shouldRevalidateAfterFailure = false;

      const run = (async (): Promise<SwitchOrganizationResponse> => {
        isRotatingRef.current = true;
        setIsRotatingSession(true);
        const transitionToken = beginOrgTransition();
        setGlobalNotice(undefined);

        let serverSwitchSucceeded = false;
        let preTransitionOrgQueries: ReadonlySet<Query> | undefined;

        try {
          publishBroadcast({ type: "auth:org_switch_started" });
          preTransitionOrgQueries = new Set(
            queryClient.getQueryCache().findAll({ queryKey: orgKeys.all }),
          );
          await queryClient.cancelQueries({ queryKey: authKeys.me });
          await queryClient.cancelQueries({ queryKey: orgKeys.all });

          const response = await postSwitchActiveOrganization(
            organizationId,
            client,
          );
          serverSwitchSucceeded = true;
          if (!isCurrentEpoch(expectedEpoch)) {
            throw new Error(
              "Session state changed while switching organizations.",
            );
          }

          const meResp = await fetchAuthMe(client);
          if (!isCurrentEpoch(expectedEpoch)) {
            throw new Error(
              "Session state changed while refreshing authentication context.",
            );
          }

          // Commit authoritative authKeys.me BEFORE removing stale org queries so
          // mounted old-org observers unmount/disable instead of refetching (F16F2B-03).
          hadAuthenticatedSessionRef.current = true;
          activeOrganizationIdRef.current = meResp.data.active_organization_id;
          queryClient.setQueryData<AuthMeResponse>(authKeys.me, meResp.data);

          await cancelAndClearStaleOrganizationCaches(
            queryClient,
            meResp.data.active_organization_id,
            preTransitionOrgQueries,
          );
          if (!isCurrentEpoch(expectedEpoch)) {
            throw new Error(
              "Session state changed while switching organizations.",
            );
          }

          publishBroadcast({
            type: "auth:org_switched",
            activeOrganizationId: response.data.active_organization_id,
          });
          return response.data;
        } catch (error: unknown) {
          if (serverSwitchSucceeded && isCurrentEpoch(expectedEpoch)) {
            await cancelAndClearStaleOrganizationCaches(
              queryClient,
              undefined,
              preTransitionOrgQueries,
            );
          }
          if (
            isCurrentEpoch(expectedEpoch) &&
            (isUnauthorizedSessionError(error) ||
              (isApiError(error) && error.status === 404))
          ) {
            shouldRevalidateAfterFailure = true;
          }
          throw error;
        } finally {
          isRotatingRef.current = false;
          setIsRotatingSession(false);
          endOrgTransition(transitionToken);
        }
      })();

      rotationPromiseRef.current = run;
      try {
        return await run;
      } finally {
        if (rotationPromiseRef.current === run) {
          rotationPromiseRef.current = null;
        }
        if (shouldRevalidateAfterFailure && isCurrentEpoch(expectedEpoch)) {
          void revalidateSession();
        }
      }
    },
    [
      advanceSessionEpoch,
      beginOrgTransition,
      client,
      endOrgTransition,
      isCurrentEpoch,
      publishBroadcast,
      queryClient,
      revalidateSession,
    ],
  );

  const changePassword = useCallback(
    async (payload: ChangePasswordRequest): Promise<void> => {
      if (rotationPromiseRef.current !== null || isRotatingRef.current) {
        throw new Error(
          "A session update is already in progress. Please wait for it to finish.",
        );
      }

      const expectedEpoch = advanceSessionEpoch();

      const run = (async (): Promise<void> => {
        isRotatingRef.current = true;
        setIsRotatingSession(true);
        const transitionToken = beginOrgTransition();
        let serverPasswordChanged = false;
        let preTransitionOrgQueries: ReadonlySet<Query> | undefined;
        try {
          preTransitionOrgQueries = new Set(
            queryClient.getQueryCache().findAll({ queryKey: orgKeys.all }),
          );
          await queryClient.cancelQueries({ queryKey: authKeys.me });
          await queryClient.cancelQueries({ queryKey: orgKeys.all });

          await postChangePassword(payload, client);
          serverPasswordChanged = true;
          if (!isCurrentEpoch(expectedEpoch)) {
            return;
          }

          const meResp = await fetchAuthMe(client);
          if (!isCurrentEpoch(expectedEpoch)) {
            return;
          }

          hadAuthenticatedSessionRef.current = true;
          activeOrganizationIdRef.current = meResp.data.active_organization_id;
          queryClient.setQueryData<AuthMeResponse>(authKeys.me, meResp.data);

          await cancelAndClearStaleOrganizationCaches(
            queryClient,
            meResp.data.active_organization_id,
            preTransitionOrgQueries,
          );
          queryClient.removeQueries({ queryKey: authKeys.sessions });
          if (!isCurrentEpoch(expectedEpoch)) {
            return;
          }
          publishBroadcast({ type: "auth:password_changed" });
        } catch (error: unknown) {
          if (serverPasswordChanged && isCurrentEpoch(expectedEpoch)) {
            await cancelAndClearStaleOrganizationCaches(
              queryClient,
              undefined,
              preTransitionOrgQueries,
            );
            queryClient.removeQueries({ queryKey: authKeys.sessions });
          }
          throw error;
        } finally {
          isRotatingRef.current = false;
          setIsRotatingSession(false);
          endOrgTransition(transitionToken);
        }
      })();

      rotationPromiseRef.current = run;
      try {
        await run;
      } finally {
        if (rotationPromiseRef.current === run) {
          rotationPromiseRef.current = null;
        }
      }
    },
    [
      advanceSessionEpoch,
      beginOrgTransition,
      client,
      endOrgTransition,
      isCurrentEpoch,
      publishBroadcast,
      queryClient,
    ],
  );

  const retryBootstrap = useCallback(async () => {
    setSignedOutFlag(false);
    await meQuery.refetch();
  }, [meQuery, setSignedOutFlag]);

  const status: AuthBootstrapStatus = useMemo(() => {
    if (forcedUnauthenticated) {
      return "unauthenticated";
    }
    const queryError: unknown = meQuery.error;
    // Authoritative 401 from /v1/auth/me takes precedence over stale cached data (F16F2-01).
    if (queryError !== null && isUnauthorizedSessionError(queryError)) {
      return "unauthenticated";
    }
    if (meQuery.isPending) {
      return "loading";
    }
    if (meQuery.data !== undefined) {
      return "authenticated";
    }
    if (queryError !== null && !(queryError instanceof CancelledError)) {
      return "error";
    }
    return "unauthenticated";
  }, [forcedUnauthenticated, meQuery.data, meQuery.error, meQuery.isPending]);

  const bootstrapError =
    status === "error" && isApiError(meQuery.error) ? meQuery.error : undefined;

  const value = useMemo<AuthContextValue>(
    () => ({
      status,
      session: status === "authenticated" ? meQuery.data : undefined,
      bootstrapError,
      sessionEpoch,
      isRotatingSession,
      isOrgTransitioning,
      isLoggingOut,
      globalNotice,
      authBanner,
      getSessionEpoch,
      isCurrentSessionEpoch: isCurrentEpoch,
      getActiveOrganizationId,
      isCurrentSessionContext,
      clearGlobalNotice: () => setGlobalNotice(undefined),
      clearAuthBanner: () => setAuthBanner(undefined),
      retryBootstrap,
      revalidateSession: () => revalidateSession(),
      login,
      logout,
      logoutAll,
      switchOrganization,
      changePassword,
      handleApiError,
    }),
    [
      authBanner,
      bootstrapError,
      changePassword,
      getActiveOrganizationId,
      getSessionEpoch,
      globalNotice,
      handleApiError,
      isCurrentEpoch,
      isCurrentSessionContext,
      isLoggingOut,
      isOrgTransitioning,
      isRotatingSession,
      login,
      logout,
      logoutAll,
      meQuery.data,
      retryBootstrap,
      revalidateSession,
      sessionEpoch,
      status,
      switchOrganization,
    ],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (ctx === null) {
    throw new Error("useAuth must be used within an AuthProvider");
  }
  return ctx;
}
