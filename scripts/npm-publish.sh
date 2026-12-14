#!/usr/bin/env bash
# Publish staged npm packages from dist/npm/ (platform packages first, then leyna).
#
# Usage:
#   ./scripts/npm-publish.sh --dry-run
#   ./scripts/npm-publish.sh [--tag latest] [--provenance]
set -euo pipefail
cd "$(dirname "$0")/.."

OUT="dist/npm"
if [[ ! -f "${OUT}/leyna/package.json" ]]; then
  echo "error: ${OUT}/leyna/package.json not found; run VERSION=vX.Y.Z ./scripts/npm-stage.sh first" >&2
  exit 1
fi

EXTRA_ARGS=("--access" "public")
DRY_RUN=0
if [[ "${GITHUB_ACTIONS:-}" == "true" ]]; then
  EXTRA_ARGS+=("--provenance")
fi
while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run)
      DRY_RUN=1
      EXTRA_ARGS+=("--dry-run")
      shift
      ;;
    --provenance)
      EXTRA_ARGS+=("--provenance")
      shift
      ;;
    --tag)
      EXTRA_ARGS+=("--tag" "$2")
      shift 2
      ;;
    *)
      echo "usage: $0 [--dry-run] [--tag TAG] [--provenance]" >&2
      exit 2
      ;;
  esac
done

PKGS=(
  "leyna-darwin-arm64"
  "leyna-darwin-x64"
  "leyna-linux-arm64"
  "leyna-linux-x64"
  "leyna-win32-arm64"
  "leyna-win32-x64"
  "leyna"
)

for pkg in "${PKGS[@]}"; do
  dir="${OUT}/${pkg}"
  name="$(node -p "require('./${dir}/package.json').name")"
  ver="$(node -p "require('./${dir}/package.json').version")"
  if [[ "$DRY_RUN" -eq 0 ]] && npm view "${name}@${ver}" version >/dev/null 2>&1; then
    echo "skip ${name}@${ver} (already published)"
    continue
  fi
  echo "publishing ${name}@${ver}..."
  ( cd "$dir" && npm publish "${EXTRA_ARGS[@]}" )
done
