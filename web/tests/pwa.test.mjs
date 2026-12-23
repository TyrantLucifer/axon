import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  PWA_INSTALL_DISMISS_TTL_MS,
  detectInstallPlatform,
  detectStandaloneMode,
  dismissInstallBanner,
  isInstallBannerDismissed,
  isSecurePwaContext,
  resolveAppleStatusBarStyle,
  resolveThemeColor,
  syncAppBadge,
} from "../src/utils/pwa.ts";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const WEB_ROOT = path.resolve(__dirname, "..");
const PUBLIC_DIR = path.join(WEB_ROOT, "public");

test("manifest.webmanifest satisfies PWA installability & Lighthouse icon separation", () => {
  const raw = readFileSync(path.join(PUBLIC_DIR, "manifest.webmanifest"), "utf8");
  const manifest = JSON.parse(raw);

  assert.equal(manifest.id, "/");
  assert.equal(manifest.start_url, "/");
  assert.equal(manifest.scope, "/");
  assert.equal(manifest.display, "standalone");
  assert.ok(manifest.name && manifest.short_name);
  assert.ok(Array.isArray(manifest.icons) && manifest.icons.length >= 5);

  let hasAny192 = false;
  let hasAny512 = false;
  let hasMaskable192 = false;
  let hasMaskable512 = false;

  for (const icon of manifest.icons) {
    assert.ok(icon.src.startsWith("/"), `icon src should be root-relative: ${icon.src}`);
    const diskPath = path.join(PUBLIC_DIR, icon.src.replace(/^\/+/, ""));
    assert.equal(existsSync(diskPath), true, `manifest icon missing on disk: ${icon.src}`);
    assert.notEqual(
      icon.purpose,
      "any maskable",
      `do not combine 'any maskable' on single icon: ${icon.src}`
    );
    if (icon.sizes === "192x192" && icon.purpose === "any") hasAny192 = true;
    if (icon.sizes === "512x512" && icon.purpose === "any") hasAny512 = true;
    if (icon.sizes === "192x192" && icon.purpose === "maskable") hasMaskable192 = true;
    if (icon.sizes === "512x512" && icon.purpose === "maskable") hasMaskable512 = true;
  }

  assert.equal(hasAny192, true);
  assert.equal(hasAny512, true);
  assert.equal(hasMaskable192, true);
  assert.equal(hasMaskable512, true);

  assert.ok(Array.isArray(manifest.shortcuts) && manifest.shortcuts.length >= 4);
  for (const shortcut of manifest.shortcuts) {
    assert.ok(shortcut.name && shortcut.url?.startsWith("/"));
  }
});

