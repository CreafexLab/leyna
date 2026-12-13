# Test report: v1

Date: 2026-12-13. This report separates three kinds of evidence and never promotes one to another:

- **Automated**: tests in this repository that ran and passed, against fakes, emulators, mocks or
  local Docker. They show Leyna's logic works against **the behavior we assumed**.
- **Live-verified**: checks against the real external service (Google Secret Manager, Codex Cloud,
  Coolify). **None so far.**
- **Unverified**: everything that depends on external behavior that no automated or live test here
  has exercised.

## Environment

| | |
| --- | --- |
| Workstation | macOS (Darwin 27.0, arm64), Go 1.27.5 |
| Linux | Docker 29.6.1, linux/arm64 (Docker Desktop VM), `gcr.io/distroless/static-debian12`, `gcr.io/distroless/nodejs22-debian12:nonroot` |
| Not run on | linux/amd64, darwin/amd64 (cross-compiled only), a real systemd host |

## Automated

### Unit, contract and CLI end-to-end (`go test ./...`)

102 tests and subtests, all passing on darwin/arm64. The `internal/...` packages were also
cross-compiled and passed on linux/arm64 in a distroless container as root (uid 0) and as non-root
(uid 65532).

| Area | What is covered |
| --- | --- |
| Bundle (`internal/bundle`) | deterministic serialization; strict JSON (duplicates, non-strings, lone surrogates, control characters, invalid UTF-8, trailing data, size); dotenv without interpolation (quotes, escapes, multiline, `export`, comments, BOM); name policy (process-control never, credential-routing only by trusted allowlist); errors give positions only, never values |
| Config | strict untrusted `leyna.yaml` (anchors, aliases, merge keys, tags, duplicate keys, unknown fields, multi-document, size); Git-root-bounded discovery; trust bound to exact resources; renaming an env keeps prod; operator config 0600; daemon config validation; shipped examples parse |
| Provider contract, **fake** (memory and directory, 14 cases each) | unpublished secret fails closed; special characters round-trip; stale base → conflict, winner kept; candidate/alias race leaves candidate unpublished; bogus, `latest` and `../current` versions rejected; disabled version unreadable; missing alias fails closed; console-added version unpublished until adopted; ambiguous write never double-publishes; alias timeout reconciled; unauthenticated and denied categorized; missing secret `not_found`; history marks current; size limit before writing |
| Provider contract, **Secret Manager REST emulator** (same 14 cases) + 2 | the real REST adapter against an in-process emulator built from the documented API. Also: lost response after a successful add is reconciled to that version; aliases other than `current` are preserved; provider message text never leaks |
| Core | prod gate (non-interactive → `prod_locked`; typed confirmation); two concurrent editors cannot overwrite each other; validation and no-op publications; restore is a new publication; compare with a denied side |
| Daemon (with mock restarter) | provision, poll, rollout, no payload re-fetch when unchanged, identical content not restarted; outage keeps the app; failed rollout → previous file restored, one recovery restart, hold, no loop, cloud state untouched, explicit retry; validation hold; crash mid-update resumes; reboot (empty runtime dir); isolation between apps; symlinked runtime dir rejected; symlink planted as the bundle not followed; status socket; provisioning before the app exists holds, then turns healthy without a restart loop |
| Coolify client (httptest TLS server) | restart → deployment tracking → health; failed deployment; untrusted certificate rejected |
| Web UI (HTTP-level) | single-use bootstrap; unauthenticated requests rejected; Host/Origin/CSRF/Sec-Fetch checks; masked state, reveal, prod lock and unlock; publish conflict and typed confirmation; logout; idle expiry; assets have no third-party references |
| MCP | tool schemas; names only; allowlist and prod denial; malformed input and provider failures return fixed messages (canary absent) |
| Backup | round trip; ciphertext contains no plaintext; no overwrite; wrong key; tampering; private key refused as recipient; identity file permissions; malformed archives |
| CLI end-to-end (`test/e2e`, the real binary + fake provider) | import → list → run (exact values, no shell, exit status, credential variables stripped) → set → diff → history → restore; untrusted and changed mappings fail closed; `exec-file` (missing, invalid, required, reserved names, exit 78); backup into a new target; **pty-driven** interactive trust, prod typed confirmation and conflict recovery. Canary value checked absent from all stdout/stderr |

### Linux runtime integration (`test/integration/run.sh`)

A real `leyna daemon` (root, distroless static) writes to a real tmpfs Docker volume. A real
distroless non-root Node.js app (uid 65532, supplementary group 21001, read-only root filesystem,
all capabilities dropped) starts through `leyna exec-file`, with the binding directory mounted
read-only via `volume-subpath`. A **mock** Coolify API restarts the app container through the Docker
Engine API. The provider is the file-backed fake. Result of the final run:

