#!/usr/bin/env bash
# Reproducible release build: static (CGO_ENABLED=0), trimmed paths, empty
# build ID, for macOS and Linux on arm64 and amd64.
# Output: dist/leyna_<version>_<os>_<arch> plus dist/SHA256SUMS covering
# exactly the files built by this run.
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
mkdir -p dist
built=()
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
  os="${target%/*}" arch="${target#*/}"
  name="leyna_${VERSION}_${os}_${arch}"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=false \
    -ldflags "-s -w -buildid= -X github.com/creafexlab/leyna/internal/cli.Version=${VERSION}" \
    -o "dist/$name" ./cmd/leyna
  built+=("$name")
  echo "built dist/$name"
done
( cd dist && shasum -a 256 "${built[@]}" > SHA256SUMS )
cat dist/SHA256SUMS