test("sw.js never caches HTML navigations, skips backend namespaces, and falls back to /offline.html", () => {
  const sw = readFileSync(path.join(PUBLIC_DIR, "sw.js"), "utf8");
  const offlinePath = path.join(PUBLIC_DIR, "offline.html");

  assert.equal(existsSync(offlinePath), true, "offline.html must exist in web/public");
  assert.equal(existsSync(path.join(PUBLIC_DIR, "apple-touch-icon.png")), true);

  assert.match(sw, /\/offline\.html/);
  assert.match(sw, /relPath\.startsWith\("\/api\/"\)/);
  assert.match(sw, /relPath\.startsWith\("\/ws\/"\)/);
  assert.match(sw, /relPath\.startsWith\("\/mcp\/"\)/);
  assert.match(sw, /relPath === "\/healthz"/);
  assert.match(sw, /SCOPE_PATH/);
  assert.match(sw, /req\.mode === "navigate"/);
  assert.match(sw, /SKIP_WAITING/);
  assert.match(sw, /CLEAR_CACHES/);
  assert.match(sw, /MAX_ASSET_CACHE_ENTRIES/);
  assert.match(sw, /pruneAssetCache/);
  assert.doesNotMatch(sw, /PRECACHE_URLS\s*=\s*\[[^\]]*index\.html/);
  assert.doesNotMatch(sw, /cache\.addAll\([^)]*index\.html/);

  const offlineHtml = readFileSync(offlinePath, "utf8");
  assert.match(offlineHtml, /\/healthz/);

  const overhaulCss = readFileSync(path.join(WEB_ROOT, "src/design/overhaul.css"), "utf8");
  assert.match(overhaulCss, /\.ax-mobile-tabbar\s*\{[\s\S]*?grid-template-columns:\s*repeat\(5,/);
});

test("theme color and iOS status bar style stay synced for all 5 Axon themes", () => {
  assert.equal(resolveThemeColor("agy-light"), "#ffffff");
  assert.equal(resolveThemeColor("paper-light"), "#f6f5f1");
  assert.equal(resolveThemeColor("mist-light"), "#f8fafc");
  assert.equal(resolveThemeColor("agy-dark"), "#111318");
  assert.equal(resolveThemeColor("midnight-dark"), "#111318");
  assert.equal(resolveThemeColor("dark"), "#111318");
  assert.equal(resolveThemeColor("unknown"), "#ffffff");

  assert.equal(resolveAppleStatusBarStyle("agy-light"), "default");
  assert.equal(resolveAppleStatusBarStyle("paper-light"), "default");
  assert.equal(resolveAppleStatusBarStyle("agy-dark"), "black");
  assert.equal(resolveAppleStatusBarStyle("midnight-dark"), "black");
});

test("detectStandaloneMode detects iOS navigator.standalone and CSS display-mode", () => {
  assert.equal(detectStandaloneMode(undefined), false);
  assert.equal(detectStandaloneMode({ navigator: { standalone: true } }), true);
  assert.equal(
    detectStandaloneMode({
      matchMedia: (q) => ({ matches: q === "(display-mode: standalone)" }),
    }),
    true
  );
  assert.equal(
    detectStandaloneMode({
      matchMedia: (q) => ({ matches: q === "(display-mode: minimal-ui)" }),
    }),
    true
  );
  assert.equal(
    detectStandaloneMode({
      navigator: { standalone: false },
      matchMedia: () => ({ matches: false }),
    }),
    false
  );
});

test("isSecurePwaContext recognizes HTTPS, localhost, and plain HTTP LAN origins", () => {
  assert.equal(isSecurePwaContext({ isSecureContext: true }), true);
  assert.equal(isSecurePwaContext({ location: { protocol: "https:", hostname: "axon.example.com" } }), true);
  assert.equal(isSecurePwaContext({ location: { protocol: "http:", hostname: "localhost" } }), true);
  assert.equal(isSecurePwaContext({ location: { protocol: "http:", hostname: "127.0.0.1" } }), true);
  assert.equal(
    isSecurePwaContext({ isSecureContext: false, location: { protocol: "http:", hostname: "10.0.0.8" } }),
    false
  );
});

test("detectInstallPlatform distinguishes iOS Safari, macOS Safari, and Chromium", () => {
  assert.equal(
    detectInstallPlatform(
      "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Safari/604.1",
      5
    ),
    "ios-safari"
  );
  assert.equal(
    detectInstallPlatform(
      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Safari/605.1.15",
      5
    ),
    "ios-safari"
  );
  assert.equal(
    detectInstallPlatform(
      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Safari/605.1.15",
      0
    ),
    "macos-safari"
  );
  assert.equal(
    detectInstallPlatform(
      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36",
      0
    ),
    "chromium"
  );
});

test("syncAppBadge calls setAppBadge for positive counts and clearAppBadge for zero", () => {
  const calls = [];
  const nav = {
    setAppBadge: async (n) => {
      calls.push(["set", n]);
    },
    clearAppBadge: async () => {
      calls.push(["clear"]);
    },
  };

  assert.equal(syncAppBadge(5, nav), true);
  assert.equal(syncAppBadge(0, nav), true);
  assert.equal(syncAppBadge(-3, nav), true);
  assert.deepEqual(calls, [
    ["set", 5],
    ["clear"],
    ["clear"],
  ]);
  assert.equal(syncAppBadge(2, {}), false);
});

test("install banner dismissal honors 14-day snooze TTL", () => {
  const store = new Map();
  const storage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, String(v)),
  };

  const t0 = 1_700_000_000_000;
  assert.equal(isInstallBannerDismissed(storage, t0), false);
  dismissInstallBanner(storage, t0);
  assert.equal(isInstallBannerDismissed(storage, t0 + 1_000), true);
  assert.equal(isInstallBannerDismissed(storage, t0 + PWA_INSTALL_DISMISS_TTL_MS - 1), true);
  assert.equal(isInstallBannerDismissed(storage, t0 + PWA_INSTALL_DISMISS_TTL_MS), false);
});
