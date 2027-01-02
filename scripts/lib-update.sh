# shellcheck shell=sh
# shellcheck disable=SC2154 # onboard.sh sets the names of the images.
#
# lib-update.sh: the part of scripts/onboard.sh that updates an installation
# while runs are active. The runs continue in their sandboxes. The new broker
# reads the list of the runs, and their clients connect again. When one run does
# not come back, or the new broker is not healthy, the old version starts again.
#
# The folder .groundcrew/ of the repository has the data for this:
#   lock/               one install or update at a time: its process and computer
#   running/            the version that runs: copies of its compose files
#                       (1.yml, 2.yml ...), "files" with their paths, the
#                       OpenSandbox config, and agent-update.sh (update.sh of
#                       the adapter with tasks inside, lib-platform.sh)
#   agent-start         the container of the service with tasks inside that
#                       agent-update.sh started, and its configuration hash
#   updating            an update replaces the services now
#   update-failed.log   the end of the log of the broker that went back
: "${script_name:?}"

state_dir=.groundcrew
running=.groundcrew/running
# docker:29-cli
docker_cli_image=docker@sha256:cc8dfc3346c62e18fef4a763004e6a4a09edbe23c2796b5a531bc416fea27439
agent_update=groundcrew-agent-update
toml=opensandbox/sandbox.toml.local
# The command for the services: running_compose after a return to the old version.
compose_cmd="docker compose"
server_service=opensandbox-server
# Each image as "name:tag". The old version of it gets the tag "previous". The
# images of the adapters come with platform_images.
images="$execd_image $sandbox_image $broker_image $relay_image $artifacts_image"

# lock stops when a different install or update runs.
lock() {
  mkdir -p "$state_dir"
  chmod 0700 "$state_dir"
  if is_release; then
    # Each command has a container of its own, so a process number says nothing. The
    # lock goes away with its container. install/start.sh can have it already.
    if [ -z "${GC_LOCKED:-}" ]; then
      exec 9> "$state_dir/lock.file"
      flock -n 9 || die "A different install or update runs. Wait until it is done."
    fi
  elif ! mkdir "$state_dir/lock" 2>/dev/null; then
    other="$(lock_holder)"
    [ -z "$other" ] || die "$other"
  fi
  trap 'end_of_update' EXIT
  trap 'exit 1' HUP INT TERM
  is_release || echo "$$ $(uname -n)" > "$state_dir/lock/pid"
  give_files
}

# lock_holder tells which command has the lock, or prints nothing. The setup helper
# (lib-helper.sh) has its own process numbers, so the lock has the name of the computer.
lock_holder() {
  if is_release; then
    [ ! -f "$state_dir/lock.file" ] || (flock -n 9) 9>> "$state_dir/lock.file" || echo "A different install or update runs. Wait until it is done."
    return 0
  fi
  pid="" host=""
  read -r pid host 2>/dev/null < "$state_dir/lock/pid" || true
  [ -n "$pid" ] || return 0
  case "$host" in
    "" | "$(uname -n)")
      ! kill -0 "$pid" 2>/dev/null || echo "A different install or update runs (process $pid). Wait until it is done." ;;
    "$helper_name")
      [ "$(docker inspect -f '{{.State.Running}}' "$helper_name" 2>/dev/null)" != true ] || echo "The setup helper of the portal works now. Wait until it is done." ;;
    *) echo "A different install or update runs (process $pid of $host). Wait until it is done. When this command does not run anymore, delete the folder $PWD/$state_dir/lock" ;;
  esac
}

# end_of_update runs at each end of install and update. When an update stops
# before the new version starts, the old images get their names back. Without
# this, a new sandbox of the old broker would have the new image.
end_of_update() {
  result=$?
  trap '' HUP INT TERM
  trap - EXIT
  [ "$moving" = 0 ] || multica_undo
  [ "${kept:-0}" = 0 ] || old_images
  rm -rf "$state_dir/lock"
  exit "$result"
}

