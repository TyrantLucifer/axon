"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const { expectedBinaries, resolveBinary } = require("./platform");
const { ensureExecutable } = require("./install");
const { run } = require("./bin/cli");

test("resolveBinary supports macOS arm64 and Linux for both axon and axond", () => {
  assert.equal(resolveBinary("darwin", "arm64"), "axon-darwin-arm64");
  assert.equal(resolveBinary("darwin", "arm64", "axond"), "axond-darwin-arm64");
  assert.equal(resolveBinary("linux", "x64"), "axon-linux-amd64");
  assert.equal(resolveBinary("linux", "amd64", "axond"), "axond-linux-amd64");
  assert.equal(resolveBinary("linux", "arm64"), "axon-linux-arm64");
  assert.equal(resolveBinary("linux", "arm64", "axond"), "axond-linux-arm64");

  assert.equal(resolveBinary("darwin", "x64"), null);
  assert.equal(resolveBinary("win32", "x64"), null);
  assert.equal(resolveBinary("linux", "x64", "unknown"), null);
  assert.deepEqual(expectedBinaries(), [
    "axon-darwin-arm64",
    "axon-linux-amd64",
    "axon-linux-arm64",
    "axond-darwin-arm64",
    "axond-linux-amd64",
    "axond-linux-arm64",
  ]);
});

test("ensureExecutable chmods matching axon and axond binaries", () => {
  const chmodded = [];
  const ok = ensureExecutable({
    platform: "darwin",
    arch: "arm64",
    binaryDir: "/tmp/binaries",
    existsSync: () => true,
    chmodSync: (p, mode) => {
      chmodded.push({ p, mode });
    },
  });
  assert.equal(ok, true);
  assert.deepEqual(chmodded, [
    { p: "/tmp/binaries/axon-darwin-arm64", mode: 0o755 },
    { p: "/tmp/binaries/axond-darwin-arm64", mode: 0o755 },
  ]);
});

test("cli launcher reports unsupported platforms cleanly", () => {
  let out = "";
  const code = run(["--version"], {
    binName: "axond",
    platform: "win32",
    arch: "x64",
    stderr: { write: (s) => { out += s; } },
  });
  assert.equal(code, 1);
  assert.match(out, /axond: unsupported platform/);
});
