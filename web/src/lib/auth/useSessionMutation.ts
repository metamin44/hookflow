import { useCallback, useMemo, useRef } from "react";
import {
  useMutation,
  type MutateOptions,
  type UseMutationOptions,
  type UseMutationResult,
} from "@tanstack/react-query";

import type { SessionMutationContext } from "../../app/queryClient.ts";
import { useAuth } from "../../context/AuthContext.tsx";

export interface SessionMutateOptions<
  TData = unknown,
  TError = Error,
  TVariables = void,
  TContext = unknown,
> {
  readonly onSuccess?: (
    data: TData,
    variables: TVariables,
    context: TContext | undefined,
    sessionContext: SessionMutationContext,
  ) => unknown;
  readonly onError?: (
    error: TError,
    variables: TVariables,
    context: TContext | undefined,
    sessionContext: SessionMutationContext,
  ) => unknown;
  readonly onSettled?: (
    data: TData | undefined,
    error: TError | null,
    variables: TVariables,
    context: TContext | undefined,
    sessionContext: SessionMutationContext,
  ) => unknown;
}

export type SessionMutateFunction<
  TData = unknown,
  TError = Error,
  TVariables = void,
  TContext = unknown,
> = [TVariables] extends [void]
  ? (
      variables?: TVariables,
      options?: SessionMutateOptions<TData, TError, TVariables, TContext>,
    ) => void
  : (
      variables: TVariables,
      options?: SessionMutateOptions<TData, TError, TVariables, TContext>,
    ) => void;

export type SessionMutateAsyncFunction<
  TData = unknown,
  TError = Error,
  TVariables = void,
  TContext = unknown,
> = [TVariables] extends [void]
  ? (
      variables?: TVariables,
      options?: SessionMutateOptions<TData, TError, TVariables, TContext>,
    ) => Promise<TData>
  : (
      variables: TVariables,
      options?: SessionMutateOptions<TData, TError, TVariables, TContext>,
    ) => Promise<TData>;

export interface SessionMutationOptions<
  TData = unknown,
  TError = Error,
  TVariables = void,
  TContext = unknown,
> extends Omit<
    UseMutationOptions<TData, TError, TVariables, TContext>,
    "onMutate" | "onSuccess" | "onError" | "onSettled"
  > {
  /**
   * Optional explicit organization ID bound to this mutation.
   * When omitted and scopeToActiveOrganization is true (the default),
   * the current active organization ID is captured synchronously at invocation time.
   */
  readonly organizationId?: string;
  /**
   * Defaults to true: captures active organization ID alongside sessionEpoch
   * so an org switch invalidates stale mutation callbacks. Set false only for
   * user-level mutations that are not organization-scoped.
   */
  readonly scopeToActiveOrganization?: boolean;
  readonly onMutate?: (
    variables: TVariables,
    sessionContext: SessionMutationContext,
  ) => Promise<TContext | undefined> | TContext | undefined;
  readonly onSuccess?: (
    data: TData,
    variables: TVariables,
    context: TContext | undefined,
    sessionContext: SessionMutationContext,
  ) => Promise<unknown> | unknown;
  readonly onError?: (
    error: TError,
    variables: TVariables,
    context: TContext | undefined,
    sessionContext: SessionMutationContext,
  ) => Promise<unknown> | unknown;
  readonly onSettled?: (
    data: TData | undefined,
    error: TError | null,
    variables: TVariables,
    context: TContext | undefined,
    sessionContext: SessionMutationContext,
  ) => Promise<unknown> | unknown;
}

interface GuardedMutationContext<TContext> {
  readonly sessionContext: SessionMutationContext;
  readonly userContext: TContext | undefined;
}

export type SessionMutationResult<
  TData = unknown,
  TError = Error,
  TVariables = void,
  TContext = unknown,
> = Omit<
  UseMutationResult<TData, TError, TVariables, TContext>,
  "mutate" | "mutateAsync" | "context"
> & {
  readonly context: TContext | undefined;
  readonly mutate: SessionMutateFunction<TData, TError, TVariables, TContext>;
  readonly mutateAsync: SessionMutateAsyncFunction<
    TData,
    TError,
    TVariables,
    TContext
  >;
};

/**
 * Session- and organization-epoch-aware wrapper around TanStack Query's useMutation.
 *
 * Captures the active sessionEpoch and organizationId synchronously at mutation
 * invocation time and guards BOTH hook-level and per-call (mutate/mutateAsync)
 * onSuccess, onError, and onSettled callbacks if the session or active
 * organization changed while the mutation was in flight.
 */
export function useSessionMutation<
  TData = unknown,
  TError = Error,
  TVariables = void,
  TContext = unknown,
