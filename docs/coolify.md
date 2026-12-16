# Production on a Coolify host

The host daemon delivers each production bundle as a file on tmpfs. By default, omit
`restart` or use `restart: {type: file-only}`. No Coolify token is needed. The daemon updates
the mounted file without restarting the application. With `exec-file`, the process keeps its
existing environment until the next start, including a manual restart, redeploy or host reboot.
Check the new configuration before revoking old credentials.

For automatic restarts, explicitly set `restart.type: coolify-application`. The diagram and
binding below illustrate this opt-in mode. The application container reads the file at start through `leyna exec-file`, which
needs no shell, no network and no cloud credentials.

```
Secret Manager ── secrets.get every 60s ──► leyna daemon (root, systemd)
                  versions.access on change        │
                                                    │ /run/leyna/simple-post/bundle.json
                                                    │   dir 0750 root:21001, file 0640 root:21001
                                                    │ POST /api/v1/applications/{uuid}/restart
                                                    ▼
                               Coolify ──► container (uid 65532, group 21001, read-only mount)
                                           /run/secrets/bundle.json → leyna exec-file → node
```

> **Status:** the daemon, file layout, permissions, restart/rollback/hold logic and the
> distroless launcher pass the Docker integration test: a real daemon, a real tmpfs volume, a real
> distroless non-root container and a **mock** Coolify API. The real Coolify API and UI options
> marked *unverified* below have not been exercised. See [test-report.md](test-report.md).

## 1. Install the daemon

```sh
install -m 0755 leyna_vX.Y.Z_linux_amd64 /usr/local/bin/leyna     # verify SHA256SUMS first
install -d -o root -g root -m 0755 /etc/leyna
install -o root -g root -m 0600 daemon.yaml /etc/leyna/daemon.yaml     # deploy/examples/daemon.yaml
# Only for automatic restarts
install -o root -g root -m 0600 coolify.token /etc/leyna/coolify.token
install -m 0644 deploy/systemd/leyna-daemon.service /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now leyna-daemon
leyna status
```

- `/etc/leyna/*` must be owned by root and not writable by group or others, or the daemon refuses to
  start.
- The runtime root (`/run/leyna`) must be tmpfs. The daemon checks the filesystem type and refuses
  disk.
