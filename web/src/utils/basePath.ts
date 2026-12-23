declare global {
  interface Window {
    __AXON_BASE_PATH__?: string;
  }
}

const BACKEND_PREFIXES = ["/api/", "/api", "/healthz", "/mcp/", "/mcp", "/ws/", "/ws"];

let fetchPatched = false;

/**
 * Normalizes an optional reverse-proxy mount prefix (e.g. "/axon/" -> "/axon", "/" -> "").
 */
export function normalizeBasePath(raw: string | null | undefined): string {
  const trimmed = (raw || "").trim();
  if (!trimmed || trimmed === "/") return "";
  if (/[\s?#\\]/.test(trimmed)) return "";
  const cleaned = "/" + trimmed.replace(/^\/+|\/+$/g, "");
  return cleaned === "/" ? "" : cleaned;
}

/**
 * Resolves the active runtime base path injected by axond when served behind a subpath
 * (e.g. "/axon"), or "" when served from the origin root.
 */
export function getBasePath(): string {
  if (typeof window !== "undefined" && typeof window.__AXON_BASE_PATH__ === "string") {
    return normalizeBasePath(window.__AXON_BASE_PATH__);
  }
  if (typeof document !== "undefined") {
    const meta = document.querySelector<HTMLMetaElement>('meta[name="axon-base-path"]');
    if (meta?.content) {
      return normalizeBasePath(meta.content);
    }
  }
  return "";
}

/**
 * Prepends the active base path to a root-relative URL (idempotent; external URLs pass through).
 */
export function withBasePath(path: string, basePath: string = getBasePath()): string {
  const bp = normalizeBasePath(basePath);
  if (!bp || !path) return path;
  if (/^(?:[a-z][a-z0-9+.-]*:|\/\/)/i.test(path)) return path;
  if (!path.startsWith("/")) return path;
  if (path === "/") return `${bp}/`;
  if (path === bp || path.startsWith(`${bp}/`)) return path;
  return `${bp}${path}`;
}

/**
 * Builds a same-origin WebSocket URL with the active base path applied.
 */
export function buildWsUrl(
  path: string,
  loc: Pick<Location, "protocol" | "host"> | undefined = typeof window !== "undefined"
    ? window.location
    : undefined,
  basePath: string = getBasePath()
): string {
  const proto = loc?.protocol === "https:" ? "wss:" : "ws:";
  const host = loc?.host ?? "";
  return `${proto}//${host}${withBasePath(path, basePath)}`;
}

function isBackendRelativePath(pathname: string): boolean {
  for (const prefix of BACKEND_PREFIXES) {
    if (prefix.endsWith("/")) {
      if (pathname.startsWith(prefix)) return true;
    } else if (pathname === prefix || pathname.startsWith(`${prefix}?`)) {
      return true;
    }
  }
  return false;
}

/**
 * Rewrites a fetch target string/URL to include the active base path for same-origin
 * Axon backend endpoints (/api/*, /healthz, /mcp/*, /ws/*).
 */
export function rewriteBackendUrlForBasePath(
  rawUrl: string,
  basePath: string,
  origin?: string
): string {
  const bp = normalizeBasePath(basePath);
  if (!bp || !rawUrl) return rawUrl;

  if (rawUrl.startsWith("/")) {
    if (rawUrl.startsWith(`${bp}/`) || rawUrl === bp) return rawUrl;
    if (isBackendRelativePath(rawUrl)) {
      return `${bp}${rawUrl}`;
    }
    return rawUrl;
  }

  if (origin && rawUrl.startsWith(origin + "/")) {
    const tail = rawUrl.slice(origin.length);
    if (tail.startsWith(`${bp}/`) || tail === bp) return rawUrl;
    if (isBackendRelativePath(tail)) {
      return `${origin}${bp}${tail}`;
    }
  }

  return rawUrl;
}

/**
 * Installs a lightweight global window.fetch wrapper when Axon is mounted under a
 * non-root subpath (e.g. /axon) so every component's fetch("/api/v1/...") call
 * automatically routes through the subpath prefix. No-op at root "/".
 */
export function installBasePathFetchPatch(): void {
  if (fetchPatched || typeof window === "undefined" || typeof window.fetch !== "function") {
    return;
  }
  const bp = getBasePath();
  if (!bp) return;

  fetchPatched = true;
  const nativeFetch = window.fetch.bind(window);
  const origin = window.location.origin;

  window.fetch = ((input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    if (typeof input === "string") {
      const next = rewriteBackendUrlForBasePath(input, bp, origin);
      return nativeFetch(next, init);
    }
    if (input instanceof URL) {
      const nextStr = rewriteBackendUrlForBasePath(input.toString(), bp, origin);
      return nativeFetch(nextStr === input.toString() ? input : new URL(nextStr), init);
    }
    if (typeof Request !== "undefined" && input instanceof Request) {
      const nextUrl = rewriteBackendUrlForBasePath(input.url, bp, origin);
      if (nextUrl !== input.url) {
        return nativeFetch(new Request(nextUrl, input), init);
      }
    }
    return nativeFetch(input, init);
  }) as typeof window.fetch;
}
