#!/bin/sh
#
# programs_there.sh [CONTAINER]: starts each agent program of scripts/programs.txt in the
# sandbox image of the installation on this computer, with no network. It prints one line
# for each program. The exit code is 1 when one is not there or does not start.
# CONTAINER is the name of an installation in one container: its images are inside.
# install_real.sh uses it.
set -u

programs="$(dirname "$0")/../programs.sh"
if [ -n "${1:-}" ]; then set -- docker exec "$1" docker; else set -- docker; fi
result=0
for name in $(sh "$programs" --list); do
  # shellcheck disable=SC2016 # sh in the sandbox opens the variables.
  if said="$("$@" run --rm --network none --entrypoint sh groundcrew-sandbox:dev -c '
    command -v "$1" >/dev/null || exit 44
    timeout 60 "$1" --version' _ "$name" 2>&1)"; then
    echo "$name starts: $(printf '%s\n' "$said" | head -n 1)"
  elif [ $? = 44 ]; then
    echo "FAULT: $name is not in the sandbox"
    result=1
  else
    echo "FAULT: $name does not start: $(printf '%s\n' "$said" | tail -n 1)"
    result=1
  fi
done
exit "$result"
