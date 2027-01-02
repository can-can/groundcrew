# shellcheck shell=sh
# shellcheck disable=SC2034,SC2154 # onboard.sh and the other lib-*.sh share the names.
#
# lib-helper.sh: the setup helper. The owner clicks "Add adapter" in the portal, and the
# helper runs the command "platform add" for it. The broker has no Docker socket, so the
# helper is a container of its own: it has the socket, no network and no port. It asks
# the broker for work with "docker exec" (sandbox-broker helper-wait), and tells about it
# (helper-note).
#
# A job is an adapter action, a network switch, the tunnel of the remote entry, or a fixed update action from lib-programs.sh. The helper runs
# nothing else, and it takes no path, address or command from the broker.
#
# In the one container (install/start.sh), the helper is a process of that container.
#
# The folder .groundcrew/ has these files for a job:
#   helper.phase      the present step, for the page
#   helper.progress   the bytes of a download that are there, and all bytes
#   helper.log        what the command told
: "${script_name:?}"

helper_name=groundcrew-helper # also the name of the computer in the container
progress_file="$state_dir/progress"
[ -z "${GC_HELPER:-}" ] || progress_file="$state_dir/helper.progress"

# phase tells the page the present step of a job. A full disk does not stop the job here.
phase() {
  [ -n "${GC_HELPER:-}" ] || return 0
  rm -f "$state_dir/helper.progress"
  if printf '%s\n' "$1" > "$state_dir/helper.phase.new" 2>/dev/null; then
    mv -f "$state_dir/helper.phase.new" "$state_dir/helper.phase" 2>/dev/null || {
      rm -f "$state_dir/helper.phase.new"
      printf '%s\n' "$1" > "$state_dir/helper.phase" 2>/dev/null || true
    }
  else
    rm -f "$state_dir/helper.phase.new"
    printf '%s\n' "$1" > "$state_dir/helper.phase" 2>/dev/null || true
  fi
}

# give_files gives the files of $state_dir to the person: the user of the helper is root.
# Without this, a helper that stops in the middle leaves a lock that only root can delete.
give_files() { [ -z "${GC_HELPER:-}" ] || chown -R "$(stat -c %u:%g .)" "$state_dir" 2>/dev/null || true; }

# start_helper starts the setup helper, or a new one when it is different. With no
# helper, the portal shows the commands. So a fault here does not stop the install.
start_helper() {
  ! is_one || return 0
  image="$docker_cli_image"
  if is_release; then
    image="$(own_image)"
    set -- "do" helper
  else
    set -- sh scripts/onboard.sh helper
  fi
  inputs="$({ echo "$image $PWD"; cat scripts/onboard.sh scripts/lib*.sh; } | cksum | tr ' ' '-')"
  [ "$(docker inspect -f '{{.State.Running}} {{index .Config.Labels "groundcrew.helper"}}' "$helper_name" 2>/dev/null)" != "true $inputs" ] || return 0
  stop_helper
  [ -n "$image" ] && docker run -d --name "$helper_name" --hostname "$helper_name" --label "groundcrew.helper=$inputs" \
    --restart unless-stopped --init --stop-timeout 1 --network none \
    -v /var/run/docker.sock:/var/run/docker.sock -v "$PWD:$PWD" -w "$PWD" -e "GC_FOLDER=$PWD" \
    -e COMPOSE_PROJECT_NAME -e COMPOSE_PROFILES -e COMPOSE_ENV_FILES \
    "$image" "$@" >/dev/null ||
    echo "The setup helper did not start. So the portal shows a command in the place of the button \"Add adapter\"." >&2
}

stop_helper() { docker rm -f "$helper_name" >/dev/null 2>&1 || true; }

# broker_of_folder prints the ID of the broker container of this folder. $1 is -a for
# one that is stopped too. It does not read the compose files: a job changes their list.
broker_of_folder() {
  # shellcheck disable=SC2086 # No word, or one.
  docker ps ${1:-} -q --filter label=com.docker.compose.service=broker --filter label=com.docker.compose.oneoff=False \
    --filter "label=com.docker.compose.project.working_dir=$PWD" 2>/dev/null | head -n 1
}

# helper_cmd runs a command of the broker program.
helper_cmd() {
  c="$(broker_of_folder)"
  [ -n "$c" ] && docker exec -i "$c" "$broker_bin" "$1" 2>/dev/null
}

# helper_note tells the broker about the job $action $name. $1 is the state, $2 the text
# and $3 the last lines of a job that failed.
helper_note() {
  numbers=""
  if [ "$1" = running ] && read -r bytes all 2>/dev/null < "$state_dir/helper.progress" && [ -n "$all" ]; then
    numbers=",\"done\":$bytes,\"total\":$all"
  fi
  printf '{"action":"%s","platform":"%s","state":"%s","text":"%s","output":"%s"%s}\n' \
    "$action" "$name" "$1" "$(json_escape "$2")" "$(json_escape "$3")" "$numbers" | helper_cmd helper-note
}

# helper_end tells the end of the job. The job can start the broker again, so the
# broker can be away for a moment.
helper_end() {
  tries=0
  until helper_note "$@"; do
    [ "$tries" -lt 60 ] || return 0
    tries=$((tries + 1))
    sleep 2
  done
}

# wait_for_install waits until no install or update runs, at most 30 minutes. A release
# gets its sandbox image when the portal is open already, so a click can come in this
# time. When the lock is there still, the command of the job tells about it. After a wait,
# the exit code is 1: the helper must ask for the job again. An update starts a new helper
# before its lock goes away, and the new one gets the job then.
wait_for_install() {
  [ -n "$(lock_holder)" ] || return 0
  end=$(($(date +%s) + 1800))
  while [ -n "$(lock_holder)" ]; do
    [ "$(date +%s)" -lt "$end" ] || return 0
    helper_note waiting "Waiting for the end of the install or update" "" || true
    sleep 5
  done
  return 1
}