# apart runs a command in a session of its own. So Ctrl-C does not reach it:
# "docker compose" stops at Ctrl-C also when this script ignores the signal.
# macOS has no setsid.
apart() {
  if command -v setsid >/dev/null 2>&1; then
    setsid "$@"
  elif command -v perl >/dev/null 2>&1; then
    perl -MPOSIX -e 'POSIX::setsid(); exec { $ARGV[0] } @ARGV; die "$ARGV[0]: $!\n"' "$@"
  else
    command "$@" # update has a function docker, which calls apart
  fi
}

# save_running keeps the files of the version that runs now. The names of the
# compose files are in the label of the broker container.
save_running() {
  files="$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.config_files"}}' "$(broker_container)" 2>/dev/null || true)"
  files="$(real_compose_files "$files")"
  # With no copy, the next update has no version to go back to.
  [ -n "$files" ] || { rm -rf "$running"; return 0; }
  rm -rf "$running.new"
  mkdir -p "$running.new"
  n=0
  while IFS= read -r path; do
    n=$((n + 1))
    cp "$path" "$running.new/$n.yml" || { rm -rf "$running" "$running.new"; return 0; }
  done <<END
$(printf '%s\n' "$files" | tr ',' '\n')
END
  printf '%s\n' "$files" | tr ',' '\n' > "$running.new/files"
  # A broker that is the same keeps its label from before the tunnel.
  ! tunnel_added || grep -q "$tunnel_file\$" "$running.new/files" || cp "$tunnel_file" "$running.new/tunnel.yml"
  cp "$toml" "$running.new/sandbox.toml"
  [ -z "$agent_service" ] || cp "$agent_folder/update.sh" "$running.new/agent-update.sh"
  rm -rf "$running"
  mv "$running.new" "$running"
  rm -f "$state_dir/updating"
}

