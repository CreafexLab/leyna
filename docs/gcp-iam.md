# Google Secret Manager: provisioning and IAM

Leyna never creates or deletes cloud resources. An administrator provisions each secret and grants
roles once; after that, people and hosts need only the narrow permissions below.

## Layout

Recommended: two projects dedicated to secrets and shared by all applications. One holds the
development secrets and is open to developers and Codex. The other holds production secrets, with
strict permissions, audit logging and temporary grants. Nobody gets project-wide roles in either
project except an emergency admin group; all grants are per secret.

```yaml
# leyna.yaml
settings: {projectId: acme-secrets-dev}       # default project
environments:
  dev:  {secret: simple-post-dev}
  prod: {secret: simple-post-prod, projectId: acme-secrets}
```

Trust and production classification are bound to each environment's full resource (provider,
project and secret). Moving an environment to another project is a mapping change that must be
trusted again.

One secret per application environment:

| Secret | Holds | Who reads | Who publishes |
| --- | --- | --- | --- |
| `simple-post-dev` | development bundle | developers, Codex Cloud | developers |
| `simple-post-prod` | production bundle | the production host daemon, backup job | release owners, with a temporary grant |

The secret's payload is the JSON bundle. Leyna publishes by adding a version and then moving the
version alias `current` to it with the secret's ETag. Readers resolve `current` and never use
`latest`. A version that exists but is not `current` is not published.

## Create a secret

```sh
PROJECT=simple-post-secrets
gcloud services enable secretmanager.googleapis.com --project "$PROJECT"

gcloud secrets create simple-post-prod --project "$PROJECT" \
  --replication-policy=automatic \
  --labels=app=simple-post,env=prod,managed-by=leyna
```

Do not add a version here. Publish the first bundle with Leyna (`leyna import --env prod --file …`)
so that it is validated and the alias is set. If a secret already has versions (for example, values
pasted in the console), adopt one explicitly after checking it:

```sh
leyna adopt --env prod --version 3     # validates the payload, then moves current → 3
```

### Customer-managed encryption keys (optional)

Secret Manager encrypts with Google-managed keys by default. To use Cloud KMS keys, create the
secret with a replication policy that names the key. The Secret Manager service agent needs
`roles/cloudkms.cryptoKeyEncrypterDecrypter` on the key:

```sh
gcloud secrets create simple-post-prod --project "$PROJECT" \
  --replication-policy=user-managed --locations=europe-west1 \
  --kms-key-name=projects/$PROJECT/locations/europe-west1/keyRings/leyna/cryptoKeys/bundles
```

If the key is disabled or the grant removed, reads fail with `permission_denied` or `unavailable`.
The daemon keeps the last good file and the running application. Test this before you rely on CMEK.

## Roles

The predefined roles are too broad or too narrow for this model. For example, `secretAccessor` lacks
`secrets.get`, and only `admin` has `secrets.update`. Create two custom roles once, at the project
or organization level:

```sh
gcloud iam roles create leynaReader --project "$PROJECT" \
  --title="Leyna reader" \
  --permissions=secretmanager.secrets.get,secretmanager.versions.access

gcloud iam roles create leynaWriter --project "$PROJECT" \
  --title="Leyna writer" \
  --permissions=secretmanager.secrets.get,secretmanager.versions.access,secretmanager.versions.add,secretmanager.versions.list,secretmanager.versions.get,secretmanager.secrets.update
```

| Operation | Permissions |
| --- | --- |
| `run`, `list`, `check`, `diff`, daemon, backup, `exec`-time reads | `secrets.get` (alias + ETag), `versions.access` (payload) |
| `history` | + `versions.list` |
| `set`, `unset`, `import`, `edit`, `restore`, `adopt` | + `versions.add`, `versions.get`, `versions.list`, `secrets.update` (moves the alias) |

`secrets.update` also allows changing a secret's labels, annotations, expiration and rotation
settings. It does not allow deleting the secret or destroying versions. Grant it per secret, not
per project.

Grant on the individual secret, never on the project:

```sh
# developers: read and publish dev
gcloud secrets add-iam-policy-binding simple-post-dev --project "$PROJECT" \
  --member=group:simple-post-devs@example.com \
  --role=projects/$PROJECT/roles/leynaWriter

# production host: read prod only
gcloud secrets add-iam-policy-binding simple-post-prod --project "$PROJECT" \
  --member=serviceAccount:leyna-host@$PROJECT.iam.gserviceaccount.com \
  --role=projects/$PROJECT/roles/leynaReader
```

