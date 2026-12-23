import assert from "node:assert/strict";
import test from "node:test";
import {
  buildNodeJoinCommand,
  formatNodeTokenPreview,
  isMaskedNodeToken,
  resolveCopyableNodeToken,
} from "../src/utils/nodeTokens.ts";

test("isMaskedNodeToken distinguishes server-masked hashes from plaintext secrets", () => {
  assert.equal(isMaskedNodeToken(""), true);
  assert.equal(isMaskedNodeToken("   "), true);
  assert.equal(isMaskedNodeToken("sha256:29a7...af8a"), true);
  assert.equal(isMaskedNodeToken("SHA256:29a7...af8a"), true);
  assert.equal(isMaskedNodeToken("sha256:abcdef0123456789"), true);
  assert.equal(isMaskedNodeToken("axn_12...ef89"), true);
  assert.equal(isMaskedNodeToken("axn_12••••ef89"), true);
  assert.equal(isMaskedNodeToken("****"), true);

  assert.equal(
    isMaskedNodeToken("axn_0123456789abcdef0123456789abcdef0123456789abcdef"),
    false
  );
});

test("resolveCopyableNodeToken never returns masked hash from list API, but resolves session-created plaintext", () => {
  const realSecret = "axn_0123456789abcdef0123456789abcdef0123456789abcdef";
  const maskedToken = {
    id: "ntok_20261221_55486ff0",
    token: "sha256:29a7...af8a",
  };

  // Historical token fetched from GET /api/v1/nodes/tokens cannot be copied.
  assert.equal(resolveCopyableNodeToken(maskedToken, {}), null);

  // Token created in the current browser session keeps its plaintext secret in memory.
  assert.equal(
    resolveCopyableNodeToken(maskedToken, { [maskedToken.id]: realSecret }),
    realSecret
  );

  // Defensive: even if the session map somehow stored a masked value, reject it.
  assert.equal(
    resolveCopyableNodeToken(maskedToken, { [maskedToken.id]: "sha256:29a7...af8a" }),
    null
  );
});

test("formatNodeTokenPreview preserves already-masked fingerprints without double-masking", () => {
  assert.equal(formatNodeTokenPreview("sha256:29a7...af8a"), "sha256:29a7...af8a");
  assert.equal(formatNodeTokenPreview("sha256:****"), "sha256:****");
  assert.equal(
    formatNodeTokenPreview("axn_0123456789abcdef0123456789abcdef0123456789abcdef"),
    "axn_012345••••cdef"
  );
  assert.equal(formatNodeTokenPreview("short_tok"), "••••");
});

test("buildNodeJoinCommand formats HTTPS subpath URL, flags, and escaped node names", () => {
  assert.equal(
    buildNodeJoinCommand({
      serverOrigin: "https://axon.example.com/axon",
      token: "axn_0123456789abcdef",
      name: "我的 MacBook",
      daemon: true,
      autoAdopt: false,
    }),
    'axon node join -d --server https://axon.example.com/axon --token axn_0123456789abcdef --name "我的 MacBook"'
  );

  assert.equal(
    buildNodeJoinCommand({
      serverOrigin: "https://axon.example.com/axon",
      token: "axn_0123456789abcdef",
      name: 'Mac "Pro" $HOME',
      daemon: false,
      autoAdopt: true,
    }),
    'axon node join --server https://axon.example.com/axon --token axn_0123456789abcdef --name "Mac \\"Pro\\" \\$HOME" --auto-adopt'
  );
});