# running_compose is "docker compose" with the files of the version in running/.
running_compose() {
  # shellcheck disable=SC2046 # One word for each file. The names have no space.
  docker compose --project-directory . $(for f in "$running"/*.yml; do echo "-f $f"; done) "$@"
}

container_image() { docker inspect -f '{{.Image}}' "$1" 2>/dev/null; }

# broker_rev prints GC_SANDBOX_REV as the broker container $1 has it: the ID of
# the sandbox image, "-", and the ID of the execd image.
broker_rev() {
  docker inspect -f '{{range .Config.Cmd}}{{println .}}{{end}}' "$1" | sed -n 's/^--image-rev=//p'
}

# keep_old gives the images of the version that runs the tag "previous". It sets
# $kept_images to these images, and $kept to 1 when a return to this version is possible.
keep_old() {
  kept=0
  [ -f "$running/files" ] || return 0
  ! is_release || cp "$state_dir/sandbox" "$running/sandbox" 2>/dev/null || true
  kept_images=""
  adapter_images="$(platform_images)"
  for image in $images $adapter_images; do
    from="$image"
    case "$image" in
      "$broker_image") from="$(container_image "$1")" ;;
      "$sandbox_image")
        kept_rev="$(broker_rev "$1")" from="${kept_rev%%-*}"
        ! is_release || from="${sandbox_image%:*}:$from" ;;
    esac
    docker tag "${from:-none}" "${image%:*}:previous" 2>/dev/null && kept_images="$kept_images $image" && continue
    # A version from before the artifacts does not have their image, and the
    # image of an adapter can be new too.
    printf '%s\n' "$artifacts_image" "$adapter_images" | grep -qxF "$image" || return 0
  done
  kept=1
}

# old_images gives the images "previous" their normal names again. The images that an
# update built go away: they can be the cause of a full disk. After exit code 3, the person
# starts the same update again, so they stay. A release keeps its download.
old_images() {
  for image in $kept_images; do
    new="$(image_id "$image")" || new=""
    apart docker tag "${image%:*}:previous" "$image" || true
    if ! is_release && [ "${result:-1}" != 3 ] && [ -n "$new" ] && [ "$new" != "$(image_id "$image")" ]; then
      apart docker rmi "$new" >/dev/null 2>&1 || true
    fi
  done
  if is_release; then
    set_env GC_SANDBOX_REV "$kept_rev" || true
    # What the old version knows about its sandbox image.
    [ ! -f "$running/sandbox" ] || cp "$running/sandbox" "$state_dir/sandbox" || true
  else
    apart env GC_NO_HINT=1 sh scripts/build-sandbox.sh --no-build >/dev/null || true
  fi
  cp "$running/sandbox.toml" "$toml" || true
}

# agent_same is true when the container $1 of the service with tasks inside is current.
agent_same() {
  same_start "$agent_service" "$1" "$agent_image" && return 0
  # The Docker Compose of agent-update.sh can give a different hash.
  [ "$(container_image "$1")" = "$(image_id "$agent_image")" ] || return 1
  want="$(service_hash "$agent_service")" && [ -n "$want" ] || return 1
  [ "$(cat "$state_dir/agent-start" 2>/dev/null)" = "$1 $want" ]
}

# server_state prints what the OpenSandbox server that runs has read: its config,
# and execd, which it keeps in memory from its first sandbox to its end.
server_state() {
  c="$($compose_cmd ps -q "$server_service" 2>/dev/null)" && [ -n "$c" ] || return 1
  echo "$c $(docker inspect -f '{{.State.StartedAt}}' "$c") $(image_id "$execd_image") $(cksum < "$toml" | tr ' ' '-')"
}

# start_services starts the services with a change. The container of the service with
# tasks inside stays when $1 is "keep-agent", or when it is current.
start_services() {
  run="$compose_cmd"
  # The mount of the config and the name of the execd image are the same, so
  # compose does not see the change. The sandboxes do not need the server while
  # they run. The new broker waits for it.
  if state="$(server_state)" && [ "$state" != "$(cat "$state_dir/server-start" 2>/dev/null)" ]; then
    $run up -d --no-deps --force-recreate "$server_service" || return 1
  fi
  a="$(agent_container "$run")"
  if [ -n "$a" ] && { [ "$1" = keep-agent ] || agent_same "$a"; }; then
    # shellcheck disable=SC2046 # One word for each service.
    $run up -d $($run config --services | grep -vx "$agent_service")
  else
    $run up -d
  fi || return 1
  mkdir -p "$state_dir"
  server_state > "$state_dir/server-start" || rm -f "$state_dir/server-start"
}

# run_numbers prints "active ending restored back lost" of the broker that runs.
# A version from before this update does not know the command.
run_numbers() {
  numbers="$(broker_cmd update-state </dev/null 2>/dev/null)" || return 1
  printf '%s\n' "$numbers" | grep -xE '[0-9]+ [0-9]+ [0-9]+ [0-9]+ [0-9]+'
}

# runs_back waits at most 60 seconds until each run is back. It sets $restored,
# $back and $missing.
runs_back() {
  restored=0 back=0 missing=0
  end=$(($(date +%s) + 60))
  while :; do
    if numbers="$(run_numbers)"; then
      # shellcheck disable=SC2086 # Five words.
      set -- $numbers
      restored="$3" back="$4" missing=$(($3 - $4))
      [ "$missing" -gt 0 ] || return 0
      [ "$5" = 0 ] || return 1
    else
      missing=1
    fi
    [ "$(date +%s)" -lt "$end" ] || return 1
    sleep 2
  done
}

# connected prints the adapters that have a connection to the broker that runs. A
# version from before the adapters does not know the command.
connected() {
  for name in $(platforms); do
    [ "$(broker_cmd platform-state "$name" </dev/null 2>/dev/null)" != connected ] || printf '%s\n' "$name"
  done
}

# adapters_back waits at most 90 seconds until each adapter of the list $1 has its
# connection. It sets $not_back to the names of the others.
adapters_back() {
  end=$(($(date +%s) + 90))
  while :; do
    there="$(connected)"
    not_back=""
    for name in $1; do
      printf '%s\n' "$there" | grep -qxF "$name" || not_back="$not_back $name"
    done
    [ -n "$not_back" ] || return 0
    [ "$(date +%s)" -lt "$end" ] || return 1
    sleep 2
  done
}

# tell_page gives the broker a note about the update, for the page.
tell_page() { printf '%s\n' "$1" | broker_cmd update-state --json - >/dev/null 2>&1 || true; }

# start_again prints the command that starts the old version by hand.
start_again() {
  if is_release; then tell install; else echo "cd \"$PWD\" && docker compose --project-directory .$(for f in "$running"/*.yml; do printf ' -f %s' "$f"; done) up -d"; fi
}

# homes_back gives the folder of Antigravity its place in the homes of the tasks again.
# While Antigravity runs in the new version, its folder is a link to the memory of the
# sandbox, and the files are next to it (sandbox/internal/broker/memlogin.go). An older
# version cannot use the link. The homes belong to the agents: no link of them is followed.
homes_back() {
  # shellcheck disable=SC2016 # The variables are of the shell in the container.
  docker run --rm --network none --user 1000:1000 -v groundcrew-key-homes:/h "$helper_image" sh -c '
    for g in /h/*/.gemini; do
      f="$g/antigravity-cli"
      [ ! -L "${g%/.gemini}" ] && [ ! -L "$g" ] && [ -L "$f" ] && [ -d "$f.disk" ] && [ ! -L "$f.disk" ] || continue
      rm "$f" && mv "$f.disk" "$f"
    done
  ' || echo "Some tasks of Antigravity can have no history in the old version." >&2
}

# go_back starts the old version again. $1 is the cause.
go_back() {
  new_missing="${missing:-0}"
  echo "$1 The old version starts again." >&2
  # shellcheck disable=SC2046 # One word for each service.
  docker compose logs --no-color --tail 200 broker $(for name in ${not_back:-}; do echo "$name-adapter"; done) > "$state_dir/update-failed.log" 2>&1 || true
  old_images
  kept=0
  # A new adapter is not a service of the old version. The end of this script removes it.
  COMPOSE_IGNORE_ORPHANS=1
  export COMPOSE_IGNORE_ORPHANS
  compose_cmd=running_compose
  tries=1
  until start_services keep-agent >&2; do
    [ "$tries" -lt 3 ] || break
    tries=$((tries + 1))
    sleep 3
  done
  healthy_soon || die "The old version is not healthy after the return. Look at its log: $(tell logs broker)
To start the old version again: $(start_again)"
  homes_back
  rm -f "$state_dir/updating"
  if [ "$(broker_container)" = "$old" ] && numbers="$(run_numbers)"; then
    back="${numbers%% *}" how="The broker did not stop."
  else
    runs_back || true
    how="$back of $restored run(s) are back."
  fi
  tell_page "{\"result\":\"returned\",\"runs\":$back,\"missing\":$new_missing,\"version\":\"$(json_escape "$version")\",\"reason\":\"$(json_escape "$1")\"}"
  echo "The old version runs again. $how The end of the log of the new version is in $PWD/$state_dir/update-failed.log." >&2
  # The old version can have a new container of the service that waited.
  [ "$waited" = 0 ] || agent_later >&2
  exit 1
}

# stop_agent_wait stops the container that waits for a moment with no task. It is
# true when there was one. It can stop the service before its new container
# starts. So use it before start_services, which starts a service that is off.
stop_agent_wait() {
  waiting="$(docker ps -q --filter "name=^/$agent_update\$" 2>/dev/null || true)"
  docker rm -f "$agent_update" >/dev/null 2>&1 || true
  [ -n "$waiting" ]
}

# agent_later starts the container that gives the service with tasks inside its new
# version at a moment with no active task. It does nothing when the service is current.
agent_later() {
  a="$(agent_container "$compose_cmd")"
  if [ -z "$a" ] || agent_same "$a"; then
    [ "$waited" = 0 ] || tell_page '{"agent":"done"}'
    return 0
  fi
  # A release has the setup image. The engine of the one container does not have it.
  image="$docker_cli_image"
  if is_release && ! is_one; then image="$(own_image)"; fi
  docker run -d --name "$agent_update" --restart on-failure --network none \
    -v /var/run/docker.sock:/var/run/docker.sock -v "$PWD:$PWD" -w "$PWD" \
    -e COMPOSE_PROJECT_NAME -e COMPOSE_PROFILES -e COMPOSE_ENV_FILES \
    --entrypoint sh "$image" "$running/agent-update.sh" "$(service_hash "$agent_service")" >/dev/null ||
    die "The update of $agent_service did not start. The lines above tell the cause. The other services are good."
  tell_page '{"agent":"waiting"}'
  echo "The service $agent_service has a new version too. It starts by itself when no task is active. The tasks continue."
}

# new_folders makes the folders of the new version in the volumes. Without them,
# the broker of the new version does not start, also not for check-state. It
# changes no data, and the old version does not see the difference.
new_folders() {
  docker compose run --rm --no-deps -T work-init </dev/null ||
    die "The folders of the new version cannot be made. No service was changed."
}

# check_state looks if the new version can read the data. It sets $listed to the
# number of the runs that the new version will look for.
check_state() {
  checked="$(docker compose run --rm --no-deps -T broker check-state </dev/null)" ||
    die "The new version cannot read the data of this installation. No service was changed."
  printf '%s\n' "$checked"
  listed="$(printf '%s\n' "$checked" | sed -n 's/.*Runs in the list: \([0-9][0-9]*\)$/\1/p')"
}

# list_has_runs stops the update when runs are active and the new version finds
# none of them. A run that starts or ends now can make a difference for a moment.
list_has_runs() {
  tries=1
  while [ "${listed:-0}" = 0 ]; do
    [ "$tries" -lt 4 ] ||
      die "$active run(s) are active, but the new version does not find them in the data of this installation. No service was changed."
    tries=$((tries + 1))
    sleep 2
    numbers="$(run_numbers)" || continue
    # shellcheck disable=SC2086 # Five words.
    set -- $numbers
    [ $(($1 - $2)) -gt 0 ] || return 0
    check_state >/dev/null
  done
}

update() {
  restart_now="$1"
  check_engine
  [ -z "$engine_error" ] || die "$engine_error"
  compose_files
  old="$(broker_container)"
  # Docker started a moment ago, and the broker with it.
  [ "$(broker_health)" != starting ] || healthy_soon || true
  if [ -z "$old" ] || [ "$(broker_health)" != healthy ]; then
    die "The broker does not run or is not healthy, so there is nothing to continue. Run: $(tell install)"
  fi
  lock
  if [ -f "$state_dir/updating" ]; then
    # The version that runs can be the new one, and $running has the old one.
    echo "The last update stopped before its end. So there is no copy of the version that runs."
    rm -rf "$running" "$state_dir/updating"
  fi
  if multica_inside; then multica_add; fi
  keep_old "$old"

  echo "== 1/4 New version (the services continue) =="
  write_settings
  if [ -n "${program_action:-}" ]; then
    [ "$kept" = 1 ] || die "No previous image for a safe return."
    prepare_programs
  else
    program_phase "Getting Groundcrew"
    build_images all
  fi
  version="${commit:-dev}"
  docker compose pull -q --policy missing --ignore-buildable || die "An image is not available. The lines above tell the cause."
  check_macs_port

  echo "== 2/4 Checks =="
  new_folders
  check_state
  count=1
  if ! broker_same "$old"; then
    if numbers="$(run_numbers)"; then
      # shellcheck disable=SC2086 # Five words.
      set -- $numbers
      active="$1" ending="$2" why="cannot continue in the new version. They started with an older version, or the broker cannot write the list of the runs (its log tells it: $(tell logs broker))"
      if [ "$kept" = 0 ]; then
        ending="$active" why="can be lost, because there is no copy of the old version to go back to"
      fi
      while [ "$ending" -gt 0 ] && [ -n "${GC_PORTAL:-}" ]; do
        program_phase "Waits for $ending run(s)"
        sleep 5
        numbers="$(run_numbers)" || stop_for_runs
        # shellcheck disable=SC2086
        set -- $numbers
        active="$1" ending="$2"
        [ "$kept" = 1 ] || ending="$active"
      done
      if [ "$ending" -gt 0 ]; then
        count=0
        if [ "$restart_now" = 0 ]; then
          echo "$ending of $active active run(s) $why. Run the command again when they are done, or with --restart-now. No service was changed." >&2
          exit 3
        fi
      fi
      echo "$active run(s) are active."
      if [ "$restart_now" = 0 ] && [ $((active - ending)) -gt 0 ]; then list_has_runs; fi
    else
      count=0
      [ "$restart_now" = 1 ] || stop_for_runs
    fi
  fi
  with="$(connected)"
  if [ "$moving" = 1 ]; then
    multica_import
    with="$with multica"
  fi

  program_phase "Starting services and checking runs"
  echo "== 3/4 Start (do not stop this command) =="
  trap '' HUP INT TERM
  # shellcheck disable=SC2329 # The functions below call docker.
  docker() { apart docker "$@"; }
  : > "$state_dir/updating"
  can_return="$kept"
  kept=0
  cause=""
  waited=0
  if stop_agent_wait; then waited=1; fi
  if ! start_services keep-agent; then
    cause="The new version did not start."
  elif ! healthy_soon; then
    cause="The new version is not healthy."
  elif [ "$(broker_container)" = "$old" ]; then
    echo "The broker is the same."
    adapters_back "$with" || cause="No connection of an adapter to the new version:$not_back."
  elif [ "$count" = 1 ] && ! runs_back; then
    cause="$missing of $restored run(s) did not come back to the new version."
  elif ! adapters_back "$with"; then
    cause="No connection of an adapter to the new version:$not_back."
  fi
  if [ -z "$cause" ] && [ -n "${GC_PORTAL:-}" ]; then
    read_sandbox
    for p in $(sh scripts/programs.sh --list); do
      # A program that could not be downloaded does not stop the new version.
      ! is_missing "$p" || continue
      if ! printf '{"action":"startup","platform":"%s","state":"running"}' "$p" | helper_cmd helper-note >/dev/null; then
        cause="The new sandbox cannot start $p."
        break
      fi
    done
  fi
  if [ -n "$cause" ]; then
    if [ "$can_return" = 0 ]; then
      moving=0
      die "$cause There is no copy of the old version. Look at the log: $(tell logs broker)"
    fi
    go_back "$cause"
  fi

  [ -z "${program_action:-}" ] || finish_programs
  echo "== 4/4 Result =="
  # The version before this one can come back until here: it reads its own copy.
  [ "$moving" = 1 ] || multica_forget
  moving=0
  save_running
  # Remove the old fixed owner key only after the new version is confirmed running.
  # The file belongs to uid 1000 inside secrets/, so delete it in a container.
  if [ -e secrets/broker_admin_key ] || { [ -d secrets ] && { [ ! -x secrets ] || [ ! -r secrets ]; }; }; then
    apart docker run --rm --network none -v "$PWD/secrets":/s "$helper_image" rm -f /s/broker_admin_key >/dev/null 2>&1 || true
  fi
  if [ "$(broker_container)" = "$old" ]; then
    numbers="$(run_numbers)" || numbers=0
    back="${numbers%% *}" how="The broker did not stop."
  else
    [ "$count" = 1 ] || back=0
    how="$back run(s) continued."
  fi
  tell_page "{\"result\":\"done\",\"runs\":$back,\"version\":\"$(json_escape "$version")\"}"
  echo "The new version ($version) runs. $how"
  agent_later
  start_helper
  if ! is_release && [ -z "${GC_PORTAL:-}" ] && [ -z "${GC_HELPER:-}" ] && [ ! -f "${GC_CONTAINER_MARK:-/.dockerenv}" ] && [ -f scripts/groundcrew ]; then
    sh scripts/groundcrew unlock --setup --auto || true
  fi
  ! is_release || clean_images
  host_checks
  send_host_checks >/dev/null || true
}
