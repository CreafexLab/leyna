#!/usr/bin/env bash
# Live verification against real Google Secret Manager in a DISPOSABLE project.
# Never point this at a project that holds real secrets. It creates secrets
# named leyna-live-* labelled leyna-live-test=true and deletes them on exit.
#
# Requirements: gcloud (authenticated), Application Default Credentials for the
# same principal, Secret Manager API enabled in the project, and on that
# principal: roles/secretmanager.admin on the project (for creating and
# deleting the disposable secrets).
#
#   LEYNA_LIVE_GCP_PROJECT=leyna-scratch-1234 ./scripts/live-gcp-test.sh
#
# Optional:
#   LEYNA_LIVE_DENIED_SA=no-roles@leyna-scratch-1234.iam.gserviceaccount.com
#     a service account with no Secret Manager roles that you may impersonate
#     (roles/iam.serviceAccountTokenCreator on it); used to check real IAM
#     denial through the gcloud transport.
#
# Results go to stdout; copy the summary into docs/test-report.md under
# "Live-verified" with the date, project type (disposable) and gcloud version.
set -euo pipefail
: "${LEYNA_LIVE_GCP_PROJECT:?set LEYNA_LIVE_GCP_PROJECT to a disposable project}"
P="$LEYNA_LIVE_GCP_PROJECT"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/leyna-live.XXXXXX")"
SUFFIX="$(date -u +%Y%m%dt%H%M%S)-$RANDOM"
DEV="leyna-live-cli-dev-$SUFFIX" PROD="leyna-live-cli-prod-$SUFFIX"
CANARY="LEYNA_CANARY_live_$SUFFIX"
PASS=0 FAIL=0
pass() { PASS=$((PASS+1)); echo "PASS  $*"; }
fail() { FAIL=$((FAIL+1)); echo "FAIL  $*"; }
check(){ local d="$1"; shift; if "$@"; then pass "$d"; else fail "$d"; fi; }

printf 'This creates and deletes test secrets in project %s.\nType the project ID to continue: ' "$P"
read -r confirm
[ "$confirm" = "$P" ] || { echo "aborted"; exit 1; }

cleanup() {
  for s in "$DEV" "$PROD"; do gcloud secrets delete "$s" --project "$P" --quiet >/dev/null 2>&1 || true; done
  rm -rf "$WORK"
}
trap cleanup EXIT

echo "== provider contract suite (real API)"
( cd "$ROOT" && go test -tags live -count=1 -run TestLive -v ./internal/provider/gcp/ ) && pass "contract suite against Secret Manager" || fail "contract suite against Secret Manager"

echo "== CLI flow"
( cd "$ROOT" && go build -o "$WORK/leyna" ./cmd/leyna )
L="$WORK/leyna"
for s in "$DEV" "$PROD"; do
  gcloud secrets create "$s" --project "$P" --replication-policy automatic --labels leyna-live-test=true --quiet >/dev/null
done
export LEYNA_CONFIG_HOME="$WORK/cfg"; mkdir -p "$LEYNA_CONFIG_HOME" "$WORK/app/.git"; chmod 700 "$LEYNA_CONFIG_HOME"
cat > "$LEYNA_CONFIG_HOME/config.yaml" <<EOF
schema: 1
projects:
  live:
    provider: gcp
    projectId: $P
    environments:
      dev:  {secret: $DEV}
      prod: {secret: $PROD, production: true}
profiles:
  gcloud: {credentials: gcloud}
EOF
chmod 600 "$LEYNA_CONFIG_HOME/config.yaml"
cd "$WORK/app"
cat > leyna.yaml <<EOF
schema: 1
project: live
provider: gcp
settings: {projectId: $P}
environments:
  dev:  {secret: $DEV}
  prod: {secret: $PROD}
required: [DATABASE_URL]
EOF
printf 'DATABASE_URL="postgres://u:%s@db/app"\nMULTI="a\\nb"\n' "$CANARY" > .env
out() { "$L" "$@" 2>&1; }
check "doctor (ADC) before publication reports not published" bash -c "! '$L' doctor >/dev/null 2>&1"
check "import publishes" "$L" import --file .env --yes
check "check" "$L" check
check "run delivers exact values" bash -c "[ \"\$('$L' run -- /usr/bin/printenv DATABASE_URL)\" = 'postgres://u:$CANARY@db/app' ]"
check "no value in list/history/doctor output" bash -c "! { '$L' list; '$L' history; '$L' doctor; } 2>&1 | grep -q '$CANARY'"
V="$(gcloud secrets describe "$DEV" --project "$P" --format='value(versionAliases.current)')"
check "alias current points at a numeric version ($V)" bash -c "[[ '$V' =~ ^[0-9]+$ ]]"
check "an out-of-band publication via gcloud (add + alias move) is what Leyna serves" bash -c "
  printf '{\"DATABASE_URL\":\"other\"}' | gcloud secrets versions add '$DEV' --project '$P' --data-file=- --quiet >/dev/null &&
  N=\$(gcloud secrets versions list '$DEV' --project '$P' --sort-by=~createTime --limit=1 --format='value(name)') &&
  gcloud secrets update '$DEV' --project '$P' --update-version-aliases=current=\$N --quiet >/dev/null &&
  [ \"\$('$L' run -- /usr/bin/printenv DATABASE_URL)\" = other ]"
check "prod is refused unattended" bash -c "! '$L' run --env prod --non-interactive -- true 2>/dev/null"
check "daemon --once delivers to a file-only binding" bash -c "
  mkdir -p '$WORK/run' && chmod 755 '$WORK/run' && cat > '$WORK/daemon.yaml' <<EOF
schema: 1
stateDir: $WORK/state
socket: $WORK/run/d.sock
runtimeRoot: $WORK/run
bindings:
  - id: live
    provider: gcp
    settings: {projectId: $P}
    secret: $DEV
    directory: $WORK/run/live
    readerGid: \$(id -g)
    restart: {type: file-only}
EOF
  chmod 600 '$WORK/daemon.yaml' && '$L' daemon --config '$WORK/daemon.yaml' --once --allow-non-root-config --allow-disk-runtime >/dev/null 2>&1 &&
  grep -q other '$WORK/run/live/bundle.json'"
python3 - "$LEYNA_CONFIG_HOME/config.yaml" <<'PY'
import sys; p=sys.argv[1]; t=open(p).read()
if "profile: gcloud" not in t: t=t.replace("  live:\n","  live:\n    profile: gcloud\n",1)
open(p,"w").write(t)
PY
check "gcloud transport reads the published bundle" bash -c "[ \"\$('$L' run -- /usr/bin/printenv DATABASE_URL)\" = other ]"
if [ -n "${LEYNA_LIVE_DENIED_SA:-}" ]; then
  check "real IAM denial is categorized (exit 4, permission_denied)" bash -c \
    "CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT='$LEYNA_LIVE_DENIED_SA' '$L' list 2>&1 | grep -q permission_denied"
else
  echo "SKIP  real IAM denial (set LEYNA_LIVE_DENIED_SA)"
fi

printf '\nLive result: %d passed, %d failed (project %s, %s)\n' "$PASS" "$FAIL" "$P" "$(gcloud version 2>/dev/null | head -1)"
[ "$FAIL" -eq 0 ]
