# Google Secret Manager: setup and IAM

Leyna never creates or deletes cloud resources and never grants itself permissions. An
administrator provisions the GCP projects, custom roles and secrets once; after that, developers,
agents and production hosts use only the narrow permissions below.

- **New to Leyna?** Follow [Part 1](#part-1-one-time-project-setup) once for your account or
  organization, then [Part 2](#part-2-adding-an-application) for your first application.
- **Adding another app later?** Jump straight to [Part 2](#part-2-adding-an-application).

## Layout and publication model

**Recommended: two shared projects** dedicated to secrets across all applications:

- **`acme-secrets-dev`** — development secrets, accessible to developers and coding agents.
- **`acme-secrets`** — production secrets, with strict permissions, audit logs and temporary
  write grants.

**Alternative: one shared project.** For a small solo setup you can keep both dev and prod secrets
in a single project. Just set `DEV_PROJECT` and `PROD_PROJECT` to the same project ID in the
commands below.

Why shared projects instead of one project per app?

- Leyna grants IAM **per secret**, not per project. A host with `leynaReader` on
  `simple-post-prod` cannot see any other app's secrets in the same project.
- You enable the API, create the two custom roles, configure audit logging and set up OIDC
  federation once instead of repeating them per app.
- **Important rule:** nobody should hold project-wide `Owner` or `Editor` in these projects for
  day-to-day work. Reserve project-wide roles for an emergency admin account or group; grant
  everything else on individual secrets.

Each application gets one secret per environment:

| Secret | Project | Holds | Who reads | Who publishes |
| --- | --- | --- | --- | --- |
| `<app>-dev` | `$DEV_PROJECT` | development bundle | developers, Codex Cloud | developers |
| `<app>-prod` | `$PROD_PROJECT` | production bundle | production host daemon, backup job | release owners, with a temporary grant |

Each secret's payload is a flat JSON object of `NAME: value` strings. Leyna publishes by adding a
new immutable version and atomically moving the version alias `current` to it using the secret's
ETag. Readers always resolve `current` and never read `latest`. A version that exists without the
`current` alias is unpublished and ignored by readers.

## Prerequisites

1. Install the [Google Cloud CLI (`gcloud`)](https://cloud.google.com/sdk/docs/install) and `leyna`.
2. Sign in on your workstation. There are **two separate logins** in Google Cloud:

   ```sh
   gcloud auth login                       # used by gcloud commands in this guide
   gcloud auth application-default login   # used by leyna itself (ADC)
   ```

3. Confirm you have an active billing account (Secret Manager requires billing to be linked to each
   project):

   ```sh
   gcloud billing accounts list
   ```

4. Set shell variables for the rest of this guide (replace with your own globally unique project
   IDs and billing account ID):

   ```sh
   DEV_PROJECT=acme-secrets-dev
   PROD_PROJECT=acme-secrets
   BILLING_ACCOUNT=XXXXXX-XXXXXX-XXXXXX    # from gcloud billing accounts list
   ```

   > If you are using a **single project**, set `DEV_PROJECT` and `PROD_PROJECT` to the same ID and
   > run the project loops once instead of twice.

---

## Part 1: One-time project setup

Run this section once when setting up Leyna for your organization or personal account.

### 1.1 Create the projects and link billing

You can create the projects in the Google Cloud Console or from the CLI (skip this step if your
projects already exist with billing enabled):

```sh
for P in "$DEV_PROJECT" "$PROD_PROJECT"; do
  gcloud projects create "$P"
  gcloud billing projects link "$P" --billing-account="$BILLING_ACCOUNT"
done
```

### 1.2 Enable the Secret Manager API

```sh
for P in "$DEV_PROJECT" "$PROD_PROJECT"; do
  gcloud services enable secretmanager.googleapis.com --project "$P"
done
```

### 1.3 Create the two custom IAM roles

Google's predefined Secret Manager roles are either too narrow or too broad for Leyna:
`roles/secretmanager.secretAccessor` lacks `secretmanager.secrets.get` (needed to resolve the
`current` alias and read the ETag), while only `roles/secretmanager.admin` includes
`secretmanager.secrets.update` (needed to move the alias).

Create two custom roles once in each project (or once at the organization level with
`--organization`):

```sh
for P in "$DEV_PROJECT" "$PROD_PROJECT"; do
  gcloud iam roles create leynaReader --project "$P" \
    --title="Leyna reader" \
    --description="Read published Leyna bundles via the current alias" \
    --permissions=secretmanager.secrets.get,secretmanager.versions.access

  gcloud iam roles create leynaWriter --project "$P" \
    --title="Leyna writer" \
    --description="Read, inspect history, and publish Leyna bundles" \
    --permissions=secretmanager.secrets.get,secretmanager.versions.access,secretmanager.versions.add,secretmanager.versions.list,secretmanager.versions.get,secretmanager.secrets.update
done
```

Permissions breakdown:

| Leyna operation | Required permissions | Role |
| --- | --- | --- |
| `run`, `list`, `check`, `diff`, `doctor`, daemon, backup | `secrets.get` (alias + ETag), `versions.access` (payload) | `leynaReader` |
| `history` | + `versions.list` | `leynaWriter` |
| `set`, `unset`, `import`, `edit`, `restore`, `adopt` | + `versions.add`, `versions.get`, `versions.list`, `secrets.update` (moves `current`) | `leynaWriter` |

`secretmanager.secrets.update` also permits editing a secret's labels, annotations, expiration and
rotation metadata. It does **not** permit deleting the secret or destroying versions. Always bind
it per secret, never on the whole project.

### 1.4 Enable audit logs (recommended for prod)

In the Google Cloud Console, open **IAM & Admin → Audit Logs** for `$PROD_PROJECT`, select
**Secret Manager API**, and enable **Data Read** and **Data Write**. This records every
`AccessSecretVersion`, `AddSecretVersion` and `UpdateSecret` call with the caller's identity.

Check project-level bindings on `$PROD_PROJECT` to verify only your emergency admin account or
group holds `Owner`/`Editor`:

```sh
gcloud projects get-iam-policy "$PROD_PROJECT"
```

---

## Part 2: Adding an application

Run this section once for each application repository. Make sure `DEV_PROJECT` and `PROD_PROJECT`
are set in your shell, then set the application name (this becomes `project` in `leyna.yaml`):

```sh
APP=simple-post
```

### 2.1 Create the empty secrets

```sh
gcloud secrets create "${APP}-dev" --project "$DEV_PROJECT" \
  --replication-policy=automatic \
  --labels="app=${APP},env=dev,managed-by=leyna"

gcloud secrets create "${APP}-prod" --project "$PROD_PROJECT" \
  --replication-policy=automatic \
  --labels="app=${APP},env=prod,managed-by=leyna"
```

**Leave both secrets empty.** Do not add a version in the Google Cloud Console — publish the first
bundle through Leyna in step 2.4 so it is validated and the `current` alias is set.

- To encrypt with a Cloud KMS key instead of Google-managed keys, see
  [Customer-managed encryption keys](#customer-managed-encryption-keys-optional).
- If a secret already has versions from before Leyna, see
  [Adopting an existing secret](#adopting-an-existing-secret).

### 2.2 Grant per-secret IAM access

Bind roles on the **individual secret**, never on the project.

**Developers** — read and publish the development secret:

```sh
gcloud secrets add-iam-policy-binding "${APP}-dev" --project "$DEV_PROJECT" \
  --member="group:simple-post-devs@example.com" \
  --role="projects/${DEV_PROJECT}/roles/leynaWriter"
```

*(For a single developer, use `--member="user:you@example.com"`. If you created the projects, your
account is already Owner and can access everything; verify narrow permissions using a non-Owner
user or service account.)*

**Production host daemon** — read the production secret only. Create a service account once per
host (if it does not exist yet), then grant it `leynaReader` on this app's prod secret:

```sh
# Once per production host:
gcloud iam service-accounts create leyna-host --project "$PROD_PROJECT" \
  --display-name="Leyna production host reader"

# Once per app deployed on that host:
gcloud secrets add-iam-policy-binding "${APP}-prod" --project "$PROD_PROJECT" \
  --member="serviceAccount:leyna-host@${PROD_PROJECT}.iam.gserviceaccount.com" \
  --role="projects/${PROD_PROJECT}/roles/leynaReader"
```

- **Codex Cloud / CI agents:** grant `leynaReader` on `${APP}-dev` only via OIDC workload identity
  federation. See [codex-cloud.md](codex-cloud.md).
- **Encrypted backups:** grant `leynaReader` to a dedicated backup service account on the secrets
  you want to back up. See [backup.md](backup.md).
- **Production writes:** do **not** grant permanent `leynaWriter` on `${APP}-prod`. Use a
  time-limited grant when publishing to prod; see
  [Temporary production access](#temporary-production-access).

### 2.3 Initialize and trust the repository

From the root of your application repository, run `leyna init` interactively:

```sh
leyna init
```

The wizard prompts for the application name (defaulting to the current directory name), the
environment list (default `dev,prod` — you can also add environments such as `staging`, `qa` or
`local`), each environment's GCP project ID and secret ID, and whether custom environments require
production confirmation.

Or pass flags directly (for scripting or copy-paste):

```sh
# Two-project layout (recommended):
leyna init --app "$APP" \
  --env "dev=${DEV_PROJECT}" \
  --env "prod=${PROD_PROJECT}"

# Additional environments or custom secret IDs (NAME=PROJECT or NAME=PROJECT/SECRET):
# leyna init --app "$APP" \
#   --env "dev=${DEV_PROJECT}" \
#   --env "staging=${DEV_PROJECT}" \
#   --env "prod=${PROD_PROJECT}/my-existing-prod-secret"

# Single-project layout (when DEV_PROJECT == PROD_PROJECT):
# leyna init --app "$APP" --gcp-project "$DEV_PROJECT"
```

This creates `leyna.yaml` (commit it — it contains identifiers only, never secret values):

```yaml
schema: 1
project: simple-post
provider: gcp
environments:
  dev:
    projectId: acme-secrets-dev
    secret: simple-post-dev
  prod:
    projectId: acme-secrets
    secret: simple-post-prod
required: []
```

*(When all environments share one GCP project, `leyna init` hoists `projectId` under `settings:`
instead of repeating it per environment.)*

`leyna init` then:

1. Displays the exact `provider:projects/<project>/secrets/<secret>` mapping for each environment
   and asks you to **trust** it. Your approval is saved in your local operator config outside the
   repository. Any later change to a project or secret ID in `leyna.yaml` requires trusting again.
2. Checks development reachability (`empty: publish a first revision…`) and skips production
   (touching prod always requires explicit confirmation).

Optional: list required variable names under `required:` in `leyna.yaml` (for example,
`DATABASE_URL` and `STRIPE_SECRET_KEY`). `leyna run`, `check`, the daemon and `exec-file` will
refuse a bundle if any required variable is missing or empty.

### 2.4 Verify and publish the first revision

Check the full path (config, trust, ADC identity, `secrets.get` reachability):

```sh
leyna doctor
```

Before anything is published, every check reports `OK` except `published alias`, which reports
`WARN` (`no 'current' alias: nothing is published`). That is expected — readers fail closed until a
revision is published.

Publish the first development revision from a local `.env` or JSON file, then re-run `doctor`:

```sh
leyna import --env dev --file .env
leyna doctor
```

Every check should now report `OK`, including `published alias` (`current → version 1`) and
`payload access (versions.access)`.

To verify production (requires an interactive terminal, typed `project/env` confirmation, and an
active prod grant):

```sh
leyna doctor --env prod
```

`doctor` distinguishes whether `provider metadata (secrets.get)` or
`payload access (versions.access)` failed without printing raw provider errors or secret values.

---

## Identities

| Where | Identity | Leyna configuration |
| --- | --- | --- |
| Developer laptop | Your user via `gcloud auth application-default login` | `credentials: adc` (default) |
| Codex Cloud | OIDC workload identity federation via `gcloud` | `credentials: gcloud` — see [codex-cloud.md](codex-cloud.md) |
| Production host on Google Cloud | The VM's attached service account (metadata server) | Daemon `providers.gcp.credentials: adc` |
| Production host elsewhere (e.g. Coolify VPS) | Workload identity federation if available; otherwise a reader-only service account key | Daemon `providers.gcp.credentials: adc` |

### Service account key on a non-GCP VPS

Use a service account that holds `leynaReader` on the host's production secrets only:

```sh
# On your workstation:
gcloud iam service-accounts keys create leyna-host.json \
  --iam-account="leyna-host@${PROD_PROJECT}.iam.gserviceaccount.com"
```

Copy `leyna-host.json` securely to the VPS, delete the local copy, and wire it into the systemd
unit:

```sh
# On the VPS (as root):
install -o root -g root -m 0600 leyna-host.json /etc/leyna/gcp-reader.json
rm -f leyna-host.json
systemctl edit leyna-daemon
```

Add the drop-in override and restart:

```ini
[Service]
Environment=GOOGLE_APPLICATION_CREDENTIALS=/etc/leyna/gcp-reader.json
```

```sh
systemctl restart leyna-daemon
```

Rotate keys regularly (`gcloud iam service-accounts keys create` / `delete`), and consider the
`iam.disableServiceAccountKeyCreation` organization policy everywhere keys are not needed.

`leyna run` strips `GOOGLE_APPLICATION_CREDENTIALS`, `CLOUDSDK_*` and similar variables from the
child process environment so the application never inherits the operator's or host's cloud
identity.

### ADC quota project (if required)

If your organization requires an explicit billing/quota project header (`x-goog-user-project`) on
user ADC calls, set `quotaProject` on your profile in the local operator config
(`~/Library/Application Support/leyna/config.yaml` on macOS, `~/.config/leyna/config.yaml` on
Linux):

```yaml
profiles:
  default:
    credentials: adc
    quotaProject: acme-secrets-dev
```

---

## Temporary production access

Nobody should hold `leynaWriter` on a production secret permanently. Grant write access only for
the duration of a change:

- **Recommended:** configure a
  [Privileged Access Manager (PAM)](https://cloud.google.com/iam/docs/pam-overview) entitlement for
  `projects/${PROD_PROJECT}/roles/leynaWriter` with a short duration (for example, 15 minutes).
- **Lightweight alternative:** add an IAM binding with an expiring time condition:

  ```sh
  # 15 minutes from now in UTC:
  EXPIRES=$(date -u -v+15M '+%Y-%m-%dT%H:%M:%SZ')           # macOS
  # EXPIRES=$(date -u -d '+15 minutes' '+%Y-%m-%dT%H:%M:%SZ') # Linux

  gcloud secrets add-iam-policy-binding "${APP}-prod" --project "$PROD_PROJECT" \
    --member="user:release-owner@example.com" \
    --role="projects/${PROD_PROJECT}/roles/leynaWriter" \
    --condition="expression=request.time < timestamp(\"${EXPIRES}\"),title=leyna-release-window"
  ```

Cloud IAM is the enforcement boundary; expiry is enforced by Google. Leyna's own production gate
(interactive terminal plus typed `project/env` confirmation) prevents human mistakes and does not
replace IAM.

## Adopting an existing secret

If a secret already has versions (for example, values created before Leyna or pasted in the Google
Cloud Console), Leyna ignores them until `current` points to a validated version. Adopt a specific
enabled version explicitly:

```sh
leyna adopt --env prod --version 3     # validates the JSON payload, then moves current → 3
```

Any version added directly in the Google Cloud Console stays unpublished until adopted or replaced
by a Leyna publication.

## Customer-managed encryption keys (optional)

Secret Manager encrypts with Google-managed keys by default. To use a Cloud KMS key instead:

1. Ensure the Secret Manager service agent exists and can encrypt/decrypt with the key:

   ```sh
   PROD_NUMBER=$(gcloud projects describe "$PROD_PROJECT" --format='value(projectNumber)')
   gcloud beta services identity create \
     --service=secretmanager.googleapis.com --project "$PROD_PROJECT"

   gcloud kms keys add-iam-policy-binding bundles \
     --project "$PROD_PROJECT" --location=europe-west1 --keyring=leyna \
     --member="serviceAccount:service-${PROD_NUMBER}@gcp-sa-secretmanager.iam.gserviceaccount.com" \
     --role=roles/cloudkms.cryptoKeyEncrypterDecrypter
   ```

2. Create the secret with a `user-managed` replication policy naming the key:

   ```sh
   gcloud secrets create "${APP}-prod" --project "$PROD_PROJECT" \
     --replication-policy=user-managed --locations=europe-west1 \
     --kms-key-name="projects/${PROD_PROJECT}/locations/europe-west1/keyRings/leyna/cryptoKeys/bundles" \
     --labels="app=${APP},env=prod,managed-by=leyna"
   ```

If the key is disabled or the IAM binding is removed, reads fail with `permission_denied` or
`unavailable`. The production daemon keeps the last healthy file and leaves the running
application alone. Test key disablement and recovery before relying on CMEK.

## Versions, orphans and cleanup

- Every publication adds a new secret version. Leyna does not destroy versions in v1; older ones
  remain available for `leyna history`, `leyna restore` and audit.
- A failed or ambiguous write can leave an **unpublished candidate** version. Leyna never serves
  it (only `current` is read) and reconciles ambiguous writes by comparing content before retrying.
  `leyna history` shows such versions without the `current` marker.
- To limit storage cost and exposure, disable and later destroy old versions you no longer need.
  **Never disable or destroy the version `current` points to:**

  ```sh
  gcloud secrets describe "${APP}-prod" --project "$PROD_PROJECT" --format='value(versionAliases)'
  gcloud secrets versions list "${APP}-prod" --project "$PROD_PROJECT" --sort-by=~createTime

  gcloud secrets versions disable 12 --secret "${APP}-prod" --project "$PROD_PROJECT"
  # After a waiting period, and only if you no longer need it for restore:
  gcloud secrets versions destroy 12 --secret "${APP}-prod" --project "$PROD_PROJECT"
  ```

Keep at least the last few published versions so `leyna restore` stays fast. Rely on encrypted
backups ([backup.md](backup.md)) for long-term recovery.

## Pricing

Secret Manager bills per active secret version per replication location per month, and per access
operation. See the [current pricing page](https://cloud.google.com/secret-manager/pricing). With
Leyna:

- The daemon polls `secrets.get` (metadata), not `versions.access`. Payloads are fetched only when
  `current` changes, at startup, or if the runtime file is missing.
- A 60-second poll interval is roughly 44,000 metadata calls per binding per month.
- Each publication adds one active version, so storage cost grows with the number of enabled
  versions. Disabling and destroying old versions (above) keeps cost flat.

## Disposable live test

`scripts/live-gcp-test.sh` exercises the GCP adapter and CLI against a **disposable** Google Cloud
project, creating and deleting its own secrets. Never point it at a project that holds real
secrets.
