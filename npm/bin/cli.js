#!/usr/bin/env node
"use strict";

const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { spawn, spawnSync } = require("node:child_process");
const { resolveBinary } = require("../platform");

function resolveExecutable(options = {}) {
  const binName = options.binName || "axon";
  const platform = options.platform || os.platform();
  const arch = options.arch || os.arch();
  const binary = resolveBinary(platform, arch, binName);
  const stderr = options.stderr || process.stderr;
  const existsSync = options.existsSync || fs.existsSync;

  if (!binary) {
    stderr.write(
      `${binName}: unsupported platform/architecture ${platform}/${arch} (supported: darwin/arm64, linux/amd64, linux/arm64)\n`
    );
    return null;
  }

  const binaryPath = path.join(__dirname, "..", "binaries", binary);
  if (!existsSync(binaryPath)) {
    stderr.write(`${binName}: packaged binary is missing for ${platform}/${arch}: ${binary}\n`);
    return null;
  }
  return { binName, binary, binaryPath, stderr };
}

function run(args = process.argv.slice(2), options = {}) {
  const resolved = resolveExecutable(options);
  if (!resolved) return 1;
  const { binName, binary, binaryPath, stderr } = resolved;
  const execSync = options.spawnSync || spawnSync;
  const signal = options.signal || ((value) => process.kill(process.pid, value));

  const result = execSync(binaryPath, args, { stdio: "inherit" });
  if (result.error) {
    stderr.write(`${binName}: failed to execute ${binary}: ${result.error.message}\n`);
    return 1;
  }
  if (typeof result.status === "number") return result.status;
  if (result.signal) {
    signal(result.signal);
    return 1;
  }
  stderr.write(`${binName}: ${binary} exited without a status or signal\n`);
  return 1;
}

// runMain uses async spawn and exits on child "exit" (never waiting on detached daemon FDs)
// while keeping Node signal handlers non-blocking so Ctrl+C / SIGTERM always exits cleanly.
function runMain(args = process.argv.slice(2), options = {}) {
  const resolved = resolveExecutable(options);
  if (!resolved) {
    process.exit(1);
    return;
  }
  const { binName, binary, binaryPath, stderr } = resolved;
  const child = spawn(binaryPath, args, { stdio: "inherit" });

  // Ignore SIGINT in this thin wrapper while the Go binary handles Ctrl+C directly;
  // forward SIGTERM/SIGHUP cleanly so external kills propagate immediately.
  const onSigInt = () => {};
  const forwardSignal = (sig) => {
    try {
      if (child.pid) child.kill(sig);
    } catch {
      // child already exited
    }
  };
  const onSigTerm = () => forwardSignal("SIGTERM");
  const onSigHup = () => forwardSignal("SIGHUP");

  process.on("SIGINT", onSigInt);
  process.on("SIGTERM", onSigTerm);
  process.on("SIGHUP", onSigHup);

  const cleanup = () => {
    process.removeListener("SIGINT", onSigInt);
    process.removeListener("SIGTERM", onSigTerm);
    process.removeListener("SIGHUP", onSigHup);
  };

  child.on("error", (err) => {
    cleanup();
    stderr.write(`${binName}: failed to execute ${binary}: ${err.message}\n`);
    process.exit(1);
  });

  child.on("exit", (code, sig) => {
    cleanup();
    if (typeof code === "number") {
      process.exit(code);
      return;
    }
    if (sig) {
      process.exit(sig === "SIGINT" ? 130 : 143);
      return;
    }
    process.exit(0);
  });
}

if (require.main === module) {
  runMain();
}

module.exports = { run, runMain };
