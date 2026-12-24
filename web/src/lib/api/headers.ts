const MAX_IDEMPOTENCY_KEY_BYTES = 200;

export interface ApiResponseHeaders {
  readonly etag?: string;
  readonly retryAfter?: string;
  readonly retryAfterSeconds?: number;
  readonly requestId?: string;
  readonly location?: string;
  readonly idempotentReplay: boolean;
}

function readOptionalHeader(headers: Headers, name: string): string | undefined {
  const value = headers.get(name);
  if (value === null) {
    return undefined;
  }
  const trimmed = value.trim();
  return trimmed === "" ? undefined : trimmed;
}

export function parseRetryAfterSeconds(
  rawValue: string | undefined,
  nowMs: number = Date.now(),
): number | undefined {
  if (rawValue === undefined) {
    return undefined;
  }
  if (/^\d+$/.test(rawValue)) {
    const parsed = Number.parseInt(rawValue, 10);
    return Number.isSafeInteger(parsed) ? parsed : undefined;
  }
  const timestampMs = Date.parse(rawValue);
  if (Number.isNaN(timestampMs)) {
    return undefined;
  }
  return Math.max(0, Math.ceil((timestampMs - nowMs) / 1000));
}

export function extractResponseHeaders(
  headers: Headers,
  nowMs: number = Date.now(),
): ApiResponseHeaders {
  const etag = readOptionalHeader(headers, "ETag");
  const retryAfter = readOptionalHeader(headers, "Retry-After");
  const retryAfterSeconds = parseRetryAfterSeconds(retryAfter, nowMs);
  const requestId = readOptionalHeader(headers, "X-Request-Id");
  const location = readOptionalHeader(headers, "Location");
  const replayRaw = readOptionalHeader(headers, "HookFlow-Idempotent-Replay");

  return {
    ...(etag !== undefined ? { etag } : {}),
    ...(retryAfter !== undefined ? { retryAfter } : {}),
    ...(retryAfterSeconds !== undefined ? { retryAfterSeconds } : {}),
    ...(requestId !== undefined ? { requestId } : {}),
    ...(location !== undefined ? { location } : {}),
    idempotentReplay: replayRaw?.toLowerCase() === "true",
  };
}

function hasControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f || (code >= 0x80 && code <= 0x9f)) {
      return true;
    }
  }
  return false;
}

export function validateIdempotencyKey(key: string): string {
  if (key.trim() === "" || hasControlChars(key)) {
    throw new Error("Idempotency-Key must be a non-empty printable string");
  }
  const byteLength = new TextEncoder().encode(key).byteLength;
  if (byteLength > MAX_IDEMPOTENCY_KEY_BYTES) {
    throw new Error(
      `Idempotency-Key must not exceed ${MAX_IDEMPOTENCY_KEY_BYTES} bytes`,
    );
  }
  return key;
}

export function validateIfMatch(etag: string): string {
  const trimmed = etag.trim();
  if (trimmed === "" || hasControlChars(trimmed)) {
    throw new Error("If-Match must be a non-empty printable validator");
  }
  return trimmed;
}

/**
 * Generates a fresh UUIDv4 idempotency key for a new logical user action.
 * Callers must reuse the same key if explicitly retrying the same action.
 */
export function createIdempotencyKey(): string {
  return globalThis.crypto.randomUUID();
}
