# Leyna

Leyna keeps an application's environment variables as **one versioned JSON bundle per environment**
in your cloud secret store, and delivers the published bundle wherever it is needed: to a process on
your laptop, to a local web editor, to a Linux production host, to a shell-free distroless container
and, as names only, to coding agents over MCP.

Google Secret Manager is the first provider. The bundle is one secret; each publication is a new
secret version; the published pointer is the version alias `current`, moved with an ETag
compare-and-swap so two people can never silently overwrite each other.

```
leyna.yaml (in the repo)          operator config (on your machine, trusted)
     │  untrusted mapping               │  trust, prod classification, profiles
     ▼                                  ▼
  leyna CLI / UI / MCP  ──────►  Secret Manager: secret "simple-post-prod"
                                    versions 1..N, alias current → 7
                                              ▲
  Linux host: leyna daemon  ── polls ─────────┘
     │ writes /run/leyna/simple-post/bundle.json (tmpfs, 0640, reader group)
     │ restarts the Coolify application, checks health, rolls back on failure
     ▼
  distroless container: leyna exec-file /run/secrets/bundle.json -- node server.js
```

One static executable contains everything: the CLI, the web UI, the host daemon, the container
launcher, the MCP server and age-encrypted backup.

## Install

Download the binary for your platform from the releases page and verify it:

```sh
shasum -a 256 -c SHA256SUMS --ignore-missing
install -m 0755 leyna_<version>_darwin_arm64 /usr/local/bin/leyna
```

Or build from source (Go 1.27+): `./scripts/build.sh` builds static binaries for macOS and Linux on
arm64 and amd64 plus `dist/SHA256SUMS`. The build is reproducible: the same commit and Go version
produce byte-identical binaries.

## Quick start (no cloud account)

```sh
./scripts/demo.sh
```

The demo uses the file-backed fake provider and fake values only. It runs import, list, check, run,
set, history, restore, diff, the production lock, doctor and an encrypted backup.

## Using it with Google Secret Manager

1. **Provision** the projects, custom roles and empty secrets once (Leyna never creates cloud
   resources): see [docs/gcp-iam.md](docs/gcp-iam.md).
2. **Map** the repository:

   ```sh
   # Recommended two-project layout (separate dev and prod projects):
   leyna init --project simple-post --project-id acme-secrets-dev --env-project-id prod=acme-secrets
   ```

   For a single shared project, omit `--env-project-id`. This writes `leyna.yaml`, shows the
   mapping, asks you to trust it and checks that the development secret is reachable. Commit
   `leyna.yaml`; it contains no secrets.
3. **Load** values:

   ```sh
   leyna import --file .env            # merge; --replace deletes names missing from the file
   printf %s "$VALUE" | leyna set STRIPE_SECRET_KEY --stdin
   leyna edit                          # web UI
   ```

4. **Use** them:

   ```sh
   leyna run -- npm run dev            # dev by default; the child gets the values, nothing else does
   leyna run --env prod -- ./migrate   # production: typed confirmation on a terminal
   ```

## Commands

| Command | What it does |
| --- | --- |
| `init` | Create or trust `leyna.yaml`; verify the mapping. Never provisions. |
| `doctor` | Mapping, trust, identity, provider reachability, alias state, required names, size. |
| `run -- CMD` | Fetch the published bundle and `exec` CMD directly (no shell); exit status, signals and stdio belong to CMD. Inherited cloud credential variables are stripped unless `--keep-provider-env`. |
| `list`, `check` | Names and state, never values; required names present and nonempty. |
| `set`, `unset`, `import` | Build a new revision from the published one, show the plan (names only), confirm, publish. |
| `edit`, `ui` | Local web UI on `127.0.0.1` with a one-time token. |
| `diff A B` | Compare two environments by name: same, different, only in one, inaccessible. |
| `history`, `restore --version V` | Revision metadata; republish an older revision's contents as a new revision. |
| `adopt --version V` | Publish a version created outside Leyna (e.g. in the console) after validating it. |
| `backup create/inspect/restore/batch` | age-encrypted export and full-validation recovery. See [docs/backup.md](docs/backup.md). |
| `mcp` | Stdio MCP server for coding agents: names and metadata only, operator allowlist, production denied by default. |
| `daemon`, `status`, `retry` | Linux host delivery. See [docs/coolify.md](docs/coolify.md) and [docs/runbook.md](docs/runbook.md). |
| `exec-file BUNDLE -- CMD` | Container launcher for distroless images: read a local bundle, validate, `exec`. No network, no shell. Exits 78 when the bundle is missing or invalid. |

