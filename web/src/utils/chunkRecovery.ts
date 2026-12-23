import {
  createElement,
  lazy,
  type ComponentProps,
  type ComponentType,
  type LazyExoticComponent,
} from "react";

const RELOAD_STORAGE_KEY = "axon:chunk-reload-at";
const DEFAULT_RELOAD_COOLDOWN_MS = 15_000;
const RELOAD_SETTLE_GRACE_MS = 5_000;

let fallbackLastReloadAt = 0;
let reloadInFlight = false;

const CHUNK_ERROR_PATTERNS: RegExp[] = [
  /failed to fetch dynamically imported module/i,
  /error loading dynamically imported module/i,
  /importing a module script failed/i,
  /unable to preload css for/i,
  /loading (?:css )?chunk [\w-]+ failed/i,
];

function extractErrorMessage(err: unknown): string {
  if (!err) return "";
  if (typeof err === "string") return err;
  if (typeof err === "object") {
    const rec = err as { name?: unknown; message?: unknown; payload?: unknown };
    if (typeof rec.name === "string" && rec.name === "ChunkLoadError") {
      return "ChunkLoadError";
    }
    if (typeof rec.message === "string" && rec.message) {
      return rec.message;
    }
    if (rec.payload !== undefined) {
      return extractErrorMessage(rec.payload);
    }
  }
  return String(err);
}

/**
 * Returns true when an error indicates a stale Vite/ESM dynamic chunk or CSS preload
 * failure (most commonly after an axond self-upgrade replaces content-hashed assets).
 */
export function isChunkLoadError(err: unknown): boolean {
  const msg = extractErrorMessage(err);
  if (!msg) return false;
  if (msg === "ChunkLoadError") return true;
  return CHUNK_ERROR_PATTERNS.some((re) => re.test(msg));
}

export interface ChunkReloadOptions {
  storage?: Pick<Storage, "getItem" | "setItem"> | null;
  now?: () => number;
  reload?: () => void;
  cooldownMs?: number;
}

function defaultStorage(): Pick<Storage, "getItem" | "setItem"> | null {
  try {
    if (typeof window !== "undefined" && window.sessionStorage) {
      return window.sessionStorage;
    }
  } catch {
    // Private browsing or blocked storage: fall back to in-memory timestamp.
  }
  return null;
}

function readLastReloadAt(storage: Pick<Storage, "getItem"> | null): number {
  if (storage) {
    try {
      const raw = storage.getItem(RELOAD_STORAGE_KEY);
      if (raw) {
        const parsed = Number(raw);
        if (Number.isFinite(parsed) && parsed > 0) return parsed;
      }
    } catch {
      // ignore storage errors
    }
  }
  return fallbackLastReloadAt;
}

function writeLastReloadAt(
  storage: Pick<Storage, "setItem"> | null,
  ts: number
): void {
  fallbackLastReloadAt = ts;
  if (storage) {
    try {
      storage.setItem(RELOAD_STORAGE_KEY, String(ts));
    } catch {
      // ignore storage errors
    }
  }
}

/**
 * Triggers a guarded one-shot page reload to load fresh index.html and matching
 * content-hashed chunks after a server upgrade. Returns false if suppressed by
 * the anti-loop cooldown window.
 */
export function recoverFromChunkError(options: ChunkReloadOptions = {}): boolean {
  const storage =
    options.storage !== undefined ? options.storage : defaultStorage();
  const now = options.now ?? (() => Date.now());
  const cooldownMs = options.cooldownMs ?? DEFAULT_RELOAD_COOLDOWN_MS;
  const reload =
    options.reload ??
    (() => {
      if (typeof window !== "undefined") {
        window.location.reload();
      }
    });

  const currentTs = now();
  const lastTs = readLastReloadAt(storage);
  if (lastTs > 0 && currentTs - lastTs < cooldownMs) {
    return false;
  }

  writeLastReloadAt(storage, currentTs);
  reloadInFlight = true;
  reload();
  return true;
}

/**
 * Installs Vite's official `vite:preloadError` listener so dynamic import or CSS
 * preload mismatches automatically recover once without reloading on unrelated
 * module evaluation exceptions. Intentionally does NOT call `event.preventDefault()`
 * so callers' `.catch()` / ErrorBoundary still observe the real chunk error instead
 * of receiving `undefined` as a resolved module.
 */
export function installGlobalChunkErrorRecovery(
  target: Pick<EventTarget, "addEventListener" | "removeEventListener"> | undefined =
    typeof window !== "undefined" ? window : undefined,
  options: ChunkReloadOptions = {}
): () => void {
  if (!target) return () => {};
  const listener = (event: Event) => {
    const payload = (event as CustomEvent<unknown> & { payload?: unknown }).payload ?? event;
    if (payload !== event && !isChunkLoadError(payload)) {
      return;
    }
    recoverFromChunkError(options);
  };
  target.addEventListener("vite:preloadError", listener);
  return () => {
    target.removeEventListener("vite:preloadError", listener);
  };
}

/**
 * Drop-in resilient wrapper around React.lazy:
 * - On stale chunk errors after an upgrade, triggers guarded reload (or joins an
 *   in-flight reload started by `vite:preloadError`) and briefly suspends so
 *   ErrorBoundary does not flash during page navigation.
 * - On transient/suppressed errors, resets the cached lazy wrapper so ErrorBoundary
 *   "重试当前视图" actually re-invokes the dynamic import instead of rethrowing a
 *   permanently-cached rejected promise.
 */
// eslint-disable-next-line @typescript-eslint/no-explicit-any
export function lazyWithRetry<T extends ComponentType<any>>(
  importer: () => Promise<{ default: T }>,
  options: ChunkReloadOptions & { reloadGraceMs?: number } = {}
): ComponentType<ComponentProps<T>> {
  let currentLazy: LazyExoticComponent<T>;

  const load = (): Promise<{ default: T }> =>
    importer().catch((err: unknown) => {
      if (isChunkLoadError(err) && (reloadInFlight || recoverFromChunkError(options))) {
        const graceMs = options.reloadGraceMs ?? RELOAD_SETTLE_GRACE_MS;
        return new Promise<{ default: T }>((_resolve, reject) => {
          setTimeout(() => {
            reloadInFlight = false;
            currentLazy = lazy(load);
            reject(err);
          }, graceMs);
        });
      }
      currentLazy = lazy(load);
      throw err;
    });

  currentLazy = lazy(load);

  return function LazyRetryWrapper(props: ComponentProps<T>) {
    return createElement(currentLazy, props);
  };
}

/** Test-only helper to clear the in-memory reload guard state. */
export function __resetChunkRecoveryForTest(): void {
  fallbackLastReloadAt = 0;
  reloadInFlight = false;
}
