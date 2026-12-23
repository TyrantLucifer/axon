import assert from "node:assert/strict";
import test from "node:test";
import {
  buildWsUrl,
  normalizeBasePath,
  rewriteBackendUrlForBasePath,
  withBasePath,
} from "../src/utils/basePath.ts";

test("normalizeBasePath handles empty, root, trailing slashes, and rejects invalid chars", () => {
  assert.equal(normalizeBasePath(""), "");
  assert.equal(normalizeBasePath("/"), "");
  assert.equal(normalizeBasePath("axon"), "/axon");
  assert.equal(normalizeBasePath("/axon/"), "/axon");
  assert.equal(normalizeBasePath("/tools/axon/"), "/tools/axon");
  assert.equal(normalizeBasePath("/axon?bad=1"), "");
  assert.equal(normalizeBasePath("/axon bad"), "");
});

test("withBasePath prefixes root-relative URLs idempotently and leaves external URLs untouched", () => {
  assert.equal(withBasePath("/api/v1/sessions", ""), "/api/v1/sessions");
  assert.equal(withBasePath("/api/v1/sessions", "/axon"), "/axon/api/v1/sessions");
  assert.equal(withBasePath("/axon/api/v1/sessions", "/axon"), "/axon/api/v1/sessions");
  assert.equal(withBasePath("/", "/axon"), "/axon/");
  assert.equal(withBasePath("/sw.js", "/axon"), "/axon/sw.js");
  assert.equal(withBasePath("https://example.com/a", "/axon"), "https://example.com/a");
  assert.equal(withBasePath("data:image/png;base64,abc", "/axon"), "data:image/png;base64,abc");
  assert.equal(withBasePath("relative/path", "/axon"), "relative/path");
});

test("buildWsUrl builds wss/ws URLs with subpath prefix", () => {
  assert.equal(
    buildWsUrl("/api/v1/sessions/s1/terminal/ws?term_id=1", { protocol: "https:", host: "axon.example.com" }, "/axon"),
    "wss://axon.example.com/axon/api/v1/sessions/s1/terminal/ws?term_id=1"
  );
  assert.equal(
    buildWsUrl("/api/v1/nodes/n1/pty", { protocol: "http:", host: "127.0.0.1:7788" }, ""),
    "ws://127.0.0.1:7788/api/v1/nodes/n1/pty"
  );
});

test("rewriteBackendUrlForBasePath rewrites same-origin backend fetches without double-prefixing", () => {
  const origin = "https://axon.example.com";
  assert.equal(
    rewriteBackendUrlForBasePath("/api/v1/sessions", "/axon", origin),
    "/axon/api/v1/sessions"
  );
  assert.equal(
    rewriteBackendUrlForBasePath("/healthz", "/axon", origin),
    "/axon/healthz"
  );
  assert.equal(
    rewriteBackendUrlForBasePath("/axon/api/v1/sessions", "/axon", origin),
    "/axon/api/v1/sessions"
  );
  assert.equal(
    rewriteBackendUrlForBasePath(`${origin}/api/v1/todos?status=open`, "/axon", origin),
    `${origin}/axon/api/v1/todos?status=open`
  );
  assert.equal(
    rewriteBackendUrlForBasePath("https://other.example.com/api/v1/sessions", "/axon", origin),
    "https://other.example.com/api/v1/sessions"
  );
  assert.equal(
    rewriteBackendUrlForBasePath("/other-app/data", "/axon", origin),
    "/other-app/data"
  );
});
