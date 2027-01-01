#!/bin/sh
# artifacts-start.sh: the main program of the service artifacts. The daemon of
# Open Artifacts listens on 127.0.0.1, on the port that the browser of the owner
# uses. gc-relay gives the broker a way to it. When one of the two ends, the
# container ends, and Docker starts it again.
set -eu
port="${OPEN_ARTIFACTS_PORT:-3200}"
# An older version had the token of the daemon in this file.
[ -z "${OPEN_ARTIFACTS_DAEMON_FILE:-}" ] || rm -f /data/daemon.json
gc-relay --route ":4801=127.0.0.1:$port" &
relay=$!
node /opt/open-artifacts/scripts/open-artifacts.mjs daemon run &
daemon=$!
trap 'kill "$daemon" "$relay" 2>/dev/null || true' TERM INT
while kill -0 "$relay" 2>/dev/null && kill -0 "$daemon" 2>/dev/null; do
	sleep 2 &
	wait $! || true
done
kill "$daemon" "$relay" 2>/dev/null || true
wait
