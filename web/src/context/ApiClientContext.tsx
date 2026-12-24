import { createContext, useContext, type ReactNode } from "react";

import type { ApiClient } from "../lib/api/index.ts";

const ApiClientContext = createContext<ApiClient | null>(null);

export interface ApiClientProviderProps {
  readonly client: ApiClient;
  readonly children: ReactNode;
}

/**
 * Provides the single shared ApiClient instance to both authentication and
 * organization-scoped feature modules without creating secondary clients.
 */
export function ApiClientProvider({
  client,
  children,
}: ApiClientProviderProps) {
  return (
    <ApiClientContext.Provider value={client}>
      {children}
    </ApiClientContext.Provider>
  );
}

/**
 * Returns the injected ApiClient from the nearest ApiClientProvider.
 * Throws a clear developer-facing error when called outside a provider.
 */
export function useApiClient(): ApiClient {
  const client = useContext(ApiClientContext);
  if (client === null) {
    throw new Error(
      "useApiClient must be used within an ApiClientProvider (e.g. AppProviders)",
    );
  }
  return client;
}
