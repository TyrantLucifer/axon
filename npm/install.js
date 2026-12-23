"use strict";

const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { BIN_NAMES, resolveBinary } = require("./platform");

function ensureExecutable(options = {}) {
  const platform = options.platform || os.platform();
  const arch = options.arch || os.arch();
  const binaryDir = options.binaryDir || path.join(__dirname, "binaries");
  const existsSync = options.existsSync || fs.existsSync;
  const chmodSync = options.chmodSync || fs.chmodSync;

  let changed = false;
  for (const binName of BIN_NAMES) {
    const binary = resolveBinary(platform, arch, binName);
    if (!binary) continue;
    const binaryPath = path.join(binaryDir, binary);
    if (!existsSync(binaryPath)) continue;
    chmodSync(binaryPath, 0o755);
    changed = true;
  }
  return changed;
}

if (require.main === module) {
  ensureExecutable();
}

module.exports = { ensureExecutable };
