#!/usr/bin/env node
"use strict";

const { spawn } = require("child_process");

const PLATFORMS = {
  "darwin:arm64": { pkg: "leyna-darwin-arm64", bin: "bin/leyna" },
  "darwin:x64": { pkg: "leyna-darwin-x64", bin: "bin/leyna" },
  "linux:arm64": { pkg: "leyna-linux-arm64", bin: "bin/leyna" },
  "linux:x64": { pkg: "leyna-linux-x64", bin: "bin/leyna" },
  "win32:arm64": { pkg: "@creafexlab/leyna-win32-arm64", bin: "bin/leyna.exe" },
  "win32:x64": { pkg: "@creafexlab/leyna-win32-x64", bin: "bin/leyna.exe" },
};

function resolveBinary() {
  if (process.env.LEYNA_BIN) {
    return process.env.LEYNA_BIN;
  }
  const key = `${process.platform}:${process.arch}`;
  const entry = PLATFORMS[key];
  if (!entry) {
    console.error(
      `leyna: unsupported platform ${process.platform}/${process.arch}. ` +
        `Prebuilt binaries are available for darwin, linux and win32 on arm64 and x64.`
    );
    process.exit(1);
  }
  try {
    return require.resolve(`${entry.pkg}/${entry.bin}`);
  } catch (_) {
    console.error(
      `leyna: could not find native binary package "${entry.pkg}".\n` +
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
if (process.platform !== "win32") {
  for (const sig of ["SIGTERM", "SIGHUP"]) {
    process.on(sig, () => {
      try {
        child.kill(sig);
      } catch (_) {
        /* child already exited */
      }
    });
  }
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
