#!/usr/bin/env node
"use strict";

// Launches the prebuilt arboveil binary from the platform package that npm installed
// for this OS and CPU. Each platform package lists its os and cpu, so npm installs only one.

const { spawnSync } = require("node:child_process");

const PLATFORM_PACKAGES = {
  "win32-x64": "@niks0501/arboveil-win32-x64",
  "win32-arm64": "@niks0501/arboveil-win32-arm64",
  "darwin-x64": "@niks0501/arboveil-darwin-x64",
  "darwin-arm64": "@niks0501/arboveil-darwin-arm64",
  "linux-x64": "@niks0501/arboveil-linux-x64",
  "linux-arm64": "@niks0501/arboveil-linux-arm64",
};

const key = `${process.platform}-${process.arch}`;
const pkg = PLATFORM_PACKAGES[key];
if (!pkg) {
  console.error(`arboveil: no prebuilt binary for ${key}`);
  process.exit(1);
}

const exe = process.platform === "win32" ? "arboveil.exe" : "arboveil";
let binary;
try {
  binary = require.resolve(`${pkg}/bin/${exe}`);
} catch {
  console.error(`arboveil: platform package ${pkg} is missing; reinstall with: npm install -g @niks0501/arboveil`);
  process.exit(1);
}

const result = spawnSync(binary, process.argv.slice(2), { stdio: "inherit" });
if (result.error) {
  console.error(`arboveil: failed to start ${binary}: ${result.error.message}`);
  process.exit(1);
}
if (result.signal) {
  process.kill(process.pid, result.signal);
}
process.exit(result.status === null ? 1 : result.status);
