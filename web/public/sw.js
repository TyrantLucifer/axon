// Axon PWA Service Worker (supports both origin root "/" and subpath scopes like "/axon/"):
// - Derives mount prefix dynamically from self.registration.scope.
// - Caches content-hashed /assets/* (cache-first with bounded FIFO pruning) for instant PWA launch.
// - Keeps HTML navigations strictly network-first (NEVER caches index.html) so
//   axond self-upgrades never serve stale chunk hashes; falls back to precached
//   offline.html only when the network or daemon is unreachable.
// - Never intercepts /api/*, /ws/*, /mcp/*, /healthz, or sibling apps outside our scope.
const CACHE_NAME = "axon-shell-v4";
const MAX_ASSET_CACHE_ENTRIES = 64;

const SCOPE_PATH = (() => {
  try {
    const scope = (self.registration && self.registration.scope) || self.location.href;
    const pathname = new URL(scope).pathname.replace(/\/+$/, "");
    return pathname === "/" ? "" : pathname;
  } catch {
    return "";
  }
})();

function withBase(path) {
  return SCOPE_PATH ? SCOPE_PATH + path : path;
}

function stripBase(pathname) {
  if (!SCOPE_PATH) return pathname;
  if (pathname === SCOPE_PATH) return "/";
  if (pathname.startsWith(SCOPE_PATH + "/")) {
    return pathname.slice(SCOPE_PATH.length) || "/";
  }
  return null;
}

const PRECACHE_URLS = [
  withBase("/offline.html"),
  withBase("/favicon.svg"),
  withBase("/manifest.webmanifest"),
  withBase("/icon-192.png"),
];

const STATIC_ICON_PATHS = new Set([
  "/favicon.svg",
  "/manifest.webmanifest",
  "/icon-192.png",
  "/icon-512.png",
  "/icon-192-maskable.png",
  "/icon-512-maskable.png",
  "/apple-touch-icon.png",
]);

function pruneAssetCache(cache) {
  return cache
    .keys()
    .then((requests) => {
      const assetReqs = requests.filter((r) => {
        try {
          const rel = stripBase(new URL(r.url).pathname);
          return typeof rel === "string" && rel.startsWith("/assets/");
        } catch {
          return false;
        }
      });
      if (assetReqs.length <= MAX_ASSET_CACHE_ENTRIES) return;
      const toDelete = assetReqs.slice(0, assetReqs.length - MAX_ASSET_CACHE_ENTRIES);
      return Promise.all(toDelete.map((r) => cache.delete(r)));
    })
    .catch(() => {});
}

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches
      .open(CACHE_NAME)
      .then((cache) => cache.addAll(PRECACHE_URLS))
      .then(() => self.skipWaiting())
      .catch(() => self.skipWaiting())
  );
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k)))
      )
      .then(() => self.clients.claim())
  );
});

self.addEventListener("message", (event) => {
  const data = event && event.data;
  if (!data || typeof data !== "object") return;
  if (data.type === "SKIP_WAITING") {
    self.skipWaiting();
    return;
  }
  if (data.type === "CLEAR_CACHES") {
    event.waitUntil(
      caches
        .keys()
        .then((keys) => Promise.all(keys.map((k) => caches.delete(k))))
        .then(() => {
          if (event.ports && event.ports[0]) {
            event.ports[0].postMessage({ ok: true });
          }
        })
        .catch(() => {
          if (event.ports && event.ports[0]) {
            event.ports[0].postMessage({ ok: false });
          }
        })
    );
  }
});

self.addEventListener("fetch", (event) => {
  const req = event.request;
  if (req.method !== "GET") return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;

  const relPath = stripBase(url.pathname);
  if (relPath === null) return;

  if (
    relPath.startsWith("/api/") ||
    relPath === "/api" ||
    relPath.startsWith("/ws/") ||
    relPath === "/ws" ||
    relPath.startsWith("/mcp/") ||
    relPath === "/mcp" ||
    relPath === "/healthz"
  ) {
    return;
  }

  // Navigations: strictly network-first (never serve cached index.html),
  // falling back to branded offline.html only when network/daemon is unreachable.
  if (req.mode === "navigate") {
    event.respondWith(
      fetch(req).catch(() =>
        caches.match(withBase("/offline.html")).then(
          (cached) =>
            cached ||
            new Response("Axon is currently offline. Please retry.", {
              status: 503,
              headers: { "Content-Type": "text/plain; charset=utf-8" },
            })
        )
      )
    );
    return;
  }

  // Content-hashed Vite bundles: cache-first for instant mobile/desktop PWA reopen.
  // Guard against caching HTML fallback/error responses under /assets/.
  if (relPath.startsWith("/assets/")) {
    event.respondWith(
      caches.match(req).then((cached) => {
        if (cached) return cached;
        return fetch(req).then((resp) => {
          const ct = (resp && resp.headers && resp.headers.get("content-type")) || "";
          if (resp && resp.ok && !ct.toLowerCase().includes("text/html")) {
            const copy = resp.clone();
            caches
              .open(CACHE_NAME)
              .then((c) => c.put(req, copy).then(() => pruneAssetCache(c)))
              .catch(() => {});
          }
          return resp;
        });
      })
    );
    return;
  }

  // PWA manifest & icons: network-first with cache fallback so updates arrive promptly
  // while remaining available offline.
  if (STATIC_ICON_PATHS.has(relPath)) {
    event.respondWith(
      fetch(req)
        .then((resp) => {
          if (resp && resp.ok) {
            const copy = resp.clone();
            caches.open(CACHE_NAME).then((c) => c.put(req, copy)).catch(() => {});
          }
          return resp;
        })
        .catch(() => caches.match(req).then((cached) => cached || Response.error()))
    );
  }
});
