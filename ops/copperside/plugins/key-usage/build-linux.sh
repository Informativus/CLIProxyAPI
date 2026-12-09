#!/usr/bin/env bash
set -euo pipefail
# Build only this module; never place a partial library in a watched plugin directory.
source_dir=$(cd "$(dirname "$0")" && pwd)
output_dir=${1:-$PWD/dist}
mkdir -p "$output_dir"
output_dir=$(cd "$output_dir" && pwd)
docker run --rm --platform linux/amd64 \
  -e CGO_ENABLED=1 -e GOMAXPROCS=2 \
  -v "$source_dir:/src:ro" -v "$output_dir:/out" -w /src \
  golang:1.26-bookworm go build -p 2 -trimpath -buildmode=c-shared \
  -o /out/key-usage.so .