# disk_full is true when the job of $log stopped because of a full disk.
disk_full() {
  grep -q "no space left on device\|No space left on device" "$log" 2>/dev/null ||
    [ "$(df -Pk "$state_dir" | awk 'END { print $4 }')" -lt 1024 ]
}

# helper_job does the job $action $name.
helper_job() {
  case "$action" in
    add | remove)
      if ! is_platform "$name"; then
        name="$(printf %s "$name" | tr -cd 'a-z0-9-')"
        helper_end failed "The setup helper has no adapter with this name." ""
        return 0
      fi ;;
    network | tunnel)
      case "$name" in
        open | close) ;;
        *)
          name="$(printf %s "$name" | tr -cd 'a-z0-9-')"
          helper_end failed "The setup helper accepts only open or close for $action." ""
          return 0 ;;
      esac ;;
    *)
      if is_release && program_word "$action" "$name"; then
        portal_job || helper_end failed "The setup image could not start the update." ""
      else
        echo "Rejected an unknown setup job." >&2
        action="$(printf %s "$action" | tr -cd 'a-z-')"
        name="$(printf %s "$name" | tr -cd 'a-z0-9-')"
        helper_end failed "The setup helper cannot do this." ""
      fi
      return 0 ;;
  esac
  wait_for_install || return 0
  log="$state_dir/helper.log"
  rm -f "$state_dir/helper.phase" "$state_dir/helper.progress"
  case "$action" in
    add | remove) sh scripts/onboard.sh platform "$action" "$name" > "$log" 2>&1 </dev/null & ;;
    *) sh scripts/onboard.sh "$action" "$name" > "$log" 2>&1 </dev/null & ;;
  esac
  job_process=$!
  told="" quiet=0
  while kill -0 "$job_process" 2>/dev/null; do
    step="$(cat "$state_dir/helper.phase" 2>/dev/null || true)"
    prog="$(cat "$state_dir/helper.progress" 2>/dev/null || true)"
    now="$step|$prog"
    quiet=$((quiet + 1))
    # The broker has a time limit for a helper that says nothing.
    if [ -n "$step" ] && { [ "$now" != "$told" ] || [ "$quiet" -gt 5 ]; }; then
      if helper_note running "$step" ""; then told="$now" quiet=0; fi
    fi
    sleep 2
  done
  result=0
  wait "$job_process" || result=$?
  give_files
  if [ "$result" = 0 ]; then
    helper_end "done" "" ""
    return 0
  fi
  cause="$(sed -n 's/^onboard: //p' "$log" | tail -n 1 | sed 's/ The lines above tell the cause\.$//')"
  cause="${cause:-The command stopped with the code $result.}"
  ! disk_full || cause="The disk of the Docker host is full. $cause"
  helper_end failed "$cause" "$(tail -n 20 "$log" | cut -c 1-1000)"
}

# helper_loop is the program of the setup helper.
helper_loop() {
  GC_HELPER=1
  export GC_HELPER
  mkdir -p "$state_dir"
  # A lock of a helper that stopped in the middle.
  [ "$(sed -n 's/^[0-9]* //p' "$state_dir/lock/pid" 2>/dev/null)" != "$helper_name" ] || rm -rf "$state_dir/lock"
  give_files
  inventory_sent="" files_version=""
  ! is_release || files_version="$(installed_version)"
  gone=""
  while :; do
    # After an update, the files of this program are new. The container, or the loop in
    # install/start.sh, starts it again.
    ! is_release || [ "$(installed_version)" = "$files_version" ] || exit 0
    if [ -f scripts/programs.txt ]; then
      if is_release && ! (flock -n 8) 8>> "$state_dir/portal.active"; then sleep 2; continue; fi
      if [ -z "$inventory_sent" ] && (action=inventory; name=""; helper_note "done" "$(inventory)" ""); then inventory_sent=1; fi
    fi
    if job="$(helper_cmd helper-wait </dev/null)"; then
      gone=""
      action="${job%% *}" name="${job#* }"
      [ "$name" != "$job" ] || name=""
      [ -z "$job" ] || helper_job
      continue
    fi
    # The broker starts, or it is of a version with no helper. When there is no broker
    # container for 5 minutes, the person removed Groundcrew ("docker compose down").
    if [ -n "$(broker_of_folder -a)" ]; then
      gone=""
    elif [ -z "$gone" ]; then
      gone="$(date +%s)"
    elif [ $(($(date +%s) - gone)) -gt 300 ] && ! is_one; then
      stop_helper
      exit 0
    fi
    sleep 3
  done
}

# get_bases gets the base images of the Dockerfiles $@ that are not there. The helper has
# no network, and a build asks the registry for a token from the program docker. The
# engine can get them. drop_bases deletes them after the build: its cache has the parts.
bases=""
get_bases() {
  [ -n "${GC_HELPER:-}" ] || return 0
  for base in $(sed -n 's/^FROM \(--platform=[^ ]* \)*\([^ ]*@sha256:[0-9a-f]*\).*/\2/p' "$@" | sort -u); do
    ! image_id "$base" >/dev/null || continue
    if ! cause="$(docker pull -q "$base" 2>&1 >/dev/null)"; then
      drop_bases
      echo "$cause" >&2
      die "The download of a base image failed: ${cause##*: }."
    fi
    bases="$bases $base"
  done
}
drop_bases() {
  # shellcheck disable=SC2086 # One word for each image.
  [ -z "$bases" ] || docker rmi $bases >/dev/null 2>&1 || true
}
