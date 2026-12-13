# Codex Cloud: development secrets through OIDC

Goal: a Codex Cloud task can run `leyna run -- npm test` against the **development** bundle without
any long-lived Google credential stored in Codex. The task authenticates to Google Cloud through
Codex Cloud's OIDC identity and Google workload identity federation.

> **Status: unverified.** Nothing in this guide has been tested against a real Codex Cloud
> environment yet. The Leyna side (the `gcloud` transport and the `prod_locked` behavior) is
> covered by automated tests. The Codex side is written from Codex's documentation, which leaves
> some details to its UI. Those details are marked below. See [test-report.md](test-report.md).

## What Codex Cloud provides

From the Codex Cloud documentation:

- Environments have an **OIDC** setting under *Advanced*. When it is enabled, the environment can
  obtain identity tokens for workload identity federation. Codex lists Google Cloud Secret Manager
  among supported targets and names `gcloud` as a tested client.
- The issuer, audience and subject are shown in the Codex UI for that environment. They are not
  given as fixed values in the documentation. **Copy them from the UI.**
- How the token is delivered inside the container (file path or environment) is not documented as a
  stable interface. That is why Leyna uses `gcloud` here: the Codex-configured `gcloud` handles
  token exchange, and Leyna invokes it with an argument array (`credentials: gcloud`).
- Internet access for the agent phase is controlled per environment. The domains below must be
  allowed.

## 1. Google side: pool, provider, grant

```sh
PROJECT=simple-post-secrets
PROJECT_NUMBER=$(gcloud projects describe $PROJECT --format='value(projectNumber)')

gcloud iam workload-identity-pools create codex --project $PROJECT \
  --location=global --display-name="Codex Cloud"

# ISSUER and AUDIENCE: copy them from the Codex environment's OIDC panel.
gcloud iam workload-identity-pools providers create-oidc codex-env --project $PROJECT \
  --location=global --workload-identity-pool=codex \
  --issuer-uri="$ISSUER" \
  --allowed-audiences="$AUDIENCE" \
  --attribute-mapping="google.subject=assertion.sub" \
  --attribute-condition="assertion.sub == '$SUBJECT'"   # SUBJECT: also from the Codex UI
```

The attribute condition is essential. Without it, any token from that issuer is accepted, which may
include other Codex customers' environments.

Grant the federated principal **reader access on the dev secret only**. Use direct resource access
(no service account):

```sh
gcloud secrets add-iam-policy-binding simple-post-dev --project $PROJECT \
  --member="principal://iam.googleapis.com/projects/$PROJECT_NUMBER/locations/global/workloadIdentityPools/codex/subject/$SUBJECT" \
  --role=projects/$PROJECT/roles/leynaReader
```

To let Codex tasks publish development changes, grant `leynaWriter` on `simple-post-dev` instead.
**Never grant anything on production secrets to this principal.** See [gcp-iam.md](gcp-iam.md) for
the roles.

## 2. Codex side: environment

1. Enable OIDC in the environment's *Advanced* settings.
2. Configure `gcloud` to use the federated credential as Codex documents for Google Cloud. This
   usually means a credential configuration created with
   `gcloud iam workload-identity-pools create-cred-config` and pointed to the token source Codex
   provides. The exact token source is shown or documented by Codex. **Not verified here.**
3. Allow these domains for the agent phase:
   - `secretmanager.googleapis.com`
   - `sts.googleapis.com`
   - `iamcredentials.googleapis.com` (only needed with service account impersonation)
   - `oauth2.googleapis.com`
4. Install Leyna in the setup script. Download the Linux binary that matches the environment's
   architecture and check it against `SHA256SUMS`:

   ```sh
   curl -fsSLo /usr/local/bin/leyna https://github.com/creafexlab/leyna/releases/download/vX.Y.Z/leyna_vX.Y.Z_linux_amd64
   echo "<sha256>  /usr/local/bin/leyna" | sha256sum -c -
   chmod 0755 /usr/local/bin/leyna
   ```

5. Give Leyna an operator config inside the environment. It is the trusted side: create it in the
   setup script, not from the repository:

   ```sh
   mkdir -p ~/.config/leyna && chmod 700 ~/.config/leyna
   cat > ~/.config/leyna/config.yaml <<'EOF'
   schema: 1
   projects:
     simple-post:
       provider: gcp
       projectId: simple-post-secrets
       environments:
         dev:  {secret: simple-post-dev}
         prod: {secret: simple-post-prod, production: true}
       profile: codex
   profiles:
     codex:
       credentials: gcloud
   EOF
   chmod 600 ~/.config/leyna/config.yaml
   ```

   Listing `prod` with `production: true` is deliberate. If a commit tries to point `dev` at the
   production secret, Leyna still classifies that resource as production and refuses it.

## 3. Use

```sh
leyna doctor                      # identity source=gcloud; secrets.get and versions.access on dev
leyna run -- npm test             # values go to npm only
```

Production is refused, because a Codex task has no interactive terminal:

```
$ leyna run --env prod -- true
leyna: prod_locked: simple-post/prod is production; unattended run is refused
```

## What the agent can see

`leyna run` puts the development values into the child's environment. That is the point: the tests
need them. The agent controls the child, so it can read those values. Treat everything in the
development bundle as visible to Codex: use test-mode API keys and throwaway database credentials.
The MCP server (`leyna mcp`) is a better fit when the agent only needs to know which names exist; it
never returns values.

## Verification checklist (pending)

- [ ] Issuer, audience and subject copied from the UI; the provider's attribute condition accepts
      only this environment's subject.
- [ ] `leyna doctor` in a Codex task shows `identity source=gcloud` and passes `secrets.get` and
      `versions.access` on dev.
- [ ] `leyna run -- printenv SOME_DEV_NAME` prints the dev value.
- [ ] `leyna list --env prod` fails with `prod_locked`. With the prod mapping removed from the
      operator config, `permission_denied` from Google shows that the principal really lacks access.
- [ ] With the domains above removed from the allowlist, Leyna fails with `unavailable` and a clear
      message.
