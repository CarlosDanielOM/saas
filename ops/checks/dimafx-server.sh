#!/bin/sh
# DimaFX extension server: Twitch JWT auth, signed Bits receipts and Helix confirmation, API proxying and fallback,
# Local Test files, diagnostic, review invitation (valid, expired, across restarts) and a clean stop, on the exact image.
# The check is a Go program (dimafx/server/check). The image has no Go or Node, so compile it first:
#   export PATH="/root/saas/tmp/cron-go-lab/go/bin:$PATH"; mkdir -p tmp/dimafx-fixtures
#   (cd dimafx/server && CGO_ENABLED=0 go build -o ../../tmp/dimafx-fixtures/check ./check)
# verify: scripts/saas-ops verify dimafx-server-<run> --fixtures tmp/dimafx-fixtures --test-env ops/checks/dimafx-server.test-env.json --check ops/checks/dimafx-server.sh
set -eu
test "$SAAS_TARGET" = dimafx-server
check=/tmp/saas-fixtures/check
test -x "$check" || { echo "Missing $check: compile it and pass --fixtures (see this file's header)"; exit 1; }
if command -v node >/dev/null; then echo "The runtime image must not ship Node"; exit 1; fi
exec "$check"
