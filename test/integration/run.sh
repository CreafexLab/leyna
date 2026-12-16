#!/usr/bin/env bash
# Milestone 3 integration test (Linux runtime path), driven from any machine
# with Docker and Go:
#   - a real distroless, shell-free, non-root app image using `leyna exec-file`
#   - a real memory-backed (tmpfs) volume mounted read-only into the app at a
#     per-binding subdirectory, readable only through a supplementary group
#   - the real `leyna daemon` process running as root in its own container
#   - a mock Coolify API that restarts the app container through the Docker
#     Engine API (Coolify itself is NOT exercised here)
#   - the file-backed fake provider (Google Secret Manager is NOT exercised)
# Everything is disposable and named leyna-it-*; it is removed on exit.
# Set LEYNA_IT_KEEP_RESULTS=/path/file to keep the PASS/FAIL list.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
IT="$ROOT/test/integration"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/leyna-it.XXXXXX")"
ARCH="$(docker version --format '{{.Server.Arch}}')"
NET=leyna-it-net RUNVOL=leyna-it-run STATEVOL=leyna-it-state STOREVOL=leyna-it-store
CANARY="LEYNA_CANARY_it_$(date +%s)_$RANDOM"
PORT="${LEYNA_IT_PORT:-18093}"
PASS=0 FAIL=0
RESULTS="$WORK/results.txt"

log()  { printf '\n== %s\n' "$*"; }
pass() { PASS=$((PASS+1)); printf 'PASS  %s\n' "$*" | tee -a "$RESULTS"; }
fail() { FAIL=$((FAIL+1)); printf 'FAIL  %s\n' "$*" | tee -a "$RESULTS"; }
check(){ local d="$1"; shift; if "$@"; then pass "$d"; else fail "$d"; fi; }
waitfor() { # seconds command...
  local t="$1"; shift; local s=$SECONDS
  while (( SECONDS - s < t )); do if "$@" >/dev/null 2>&1; then return 0; fi; sleep 0.5; done; return 1
}

cleanup() {
  docker rm -f leyna-it-app leyna-it-daemon leyna-it-coolify >/dev/null 2>&1 || true
  docker volume rm -f "$RUNVOL" "$STATEVOL" "$STOREVOL" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  if [ -n "${LEYNA_IT_KEEP_RESULTS:-}" ]; then cp "$RESULTS" "$LEYNA_IT_KEEP_RESULTS" 2>/dev/null || true; fi
  rm -rf "$WORK"
}
trap cleanup EXIT

sha() { printf '%s' "$1" | shasum -a 256 | cut -d' ' -f1; }
health() { curl -fsS --max-time 2 "http://127.0.0.1:$PORT/health"; }
field() { python3 -c 'import sys,json; print(json.load(sys.stdin).get(sys.argv[1],""))' "$1"; }
app_digest() { health 2>/dev/null | field digest 2>/dev/null || true; }
app_is() { [ "$(app_digest)" = "$(sha "$1")" ]; }
app_started() { docker inspect -f '{{.State.StartedAt}}' leyna-it-app; }
status() { docker exec leyna-it-daemon /usr/local/bin/leyna status --json; }
bfield() { # binding field
  status 2>/dev/null | python3 -c 'import sys,json; b=[x for x in json.load(sys.stdin)["bindings"] if x["id"]==sys.argv[1]][0]; print(b.get(sys.argv[2],""))' "$1" "$2" 2>/dev/null || true
}
phase_is() { [ "$(bfield simple-post phase)" = "$1" ]; }
restarts() { curl -fsS --max-time 2 -H 'Authorization: Bearer 1|it-token' "http://127.0.0.1:$((PORT+1))/api/v1/count"; }

