#!/usr/bin/env bash
# Stage the npm wrapper package and 4 platform binary packages into dist/npm/.
# Uses optionalDependencies (zero postinstall scripts, safe under --ignore-scripts).
#
# Usage:
#   VERSION=v0.1.0 ./scripts/npm-stage.sh
#   VERSION=0.1.0  ./scripts/npm-stage.sh
set -euo pipefail
cd "$(dirname "$0")/.."

RAW_VERSION="${VERSION:-0.1.0}"
NPM_VERSION="${RAW_VERSION#v}"
BIN_VERSION="${RAW_VERSION}"

if ! [[ "$NPM_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.-]+)?$ ]]; then
  echo "error: VERSION must be semver (e.g. 0.1.0 or v0.1.0), got: ${RAW_VERSION}" >&2
  exit 1
fi

# Build release binaries if not already present for BIN_VERSION.
need_build=0
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
  os="${target%/*}" arch="${target#*/}"
  if [[ ! -f "dist/leyna_${BIN_VERSION}_${os}_${arch}" ]]; then
    need_build=1
  fi
done
if [[ "$need_build" -eq 1 ]]; then
  VERSION="$BIN_VERSION" ./scripts/build.sh
fi

OUT="dist/npm"
rm -rf "$OUT"
mkdir -p "$OUT"

# Stage platform binary packages: Go arch amd64 maps to npm cpu x64.
stage_platform() {
  local go_os="$1" go_arch="$2" npm_cpu="$3"
  local pkg="leyna-${go_os}-${npm_cpu}"
  local dir="${OUT}/${pkg}"
  local bin="dist/leyna_${BIN_VERSION}_${go_os}_${go_arch}"

  mkdir -p "${dir}/bin"
  install -m 0755 "$bin" "${dir}/bin/leyna"
  cp LICENSE "${dir}/LICENSE"

  cat > "${dir}/README.md" <<EOF
# ${pkg}

Platform binary package (${go_os}/${npm_cpu}) for [@creafexlab/leyna](https://github.com/CreafexLab/leyna).
Install \`@creafexlab/leyna\` instead of installing this package directly.
EOF

  cat > "${dir}/package.json" <<EOF
{
  "name": "${pkg}",
  "version": "${NPM_VERSION}",
  "description": "Prebuilt ${go_os}/${npm_cpu} binary for leyna",
  "license": "Apache-2.0",
  "repository": {
    "type": "git",
    "url": "git+https://github.com/CreafexLab/leyna.git"
  },
  "homepage": "https://github.com/CreafexLab/leyna#readme",
  "bugs": {
    "url": "https://github.com/CreafexLab/leyna/issues"
  },
  "os": ["${go_os}"],
  "cpu": ["${npm_cpu}"],
  "files": ["bin/leyna", "LICENSE", "README.md"]
}
EOF
  echo "staged ${dir} (${pkg}@${NPM_VERSION})"
}

stage_platform darwin arm64 arm64
stage_platform darwin amd64 x64
stage_platform linux  arm64 arm64
stage_platform linux  amd64 x64

# Stage the main wrapper package.
MAIN="${OUT}/leyna"
mkdir -p "${MAIN}/bin"
install -m 0755 npm/leyna/bin/leyna.js "${MAIN}/bin/leyna.js"
cp README.md "${MAIN}/README.md"
cp LICENSE "${MAIN}/LICENSE"

node -e '
const fs = require("fs");
const [src, dst, ver] = process.argv.slice(1);
const pkg = JSON.parse(fs.readFileSync(src, "utf8"));
pkg.version = ver;
for (const k of Object.keys(pkg.optionalDependencies || {})) {
  pkg.optionalDependencies[k] = ver;
}
fs.writeFileSync(dst, JSON.stringify(pkg, null, 2) + "\n");
' npm/leyna/package.json "${MAIN}/package.json" "${NPM_VERSION}"
echo "staged ${MAIN} (@creafexlab/leyna@${NPM_VERSION})"

# Smoke-test the Node wrapper against the host platform binary in a temp dir.
HOST_OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
HOST_ARCH="$(uname -m)"
case "$HOST_ARCH" in
  x86_64) HOST_CPU="x64" ;;
  aarch64|arm64) HOST_CPU="arm64" ;;
  *) HOST_CPU="" ;;
esac

if [[ -n "$HOST_CPU" && -d "${OUT}/leyna-${HOST_OS}-${HOST_CPU}" ]]; then
  SMOKE="$(mktemp -d)"
  trap 'rm -rf "$SMOKE"' EXIT
  cp -R "${MAIN}" "${SMOKE}/leyna"
  mkdir -p "${SMOKE}/leyna/node_modules"
  ln -s "$(pwd)/${OUT}/leyna-${HOST_OS}-${HOST_CPU}" "${SMOKE}/leyna/node_modules/leyna-${HOST_OS}-${HOST_CPU}"
  GOT="$(node "${SMOKE}/leyna/bin/leyna.js" --version)"
  echo "smoke test (${HOST_OS}/${HOST_CPU}): ${GOT}"
  if [[ "$GOT" != *"${BIN_VERSION}"* ]]; then
    echo "error: expected version output to contain ${BIN_VERSION}, got: ${GOT}" >&2
    exit 1
  fi
fi
