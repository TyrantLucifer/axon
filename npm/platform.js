"use strict";

const BIN_NAMES = Object.freeze(["axon", "axond"]);

const SUPPORTED_TARGETS = Object.freeze([
  Object.freeze({ platform: "darwin", arch: "arm64", suffix: "darwin-arm64" }),
  Object.freeze({ platform: "linux", arch: "x64", suffix: "linux-amd64" }),
  Object.freeze({ platform: "linux", arch: "arm64", suffix: "linux-arm64" }),
]);

function normalizeArch(arch) {
  if (arch === "arm64") return "arm64";
  if (arch === "x64" || arch === "amd64") return "amd64";
  return null;
}

function resolveBinary(platform, arch, binName = "axon") {
  if (!BIN_NAMES.includes(binName)) return null;
  const normalizedArch = normalizeArch(arch);
  if (!normalizedArch) return null;
  if (platform === "darwin" && normalizedArch === "arm64") {
    return `${binName}-darwin-arm64`;
  }
  if (platform === "linux" && (normalizedArch === "amd64" || normalizedArch === "arm64")) {
    return `${binName}-linux-${normalizedArch}`;
  }
  return null;
}

function expectedBinaries() {
  const out = [];
  for (const binName of BIN_NAMES) {
    for (const t of SUPPORTED_TARGETS) {
      out.push(`${binName}-${t.suffix}`);
    }
  }
  return out;
}

module.exports = {
  BIN_NAMES,
  SUPPORTED_TARGETS,
  expectedBinaries,
  normalizeArch,
  resolveBinary,
};