### Production writes: temporary access

Nobody should hold `leynaWriter` on a production secret permanently. Use
[Privileged Access Manager](https://cloud.google.com/iam/docs/pam-overview) entitlements, or an IAM
condition with an expiry. For example:

```sh
gcloud secrets add-iam-policy-binding simple-post-prod --project "$PROJECT" \
  --member=user:release-owner@example.com \
  --role=projects/$PROJECT/roles/leynaWriter \
  --condition='expression=request.time < timestamp("2026-12-14T18:00:00Z"),title=release-window'
```

Leyna's `permission_denied` hint suggests requesting a temporary grant. Grant expiry is enforced
by Google; Leyna's own prod gate (TTY plus typed confirmation) is an extra check, not a replacement.

## Identities

| Where | Identity | Leyna profile |
| --- | --- | --- |
| Developer laptop | your user via `gcloud auth application-default login` | `credentials: adc` (default) |
| Codex Cloud | OIDC workload identity federation, via `gcloud` | `credentials: gcloud`. See [codex-cloud.md](codex-cloud.md) |
| Production host on Google Cloud | the VM's attached service account (metadata server) | daemon `providers.gcp.credentials: adc` |
| Production host elsewhere (e.g. a Coolify VPS) | workload identity federation if your platform issues OIDC tokens; otherwise a reader-only service account key | daemon `providers.gcp.credentials: adc` |

For a key file on a VPS, use a service account that holds `leynaReader` on the production secrets
only. Then:

```sh
install -o root -g root -m 0600 leyna-host.json /etc/leyna/gcp-reader.json
systemctl edit leyna-daemon   # add:
# [Service]
# Environment=GOOGLE_APPLICATION_CREDENTIALS=/etc/leyna/gcp-reader.json
```

Rotate the key regularly (`gcloud iam service-accounts keys create/delete`), and consider the
`iam.disableServiceAccountKeyCreation` organization policy everywhere else. `leyna run` strips
`GOOGLE_APPLICATION_CREDENTIALS`, `CLOUDSDK_*` and similar variables from the child's environment,
so the application never inherits the operator's or host's cloud identity.

## Checking access

```sh
leyna doctor --env dev          # identity source/type, secrets.get, versions.access, alias, size
leyna doctor --env prod         # interactive confirmation; shows the same checks for prod
```

Doctor reports which permission failed (`provider metadata (secrets.get)` or
`payload access (versions.access)`) without printing provider error text.

## Versions, orphans and cleanup

- Every publication creates a version. Leyna does not destroy versions in v1. Old ones remain
  available for `history`, `restore` and audit.
- A failed or ambiguous publication can leave an **unpublished candidate** version. Leyna never
  serves it, because only `current` is read, and it reconciles ambiguous writes by comparing content
  before retrying. `leyna history` lists such versions without the `current` marker.
- To limit cost and exposure, disable and later destroy versions you no longer need. Never touch
  the one `current` points to:

```sh
gcloud secrets describe simple-post-prod --project "$PROJECT" --format='value(versionAliases)'
gcloud secrets versions list simple-post-prod --project "$PROJECT" --sort-by=~createTime
gcloud secrets versions disable 12 --secret simple-post-prod --project "$PROJECT"
# after a waiting period, and only if you no longer need it for recovery:
gcloud secrets versions destroy 12 --secret simple-post-prod --project "$PROJECT"
```

Keep at least the last few published versions so `restore` stays possible. Rely on encrypted backups
([backup.md](backup.md)) for anything older.

## Audit

Enable Data Access audit logs for Secret Manager (`DATA_READ`, `DATA_WRITE`) to record every
`AccessSecretVersion`, `AddSecretVersion` and `UpdateSecret` with the caller's identity. Leyna's own
output never contains values, so its logs can be kept without special handling.

## Pricing

Secret Manager bills per active secret version per location per month, and per access operation.
See the [current pricing page](https://cloud.google.com/secret-manager/pricing). With Leyna:

- the daemon's polling uses `secrets.get` (metadata), not `versions.access`. Payloads are fetched
  only when `current` changes, at startup, or when the runtime file is missing;
- each publication adds one active version, so cost grows with versions you keep enabled. Disabling
  and destroying old versions (above) keeps it flat;
- a 60-second poll interval is about 44,000 metadata calls per binding per month.

## Disposable live test

`scripts/live-gcp-test.sh` exercises the adapter and the CLI against a **disposable** project, with
secrets it creates and deletes itself. Never point it at a project that holds real secrets.
