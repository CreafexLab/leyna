# Encrypted backup and recovery

Secret Manager keeps version history, but it does not protect you from losing the project, the
secret, a destroyed version, or your access to them. Leyna exports bundles as
[age](https://age-encryption.org)-encrypted archives that you keep elsewhere. It can restore one
into the same secret or into a new one.

## Archive format

An archive is an age file. Its plaintext is a small JSON document:

```json
{"format":"leyna-backup","version":1,"project":"simple-post","environment":"prod",
 "provider":"gcp","resource":"gcp:projects/simple-post-secrets/secrets/simple-post-prod",
 "sourceVersion":"7","createdAt":"2026-12-13T03:17:00Z","bundle":{"DATABASE_URL":"…"}}
```

- Encryption is to one or more age **recipients** (public keys). Leyna refuses to treat an
  `AGE-SECRET-KEY-…` value as a recipient.
- Plaintext exists only in memory. The file is written to a 0600 temporary file and linked into
  place, so it never overwrites an existing archive unless you pass `--force`.
- Decryption reads at most 1 MiB, decrypts completely, and validates the whole document (format,
  version, known fields only, the bundle under the same rules as a publication) **before** anything
  is shown or published.

## Keys

```sh
age-keygen -o leyna-backup.key      # keep OFFLINE: password manager, hardware token or paper
age-keygen -y leyna-backup.key      # prints the recipient age1…
```

Use at least two recipients held by different people, or one person plus an offline escrow copy.
Put only the **recipients** in configuration:

```yaml
# operator config (workstation)
backup:
  recipients: [age1…alice, age1…escrow]
```

Identity files passed to `--identity` must be mode 0600. Without `--identity`, Leyna prompts for the
key on the terminal with input hidden.

## Ad-hoc export from a workstation

```sh
leyna backup create --env dev --out simple-post-dev.age
leyna backup create --env prod --out simple-post-prod-2026-12-13.age   # typed confirmation
leyna backup inspect --in simple-post-prod-2026-12-13.age --identity leyna-backup.key
```

`inspect` prints metadata and names only.

## Scheduled backup on the host

```sh
install -d -o root -g root -m 0700 /var/backups/leyna
install -o root -g root -m 0600 deploy/examples/backup.yaml /etc/leyna/backup.yaml   # edit recipients and bindings
install -m 0644 deploy/systemd/leyna-backup.service deploy/systemd/leyna-backup.timer /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now leyna-backup.timer
systemctl start leyna-backup.service && journalctl -u leyna-backup -n 20
```

`backup batch` writes `<id>-<UTC timestamp>-v<version>.age` for every binding. It reports each
result separately and exits nonzero if **any** binding failed, so a partial failure is visible. It
uses the host's reader identity (`leynaReader` is enough).

### Off-host copy and retention

Archives are ciphertext, so any storage works: object storage with versioning and a retention lock,
another machine, or offline media. For example, with a write-only bucket credential:

```sh
# /etc/systemd/system/leyna-backup.service.d/copy.conf
[Service]
ExecStartPost=/usr/bin/rclone copy /var/backups/leyna remote:leyna-backups --immutable
```

Keep local copies short (for example, 14 days:
`find /var/backups/leyna -name '*.age' -mtime +14 -delete` in a second `ExecStartPost`). Keep the
off-host copies as long as your recovery policy requires. Encrypting a value does not make it safe to
keep forever: once a credential has been rotated, its old archives only matter for audit.

## Restore

```sh
leyna backup restore --in simple-post-prod-2026-12-13.age --env prod --identity leyna-backup.key
```

1. The archive is decrypted and validated completely. Nothing touches the target before that.
2. Leyna shows the archive's origin (project, environment, resource, source version, date). If you
   are restoring into a **different** resource, it says so.
3. You get the usual publication plan against the target's current revision (names added, changed,
   removed) and a typed confirmation. Restore always requires an interactive terminal.
4. The archive is published as a **new** revision with the normal compare-and-swap. History is never
   rewritten.

To recover into a new project after losing the old one: provision the secret
([gcp-iam.md](gcp-iam.md)), point `leyna.yaml` (or a copy) at it, trust the new mapping, and restore.
The end-to-end test runs this path (export, new target, restore, read back).

## Restore drill (quarterly)

1. Pick the newest off-host archive for one production binding.
2. Into a **scratch** secret (for example `simple-post-restore-drill` in a non-production project),
   run `leyna backup restore --in … --env drill`.
3. `leyna diff prod drill` should report every name as `same` (typed confirmation for prod).
4. Delete the scratch secret. Record the date, archive name and result.
