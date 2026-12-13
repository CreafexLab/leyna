# Runbook

## Everyday tasks

| Task | Command |
| --- | --- |
| Add or change a value | `leyna set NAME` (prompts, hidden), or `printf %s "$v" \| leyna set NAME --stdin` |
| Change several | `leyna edit` (web UI) or `leyna import --file changes.env` |
| Remove | `leyna unset NAME…` |
| What is published | `leyna list`, `leyna history` |
| Compare dev and prod | `leyna diff dev prod` |
| Undo a publication | `leyna history`, then `leyna restore --version V` (publishes V's contents as a new revision) |
| Check a machine's access | `leyna doctor [--env prod]` |
| Check a host | `leyna status` on the host |

Every write shows a plan first: the target resource, the base revision, and the names added,
changed and removed. Values never appear in plans, logs or errors. Production needs a terminal and
the typed `project/env`.

## Rotating a credential

1. Create the new credential at the issuer (database, Stripe, …). Keep the old one valid.
2. `leyna set STRIPE_SECRET_KEY --env prod` (typed confirmation).
3. Hosts pick up the change within the poll interval (default 60 s ±10 %). Each one restarts its
   application, waits for the deployment, checks health, and reports `healthy` in `leyna status`.
4. When every host reports the new revision as `lastHealthy`, revoke the old credential at the
   issuer.
5. Processes started with `leyna run` keep the values they started with. Restart them.

## When a write is refused

| Message | Meaning | What to do |
| --- | --- | --- |
| `conflict: … another publication won` | someone published since you read; Leyna lists the names they changed | review; the CLI offers to rebuild your change on top (up to 3 times), and the UI keeps your staged edits |
| `ambiguous_write` | the provider may or may not have stored your candidate; Leyna reconciled and could not confirm | `leyna history`: if your change is not `current`, run it again. An unpublished candidate is harmless |
| `prod_locked` | production without an interactive terminal | run it yourself on a terminal; automation never writes prod |
| `permission_denied` | IAM refused | for prod, request your temporary grant ([gcp-iam.md](gcp-iam.md)) |
| `validation` | the result would be invalid: empty required name, reserved name, bad name, duplicates | fix the input; the message names the variable, never the value |
| `limit` | over 64 KiB | move large blobs (certificates, keys) to their own secret or file |
| `trust` | the repository's `leyna.yaml` mapping changed, or was never trusted | read the shown mapping carefully before you accept it |

## Host daemon problems

Start with `leyna status` and `journalctl -u leyna-daemon -n 100`. Logs contain revision IDs,
digests and error categories only.

**`stale` (`unauthenticated` / `permission_denied` / `unavailable`)**: the provider can't be
reached, or it rejects the host. The application keeps running on its current file. Check:

```sh
journalctl -u leyna-daemon | tail   # which category
ls -l /etc/leyna/gcp-reader.json    # key present, root 0600 (if you use a key)
curl -sS https://secretmanager.googleapis.com/ -o /dev/null -w '%{http_code}\n'   # network
```

The daemon backs off up to 10 minutes. It recovers by itself once access returns. To retry now,
restart it: `systemctl restart leyna-daemon`.

**`held` after a failed rollout**: the new revision's deployment or health check failed. The
previous file has been restored and the app restarted once on it. Find out why: Coolify's
deployment log, or the app's own logs. Then either publish a fixed revision (picked up
automatically) or, if the failure was transient, `leyna retry --binding <id>`. The daemon never
changes cloud state. If the bad revision must not be picked up again by other hosts, publish the
good one with `leyna restore --env prod --version <lastHealthy>`.

**`held` after validation**: the published bundle is missing required names, or contains reserved
names. Nothing was written. Fix the bundle from a workstation.

**`unpublished`**: the secret has no `current` alias, for example a new secret or one whose alias
was removed by hand. Publish or adopt from a workstation.

**`error`**: a local problem, such as the runtime directory, permissions, disk or a state file.
The log line names it. The daemon refuses symlinked or foreign-owned runtime directories on
purpose.

**Daemon not starting**: `journalctl -u leyna-daemon -b`. Usual causes: the config is not
root-owned or is group/world writable; `/run/leyna` is not tmpfs; two bindings share a directory or
reader GID; a `baseUrl` is not HTTPS.

## Host reboot

Expected sequence: `leyna-daemon` starts, writes every bundle it can fetch, then Docker and Coolify
start the containers. If the provider is unreachable at boot, the containers exit 78 and retry.
When the daemon fetches, it writes the file and, if the app is still down, asks Coolify for one
restart. No manual step is needed. If an app stays down, run `leyna status`, then
`docker logs <container>`: exit 78 with "bundle file is absent" means the daemon has no file yet.

## Emergencies

**A secret leaked.** Rotate it (above). Speed matters more than order: publish the new value
first, then revoke the old one at the issuer once hosts are healthy. Check Secret Manager's Data
Access audit logs to see who accessed which version.

**A workstation or token is lost.** Remove that person's IAM bindings, or let temporary grants
expire. Their operator config contains no secrets. Rotate anything they could read, based on the
grants they held.

**The Coolify API token is exposed.** Revoke it in Coolify, create a new one, write it to
`/etc/leyna/coolify.token` (root 0600), then `systemctl restart leyna-daemon`.

**The project or secret is gone.** Recover from backup ([backup.md](backup.md#restore)).

## Upgrading Leyna

1. Download the new release and verify `SHA256SUMS`.
2. Workstations: replace the binary.
3. Hosts: replace `/usr/local/bin/leyna`, then `systemctl restart leyna-daemon`. State and the
   runtime files survive: `RuntimeDirectoryPreserve=yes` keeps `/run/leyna` (and the inodes that
   containers have bind-mounted) across restarts.
4. Images: rebuild with the new binary at your next deploy. `exec-file` has no runtime dependency on
   the daemon version, because the bundle format is versioned.

## Removing Leyna from a host

`systemctl disable --now leyna-daemon`. The files in `/run/leyna` stay until reboot. Containers keep
running until they restart, then fail closed. Move the applications to another secret source first.
