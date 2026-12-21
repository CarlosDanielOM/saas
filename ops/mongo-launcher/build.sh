#!/bin/sh
# Offline static build from the repository root: ops/mongo-launcher/build.sh [OUTPUT]
# Standard library only; no module downloads. Prints the binary's SHA-256 for the execution sheet.
set -eu
go="$PWD/tmp/cron-go-lab/go/bin/go"
[ -x "$go" ] || go="$(command -v go)"
out="${1:-$PWD/tmp/mongo-launcher/launcher}"
mkdir -p "$(dirname "$out")"
cd ops/mongo-launcher
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOFLAGS=-mod=mod CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  nice -n 10 "$go" build -p 2 -trimpath -buildvcs=false -ldflags='-s -w' -o "$out" .
chmod 0755 "$out"
sha256sum "$out"