Global flags: `--config PATH` (leyna.yaml), `--non-interactive` (never prompt; fail closed), and
`--json` on commands that report.

### Exit codes

| Code | Category |
| --- | --- |
| 0 | success (for `run`/`exec-file`: the child's own status) |
| 2 | `usage` |
| 3 | `config`, `trust` |
| 4 | `unauthenticated`, `permission_denied`, `prod_locked` |
| 5 | `conflict`, `ambiguous_write` |
| 6 | `validation`, `limit` |
| 7 | `unavailable` |
| 8 | `not_found`, `not_published` |
| 9 | `unsupported` |
| 78 | `exec-file`: bundle missing or invalid (container fails closed) |
| 130 | `cancelled` |

Error messages name the category, the resource and a remediation. They never contain values, and
provider error text is never passed through.

## The bundle

A bundle is a flat JSON object of string names to string values, compact and sorted:

```json
{"DATABASE_URL":"postgres://…","STRIPE_SECRET_KEY":"sk_live_…"}
```

- Names match `[A-Za-z_][A-Za-z0-9_]*`. Values are any UTF-8 text, including empty strings,
  newlines, quotes, `$` and `=`; nothing is interpolated.
- Duplicate names, non-string values, invalid UTF-8 and trailing data are rejected. The size limit is
  the provider's (64 KiB for Secret Manager).
- **Process-control names** (`PATH`, `LD_PRELOAD`, `LD_LIBRARY_PATH`, `DYLD_*`, `NODE_OPTIONS`,
  `PYTHONPATH`, `BASH_ENV`, …) can never be stored or injected.
- **Credential-routing names** (`GOOGLE_APPLICATION_CREDENTIALS`, `AWS_PROFILE`,
  `CLOUDSDK_CONFIG`, …) are refused unless the trusted operator or daemon config allows them by name.
- `required` names in `leyna.yaml` must be present and nonempty for `run`, `check`, the daemon and
  `exec-file`. Publishing with a required name missing warns. Publishing it empty is refused.

## Trust and production

`leyna.yaml` lives in the repository, so Leyna treats it as untrusted. The first time you use a
mapping, Leyna shows the project, environments and exact secret resources and asks you to trust
them. Your answer goes in your operator config (mode 0600, outside the checkout). If a later commit
changes any mapping, Leyna stops and asks again.

An environment is **production** if your trusted entry marks it, if it is named `prod` or
`production`, or if its secret resource is marked production anywhere in your trust store. Renaming
an environment in the repository cannot remove production handling. Every production read, run,
write, restore and export needs an interactive terminal and a typed `project/env` confirmation.
`--non-interactive`, CI and agents get `prod_locked`. Unattended production delivery is done only by
the host daemon and the backup job, which have their own root-owned configuration.

## Documentation

- [docs/gcp-iam.md](docs/gcp-iam.md): secrets, custom roles, conditions, CMEK, cleanup, pricing
- [docs/codex-cloud.md](docs/codex-cloud.md): Codex Cloud with OIDC workload identity federation
- [docs/coolify.md](docs/coolify.md): host daemon, Coolify mounts, groups, previews, boot
- [docs/runbook.md](docs/runbook.md): operating, failures, rotation, recovery
- [docs/backup.md](docs/backup.md): scheduled encrypted backup, off-host copies, restore drill
- [docs/security.md](docs/security.md): threat model and guarantees
- [docs/test-report.md](docs/test-report.md): automated, live-verified and unverified checks
- `deploy/`: systemd units, example configs and a distroless Dockerfile

## Development

```sh
make test          # vet, gofmt check, unit + contract tests
make e2e           # real binary against the fake provider, including a pty-driven prod flow
make integration   # Docker: distroless app, tmpfs mount, real daemon, mock Coolify
make release       # cross-platform build + SHA256SUMS
```

The live test (`scripts/live-gcp-test.sh`) runs against a **disposable** Google Cloud project only.

## License

Apache-2.0. See [LICENSE](LICENSE).
