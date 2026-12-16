# Leyna

**Versioned application secrets in one static Go binary — no `.env` files on laptops, no secrets in Git or Coolify, no image rebuilds when rotating credentials.**

[![CI](https://github.com/CreafexLab/leyna/actions/workflows/ci.yml/badge.svg)](https://github.com/CreafexLab/leyna/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/CreafexLab/leyna)](https://github.com/CreafexLab/leyna/releases)
[![npm](https://img.shields.io/npm/v/%40creafexlab%2Fleyna)](https://www.npmjs.com/package/@creafexlab/leyna)
[![License](https://img.shields.io/github/license/CreafexLab/leyna)](LICENSE)

Leyna keeps each environment's configuration as **one versioned JSON bundle** in Google Secret Manager (behind a portable provider interface) and delivers the published `current` revision to developer laptops, coding agents, a local web UI, Linux production hosts, and distroless containers.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/architecture-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/architecture-light.svg">
    <img alt="Leyna architecture diagram" src="docs/architecture-light.svg" width="960">
  </picture>
</p>

## Getting Started

### 1. Install

```sh
npm install -g @creafexlab/leyna
```

Installs the `leyna` command with prebuilt native binaries for **macOS, Linux, and Windows** (`arm64` & `x64`) — zero `postinstall` scripts and zero runtime dependencies (`--ignore-scripts` safe).

- **No Node (VPS / containers / CI):** download the static binary and `SHA256SUMS` from [GitHub Releases](https://github.com/CreafexLab/leyna/releases).
- **From source (Go 1.27+):** `git clone https://github.com/CreafexLab/leyna.git && cd leyna && make build`.

---

### 2. Start with an AI coding agent *(recommended)*

Most setup and day-to-day onboarding can be handed straight to your coding agent (Claude Code, Codex, Cursor, etc.). Paste this prompt in your app repository:

> Set up Leyna (`@creafexlab/leyna`) for this repo using https://github.com/CreafexLab/leyna/blob/main/docs/gcp-iam.md (and `docs/coolify.md` for production).
> 1. Install `leyna` if missing and check `gcloud` / ADC auth.
> 2. Create the empty dev and prod secrets in my GCP secret project(s) (`<DEV_PROJECT>`, `<PROD_PROJECT>`), or show me the exact `gcloud` commands to run.
> 3. Run `leyna init --app <APP> --env dev=<DEV_PROJECT> --env prod=<PROD_PROJECT>`, add required variable names to `leyna.yaml`, and stop so I can trust the mapping interactively.
> 4. Wire `leyna run -- ...` into our local dev command and verify with `leyna doctor` and `leyna check`.
> Never print, log, or commit secret values; leave any production confirmation or IAM grant steps for me.

**What your agent handles vs. what stays human-only (enforced by Leyna):**
- **Agent can do:** install `leyna`, scaffold `leyna.yaml`, declare `required:` keys, import/update dev variables (`--yes`), run dev commands (`leyna run -- pnpm dev`), wire `exec-file` into your Dockerfile, and inspect names/diffs safely via `leyna mcp` (names & metadata only, prod denied by default).
- **Human does once on a terminal:** `gcloud auth login` & `gcloud auth application-default login`, confirming trust on `leyna init`, and any production read/write (always requires a TTY + typed `project/env` confirmation + a temporary cloud grant).

---

### 3. Or start manually

1. **Provision GCP once** (projects, `leynaReader`/`leynaWriter` roles, empty secrets) — follow [docs/gcp-iam.md](docs/gcp-iam.md).
2. **Initialize & trust your repo:**
   ```sh
   leyna init                     # interactive wizard (supports custom envs like staging, local)
   ```
   Commit the generated `leyna.yaml` — it holds identifiers and `required:` names only, never secrets.
3. **Import or edit dev values:**
   ```sh
   leyna import --file .env       # preview names and publish revision 1
   leyna ui                       # or edit in the local web UI
   ```
4. **Run your app without a `.env` file:**
   ```sh
   leyna run -- pnpm dev          # dev by default
   leyna run --env prod -- ./cmd  # prod requires typed confirmation
   ```

*Want to try Leyna locally without a cloud account?* Clone the repo and run `./scripts/demo.sh`.

## What's Inside

- **CLI (`leyna run`, `set`, `diff`, `restore`)** — fetches at launch, validates required keys, strips inherited cloud creds, and `exec`s directly without a shell.
- **Local Web UI (`leyna ui`)** — embedded loopback editor (`127.0.0.1`), masked by default with per-field reveal, diff, history, restore, and ETag conflict protection.
- **Linux Host Daemon (`leyna daemon` + `exec-file`)** — polls metadata every 60 s and atomically writes `bundle.json` to tmpfs with per-app Unix group isolation; file-only by default with opt-in Coolify restarts & rollback.
- **MCP Server (`leyna mcp`)** — stdio server for coding agents returning names, required-key status, and diffs only; operator allowlisted, production denied by default.
- **Encrypted Backups (`leyna backup`)** — streams directly into `age` archives with offline inspection and cloud-independent restore.

## Everyday Commands

| Command | What it does |
| --- | --- |
| `leyna init` | Create or trust `leyna.yaml` and verify reachability (never provisions cloud resources). |
| `leyna doctor` | Check config, trust, identity, `secrets.get`, `current` alias, `versions.access`, and required keys. |
| `leyna run -- CMD` | Fetch published bundle and execute `CMD` directly (no shell). |
| `leyna list` / `check` | List variable names and validate required keys (never prints values). |
| `leyna set` / `unset` / `import` | Preview affected names and conditionally publish a new revision. |
| `leyna ui` / `edit` | Open the local web editor with a single-use session token. |
| `leyna diff A B` | Compare two environments in memory (`same`, `different`, `only in A/B`, `inaccessible`). |
| `leyna history` / `restore` / `adopt` | View revision history, republish an older version as a new one, or adopt an external version. |
| `leyna backup create/inspect/restore` | Create, inspect offline, or restore `age`-encrypted archives. |
| `leyna mcp` | Run the read-only, names-only stdio MCP server. |
| `leyna daemon` / `status` / `retry` | Run or inspect the Linux production host daemon. |
| `leyna exec-file BUNDLE -- CMD` | Shell-free, network-free container launcher (exits `78` if bundle missing/invalid). |

Global flags: `--config PATH`, `--non-interactive`, and `--json` on reporting commands.

## Security at a Glance

- **Untrusted repo config:** `leyna.yaml` can never set credentials, endpoints, hooks, or bypass prod locks; mappings must be trusted locally (`0600`) before first use or after any change.
- **Safe concurrent edits:** every publish creates an immutable version and moves the `current` alias via ETag compare-and-swap — never `latest`, no silent overwrites.
- **Production fail-closed:** `prod`/`production` and any resource classified as production require an interactive terminal and typed `project/env` confirmation; unattended CLI calls fail with `prod_locked`.
- **Zero secret leakage:** values never appear in logs, errors, `doctor`, `status`, MCP, or initial UI payloads; process-control vars (`PATH`, `LD_*`, `NODE_OPTIONS`, …) are blocked.

Full threat model: [docs/security.md](docs/security.md).

## Documentation

| Guide | Covers |
| --- | --- |
| [docs/gcp-iam.md](docs/gcp-iam.md) | Step-by-step GCP setup, two-project layout, `leynaReader`/`leynaWriter` roles, temporary prod grants, CMEK |
| [docs/coolify.md](docs/coolify.md) | Linux host daemon, tmpfs mounts, per-app GIDs, distroless `exec-file`, opt-in Coolify restarts |
| [docs/runbook.md](docs/runbook.md) | Rotating credentials, conflict handling, daemon troubleshooting and exit codes |
| [docs/backup.md](docs/backup.md) | Scheduled `age` backups, off-host retention, and restore drills |
| [docs/codex-cloud.md](docs/codex-cloud.md) | Codex Cloud OIDC workload identity federation |
| [docs/security.md](docs/security.md) | Threat model, trust boundaries, and browser UI hardening |
| [docs/test-report.md](docs/test-report.md) | Automated, live-verified, and unverified checks |
| [AGENT.md](AGENT.md) | Repo map, invariants, and release checklist for contributors & coding agents |

## Development

```sh
make test                         # go vet, gofmt, unit & provider contract tests
make e2e                          # real binary e2e suite
make integration                  # Docker: distroless app, tmpfs, daemon, mock Coolify
VERSION=vX.Y.Z make npm-dry-run   # build all 6 targets + stage & smoke-test npm packages
```

Pushing a `v*` tag triggers GitHub Actions to publish the GitHub Release and npm packages via **npm Trusted Publishing (OIDC)** with provenance.

## License

Apache-2.0 — see [LICENSE](LICENSE).