- Google credentials: see [gcp-iam.md](gcp-iam.md#identities). The host identity needs only
  `leynaReader` on the production secrets it serves.
- **Coolify API token (automatic restarts only):** create one in Coolify (*Keys & Tokens → API tokens*) with the least
  permission that can restart the application. Store it as `<id>|<token>` in
  `/etc/leyna/coolify.token`. The daemon sends `Authorization: Bearer <id>|<token>`, follows no
  redirects, requires HTTPS (unless `allowInsecureHttp` is set for a local test) and never logs it.

## 2. Bindings

Example with automatic restarts enabled. Each application gets one binding in `/etc/leyna/daemon.yaml`:

```yaml
bindings:
  - id: simple-post
    provider: gcp
    settings: {projectId: simple-post-secrets}
    secret: simple-post-prod
    required: [DATABASE_URL, STRIPE_SECRET_KEY]
    directory: /run/leyna/simple-post        # a direct child of runtimeRoot
    readerGid: 21001                         # unique per binding
    restart:
      type: coolify-application
      baseUrl: https://coolify.example.com
      applicationUuid: <from the Coolify application URL>
      tokenFile: /etc/leyna/coolify.token
      healthUrl: https://simple-post.example.com/health
      deployTimeout: 10m
      healthTimeout: 2m
```

- `readerGid` is the only group that can read the directory. Use a different GID for every
  application, so one application's container cannot read another's bundle. The integration test
  checks this.
- `restart.type: file-only` writes the file and never restarts. Use it for apps that re-read the
  file themselves, or for backups and inspection.
- `healthUrl` is optional but strongly recommended. Without it, "deployment finished" counts as
  healthy.

## 3. The application image

The image contains Leyna's binary and no secrets. `exec-file` is the entrypoint
(`deploy/docker/Dockerfile`):

```dockerfile
FROM gcr.io/distroless/nodejs22-debian12:nonroot
COPY --from=leyna /leyna /usr/local/bin/leyna
ENTRYPOINT ["/usr/local/bin/leyna", "exec-file", "/run/secrets/bundle.json",
            "--required", "DATABASE_URL", "--required", "STRIPE_SECRET_KEY", "--"]
CMD ["/nodejs/bin/node", "server.js"]
```

`exec-file` requires a regular file (at most 64 KiB), validates the bundle, merges it over the
container's own environment, and `exec`s the command, so the app is PID 1 and receives signals
directly. It exits **78** when the file is missing or invalid, and the container fails closed. If
the platform may start the container a moment before the daemon writes the file, use
`--wait 30s`.

## 4. Mount and group in Coolify

The container needs two things: the binding directory mounted **read-only** at `/run/secrets`, and
the reader GID among its groups. Two ways:

### A. Docker Compose build pack (recommended)

Compose states both explicitly, and Coolify deploys it as written:

```yaml
services:
  app:
    build: .
    user: "65532:65532"
    group_add: ["21001"]
    read_only: true
    volumes:
      - type: bind
        source: /run/leyna/simple-post
        target: /run/secrets
        read_only: true
    restart: unless-stopped
```

*Unverified:* that Coolify passes `group_add` and a read-only bind through unchanged. After the first
deploy, check with `docker inspect <container> --format '{{json .HostConfig.GroupAdd}} {{json .Mounts}}'`.

### B. Dockerfile / Nixpacks application with a Directory Mount

- *Persistent Storage → Directory Mount*: source `/run/leyna/simple-post`, destination
  `/run/secrets`. Coolify's documentation does not describe a read-only option for directory
  mounts (*unverified*). Without one, the mount is writable by the container. The directory is
  0750 root-owned, so a non-root container still cannot write to it.
- Group: Coolify's "Custom Docker Options" may not accept `--group-add` (*unverified*). Instead, make
  the reader GID the image's **primary** group, which needs no platform support:

  ```dockerfile
  USER 65532:21001
  ```

Either way, verify inside the running container (distroless has no shell, so use the app's runtime):

```sh
docker exec <container> /nodejs/bin/node -e 'console.log(process.getgroups(), require("fs").readdirSync("/run/secrets"))'
```

## 5. Preview deployments

Coolify can deploy pull requests as preview applications. **A preview of an application bound to a
production bundle would run untrusted PR code with the production secrets mounted.** For every
application that mounts `/run/leyna/...`:

- disable preview deployments, or
- make sure preview containers do not get the mount and group. In Compose (A) that requires a
  separate preview configuration; in Coolify's UI, check what previews inherit (*unverified*).

The daemon restarts only the application UUID it is configured with, never previews.

## 6. Boot, outages and retries

- `leyna-daemon.service` starts before `docker.service`. On boot it writes every bundle it can
  fetch before Coolify starts containers.
- If Secret Manager is unreachable at boot, the directory exists but is empty. The containers exit
  78 and their restart policy (`unless-stopped`) retries with backoff. Once the daemon can fetch, it
  writes the file. In automatic mode, if the application is still unhealthy, it asks Coolify for one restart. The
  integration test runs exactly this scenario (reboot during an outage).
- During a provider outage at run time, the daemon reports `stale`. It keeps the current file and
  the running application, and backs off up to 10 minutes between polls.
- A published bundle that fails validation (missing required names, reserved names, too large) is
  **held**. Nothing is written or restarted.
- In automatic mode, a rollout whose deployment fails or whose health check fails is rolled back. The daemon restores
  the previous file, restarts once more, and holds that revision. It does not retry it until a new
  revision is published or someone runs `leyna retry --binding simple-post`. Cloud state is never
  rolled back automatically: the operator decides with `leyna restore`.
- If the daemon crashes mid-rollout, it resumes from its state file
  (`/var/lib/leyna/<id>.state.json`, non-secret) and finishes or rolls back the interrupted step.

## 7. Status

```sh
leyna status                    # table: phase, desired/written/healthy revisions, last poll, error
leyna status --json
leyna retry --binding simple-post
```

The socket `/run/leyna/daemon.sock` is mode 0660, owned by root and the configured `socketGid`.
Status shows revision IDs, digests, timings and error categories, never values.

| Phase | Meaning | Action |
| --- | --- | --- |
| `healthy` | the published revision is written and the app is healthy | none |
| `deploying` | a restart or health check is in progress | wait |
| `stale` | the provider is unreachable or denied; the last good file is kept | check the identity and network ([runbook](runbook.md)) |
| `unpublished` | the secret has no `current` alias | publish from a workstation |
| `held` | the revision failed validation or rollout; the previous file is restored | fix and publish, or `leyna retry` |
| `error` | local problem (permissions, disk, config) | see the log: `journalctl -u leyna-daemon` |
