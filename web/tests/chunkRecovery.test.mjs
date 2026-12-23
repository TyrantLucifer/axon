import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  __resetChunkRecoveryForTest,
  installGlobalChunkErrorRecovery,
  isChunkLoadError,
  recoverFromChunkError,
} from "../src/utils/chunkRecovery.ts";

function makeMemoryStorage() {
  const map = new Map();
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => {
      map.set(k, String(v));
    },
  };
}

test("isChunkLoadError detects Chromium, Firefox, Safari, and Vite preload failures", () => {
  const positive = [
    new TypeError(
      "Failed to fetch dynamically imported module: http://axon.example.com:7788/assets/ProjectDrawer-BcaHmy8I.js"
    ),
    new TypeError("error loading dynamically imported module: /assets/Foo-123.js"),
    new TypeError("Importing a module script failed."),
    new Error("Unable to preload CSS for /assets/index-abc.css"),
    new Error("Loading chunk 42 failed."),
    Object.assign(new Error("boom"), { name: "ChunkLoadError" }),
    { payload: new TypeError("Failed to fetch dynamically imported module: /assets/x.js") },
  ];

  for (const err of positive) {
    assert.equal(isChunkLoadError(err), true, `expected chunk error for: ${String(err)}`);
  }

  const negative = [
    null,
    undefined,
    "",
    new Error("Cannot read properties of undefined (reading 'id')"),
    new TypeError("Failed to fetch"),
    new RangeError("Maximum call stack size exceeded"),
  ];

  for (const err of negative) {
    assert.equal(isChunkLoadError(err), false, `expected non-chunk error for: ${String(err)}`);
  }
});

test("recoverFromChunkError triggers a single reload and prevents reload loops within cooldown", () => {
  __resetChunkRecoveryForTest();
  const storage = makeMemoryStorage();
  let clock = 1_000_000;
  let reloads = 0;

  const opts = {
    storage,
    now: () => clock,
    reload: () => {
      reloads += 1;
    },
    cooldownMs: 15_000,
  };

  assert.equal(recoverFromChunkError(opts), true);
  assert.equal(reloads, 1);

  // Within cooldown window: suppressed so an offline server cannot loop forever.
  clock += 5_000;
  assert.equal(recoverFromChunkError(opts), false);
  assert.equal(reloads, 1);

  // After cooldown expires: allowed to recover again on a subsequent deployment.
  clock += 11_000;
  assert.equal(recoverFromChunkError(opts), true);
  assert.equal(reloads, 2);
});

test("recoverFromChunkError falls back safely when sessionStorage throws", () => {
  __resetChunkRecoveryForTest();
  const throwingStorage = {
    getItem: () => {
      throw new Error("SecurityError");
    },
    setItem: () => {
      throw new Error("SecurityError");
    },
  };
  let clock = 2_000_000;
  let reloads = 0;
  const opts = {
    storage: throwingStorage,
    now: () => clock,
    reload: () => {
      reloads += 1;
    },
    cooldownMs: 10_000,
  };

  assert.equal(recoverFromChunkError(opts), true);
  assert.equal(reloads, 1);

  clock += 2_000;
  assert.equal(recoverFromChunkError(opts), false);
  assert.equal(reloads, 1);
});

test("installGlobalChunkErrorRecovery reloads on chunk preload errors without suppressing rejection and ignores non-chunk payloads", () => {
  __resetChunkRecoveryForTest();
  const target = new EventTarget();
  const storage = makeMemoryStorage();
  let clock = 3_000_000;
  let reloads = 0;

  const dispose = installGlobalChunkErrorRecovery(target, {
    storage,
    now: () => clock,
    reload: () => {
      reloads += 1;
    },
    cooldownMs: 15_000,
  });

  // Non-chunk runtime exception inside a loaded dynamic module must NOT trigger a reload.
  const nonChunk = Object.assign(new Event("vite:preloadError", { cancelable: true }), {
    payload: new TypeError("Cannot read properties of undefined (reading 'foo')"),
  });
  target.dispatchEvent(nonChunk);
  assert.equal(reloads, 0);
  assert.equal(nonChunk.defaultPrevented, false);

  // Genuine chunk load failure triggers a single reload and leaves event uncanceled so
  // callers' `.catch()` / ErrorBoundary still observe the real rejection instead of `undefined`.
  const first = Object.assign(new Event("vite:preloadError", { cancelable: true }), {
    payload: new TypeError("Failed to fetch dynamically imported module: /assets/Foo-123.js"),
  });
  target.dispatchEvent(first);
  assert.equal(reloads, 1);
  assert.equal(first.defaultPrevented, false);

  // Suppressed retry within cooldown does not reload again.
  clock += 1_000;
  const second = new Event("vite:preloadError", { cancelable: true });
  target.dispatchEvent(second);
  assert.equal(reloads, 1);
  assert.equal(second.defaultPrevented, false);

  dispose();
  clock += 20_000;
  const afterDispose = new Event("vite:preloadError", { cancelable: true });
  target.dispatchEvent(afterDispose);
  assert.equal(reloads, 1);
});

test("workspace drawers/modals are statically bundled and sw.js does not cache HTML navigations", () => {
  const workspaceSrc = readFileSync(
    new URL("../src/features/workspace/WorkspaceView.tsx", import.meta.url),
    "utf8"
  );
  assert.doesNotMatch(
    workspaceSrc,
    /lazy\(\s*\(\)\s*=>\s*import\([^)]*(ProjectDrawer|ProjectModal|FilePreviewDrawer|TerminalPanel)/
  );

  const swSrc = readFileSync(new URL("../public/sw.js", import.meta.url), "utf8");
  assert.match(swSrc, /CACHE_NAME\s*=\s*"axon-shell-v[2-9]\d*"/);
  assert.doesNotMatch(swSrc, /PRECACHE_URLS\s*=\s*\[[^\]]*["'](?:\/|\/index\.html)["']/);
  const navBlockMatch = swSrc.match(/if\s*\(req\.mode\s*===\s*"navigate"\)\s*\{[\s\S]*?\n\s*return;\s*\n\s*\}/);
  assert.ok(navBlockMatch, "sw.js should handle navigate requests explicitly");
  assert.match(navBlockMatch[0], /fetch\(req\)\.catch/);
  assert.doesNotMatch(navBlockMatch[0], /\.put\(/);
});
