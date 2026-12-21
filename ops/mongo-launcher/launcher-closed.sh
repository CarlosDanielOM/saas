#!/bin/sh
# Read-only saas-ops config-apply check. The old service must have drained separately.
set -eu
[ "$SAAS_TARGET" = "$DIMA_LAUNCHER_INSTANCE" ]
[ "$(tr '\000' '\n' </proc/1/cmdline | head -n 1)" = /opt/dima-launcher/launcher ]
/opt/dima-launcher/launcher status --expect paused >/dev/null
