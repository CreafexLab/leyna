# Security model

## What Leyna protects, and what it does not

Leyna moves secrets from one authoritative store to the processes that need them, without copies
lying around on the way. It aims to:

- keep values out of repositories, images, image layers, container metadata, process arguments,
  shell history, logs, error messages, status output and MCP responses;
- make concurrent edits safe: no lost updates, no half-published state, no serving of unpublished
  versions;
- make production deliberate: a human on a terminal, typing the target, under their own (ideally
  temporary) cloud grant;
- fail closed: missing, invalid or unauthorized means "do not start", never "start with less".

It does **not** protect against:

- root on a host that runs the daemon or the application;
- the application process itself, or anything that controls it: a process can read its own
  environment, so a dependency, debugger or agent that runs code in it sees its values;
- someone who already holds the cloud role. Leyna's prod gate is a second check, not an access
  control. IAM is the access control.

## Trust boundaries

| Input | Trusted? | Handling |
| --- | --- | --- |
| `leyna.yaml` (repository) | no | strict parser (size cap, single document, no anchors/aliases/tags/duplicate keys, known fields only); mapping must be confirmed by the operator and re-confirmed when it changes |
| operator config | yes | 0600, owned by the user, outside the checkout; holds trust decisions, production marks, profiles, allowlists |
| daemon / backup config | yes | root-owned, not group/world writable |
| bundle contents | no | strict JSON (no duplicates, strings only, valid UTF-8, no trailing data, size limit); names validated; reserved names refused |
| provider error text | no | never shown; mapped to fixed categorized messages |
| backup archives | no | size-capped, fully decrypted and validated before use |
| web UI requests | no | see below |

## Name policy

- **Process-control names** can change how a program is loaded or run, for example `PATH`,
  `LD_*`, `DYLD_*`, `NODE_OPTIONS`, `PYTHONPATH`, `BASH_ENV`, `JAVA_TOOL_OPTIONS`,
  `GIT_SSH_COMMAND`, `GLIBC_TUNABLES` and `LEYNA_*`. They can never be stored or injected.
  A bundle that contains one is refused at publish time and at run time.
- **Credential-routing names** can redirect identity, trust or traffic, for example
  `GOOGLE_APPLICATION_CREDENTIALS`, `CLOUDSDK_*`, `AWS_*`, `KUBECONFIG`, `DOCKER_HOST`,
  `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `HTTPS_PROXY` and `COOLIFY_*`. They are refused unless the
  trusted operator or daemon config allows the exact name. The repository can't allow them.
- `leyna run` strips inherited cloud credential variables from the child's environment, so the
  child cannot reuse the operator's identity, unless `--keep-provider-env` is given.

## Publication

- The bundle is serialized deterministically, and one publication is one new version.
- The pointer `current` is moved with the secret's ETag. If anyone else published since the base
  was read, the move fails with `conflict` and the candidate stays unpublished.
- The candidate is read back by its exact version and compared byte for byte before the pointer
  moves. CRC32C checksums are sent on write and checked on read.
- A write whose outcome is unknown (lost response) is reconciled by listing recent versions and
  comparing content. It is never blindly repeated. When the outcome can't be confirmed, Leyna
  reports `ambiguous_write`.
- Readers resolve `current` only. They never use `latest`, a guessed number, or "the newest
  version".

## Production gate

Production is recognized by the trusted classification: a trusted mark, the name `prod` or
`production`, or a resource marked production anywhere in the trust store. Editing the repository
cannot change it. Reads, runs, writes, restores and exports of production need:

1. a real terminal on stdin and stderr (input is read from `/dev/tty`);
2. a box showing project, environment, resource, action and detail (for `run`, the exact command);
3. typing `project/env`.

`--non-interactive`, pipes, CI and agents get `prod_locked`. The UI requires an unlock with the
same typed confirmation. The unlock lasts 10 minutes per session and is needed again for reveal
and publish.

## Web UI

- Listens on `127.0.0.1` on a random port. The `Host` header must be exactly `127.0.0.1:<port>`
  (DNS-rebinding defense).
- Bootstrap: a one-time token in the URL fragment (never sent in requests or logged). It is
  single-use and expires after 2 minutes, and it is exchanged for an `HttpOnly`,
  `SameSite=Strict`, port-scoped session cookie. The session ends after 15 minutes idle.
- State-changing requests need the exact `Origin`, `Content-Type: application/json` and a CSRF
  header. Cross-site `Sec-Fetch-Site` is refused, and there is no CORS.
- Strict CSP with no inline script, `no-store` caching, `frame-ancestors 'none'`, `nosniff` and
  no referrer. The UI uses no `innerHTML` and no browser storage.
- Values are masked by default. Revealing one fetches only that value from the exact version and
  hides it again after 20 seconds, or when the window loses focus or visibility.

## MCP server

`leyna mcp` exposes four read-only tools: `list_projects`, `list_secret_names`, `check_required`
and `compare_environments`. It returns names, states and revision metadata, never values. Each call
is checked against the operator's allowlist before any provider call. Production is denied unless
explicitly allowed, and even then only names are returned. Errors are fixed per-category messages.

## Host daemon

- Runs as root to give each binding's directory to its reader group. systemd hardening is in
  `deploy/systemd/leyna-daemon.service`.
- Runtime root must be tmpfs (checked with `statfs`), so plaintext is gone after a reboot.
- Per binding: directory 0750 `root:<readerGid>`, file 0640. The file is written with
  `openat(O_EXCL|O_NOFOLLOW)` in that directory, then `fchown`, `fchmod`, `fsync`, `renameat` and a
  directory `fsync`. Symlinked directories are refused. A symlink planted as the file is never
  followed; it is replaced.
- The state file holds revision IDs and digests only.
- The Coolify token file must be root-owned 0600. The HTTP client verifies TLS, requires HTTPS, does
  not follow redirects, and uses bounded timeouts.
- The status socket is 0660 with a configured group and returns no values.

## Container launcher

`exec-file` reads a local regular file (no network), validates it under the same rules, merges it
over the image's environment, and `exec`s the command directly, with no shell. If the file is
missing or invalid it exits 78, so the container never starts half-configured. Values are not
passed in arguments.

## Backups

age-encrypted to configured public recipients. Plaintext exists only in memory. Archives are never
overwritten without `--force`. Identity files must be 0600. Restore validates the whole archive
before touching anything, shows the origin and the plan, and publishes a new revision through the
normal compare-and-swap.

## Reporting a vulnerability

Please report security issues privately via GitHub security advisories on this repository.
