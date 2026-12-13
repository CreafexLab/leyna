#!/usr/bin/env node
"use strict";

const { spawn } = require("child_process");

const PLATFORMS = {
  "darwin:arm64": "leyna-darwin-arm64",
  "darwin:x64": "leyna-darwin-x64",
  "linux:arm64": "leyna-linux-arm64",
  "linux:x64": "leyna-linux-x64",
};

function resolveBinary() {
  if (process.env.LEYNA_BIN) {
    return process.env.LEYNA_BIN;
  }
  const key = `${process.platform}:${process.arch}`;
  const pkg = PLATFORMS[key];
  if (!pkg) {
    console.error(
      `leyna: unsupported platform ${process.platform}/${process.arch}. ` +
        `Prebuilt binaries are available for darwin/linux on arm64 and x64.`
    );
    process.exit(1);
  }
  try {
    return require.resolve(`${pkg}/bin/leyna`);
  } catch (_) {
    console.error(
      `leyna: could not find native binary package "${pkg}".\n` +
        `If you installed with --no-optional, reinstall without it, or download the binary from:\n` +
        `  https://github.com/CreafexLab/leyna/releases`
    );
    process.exit(1);
  }
}

const bin = resolveBinary();
const child = spawn(bin, process.argv.slice(2), { stdio: "inherit" });

// Let the Go binary handle SIGINT (e.g. leyna run / leyna ui) directly.
process.on("SIGINT", () => {});
for (const sig of ["SIGTERM", "SIGHUP"]) {
  process.on(sig, () => {
    try {
      child.kill(sig);
    } catch (_) {
      /* child already exited */
    }
  });
}

child.on("error", (err) => {
  console.error(`leyna: failed to launch ${bin}: ${err.message}`);
  process.exit(1);
});

child.on("exit", (code, signal) => {
  if (signal) {
    process.kill(process.pid, signal);
    return;
  }
  process.exit(code ?? 1);
});