```
PASS  daemon writes the bundle before the app exists
      phase before the app exists: deploying
PASS  app starts on v1 via exec-file
PASS  app process runs as uid 65532 with reader group 21001
PASS  fixture image has no shell
PASS  binding dir 0750 and bundle 0640, owned root:21001 (got: 750 640 0 21001 0 21001)
PASS  a container with the right group can read the bundle
PASS  a container with another binding's group cannot read it (exec-file fails closed)
PASS  the app cannot write to its read-only mount
PASS  no payload reads while unchanged (payloadReads 1→1, headPolls 1→3)
PASS  published change reaches the app after a restart
PASS  daemon reports healthy after the rollout
      publish→app serving new value: 7s (poll 5s ±10%); daemon rollout incl. restart+health: 6.019s
PASS  the app container was restarted exactly once
PASS  file-only binding untouched (phase healthy)
PASS  daemon holds the failed revision
PASS  previous bundle restored; app healthy on v2
PASS  exactly two restarts (rollout + recovery), no loop (1→3→3)
PASS  status output contains no secret values
PASS  retry rejects an unknown binding
PASS  retry on the held binding is accepted
PASS  app moves to v3
PASS  outage reported as stale with a categorized error
PASS  running app and its file untouched during the outage
PASS  daemon recovers from the outage
PASS  daemon killed while phase=deploying
PASS  restarted daemon finishes the interrupted rollout (app on v4, healthy)
PASS  daemon prepares an empty binding directory during the outage
PASS  app fails closed without a bundle (exit 78, restarting)
PASS  app logs name the failure without values
PASS  after the outage the daemon writes the bundle and the app comes up on v4
PASS  docker inspect
PASS  image history
PASS  process arguments
PASS  daemon logs
PASS  app logs
PASS  mock Coolify logs

Integration result: 35 passed, 0 failed (docker 29.6.1, linux/arm64)
```

Scenarios, in order: first provisioning (daemon before app), permissions and group isolation, metadata-only polling, change delivery, failed health check (rollback + hold), retry, new publication clearing the hold, provider outage, daemon `SIGKILL` during a rollout, host reboot during an outage (fresh tmpfs, app fails closed and recovers), and canary absence from `docker inspect`/`history`/`top` and all logs. Coolify itself was **not** involved: the mock implements only the two documented endpoints.

### Also checked

- `scripts/build.sh`: static binaries for darwin/linux × arm64/amd64 and `SHA256SUMS`. Two
  consecutive builds gave byte-identical results.
- On Linux the daemon refuses a disk-backed runtime root (`config` error, exit 3) and accepts tmpfs.
- `scripts/demo.sh` runs end to end with fake values.
- `go vet` and `gofmt` are clean.

## Live-verified

None. No real Google Cloud project, Codex Cloud environment or Coolify instance was used in this
build. Nothing in this report should be read as a passed live test.

## Unverified, and how to verify

| Item | Assumption made | How to verify |
| --- | --- | --- |
| Secret Manager: `PATCH …?updateMask=version_aliases` replaces the whole alias map | Leyna sends the full map, which is safe either way | `scripts/live-gcp-test.sh` (contract suite: other aliases preserved) |
| Secret Manager: ETag in the PATCH body (quoted); mismatch → `FAILED_PRECONDITION`/400 | documented; emulator follows it | live contract suite (race and stale-base cases) |
| Secret Manager: `addVersion` changes the secret's ETag | assumed pessimistically; Leyna re-reads before the alias move | live contract suite |
| Secret Manager: access by version number is strongly consistent right after add; `versions.list` newest first | documented | live contract suite (lost-response reconciliation) |
| Secret Manager: HTTP/status mapping for 401/403/404/429/5xx | documented codes | live script with `LEYNA_LIVE_DENIED_SA`; network-off run |
| `gcloud` transport (describe/access/add/update/list/describe) | flags as documented | live script (gcloud profile step) |
| Codex Cloud OIDC: issuer/audience/subject from the UI, token delivery, `gcloud` federation, domain allowlist | from Codex documentation; details left to its UI | checklist in [codex-cloud.md](codex-cloud.md#verification-checklist-pending) |
| Coolify API: `POST /api/v1/applications/{uuid}/restart` → `deployment_uuid`; `GET /api/v1/deployments/{uuid}` `status` values `queued`/`in_progress`/`finished`/`failed`/`cancelled-by-user` | from Coolify API docs; mock implements exactly this | a disposable Coolify app with a `file-only` → `coolify-application` binding |
| Coolify "list deployments for an application" endpoint (used only to reconcile an ambiguous restart request) | `/api/v1/deployments/applications/{uuid}?skip=0&take=10`; doc page not found | same; if absent, Leyna retries the restart once |
| Coolify Directory Mount read-only; `--group-add` / Compose `group_add` pass-through; what preview deployments inherit | not documented | [coolify.md](coolify.md) § 4–5 inspection commands |
| systemd unit (`Type=notify`, hardening, `CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER`, `RuntimeDirectoryPreserve`) | standard systemd semantics | install on a disposable VM; `systemd-analyze security leyna-daemon` |
| Web UI in a real browser (layout, keyboard, reveal timers, blur re-masking) | HTTP-level tests only | manual pass with `leyna ui --no-browser` in a browser |
| linux/amd64 and darwin/amd64 runtime | cross-compiled only | run `make test` on those platforms |

## Re-running

```sh
make test e2e                  # ~10 s
make integration               # ~3–4 min, needs Docker
LEYNA_LIVE_GCP_PROJECT=<disposable> ./scripts/live-gcp-test.sh   # live, creates and deletes its own secrets
```
