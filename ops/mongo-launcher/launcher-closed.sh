#!/bin/sh
# Read-only saas-ops config-apply check. The old service must have drained separately.
set -eu
[ "$SAAS_TARGET" = "$DIMA_LAUNCHER_INSTANCE" ]
[ "$(tr '\000' '\n' </proc/1/cmdline | head -n 1)" = /opt/dima-launcher/launcher ]
# Wait for an acknowledgement written after the probe began. A previous
# container can leave a fresh-looking file under the same name.
ack="$DIMA_WRITER_PAUSE_ACK_DIR/$SAAS_TARGET.json"
before=$(cat "$ack" 2>/dev/null || :)
for attempt in 1 2 3 4; do
    sleep 1
    current=$(cat "$ack" 2>/dev/null || :)
    if [ -n "$current" ] && [ "$current" != "$before" ]; then
        exec /opt/dima-launcher/launcher status --expect paused >/dev/null
    fi
done
exit 3
