const MAX_DECODE_ITERATIONS = 5;

const PROTECTED_AUTH_PATH_PREFIXES = ["/login"] as const;

function hasControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f || (code >= 0x80 && code <= 0x9f)) {
      return true;
    }
  }
  return false;
}

function isUnsafeDecodedSegment(value: string): boolean {
  return (
    value === "." ||
    value === ".." ||
    value.includes("/") ||
    value.includes("\\") ||
    hasControlChars(value)
  );
}

/**
 * Iteratively decodes a single path segment up to MAX_DECODE_ITERATIONS.
 * Returns the fully decoded segment if safe, or undefined if it contains
 * traversal dots, encoded separators, control characters, malformed escapes,
 * or residual nested encoding past the maximum decoding depth.
 */
function decodeAndValidateSegment(segment: string): string | undefined {
  let current = segment;
  for (let i = 0; i < MAX_DECODE_ITERATIONS; i += 1) {
    if (isUnsafeDecodedSegment(current)) {
      return undefined;
    }
    let decoded: string;
    try {
      decoded = decodeURIComponent(current);
    } catch {
      return undefined;
    }
    if (decoded === current) {
      return current;
    }
    current = decoded;
  }

  // Final check after bounded iterations; reject residual over-encoded payloads too.
  if (isUnsafeDecodedSegment(current)) {
    return undefined;
  }
  try {
    if (decodeURIComponent(current) !== current) {
      return undefined;
    }
  } catch {
    return undefined;
  }
  return current;
}

/**
 * Validates every segment of a pathname and returns the normalized decoded
 * pathname (lowercase-comparable) for protected-route checks, or undefined
 * if any segment is unsafe.
 */
function decodeAndValidatePathname(pathname: string): string | undefined {
  const decodedSegments: string[] = [];
  for (const segment of pathname.split("/")) {
    if (segment === "") {
      continue;
    }
    const decoded = decodeAndValidateSegment(segment);
    if (decoded === undefined) {
      return undefined;
    }
    decodedSegments.push(decoded);
  }
  return `/${decodedSegments.join("/")}`;
}

const PERCENT_ESCAPE_PATTERN = /%[0-9A-Fa-f]{2}/;

function hasUnsafeQueryEncoding(search: string): boolean {
  if (search === "") {
    return false;
  }
  const raw = search.startsWith("?") ? search.slice(1) : search;
  for (const part of raw.split("&")) {
    if (part === "") {
      continue;
    }
    if (hasControlChars(part)) {
      return true;
    }
    // Always validate raw RFC 3986 percent-encoding strictly on the initial pass.
    let current: string;
    try {
      current = decodeURIComponent(part);
    } catch {
      return true;
    }
    if (hasControlChars(current)) {
      return true;
    }

    // On subsequent passes, stop once no valid %HH escape remains so single-encoded
    // literal percent signs (e.g. ?q=100%25 -> q=100%) are preserved, while any
    // remaining encoded sequence continues bounded decoding and fails closed on
    // malformed or excessive residual encoding.
    let stabilized = !PERCENT_ESCAPE_PATTERN.test(current);
    for (let i = 1; !stabilized && i < MAX_DECODE_ITERATIONS; i += 1) {
      let decoded: string;
      try {
        decoded = decodeURIComponent(current);
      } catch {
        return true;
      }
      if (hasControlChars(decoded)) {
        return true;
      }
      current = decoded;
      stabilized = !PERCENT_ESCAPE_PATTERN.test(current);
    }
    if (!stabilized) {
      return true;
    }
  }
  return false;
}

function isProtectedAuthPath(decodedPathname: string): boolean {
  const lowerPath = decodedPathname.toLowerCase();
  return PROTECTED_AUTH_PATH_PREFIXES.some(
    (prefix) => lowerPath === prefix || lowerPath.startsWith(`${prefix}/`),
  );
}

/**
 * Validates an internal SPA redirect target (returnTo).
 * Rejects external origins, protocol-relative URLs, backslashes, control chars,
 * single/multi-encoded dot-segment traversal, encoded separators, malformed
 * escapes, residual over-encoding past MAX_DECODE_ITERATIONS, fragments, and
 * literal or percent-encoded /login redirect loops.
 */
export function sanitizeReturnTo(
  raw: string | null | undefined,
): string | undefined {
  if (raw === null || raw === undefined) {
    return undefined;
  }
  const trimmed = raw.trim();
  if (
    trimmed === "" ||
    !trimmed.startsWith("/") ||
    trimmed.startsWith("//") ||
    trimmed.includes("\\") ||
    trimmed.includes("#") ||
    hasControlChars(trimmed)
  ) {
    return undefined;
  }

  const queryIdx = trimmed.indexOf("?");
  const rawPathname = queryIdx === -1 ? trimmed : trimmed.slice(0, queryIdx);
  const rawSearch = queryIdx === -1 ? "" : trimmed.slice(queryIdx);
  const decodedRawPath = decodeAndValidatePathname(rawPathname);
  if (decodedRawPath === undefined || hasUnsafeQueryEncoding(rawSearch)) {
    return undefined;
  }

  let parsed: URL;
  try {
    parsed = new URL(trimmed, "https://hookflow.invalid");
  } catch {
    return undefined;
  }

  if (parsed.origin !== "https://hookflow.invalid") {
    return undefined;
  }
  const decodedParsedPath = decodeAndValidatePathname(parsed.pathname);
  if (
    decodedParsedPath === undefined ||
    hasUnsafeQueryEncoding(parsed.search)
  ) {
    return undefined;
  }

  if (
    isProtectedAuthPath(decodedRawPath) ||
    isProtectedAuthPath(decodedParsedPath)
  ) {
    return undefined;
  }

  return `${parsed.pathname}${parsed.search}`;
}

export function buildLoginRedirectPath(
  pathname: string,
  search: string,
): string {
  const safeTarget = sanitizeReturnTo(`${pathname}${search}`);
  if (safeTarget === undefined || safeTarget === "/") {
    return "/login";
  }
  const params = new URLSearchParams({ returnTo: safeTarget });
  return `/login?${params.toString()}`;
}
