# Leyna

**Versioned application secrets in one static Go binary — no `.env` files on laptops, no secrets in Git or Coolify, no image rebuilds when rotating credentials.**

Leyna stores each environment's configuration as **one versioned JSON bundle** in your cloud secret store and delivers the published revision everywhere you work:

- **Developer laptops & VPSes (`leyna run`)** — fetch on launch, validate, inject into the child process directly (no shell, no plaintext `.env` on disk), strip inherited cloud credentials.
- **Local web UI (`leyna ui`)** — loopback-only, embedded, zero third-party assets, masked by default with per-field reveal, diff, history, restore and ETag conflict protection.
- **Production Linux hosts (`leyna daemon` + `leyna exec-file`)** — polls metadata every 60 s, writes `bundle.json` atomically to tmpfs with per-app Unix group isolation, restarts only the affected Coolify application, verifies `/health`, and rolls back on failure.
- **Coding agents (`leyna mcp`)** — stdio MCP server exposing names, required-key checks and environment diffs only; operator allowlisted, production denied by default.
- **Offline recovery (`leyna backup`)** — streams directly into `age`-encrypted archives without staging plaintext on disk, recoverable even if the original cloud project is gone.

Google Secret Manager is the first storage provider (with a portable, contract-tested provider interface for future clouds). Each publication adds an immutable secret version and moves the reserved `current` alias with an ETag compare-and-swap — two editors can never silently overwrite each other, and readers never substitute `latest`.

```text
leyna.yaml (committed in repo)       operator config (local, mode 0600, trusted)
     │  untrusted mapping                  │  resource trust, prod lock, profiles
     ▼                                     ▼
  leyna CLI / UI / MCP  ─────────►  Google Secret Manager
                                      secret: simple-post-prod
                                      versions 1..N, alias current → 7
                                                ▲
  Linux host: leyna daemon  ─── polls metadata ─┘
     │ writes /run/leyna/simple-post/bundle.json (tmpfs, 0640, per-app GID)
     │ restarts Coolify app, waits for deployment & /health, rolls back on failure
     ▼
  distroless container: leyna exec-file /run/secrets/bundle.json -- node server.js
```

## Install

### npm (macOS, Linux & Windows — arm64 & x64)

```sh
npm install -g @creafexlab/leyna
# or run without installing globally:
npx @creafexlab/leyna --version
```

The `@creafexlab/leyna` npm package installs the `leyna` command and distributes prebuilt native Go binaries via `optionalDependencies` (`leyna-darwin-arm64`, `leyna-darwin-x64`, `leyna-linux-arm64`, `leyna-linux-x64`, `@creafexlab/leyna-win32-arm64`, `@creafexlab/leyna-win32-x64`). There are **no `postinstall` scripts** and zero runtime npm dependencies — it works cleanly even with `npm install --ignore-scripts`. *(The production host daemon is Linux-only; all workstation CLI, web UI, MCP and backup commands run natively on macOS, Linux and Windows.)*

### Prebuilt binary (GitHub Releases)