>(
  options: SessionMutationOptions<TData, TError, TVariables, TContext>,
): SessionMutationResult<TData, TError, TVariables, TContext> {
  const {
    getSessionEpoch,
    getActiveOrganizationId,
    isCurrentSessionContext,
  } = useAuth();

  const {
    organizationId,
    scopeToActiveOrganization = true,
    onMutate,
    onSuccess,
    onError,
    onSettled,
    ...rest
  } = options;

  const captureSessionContext = useCallback((): SessionMutationContext => {
    const boundOrgId =
      organizationId ??
      (scopeToActiveOrganization ? getActiveOrganizationId() : undefined);
    return {
      sessionEpoch: getSessionEpoch(),
      ...(boundOrgId !== undefined ? { organizationId: boundOrgId } : {}),
    };
  }, [
    getActiveOrganizationId,
    getSessionEpoch,
    organizationId,
    scopeToActiveOrganization,
  ]);

  // Per-invocation WeakMap keyed by TanStack Query 5.108.7's unique
  // mutationFnContext object created inside Mutation.execute(). Preserves the
  // exact invocation SessionMutationContext for hook-level onError/onSettled even
  // when user onMutate throws before returning GuardedMutationContext (F16F2F-02),
  // with zero cross-contamination between concurrent invocations.
  const invocationContextMapRef = useRef(
    new WeakMap<object, SessionMutationContext>(),
  );

  const mutation = useMutation<
    TData,
    TError,
    TVariables,
    GuardedMutationContext<TContext>
  >({
    ...rest,
    onMutate: async (variables, mutationFnContext) => {
      const sessionContext = captureSessionContext();
      invocationContextMapRef.current.set(mutationFnContext, sessionContext);
      const userContext =
        onMutate !== undefined
          ? await onMutate(variables, sessionContext)
          : undefined;
      return {
        sessionContext,
        userContext,
      };
    },
    onSuccess: async (data, variables, context, mutationFnContext) => {
      const sessionContext =
        context?.sessionContext ??
        invocationContextMapRef.current.get(mutationFnContext);
      if (
        sessionContext === undefined ||
        !isCurrentSessionContext(sessionContext)
      ) {
        return;
      }
      await onSuccess?.(
        data,
        variables,
        context?.userContext,
        sessionContext,
      );
    },
    onError: async (error, variables, context, mutationFnContext) => {
      const sessionContext =
        context?.sessionContext ??
        invocationContextMapRef.current.get(mutationFnContext);
      if (
        sessionContext === undefined ||
        !isCurrentSessionContext(sessionContext)
      ) {
        return;
      }
      await onError?.(
        error,
        variables,
        context?.userContext,
        sessionContext,
      );
    },
    onSettled: async (data, error, variables, context, mutationFnContext) => {
      const sessionContext =
        context?.sessionContext ??
        invocationContextMapRef.current.get(mutationFnContext);
      if (
        sessionContext === undefined ||
        !isCurrentSessionContext(sessionContext)
      ) {
        return;
      }
      await onSettled?.(
        data,
        error,
        variables,
        context?.userContext,
        sessionContext,
      );
    },
  });

  const wrapCallOptions = useCallback(
    (
      callOptions:
        | SessionMutateOptions<TData, TError, TVariables, TContext>
        | undefined,
      fallbackSessionContext: SessionMutationContext,
    ):
      | MutateOptions<
          TData,
          TError,
          TVariables,
          GuardedMutationContext<TContext>
        >
      | undefined => {
      if (callOptions === undefined) {
        return undefined;
      }

      const wrapped: MutateOptions<
        TData,
        TError,
        TVariables,
        GuardedMutationContext<TContext>
      > = {};

      if (callOptions.onSuccess !== undefined) {
        const userOnSuccess = callOptions.onSuccess;
        wrapped.onSuccess = (data, variables, guardedContext) => {
          const sessionContext =
            guardedContext?.sessionContext ?? fallbackSessionContext;
          if (!isCurrentSessionContext(sessionContext)) {
            return;
          }
          userOnSuccess(
            data,
            variables,
            guardedContext?.userContext,
            sessionContext,
          );
        };
      }

      if (callOptions.onError !== undefined) {
        const userOnError = callOptions.onError;
        wrapped.onError = (error, variables, guardedContext) => {
          const sessionContext =
            guardedContext?.sessionContext ?? fallbackSessionContext;
          if (!isCurrentSessionContext(sessionContext)) {
            return;
          }
          userOnError(
            error,
            variables,
            guardedContext?.userContext,
            sessionContext,
          );
        };
      }

      if (callOptions.onSettled !== undefined) {
        const userOnSettled = callOptions.onSettled;
        wrapped.onSettled = (data, error, variables, guardedContext) => {
          const sessionContext =
            guardedContext?.sessionContext ?? fallbackSessionContext;
          if (!isCurrentSessionContext(sessionContext)) {
            return;
          }
          userOnSettled(
            data,
            error,
            variables,
            guardedContext?.userContext,
            sessionContext,
          );
        };
      }

      return wrapped;
    },
    [isCurrentSessionContext],
  );

  const rawMutate = mutation.mutate;
  const rawMutateAsync = mutation.mutateAsync;

  const guardedMutate = useCallback(
    (
      variables?: TVariables,
      callOptions?: SessionMutateOptions<TData, TError, TVariables, TContext>,
    ) => {
      const fallbackSessionContext = captureSessionContext();
      const wrappedOptions = wrapCallOptions(
        callOptions,
        fallbackSessionContext,
      );
      if (wrappedOptions !== undefined) {
        rawMutate(variables as TVariables, wrappedOptions);
      } else {
        rawMutate(variables as TVariables);
      }
    },
    [captureSessionContext, rawMutate, wrapCallOptions],
  ) as SessionMutateFunction<TData, TError, TVariables, TContext>;

  const guardedMutateAsync = useCallback(
    (
      variables?: TVariables,
      callOptions?: SessionMutateOptions<TData, TError, TVariables, TContext>,
    ): Promise<TData> => {
      const fallbackSessionContext = captureSessionContext();
      const wrappedOptions = wrapCallOptions(
        callOptions,
        fallbackSessionContext,
      );
      if (wrappedOptions !== undefined) {
        return rawMutateAsync(variables as TVariables, wrappedOptions);
      }
      return rawMutateAsync(variables as TVariables);
    },
    [captureSessionContext, rawMutateAsync, wrapCallOptions],
  ) as SessionMutateAsyncFunction<TData, TError, TVariables, TContext>;

  return useMemo(
    () =>
      ({
        ...mutation,
        context: mutation.context?.userContext,
        mutate: guardedMutate,
        mutateAsync: guardedMutateAsync,
      }) as SessionMutationResult<TData, TError, TVariables, TContext>,
    [guardedMutate, guardedMutateAsync, mutation],
  );
}
