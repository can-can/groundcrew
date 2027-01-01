#!/bin/sh
#
# update.sh: gives the Multica daemon (the service multica-agent) its new
# container when no task of the agents is active. onboard.sh starts it in the
# container groundcrew-agent-update, with a copy of this file and of the compose
# files: a change of the repository in the time of the wait has no effect.
#
#   sh .groundcrew/running/agent-update.sh HASH
#   sh adapters/multica/update.sh idle CONTAINER
#
#   HASH  the configuration hash of the service from the Docker Compose of this
#         computer. The Docker Compose of the container can calculate a
#         different one, so onboard.sh finds HASH in .groundcrew/agent-start.
#   idle  only tells if a container of the service has no task (exit code 0)
set -eu

compose() {
  # shellcheck disable=SC2046 # One word for each file. The names have no space.
  docker compose --project-directory . $(for f in .groundcrew/running/*.yml; do echo "-f $f"; done) "$@"
}

# idle is true when the daemon $1 has no active task and no result to report.
# When no daemon runs in the container (curl: 7), there is no task. A daemon
# that does not answer in time is not idle.
idle() {
  docker exec "$1" sh -c '
    body="$(curl -sS -m 5 http://127.0.0.1:19514/health 2>/dev/null)" && result=0 || result=$?
    [ "$result" != 7 ] || exit 0
    [ "$result" = 0 ] || exit 1
    printf "%s" "$body" | jq -e ".active_task_count == 0 and (.pending_terminal_report_count // 0) == 0" >/dev/null'
}

if [ "$1" = idle ]; then
  idle "$2"
  exit
fi

# The shell reads all lines up to the end of this block before it starts.
{
  # Two times in a row: a task can have a short time between two steps.
  quiet=0
  while :; do
    old="$(compose ps -q multica-agent)"
    [ -n "$old" ] || break
    if idle "$old" 2>/dev/null; then quiet=$((quiet + 1)); else quiet=0; fi
    if [ "$quiet" -ge 2 ]; then
      # At once after the check, so that no new task starts before the stop.
      docker stop -t 40 "$old" >/dev/null
      break
    fi
    sleep 5
  done
  if ! compose up -d --no-deps multica-agent; then
    echo "agent-update: the new container did not start. The old one starts again." >&2
    [ -z "$old" ] || docker start "$old" >/dev/null
    exit 1
  fi
  # The old container read the token of the adapter from this file. It stays only until the
  # move of the keys is done: the older version can come back until then.
  [ -e secrets/store_key ] || [ -e secrets/connector_encryption_key ] || rm -f secrets/adapter_multica_token
  rm -f .groundcrew/agent-start
  echo "$(compose ps -q multica-agent) $1" > .groundcrew/agent-start
  for _ in 1 2 3 4 5 6; do
    echo '{"agent":"done"}' | compose exec -T broker /usr/local/bin/sandbox-broker update-state --json - >/dev/null && break
    sleep 10
  done
  echo "agent-update: multica-agent has its new container."
  exit 0
}
