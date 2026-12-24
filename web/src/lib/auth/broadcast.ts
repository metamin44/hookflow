export const AUTH_BROADCAST_CHANNEL_NAME = "hookflow-auth";

export type AuthBroadcastMessage =
  | {
      readonly type: "auth:logout";
      readonly sourceTabId: string;
      readonly timestamp: number;
    }
  | {
      readonly type: "auth:logout_all";
      readonly sourceTabId: string;
      readonly timestamp: number;
    }
  | {
      readonly type: "auth:org_switch_started";
      readonly sourceTabId: string;
      readonly timestamp: number;
    }
  | {
      readonly type: "auth:org_switched";
      readonly sourceTabId: string;
      readonly activeOrganizationId: string;
      readonly timestamp: number;
    }
  | {
      readonly type: "auth:password_changed";
      readonly sourceTabId: string;
      readonly timestamp: number;
    }
  | {
      readonly type: "auth:session_invalidated";
      readonly sourceTabId: string;
      readonly timestamp: number;
    };

export type AuthBroadcastPayload =
  | { readonly type: "auth:logout" }
  | { readonly type: "auth:logout_all" }
  | { readonly type: "auth:org_switch_started" }
  | { readonly type: "auth:org_switched"; readonly activeOrganizationId: string }
  | { readonly type: "auth:password_changed" }
  | { readonly type: "auth:session_invalidated" };

export interface AuthBroadcastCoordinator {
  readonly tabId: string;
  readonly available: boolean;
  publish: (payload: AuthBroadcastPayload) => void;
  subscribe: (listener: (message: AuthBroadcastMessage) => void) => () => void;
  close: () => void;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function isAuthBroadcastMessage(
  value: unknown,
): value is AuthBroadcastMessage {
  if (!isRecord(value)) {
    return false;
  }
  const type = value["type"];
  const sourceTabId = value["sourceTabId"];
  const timestamp = value["timestamp"];
  if (
    typeof type !== "string" ||
    typeof sourceTabId !== "string" ||
    sourceTabId === "" ||
    typeof timestamp !== "number" ||
    !Number.isFinite(timestamp)
  ) {
    return false;
  }
  switch (type) {
    case "auth:logout":
    case "auth:logout_all":
    case "auth:org_switch_started":
    case "auth:password_changed":
    case "auth:session_invalidated":
      return true;
    case "auth:org_switched":
      return (
        typeof value["activeOrganizationId"] === "string" &&
        value["activeOrganizationId"] !== ""
      );
    default:
      return false;
  }
}

function createTabId(): string {
  if (
    typeof globalThis.crypto !== "undefined" &&
    typeof globalThis.crypto.randomUUID === "function"
  ) {
    return globalThis.crypto.randomUUID();
  }
  return `tab-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
}

/**
 * Creates a non-sensitive cross-tab auth coordinator using BroadcastChannel("hookflow-auth").
 * Falls back cleanly to a local no-op when BroadcastChannel is unavailable.
 */
export function createAuthBroadcastCoordinator(
  channelName: string = AUTH_BROADCAST_CHANNEL_NAME,
): AuthBroadcastCoordinator {
  const tabId = createTabId();
  const listeners = new Set<(message: AuthBroadcastMessage) => void>();

  if (typeof globalThis.BroadcastChannel !== "function") {
    return {
      tabId,
      available: false,
      publish: () => {},
      subscribe: (listener) => {
        listeners.add(listener);
        return () => {
          listeners.delete(listener);
        };
      },
      close: () => {
        listeners.clear();
      },
    };
  }

  const channel = new globalThis.BroadcastChannel(channelName);
  let closed = false;

  const handleMessage = (event: MessageEvent<unknown>) => {
    if (closed) {
      return;
    }
    if (!isAuthBroadcastMessage(event.data)) {
      return;
    }
    if (event.data.sourceTabId === tabId) {
      return;
    }
    for (const listener of listeners) {
      listener(event.data);
    }
  };

  channel.addEventListener("message", handleMessage);

  return {
    tabId,
    available: true,
    publish: (payload) => {
      if (closed) {
        return;
      }
      const message: AuthBroadcastMessage = {
        ...payload,
        sourceTabId: tabId,
        timestamp: Date.now(),
      };
      try {
        channel.postMessage(message);
      } catch {
        // Ignore closed-channel or browser-restricted postMessage errors.
      }
    },
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    close: () => {
      if (closed) {
        return;
      }
      closed = true;
      channel.removeEventListener("message", handleMessage);
      listeners.clear();
      channel.close();
    },
  };
}
