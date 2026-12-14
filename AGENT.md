# AGENT.md

Guide for AI coding agents and contributors working on Leyna.

## What Leyna is

Leyna ships **one static Go executable** (`cmd/leyna`) containing:

1. **CLI** (`leyna init`, `doctor`, `run`, `list`, `check`, `set`, `unset`, `import`, `diff`, `history`, `restore`, `adopt`)
2. **Local web UI** (`leyna ui`, `leyna edit`) — embedded static assets served on `127.0.0.1`
3. **Linux production host daemon** (`leyna daemon`, `leyna status`, `leyna retry`)
4. **Shell-free container entrypoint** (`leyna exec-file`)
5. **Stdio MCP server** (`leyna mcp`) — names and metadata only
6. **`age`-encrypted backup & recovery** (`leyna backup create/inspect/restore/batch`)

The CLI is also distributed on npm as `@creafexlab/leyna` (installing the `leyna` binary) using `optionalDependencies` (`leyna-darwin-arm64`, `leyna-darwin-x64`, `leyna-linux-arm64`, `leyna-linux-x64`, `@creafexlab/leyna-win32-arm64`, `@creafexlab/leyna-win32-x64`) with **no `postinstall` scripts**. The production host daemon (`internal/daemon`) is Linux/Unix-only; all workstation commands (`init`, `doctor`, `run`, `set`, `import`, `diff`, `history`, `restore`, `ui`, `mcp`, `backup`) work natively on macOS, Linux and Windows.

## Repository layout

| Path | Responsibility |
| --- | --- |
| `cmd/leyna/` | Binary entrypoint (`main.go`) |
| `internal/bundle/` | Flat JSON bundle parsing/marshaling, dotenv parser, key/value validation, reserved-name policy, name-level diffs |
| `internal/config/` | Strict YAML decoding (`strictyaml.go`), untrusted `leyna.yaml` (`repo.go`), trusted operator config (`operator.go`), root-owned daemon & backup config (`daemon.go`) |
| `internal/core/` | Shared business logic for CLI, UI, MCP and backup: trust checks, production gating, snapshots, plans, conditional publication, compares, restores |
| `internal/errs/` | Categorized, sanitized errors (`Category`, exit codes, safe messages, remediation hints) |
| `internal/provider/` | Portable `Reader` / `Manager` interfaces, `Ref`, `Head`, `Capabilities` |
| `internal/provider/gcp/` | Google Secret Manager adapter (`current` alias + ETag CAS + CRC32C), REST (`adc`) and `gcloud` CLI transports, local REST emulator tests, opt-in live test |
| `internal/provider/fake/` | File/memory fake provider with non-numeric version IDs and failure-injection hooks |
| `internal/provider/contract/` | Shared provider contract test suite run against fake, GCP emulator, and live GCP |
| `internal/cli/` | Cobra commands, interactive `init` wizard, write/publish flow, backup/daemon/MCP/exec-file commands |
| `internal/term/` | `/dev/tty`-backed interactive prompts (`Ask`, `Confirm`, `ConfirmDefaultYes`, `ConfirmTyped`, `ReadSecret`) + `Scripted` test prompter |
| `internal/runner/` | Shell-free process execution (`run` and `exec-file`), signal/exit-code forwarding, credential env stripping |
| `internal/ui/` | Loopback HTTP server, CSRF/Origin/Host/CSP/cookie security, JSON API, and `//go:embed assets/*` (`index.html`, `app.css`, `app.js`, `favicon.svg`) |
| `internal/daemon/` | Polling loop with jitter/backoff, tmpfs & symlink checks, atomic `bundle.json` replacement, Coolify restart + health verification, rollback/hold state, Unix control socket |
| `internal/mcpserver/` | Official MCP Go SDK stdio server (4 read-only name/metadata tools only) |
| `internal/backup/` | Versioned JSON backup envelope + streaming `filippo.io/age` encryption/decryption |
| `npm/leyna/` | Source template for the `leyna` npm wrapper package (`package.json`, `bin/leyna.js`) |
| `scripts/` | `build.sh`, `npm-stage.sh`, `npm-publish.sh`, `demo.sh`, `live-gcp-test.sh` |
| `test/e2e/` | Real-binary CLI end-to-end tests including PTY-driven interactive/prod flows |
| `test/integration/` | Docker integration harness: real daemon, tmpfs, distroless non-root Node container, mock Coolify API |
| `deploy/` | Systemd units, example configs and distroless Dockerfile |
| `docs/` | Operator guides (`gcp-iam.md`, `coolify.md`, `runbook.md`, `backup.md`, `codex-cloud.md`, `security.md`, `test-report.md`) |

## Non-negotiable invariants

Preserve these across every change:

