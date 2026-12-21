#!/bin/sh
# From the project root. No changes inside the cron project.
set -eu
umask 077
work=$(mktemp -d "$PWD/tmp/mongo-go.XXXXXXXX")
trap 'find "$work" -delete' EXIT
mkdir -p "$work/internal"
cp cron-go-trio/go.mod cron-go-trio/go.sum "$work"
cp -R cron-go-trio/internal/indexes "$work/internal/"
cp ops/mongo-rehearsal/probe.go "$work"
go="$PWD/tmp/cron-go-lab/go/bin/go"
output="$PWD/tmp/mongo-probe"
cd "$work"
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0 "$go" build -mod=readonly -p 2 -o "$output" .
