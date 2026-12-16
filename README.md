# Leyna

**One simple, universal tool to manage application secrets across local development machines, coding agents, and production servers.**

[![CI](https://github.com/CreafexLab/leyna/actions/workflows/ci.yml/badge.svg)](https://github.com/CreafexLab/leyna/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/CreafexLab/leyna)](https://github.com/CreafexLab/leyna/releases)
[![npm](https://img.shields.io/npm/v/%40creafexlab%2Fleyna)](https://www.npmjs.com/package/@creafexlab/leyna)
[![License](https://img.shields.io/github/license/CreafexLab/leyna)](LICENSE)

Stop copying `.env` files between laptops, pasting credentials into hosting dashboards, or worrying about coding agents touching production.

With Leyna, you store each environment's secrets once in your cloud secret store (starting with Google Secret Manager) and commit a tiny, non-secret `leyna.yaml` to your repo. Every machine then pulls only what it is allowed to see:

- **Simple:** One static binary, one `leyna.yaml` in Git, no backend server or SaaS account to run.
- **Universal:** The same workflow on macOS, Linux, and Windows laptops, cloud coding agents (Codex, Claude Code, Cursor), CI, Linux VPSes, and distroless containers.
- **Safe by default:** Development is the default, production is locked behind cloud IAM and typed human confirmation, and secret values never touch Git or logs.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/architecture-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/architecture-light.svg">
    <img alt="Leyna overview diagram" src="docs/architecture-light.svg" width="880">
  </picture>
</p>

## Getting Started

### 1. Install

```sh
npm install -g @creafexlab/leyna
```

Installs the `leyna` CLI with prebuilt native binaries for **macOS, Linux, and Windows** (`arm64` & `x64`), with zero `postinstall` scripts and zero runtime dependencies.

- **Without Node (VPS / containers / CI):** download the static binary and `SHA256SUMS` from [GitHub Releases](https://github.com/CreafexLab/leyna/releases).
- **From source (Go 1.27+):** `git clone https://github.com/CreafexLab/leyna.git && cd leyna && make build`.

### 2. Set up with an AI coding agent *(recommended)*

Hand onboarding straight to your coding agent (Claude Code, Codex, Cursor, etc.). Paste this prompt in your app repository:

> Set up Leyna (`@creafexlab/leyna`) for this repo following https://github.com/CreafexLab/leyna/blob/main/docs/gcp-iam.md (and `docs/coolify.md` for production).
> 1. Install `leyna` if missing and verify `gcloud` / ADC auth.
> 2. Create the empty dev and prod secrets in my GCP secret project(s) (`<DEV_PROJECT>`, `<PROD_PROJECT>`), or print the exact `gcloud` commands for me to run.
> 3. Run `leyna init --app <APP> --env dev=<DEV_PROJECT> --env prod=<PROD_PROJECT>`, add required variable names to `leyna.yaml`, and stop so I can trust the mapping in my terminal.
> 4. Wire `leyna run -- ...` into our local dev command and verify with `leyna doctor` and `leyna check`.
> Never print, log, or commit secret values; leave any production confirmation or IAM grant steps for me.

**Agent vs. human boundary (enforced by Leyna):**
- **Agent handles:** installing `leyna`, scaffolding `leyna.yaml`, importing/updating dev secrets (`--yes`), running dev servers (`leyna run -- pnpm dev`), wiring `exec-file` into Dockerfiles, and inspecting names/diffs safely via `leyna mcp` (names only, prod denied by default).
- **Human handles once:** `gcloud auth login` & `gcloud auth application-default login`, confirming trust during `leyna init`, and any production access (always requires a terminal, typed `project/env` confirmation, and a temporary cloud grant).

### 3. Or set up manually

1. **Provision GCP once** (projects, `leynaReader`/`leynaWriter` roles, empty secrets). Follow [docs/gcp-iam.md](docs/gcp-iam.md).
2. **Initialize your repo** and commit the generated `leyna.yaml` (identifiers only, no secrets):
   ```sh
   leyna init                     # interactive wizard (supports custom envs like staging, local)
   ```
3. **Import or edit dev values:**
   ```sh
   leyna import --file .env       # preview names and publish revision 1
   leyna ui                       # or edit in the built-in local web UI
   ```
4. **Run your app without a `.env` file:**
   ```sh
   leyna run -- pnpm dev          # dev by default
   leyna run --env prod -- ./cmd  # prod requires typed confirmation
   ```

*Want to try it without a cloud account?* Clone this repo and run `./scripts/demo.sh`.

## Commands

| Command | What it does |
| --- | --- |
| `leyna init` | Create or trust `leyna.yaml` and verify reachability (never provisions cloud resources). |
| `leyna doctor` | Check config, trust, identity, provider access, `current` alias, and required keys. |
| `leyna run -- CMD` | Fetch the published bundle and execute `CMD` directly (no shell, strips cloud creds). |
| `leyna list` / `check` | List variable names and validate required keys (never prints values). |
| `leyna set` / `unset` / `import` | Preview affected names and conditionally publish a new revision. |
| `leyna ui` / `edit` | Open the embedded local web editor (`127.0.0.1`) with masked values and history. |
| `leyna diff A B` | Compare two environments in memory (`same`, `different`, `only in A/B`, `inaccessible`). |
| `leyna history` / `restore` / `adopt` | View revisions, republish an older version as a new one, or adopt an external version. |
| `leyna backup create/inspect/restore` | Create, inspect offline, or restore `age`-encrypted backups. |
| `leyna mcp` | Run the read-only, names-only stdio MCP server for coding agents. |
| `leyna daemon` / `status` / `retry` | Sync prod bundles to tmpfs on Linux hosts (file-only by default; opt-in Coolify restarts). |
| `leyna exec-file BUNDLE -- CMD` | Shell-free, network-free container launcher (exits `78` if bundle missing or invalid). |

Global flags: `--config PATH`, `--non-interactive`, and `--json` on reporting commands.

## Documentation

| Guide | Covers |
| --- | --- |
| [docs/gcp-iam.md](docs/gcp-iam.md) | Step-by-step GCP setup, two-project layout, `leynaReader`/`leynaWriter` roles, temporary prod grants, CMEK |
| [docs/coolify.md](docs/coolify.md) | Linux host daemon, tmpfs mounts, per-app GIDs, distroless `exec-file`, opt-in Coolify restarts |
| [docs/codex-cloud.md](docs/codex-cloud.md) | Codex Cloud OIDC workload identity federation |
| [docs/runbook.md](docs/runbook.md) | Rotating credentials, conflict handling, daemon troubleshooting, and exit codes |
| [docs/backup.md](docs/backup.md) | Scheduled `age` backups, off-host retention, and restore drills |
| [docs/security.md](docs/security.md) | Threat model, trust boundaries, ETag CAS publishing, and web UI hardening |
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

Apache-2.0. See [LICENSE](LICENSE).