1. **Zero secret leakage.** Secret values must never appear in CLI stdout/stderr (except when injected into an authorized child process via `run`/`exec-file`), daemon logs, `status`, `doctor`, MCP responses, error messages, process arguments, or initial UI state. Never pass raw cloud SDK/HTTP error bodies through to callers — map every failure through `internal/errs`.
2. **Keep frontends provider-agnostic.** CLI, UI, daemon, MCP and backup must use `internal/core` and `internal/provider`, never GCP-specific types.
3. **`leyna.yaml` is untrusted.** Parse strictly (reject duplicate keys, unknown fields, oversized inputs). Repository config may declare identifiers and `required:` names only — never credentials, endpoints, hooks, commands, file paths, or a non-production override.
4. **Production classification is sticky to the resource.** `prod`, `production`, any environment marked `production: true` in operator config, and any resource key marked production anywhere in operator config (`Operator.IsProductionResource`) must stay production even if renamed in `leyna.yaml`. Unattended CLI calls (`--non-interactive` or no TTY) must fail closed on production (`errs.ProdLocked`).
5. **Publication protocol is conditional (`current` + ETag).** Never silently read or substitute `latest`. Every publish adds an immutable version, verifies integrity (CRC32C where supported), and patches only the `current` alias with the original ETag. On conflict, keep the winner and surface changed variable names only. Never blindly retry ambiguous writes without reconciling.
6. **Reserved environment variable names.** Never store or inject process-control names (`PATH`, `LD_*`, `DYLD_*`, `NODE_OPTIONS`, `PYTHONPATH`, `BASH_ENV`, etc.). Reject credential-routing names (`GOOGLE_APPLICATION_CREDENTIALS`, `CLOUDSDK_*`, `AWS_PROFILE`, etc.) unless allowlisted in trusted operator/daemon config. Strip inherited provider credential env vars in `leyna run` unless `--keep-provider-env`.
7. **Web UI browser security.** Bind only to literal `127.0.0.1`. Keep strict CSP (`default-src 'none'; script-src 'self'; style-src 'self'`), zero third-party assets, zero `http://`/`https://` strings in static assets, zero `localStorage`/`sessionStorage`/`indexedDB`, zero `innerHTML` (enforced by `TestStaticAssetsHaveNoThirdPartyReferences`), SameSite=Strict HttpOnly session cookies, CSRF header on mutations, and auto-remasking on blur/visibility/timeout.
8. **Shell-free `exec-file`.** Must never invoke a shell, never touch the network, and exit `78` when the bundle is missing or invalid.
9. **npm distribution has no `postinstall` scripts.** Keep `npm/leyna` dependency-free and `optionalDependencies`-based so it works under `--ignore-scripts`.

## Build & verification commands

Run these before committing:

```sh
make test                         # go vet, gofmt check, all internal unit + contract tests
make e2e                          # real binary e2e tests (including PTY interactive & prod flows)
```

Additional checks when touching relevant areas:

```sh
node --check internal/ui/assets/app.js npm/leyna/bin/leyna.js
make integration                  # Docker integration test (daemon, tmpfs, distroless app, mock Coolify)
VERSION=v0.1.0 make release       # cross-platform static binaries + dist/SHA256SUMS
VERSION=v0.1.0 make npm-dry-run   # stage npm packages, smoke-test Node wrapper, dry-run publish
./scripts/demo.sh                 # local fake-provider end-to-end demo
```

- **Live GCP tests:** `scripts/live-gcp-test.sh` creates and deletes real Secret Manager secrets. Only run it against a **disposable** GCP project, never a project holding real secrets.
- **Honest test reporting:** never claim real GCP, Codex Cloud or Coolify verification from mocked/emulated runs. Update `docs/test-report.md` when live checks are performed.

## Coding conventions

- Go version: see `go.mod` (`go 1.27+`). Format all Go files with `gofmt` (`make test` fails on unformatted files).
- Error handling: construct and classify errors with `internal/errs` so exit codes and `--json` error output stay stable.
- Strict YAML: use `decodeStrict` in `internal/config/strictyaml.go` for any new config fields.
- UI icons: embed SVG templates in `internal/ui/assets/index.html` and clone via `cloneNode(true)` in `app.js` (avoids `http://www.w3.org/2000/svg` strings that trip `TestStaticAssetsHaveNoThirdPartyReferences`).
- Canary testing: when adding new output paths (CLI, UI, MCP, daemon, backup), assert that a unique canary secret value never appears in stdout, stderr, logs, status or error responses.

## Releasing (GitHub Releases + npm)

Releases run via `.github/workflows/release.yml` on `v*` tags using **npm Trusted Publishing (OIDC)** with provenance (Node 24 / npm 11+, `id-token: write`, no `NPM_TOKEN` secret).

1. **One-time npm Trusted Publishing setup** (npm requires each package to exist before attaching a trusted publisher):

   ```sh
   npm login
   # Reserve/bootstrap the 5 packages once if not yet on npm:
   VERSION=0.0.0-bootstrap ./scripts/npm-stage.sh
   ./scripts/npm-publish.sh --tag bootstrap

   # Attach GitHub Actions trusted publishing to all 7 packages:
   for pkg in @creafexlab/leyna leyna-darwin-arm64 leyna-darwin-x64 leyna-linux-arm64 leyna-linux-x64 @creafexlab/leyna-win32-arm64 @creafexlab/leyna-win32-x64; do
     npm trust github "$pkg" \
       --repo CreafexLab/leyna \
       --file release.yml \
       --allow-publish \
       --yes
   done
   ```

2. **Cutting a release:**
   - Ensure `main` is green (`make test && make e2e`, plus `VERSION=vX.Y.Z make npm-dry-run`).
   - Keep `scripts/build.sh`, `scripts/npm-stage.sh`, `scripts/npm-publish.sh` and `npm/leyna/package.json` target platforms aligned (`darwin/arm64`, `darwin/amd64`→`x64`, `linux/arm64`, `linux/amd64`→`x64`, `windows/arm64`→`win32/arm64`, `windows/amd64`→`win32/x64`).
   - Tag and push (`git tag vX.Y.Z && git push origin vX.Y.Z`) to trigger `.github/workflows/release.yml`.
