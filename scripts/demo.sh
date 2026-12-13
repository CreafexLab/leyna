#!/usr/bin/env bash
# Reproducible Leyna demo with fake secrets and the file-backed fake provider.
# No cloud account, no network, nothing outside a temporary directory.
#   ./scripts/demo.sh            run the demo and clean up
#   KEEP=1 ./scripts/demo.sh     keep the temporary directory for exploration
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/leyna-demo.XXXXXX")"
[ -n "${KEEP:-}" ] || trap 'rm -rf "$WORK"' EXIT

step() { printf '\n\033[1m$ %s\033[0m\n' "$*"; }
run()  { step "leyna $*"; "$L" "$@"; }

( cd "$ROOT" && go build -trimpath -o "$WORK/bin/leyna" ./cmd/leyna )
L="$WORK/bin/leyna"
export LEYNA_CONFIG_HOME="$WORK/config"
mkdir -p "$WORK/app/.git" "$LEYNA_CONFIG_HOME"; chmod 700 "$LEYNA_CONFIG_HOME"
# Operator config (trusted, outside the checkout). The demo pre-trusts the
# mapping here; on a real machine `leyna init` or first use shows the mapping
# and asks before trusting it.
cat > "$LEYNA_CONFIG_HOME/config.yaml" <<EOF
schema: 1
fake: {storeDir: $WORK/store}
projects:
  demo:
    provider: fake
    projectId: demo-ns
    environments:
      dev:  {secret: demo-dev}
      prod: {secret: demo-prod, production: true}
EOF
chmod 600 "$LEYNA_CONFIG_HOME/config.yaml"
cd "$WORK/app"

# The fake provider stands in for Google Secret Manager. Provisioning is a
# separate, explicit step, as in the cloud (leyna init never creates secrets).
"$L" fake-provision --store "$WORK/store" --project demo-ns demo-dev demo-prod

cat > leyna.yaml <<'EOF'
schema: 1
project: demo
provider: fake
settings: {projectId: demo-ns}
environments:
  dev:  {secret: demo-dev}
  prod: {secret: demo-prod}
required: [DATABASE_URL, STRIPE_SECRET_KEY]
EOF
step "cat leyna.yaml"; cat leyna.yaml


cat > .env <<'EOF'
# Fake development values
DATABASE_URL="postgres://demo:fake-password@localhost/demo"
STRIPE_SECRET_KEY=sk_test_fake_0000
FEATURE_FLAGS='a,b,"c"'
EOF
run import --file .env --yes
run list
run check
step "leyna run -- /bin/sh -c ...   # values go only to the child process"
"$L" run -- /bin/sh -c 'echo "child sees DATABASE_URL with ${#DATABASE_URL} characters; exit status is preserved"; exit 3' || echo "(child exited $?)"
step "printf 'sk_test_fake_1111' | leyna set STRIPE_SECRET_KEY --stdin --yes"
printf 'sk_test_fake_1111' | "$L" set STRIPE_SECRET_KEY --stdin --yes
run history
FIRST="$("$L" history --json | python3 -c 'import sys,json; print(json.load(sys.stdin)["revisions"][-1]["version"])')"
run restore --version "$FIRST" --yes
run diff dev prod || true
step "leyna run --env prod --non-interactive -- true   # production fails closed without a person"
"$L" run --env prod --non-interactive -- true || echo "(exit $?: production needs an interactive terminal and typed confirmation)"
run doctor || true

if command -v age-keygen >/dev/null; then
  age-keygen -o "$WORK/identity.txt" 2>/dev/null; chmod 600 "$WORK/identity.txt"
  RECIP="$(age-keygen -y "$WORK/identity.txt")"
  printf 'backup:\n  recipients: [%s]\n' "$RECIP" >> "$LEYNA_CONFIG_HOME/config.yaml"
  run backup create --out "$WORK/demo-dev.age" --non-interactive || run backup create --out "$WORK/demo-dev.age"
  run backup inspect --in "$WORK/demo-dev.age" --identity "$WORK/identity.txt"
else
  echo "(age-keygen not installed: skipping the backup part)"
fi

step "Done. Interactive parts to try with KEEP=1: leyna ui, leyna edit --env prod, leyna backup restore"
echo "workspace: $WORK"