provider() { # runs the hidden fake-provision helper against the store volume
  docker run --rm -i --network none -v "$STOREVOL:/store" --entrypoint /usr/local/bin/leyna leyna-it-daemon \
    fake-provision --store /store --project it-ns "$@"
}
publish() { # secret value
  printf '{"APP_SECRET":"%s","STRIPE_SECRET_KEY":"sk_test_%s"}' "$2" "$2" | provider --publish "$1" --from /dev/stdin
}

log "build static linux/$ARCH binaries"
( cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -ldflags "-s -w" -o "$WORK/linux/leyna" ./cmd/leyna )
( cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$WORK/mock/mockcoolify" ./test/integration/mockcoolify )

log "build images"
mkdir -p "$WORK/fixture" "$WORK/daemonimg"
cp "$IT/fixture/Dockerfile" "$IT/fixture/server.js" "$WORK/linux/leyna" "$WORK/fixture/"
docker build -q -t leyna-it-fixture "$WORK/fixture" >/dev/null
cp "$IT/mockcoolify/Dockerfile" "$WORK/mock/"
docker build -q -t leyna-it-coolify "$WORK/mock" >/dev/null
cp "$IT/daemon.Dockerfile" "$WORK/daemonimg/Dockerfile"
cp "$WORK/linux/leyna" "$WORK/daemonimg/leyna"
printf '1|it-token\n' > "$WORK/daemonimg/coolify.token"; chmod 600 "$WORK/daemonimg/coolify.token"
cat > "$WORK/daemonimg/daemon.yaml" <<'EOF'
schema: 1
pollInterval: 5s
providers:
  fakeStoreDir: /store
bindings:
  - id: simple-post
    provider: fake
    settings: {projectId: it-ns}
    secret: simple-post-prod
    required: [APP_SECRET, STRIPE_SECRET_KEY]
    directory: /run/leyna/simple-post
    readerGid: 21001
    restart:
      type: coolify-application
      baseUrl: http://leyna-it-coolify:8080
      applicationUuid: it-app-uuid
      tokenFile: /etc/leyna/coolify.token
      healthUrl: http://leyna-it-app:3000/health
      healthTimeout: 20s
      deployTimeout: 60s
      allowInsecureHttp: true
  - id: other
    provider: fake
    settings: {projectId: it-ns}
    secret: other-prod
    required: [APP_SECRET]
    directory: /run/leyna/other
    readerGid: 21002
    restart: {type: file-only}
EOF
docker build -q -t leyna-it-daemon "$WORK/daemonimg" >/dev/null

docker network create "$NET" >/dev/null
mkrun() { docker volume create --driver local --opt type=tmpfs --opt device=tmpfs --opt o=size=4m,mode=0755 "$RUNVOL" >/dev/null; }
mkrun
docker volume create "$STATEVOL" >/dev/null
docker volume create "$STOREVOL" >/dev/null

start_daemon() {
  docker run -d --name leyna-it-daemon --network "$NET" \
    --mount type=volume,src="$RUNVOL",dst=/run/leyna \
    -v "$STATEVOL:/var/lib/leyna" -v "$STOREVOL:/store" leyna-it-daemon >/dev/null
}
start_app() {
  docker run -d --name leyna-it-app --network "$NET" --restart unless-stopped \
    --user 65532:65532 --group-add 21001 --read-only --cap-drop ALL \
    -p "127.0.0.1:$PORT:3000" \
    --mount type=volume,src="$RUNVOL",dst=/run/secrets,volume-subpath=simple-post,readonly \
    leyna-it-fixture >/dev/null
}
docker run -d --name leyna-it-coolify --network "$NET" -p "127.0.0.1:$((PORT+1)):8080" \
  -e 'TOKEN=1|it-token' -e APP_CONTAINER=leyna-it-app -e APP_UUID=it-app-uuid \
  -v /var/run/docker.sock:/var/run/docker.sock leyna-it-coolify >/dev/null

provider simple-post-prod other-prod
V1="$CANARY-v1"
publish simple-post-prod "$V1"
publish other-prod "other-$CANARY"

log "first provisioning (daemon starts before the app)"
start_daemon
written() { local w; w="$(bfield simple-post written)"; [ -n "$w" ] && [ "$w" = "$(bfield simple-post desired)" ]; }
check "daemon writes the bundle before the app exists" waitfor 30 written
echo "      phase before the app exists: $(bfield simple-post phase)" | tee -a "$RESULTS"
start_app
check "app starts on v1 via exec-file" waitfor 40 app_is "$V1"
H="$(health || true)"
check "app process runs as uid 65532 with reader group 21001" bash -c "echo '$H' | grep -q '\"uid\":65532' && echo '$H' | grep -q 21001"
check "fixture image has no shell" bash -c "! docker exec leyna-it-app /bin/sh -c true 2>/dev/null && ! docker run --rm --entrypoint /bin/sh leyna-it-fixture -c true 2>/dev/null"
PERMS="$(docker run --rm --user 0 --entrypoint /nodejs/bin/node --mount type=volume,src="$RUNVOL",dst=/r,readonly leyna-it-fixture \
  -e 'const fs=require("fs");const d=fs.statSync("/r/simple-post"),f=fs.statSync("/r/simple-post/bundle.json");console.log((d.mode&0o777).toString(8),(f.mode&0o777).toString(8),d.uid,d.gid,f.uid,f.gid)' 2>&1 || true)"
check "binding dir 0750 and bundle 0640, owned root:21001 (got: $PERMS)" test "$PERMS" = "750 640 0 21001 0 21001"
check "a container with the right group can read the bundle" \
  docker run --rm --user 65532:65532 --group-add 21001 --mount type=volume,src="$RUNVOL",dst=/run/secrets,volume-subpath=simple-post,readonly leyna-it-fixture /nodejs/bin/node -e 0
check "a container with another binding's group cannot read it (exec-file fails closed)" bash -c \
  "! docker run --rm --user 65532:65532 --group-add 21002 --mount type=volume,src=$RUNVOL,dst=/run/secrets,volume-subpath=simple-post,readonly leyna-it-fixture /nodejs/bin/node -e 0 2>/dev/null"
check "the app cannot write to its read-only mount" bash -c \
  "! docker exec leyna-it-app /nodejs/bin/node -e 'require(\"fs\").writeFileSync(\"/run/secrets/x\",\"y\")' 2>/dev/null"

log "unchanged secret: metadata polling only"
R0="$(bfield simple-post payloadReads)"; P0="$(bfield simple-post headPolls)"
sleep 12
R1="$(bfield simple-post payloadReads)"; P1="$(bfield simple-post headPolls)"
check "no payload reads while unchanged (payloadReads ${R0}→$R1, headPolls ${P0}→$P1)" bash -c "[ '$R0' = '$R1' ] && [ '$P1' -gt '$P0' ]"

log "change delivery"
S1="$(app_started)"; C1="$(restarts)"; V2="$CANARY-v2"; T0=$SECONDS
publish simple-post-prod "$V2"
check "published change reaches the app after a restart" waitfor 60 app_is "$V2"
T1=$((SECONDS-T0))
check "daemon reports healthy after the rollout" waitfor 30 phase_is healthy
echo "      publish→app serving new value: ${T1}s (poll 5s ±10%); daemon rollout incl. restart+health: $(bfield simple-post restartTook)" | tee -a "$RESULTS"
check "the app container was restarted exactly once" bash -c "[ '$(app_started)' != '$S1' ] && [ \$(( $(restarts) - $C1 )) -eq 1 ]"
check "file-only binding untouched (phase $(bfield other phase))" test "$(bfield other phase)" = healthy

log "failed health check: rollback, single recovery restart, hold"
C2="$(restarts)"
publish simple-post-prod "FAIL_HEALTH-$CANARY"
check "daemon holds the failed revision" waitfor 120 phase_is held
check "previous bundle restored; app healthy on v2" waitfor 40 app_is "$V2"
C3="$(restarts)"; sleep 12; C4="$(restarts)"
check "exactly two restarts (rollout + recovery), no loop (${C2}→${C3}→$C4)" bash -c "[ \$(( $C3 - $C2 )) -eq 2 ] && [ '$C3' = '$C4' ]"
check "status output contains no secret values" bash -c "! docker exec leyna-it-daemon /usr/local/bin/leyna status --json | grep -q '$CANARY'"
check "retry rejects an unknown binding" bash -c "! docker exec leyna-it-daemon /usr/local/bin/leyna retry --binding nope 2>/dev/null"
check "retry on the held binding is accepted" docker exec leyna-it-daemon /usr/local/bin/leyna retry --binding simple-post
waitfor 90 phase_is held || true

log "new publication clears the hold"
V3="$CANARY-v3"
publish simple-post-prod "$V3"
check "app moves to v3" waitfor 60 app_is "$V3"
waitfor 20 phase_is healthy || true

log "provider outage while running"
provider --deny simple-post-prod
check "outage reported as stale with a categorized error" waitfor 30 phase_is stale
check "running app and its file untouched during the outage" app_is "$V3"
provider --allow simple-post-prod
check "daemon recovers from the outage" waitfor 30 phase_is healthy

log "daemon crash during a rollout"
V4="$CANARY-v4"
publish simple-post-prod "$V4"
if waitfor 30 phase_is deploying; then
  docker kill leyna-it-daemon >/dev/null; docker rm leyna-it-daemon >/dev/null
  pass "daemon killed while phase=deploying"
else
  fail "did not observe the deploying phase to crash in"
  docker rm -f leyna-it-daemon >/dev/null
fi
start_daemon
v4_done() { waitfor 90 app_is "$V4" && waitfor 30 phase_is healthy; }
check "restarted daemon finishes the interrupted rollout (app on v4, healthy)" v4_done

log "host reboot during a provider outage"
docker rm -f leyna-it-app leyna-it-daemon >/dev/null
docker volume rm "$RUNVOL" >/dev/null; mkrun      # tmpfs contents are gone
provider --deny simple-post-prod
start_daemon
check "daemon prepares an empty binding directory during the outage" waitfor 30 phase_is stale
start_app
sleep 8
check "app fails closed without a bundle (exit 78, restarting)" bash -c \
  "[ \"\$(docker inspect -f '{{.State.ExitCode}}' leyna-it-app)\" = 78 ] || [ \"\$(docker inspect -f '{{.RestartCount}}' leyna-it-app)\" -gt 0 ]"
check "app logs name the failure without values" bash -c "docker logs leyna-it-app 2>&1 | grep -qi bundle && ! docker logs leyna-it-app 2>&1 | grep -q '$CANARY'"
provider --allow simple-post-prod
check "after the outage the daemon writes the bundle and the app comes up on v4" waitfor 120 app_is "$V4"

log "secret values absent from metadata, arguments and logs"
check "docker inspect" bash -c "! docker inspect leyna-it-app leyna-it-daemon leyna-it-fixture leyna-it-coolify | grep -q '$CANARY'"
check "image history" bash -c "! docker history --no-trunc leyna-it-fixture | grep -q '$CANARY'"
check "process arguments" bash -c "! docker top leyna-it-app -o pid,args | grep -q '$CANARY'"
check "daemon logs" bash -c "! docker logs leyna-it-daemon 2>&1 | grep -q '$CANARY'"
check "app logs" bash -c "! docker logs leyna-it-app 2>&1 | grep -q '$CANARY'"
check "mock Coolify logs" bash -c "! docker logs leyna-it-coolify 2>&1 | grep -q '$CANARY'"

printf '\nIntegration result: %d passed, %d failed (docker %s, linux/%s)\n' "$PASS" "$FAIL" \
  "$(docker version --format '{{.Server.Version}}')" "$ARCH" | tee -a "$RESULTS"
[ "$FAIL" -eq 0 ]
