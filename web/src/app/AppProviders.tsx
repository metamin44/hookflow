import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import {
  QueryClientProvider,
  type Mutation,
  type QueryClient,
} from "@tanstack/react-query";

import { ApiClientProvider } from "../context/ApiClientContext.tsx";
import { AuthProvider } from "../context/AuthContext.tsx";
import { OrganizationProvider } from "../context/OrganizationContext.tsx";
import { apiClient, type ApiClient } from "../lib/api/index.ts";
import type { AuthBroadcastCoordinator } from "../lib/auth/broadcast.ts";
import {
  createAppQueryClient,
  extractSessionMutationContextFromMeta,
  type SessionMutationContext,
} from "./queryClient.ts";

export interface GlobalErrorEventContext {
  readonly queryKey?: readonly unknown[];
  readonly mutationContext?: SessionMutationContext;
}

export type GlobalErrorListener = (
  error: unknown,
  context?: GlobalErrorEventContext,
) => void;

export type SessionContextSnapshotProvider = () => SessionMutationContext;

export interface AppProvidersProps {
  readonly children: ReactNode;
  readonly client?: ApiClient;
  readonly broadcastCoordinator?: AuthBroadcastCoordinator;
  /**
   * Optional read-only inspection callback (primarily for tests) to observe
   * the QueryClient instance without bypassing mandatory global error wiring.
   */
  readonly onQueryClientReady?: (queryClient: QueryClient) => void;
}

export function AppProviders({
  children,
  client = apiClient,
  broadcastCoordinator,
  onQueryClientReady,
}: AppProvidersProps) {
  const errorListenerRef = useRef<GlobalErrorListener | null>(null);
  const sessionSnapshotRef = useRef<SessionContextSnapshotProvider | null>(null);
  const mutationContextMapRef = useRef(
    new WeakMap<
      Mutation<unknown, unknown, unknown, unknown>,
      SessionMutationContext
    >(),
  );

  // Always construct QueryClient with mandatory QueryCache and MutationCache
  // global callbacks so auth/401/403 and mutation-epoch isolation can never be bypassed.
  const [ownedQueryClient] = useState<QueryClient>(() =>
    createAppQueryClient({
      onQueryError: (error, queryKey) => {
        errorListenerRef.current?.(error, { queryKey });
      },
      onMutationStart: (mutation) => {
        const explicitMetaContext = extractSessionMutationContextFromMeta(
          mutation.options.meta,
        );
        const stampedContext =
          explicitMetaContext ?? sessionSnapshotRef.current?.();
        if (stampedContext !== undefined) {
          mutationContextMapRef.current.set(mutation, stampedContext);
        }
      },
      onMutationError: (error, meta, mutation) => {
        const mutationContext =
          mutationContextMapRef.current.get(mutation) ??
          extractSessionMutationContextFromMeta(meta);
        errorListenerRef.current?.(
          error,
          mutationContext !== undefined ? { mutationContext } : undefined,
        );
      },
    }),
  );

  useEffect(() => {
    onQueryClientReady?.(ownedQueryClient);
  }, [onQueryClientReady, ownedQueryClient]);

  const registerGlobalErrorHandler = useCallback(
    (
      handler: GlobalErrorListener,
      getSessionSnapshot: SessionContextSnapshotProvider,
    ) => {
      errorListenerRef.current = handler;
      sessionSnapshotRef.current = getSessionSnapshot;
      return () => {
        if (errorListenerRef.current === handler) {
          errorListenerRef.current = null;
        }
        if (sessionSnapshotRef.current === getSessionSnapshot) {
          sessionSnapshotRef.current = null;
        }
      };
    },
    [],
  );

  return (
    <QueryClientProvider client={ownedQueryClient}>
      <ApiClientProvider client={client}>
        <AuthProvider
          client={client}
          {...(broadcastCoordinator !== undefined ? { broadcastCoordinator } : {})}
          registerGlobalErrorHandler={registerGlobalErrorHandler}
        >
          <OrganizationProvider>{children}</OrganizationProvider>
        </AuthProvider>
      </ApiClientProvider>
    </QueryClientProvider>
  );
}