Download the binary for your OS/architecture and `SHA256SUMS` from the [Releases](https://github.com/CreafexLab/leyna/releases) page, verify the checksum, and install:

```sh
shasum -a 256 -c SHA256SUMS --ignore-missing
install -m 0755 leyna_<version>_darwin_arm64 /usr/local/bin/leyna
```

### Build from source (Go 1.27+)

```sh
git clone https://github.com/CreafexLab/leyna.git
cd leyna
make build            # builds ./bin/leyna
make release          # reproducible static builds for macOS & Linux (arm64/amd64) + dist/SHA256SUMS
```

## Quick start

### Try locally without a cloud account

```sh
./scripts/demo.sh
```

Runs an end-to-end demo using the file-backed fake provider and fake values: `import`, `list`, `check`, `run`, `set`, `history`, `restore`, `diff`, the production lock, `doctor`, and an `age`-encrypted backup.

### Use with Google Secret Manager

1. **Provision** your GCP secret project(s), custom roles (`leynaReader`, `leynaWriter`) and empty secrets once (Leyna never creates cloud resources or changes IAM):
   follow the step-by-step guide in [docs/gcp-iam.md](docs/gcp-iam.md).

2. **Initialize and trust** your repository:

   ```sh
   leyna init
   ```

   The interactive wizard asks for your app name, environment list (default `dev,prod` — supports any custom names like `local`, `staging`, `qa`), GCP project IDs and secret IDs, writes `leyna.yaml`, asks you to trust the exact cloud resources on this machine, and verifies reachability.

   Or pass symmetric flags directly:

   ```sh
   # Recommended two-project layout (separate dev and prod GCP projects):
   leyna init --app simple-post \
     --env dev=acme-secrets-dev \
     --env prod=acme-secrets

   # Single shared GCP project with custom environments:
   leyna init --app simple-post --gcp-project acme-secrets \
     --env dev --env staging --env prod
   ```

   Commit `leyna.yaml` to your repository — it contains only identifiers and required variable names, never secret values.

3. **Load and edit values:**

   ```sh
   leyna import --file .env                 # preview names, merge (or --replace)
   leyna set STRIPE_SECRET_KEY              # hidden prompt (or --stdin for automation)
   leyna ui                                 # open the local web editor
   ```

4. **Run your app:**

   ```sh
   leyna run -- pnpm dev                    # dev by default; child gets secrets, nothing else does
   leyna run --env prod -- ./migrate        # production: requires terminal + typed confirmation
   ```

## Commands

| Command | Purpose |
| --- | --- |
| `leyna init` | Interactively (or via flags) create `leyna.yaml`, trust mappings locally, and verify reachability. Never provisions cloud resources. |
| `leyna doctor` | Diagnose operator config, `leyna.yaml`, trust, ADC/gcloud identity, `secrets.get`, `current` alias, `versions.access`, required names and size. |
| `leyna run -- CMD` | Fetch the published bundle, validate it, strip inherited cloud credential env vars, and `exec` `CMD` directly without a shell. |
| `leyna list`, `leyna check` | Show variable names, required flags and validation state — never values. |
| `leyna set`, `leyna unset`, `leyna import` | Stage a change from the current snapshot, preview affected names, confirm and publish conditionally via ETag. |
| `leyna ui`, `leyna edit` | Launch the local loopback web UI with a single-use URL token. |
| `leyna diff A B` | Compare two environments in memory and report `same`, `different`, `only in A/B` or `inaccessible`. |
| `leyna history`, `leyna restore --version V` | Inspect provider version metadata; republish an older version's contents as a **new** revision. |
| `leyna adopt --version V` | Validate a secret version created outside Leyna (e.g. GCP Console) and move `current` to it. |
| `leyna backup create/inspect/restore/batch` | `age`-encrypted export, offline inspection and full-validation restore ([docs/backup.md](docs/backup.md)). |
| `leyna mcp` | Stdio MCP server for coding agents: names and metadata only, operator allowlist, prod denied by default. |
| `leyna daemon`, `leyna status`, `leyna retry` | Linux host daemon, status inspection and failure-hold clearing over a restricted Unix socket ([docs/coolify.md](docs/coolify.md)). |
| `leyna exec-file BUNDLE -- CMD` | Restricted container entrypoint for distroless images: load local JSON file, validate, `exec`. No network, no shell; exits `78` on missing/invalid bundle. |

Global flags: `--config PATH`, `--non-interactive` (never prompt; fail closed), and `--json` on reporting commands.

## Bundle rules & security model

- **Flat JSON UTF-8 string map:** keys match `[A-Za-z_][A-Za-z0-9_]*`. Values preserve Unicode, empty strings, quotes, `$`, `=` and newlines verbatim (never interpolated). Duplicate keys, non-strings, NUL bytes and payloads over the provider's limit (64 KiB on Secret Manager) are rejected.
- **Reserved names blocked:** process-control variables (`PATH`, `LD_*`, `DYLD_*`, `NODE_OPTIONS`, `PYTHONPATH`, `BASH_ENV`, …) can never be stored or injected. Credential-routing variables (`GOOGLE_APPLICATION_CREDENTIALS`, `AWS_PROFILE`, `CLOUDSDK_*`, …) are refused unless explicitly allowlisted in trusted local/daemon config.
- **Repository config is untrusted:** `leyna.yaml` can declare identifiers and `required:` names — never credentials, endpoints, commands, hooks or a default prod override. First use and any mapping change require explicit trust stored outside the repo (`0600`).
- **Production protection:** `prod`, `production`, any environment classified as production in your local trust store, and any secret resource marked production anywhere in your trust store always require an interactive terminal and typed `project/env` confirmation. Renaming an environment in `leyna.yaml` can never remove production handling. Unattended CLI calls fail closed (`prod_locked`).
- **No secret leakage:** secret values never appear in CLI plans, logs, `doctor`, `status`, MCP responses, error messages or initial UI state; provider error bodies are never passed through raw.

See [docs/security.md](docs/security.md) for the full threat model.

## Exit codes

| Code | Category |
| --- | --- |
| `0` | Success (for `run` / `exec-file`: the child process's own exit code) |
| `2` | `usage` |
| `3` | `config`, `trust` |
| `4` | `unauthenticated`, `permission_denied`, `prod_locked` |
| `5` | `conflict`, `ambiguous_write` |
| `6` | `validation`, `limit` |
| `7` | `unavailable` |
| `8` | `not_found`, `not_published` |
| `9` | `unsupported` |
| `78` | `exec-file`: bundle missing or invalid (container fails closed) |
| `130` | `cancelled` |

## Documentation

- [docs/gcp-iam.md](docs/gcp-iam.md) — step-by-step Google Secret Manager setup, two-project layout, custom IAM roles, temporary prod grants, CMEK and cleanup
- [docs/coolify.md](docs/coolify.md) — Linux host daemon, tmpfs mounts, per-app GIDs, Coolify restarts and distroless containers
- [docs/runbook.md](docs/runbook.md) — day-to-day operations, credential rotation, troubleshooting and recovery
- [docs/backup.md](docs/backup.md) — scheduled `age`-encrypted backups, off-host copies and restore drills
- [docs/codex-cloud.md](docs/codex-cloud.md) — Codex Cloud OIDC workload identity federation setup
- [docs/security.md](docs/security.md) — threat model, trust boundaries and guarantees
- [docs/test-report.md](docs/test-report.md) — automated, live-verified and unverified checks
- [deploy/](deploy/) — systemd units, example configs and distroless Dockerfile
- [AGENT.md](AGENT.md) — architecture map, invariants and release guide for contributors and coding agents

## Development & releasing

```sh
make test                            # go vet, gofmt check, unit & provider contract tests
make e2e                             # real binary e2e suite (including PTY prod & init wizard flows)
make integration                     # Docker: distroless app, tmpfs mount, real daemon, mock Coolify
VERSION=v0.1.0 make release          # reproducible static binaries + dist/SHA256SUMS
VERSION=v0.1.0 make npm-dry-run      # stage npm packages, smoke-test Node wrapper, dry-run publish
```

The opt-in live GCP test (`scripts/live-gcp-test.sh`) must be run against a **disposable** GCP project only.

Releases are published automatically to GitHub Releases and npm (via **npm Trusted Publishing / OIDC** with provenance — no static `NPM_TOKEN` secret) when pushing a version tag such as `v0.1.0`:

```sh
git tag v0.1.0
git push origin v0.1.0
```

See [AGENT.md](AGENT.md#releasing-github-releases--npm) for the one-time `npm trust github` setup.

## License

Apache-2.0 — see [LICENSE](LICENSE).
