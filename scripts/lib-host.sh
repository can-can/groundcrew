# shellcheck shell=sh
#
# lib-host.sh: the part of scripts/groundcrew for an installation from a release. It
# runs on the computer of the person, which has only sh and docker. The work is done
# by a container of the setup image (install/start.sh); this file starts it, gives it
# what only the computer knows, and shows its progress.
#
# All of Groundcrew can also be in one container. There this file runs in the container:
# until the first update, the setup image is the container itself and has no address.
# On the computer, the command then calls the command in the container ($container).
: "${script_name:?}"

setup=groundcrew-setup

setup_image() { sed -n 's/^GC_SETUP_IMAGE=//p' release.env; }

# setup_state prints "running", "exited" or nothing.
setup_state() { docker ps -a --filter "name=^/$setup\$" --format '{{.State}}'; }

# busy_ports prints the ports that programs of a Mac have. Docker on a Mac opens a port
# in its VM and gives no fault when a program of the Mac has the same port. On Linux,
# Docker tells it.
busy_ports() {
  [ "$(uname -s)" = Darwin ] || return 0
  port=3200 list=""
  while [ "$port" -le 8112 ]; do
    if nc -z -w 1 127.0.0.1 "$port" 2>/dev/null; then list="$list $port"; fi
    port=$((port + 1))
    [ "$port" != 3220 ] || port=8093
  done
  echo "${list# }"
}

# addresses prints the LAN addresses of this computer. A container does not know those of
# its computer: the person can give them (-e GC_LAN).
addresses() { if is_one; then echo "${GC_LAN:-}"; else lan_list | tr '\n' ' ' | sed 's/ $//'; fi; }

# setup_here runs the setup program of this container.
setup_here() { GC_FOLDER="$PWD" GC_LAN="$(addresses)" gc-setup "$@" </dev/null; }

# in_folder runs one command of the setup image in the folder, and ends with it.
in_folder() {
  if [ -z "$(setup_image)" ]; then
    setup_here "do" "$@"
    return
  fi
  docker run --rm -v /var/run/docker.sock:/var/run/docker.sock -v "$PWD:$PWD" \
    -e GC_FOLDER="$PWD" -e GC_LAN="$(addresses)" "$(setup_image)" "do" "$@" </dev/null
}

on_terminal() { [ -t 1 ]; }

# bars shows the lines of the setup container. On a terminal, "TEXT: N%" is a bar.
bars() {
  bar=0
  while IFS= read -r line; do
    case "$line" in
      *": "*[0-9]%)
        if on_terminal; then
          n="${line##*: }" n="${n%?}"
          printf '\r%-32s %s %3s%%' "${line%: *}" "$(printf '%s' '####################....................' | cut -c "$((21 - n / 5))-$((40 - n / 5))")" "$n"
          bar=1
          [ "$n" != 100 ] || { echo; bar=0; }
          continue
        fi ;;
    esac
    [ "$bar" = 0 ] || { echo; bar=0; }
    case "$line" in
      http://*"#link="* | https://*"#link="*)
        [ -z "${GC_LINK_FILE:-}" ] || printf '%s\n' "$line" > "$GC_LINK_FILE" ;;
    esac
    printf '%s\n' "$line"
  done
}

# follow_setup shows the setup container until its end, and ends with its exit code.
# After Ctrl-C the container continues.
follow_setup() {
  what="$1"
  codes="$(mktemp "${TMPDIR:-/tmp}/groundcrew.XXXXXX")"
  installed_link_file="$(mktemp "${TMPDIR:-/tmp}/groundcrew-link.XXXXXX")"
  # From here on, so that the code is known also when a different terminal removes
  # the container.
  docker wait "$setup" > "$codes" 2>/dev/null &
  waiter=$!
  trap 'echo; echo "The $what continues. To see it again: groundcrew $what"; rm -f "$codes" "$installed_link_file"; exit 130' INT
  docker logs -f "$setup" 2>&1 | GC_LINK_FILE="$installed_link_file" bars
  wait "$waiter" || true
  trap - INT
  code="$(cat "$codes")"
  installed_link="$(cat "$installed_link_file" 2>/dev/null || true)"
  rm -f "$codes" "$installed_link_file"
  docker rm "$setup" >/dev/null 2>&1 || true
  case "$code" in
    ""|*[!0-9]*)
      code=1
      echo "The $what stopped, because Docker does not answer. When Docker runs again: groundcrew $what" >&2 ;;
  esac
}

# start_setup starts the setup image $1 with the other arguments. This call is the
# contract with each later version: do not change it (install/start.sh).
start_setup() {
  image="$1"
  shift
  docker rm "$setup" >/dev/null 2>&1 || true
  docker run -d --name "$setup" --label groundcrew.setup=1 \
    -v /var/run/docker.sock:/var/run/docker.sock -v "$PWD:$PWD" \
    -e GC_FOLDER="$PWD" -e GC_LAN="$(addresses)" -e GC_BUSY_PORTS="$(busy_ports)" \
    -e GC_HOST_USER="$(id -un)" -e SSH_CONNECTION "$image" "$@" >/dev/null ||
    die "Docker cannot start the setup container. The line above tells the cause."
}

# follow_other shows an install or update that runs already in a different terminal.
follow_other() {
  [ "$(setup_state)" = running ] || return 1
  echo "An install or update runs already. This is its progress:"
  follow_setup "$1"
}

# container_there is true when the one container is there, also when it does not run. A
# different container can have its name now.
container_there() {
  if label="$(docker container inspect -f '{{index .Config.Labels "groundcrew.image"}}' "$container" 2>/dev/null)"; then
    [ "$label" = setup ]
  else
    docker version --format '{{.Server.Version}}' >/dev/null 2>&1 || die "Docker does not answer. Start it, then run the command again."
    return 1
  fi
}

host_install() {
  if [ -n "$container" ] || is_one; then
    [ $# -eq 0 ] || usage_error "The port of this container is in its \"docker run\" command (-p and GC_PAGE_PORT)."
  fi
  if [ -n "$container" ]; then
    container_there || die "The container $container is not there. To make it again, use its \"docker run\" command. For a different installation: curl -fsSL https://ez2.dev/groundcrew/install.sh | sh"
    install_launcher
    [ -n "$(broker_container)" ] || docker start "$container" >/dev/null || die "The container $container does not start."
    in_container install
    exit "$code"
  fi
  is_one || install_launcher
  installed_link=""
  if follow_other install; then
    :
  elif [ -z "$(setup_image)" ]; then
    code=0
    setup_here install || code=$?
  else
    start_setup "$(setup_image)" install "$@"
    follow_setup install
  fi
  if [ "$code" = 0 ] && [ -n "$installed_link" ] && open_browser "$installed_link"; then
    echo "The portal opens in your browser. Not open? Run: $(tell open)"
  fi
  exit "$code"
}

host_update() {
  [ $# -eq 0 ] || [ "$*" = --restart-now ] || usage_error "usage: groundcrew update [--restart-now]"
  if [ -n "$container" ]; then
    check_broker
    in_container update "$@"
    # The command here has the version of the container.
    copy_command ||
      echo "The command groundcrew on this computer stays at its old version. The line above tells the cause." >&2
    exit "$code"
  fi
  if follow_other update; then exit "$code"; fi
  old="$(setup_image)"
  if [ -n "$old" ]; then
    newest="$(docker run --rm ${GC_RELEASE_URL:+-e "GC_RELEASE_URL=$GC_RELEASE_URL"} "$old" newest </dev/null)" || exit 1
  else
    newest="$(setup_here newest)" || exit 1
  fi
  new="$(printf '%s\n' "$newest" | sed -n 's/^GC_SETUP_IMAGE=//p')"
  echo "The newest version is $(printf '%s\n' "$newest" | sed -n 's/^GC_VERSION=//p'). This computer has $(installed_version)."
  docker image inspect "$new" >/dev/null 2>&1 || docker pull -q "$new" >/dev/null ||
    die "The registry does not answer. The line above tells the cause. Nothing was changed."
  start_setup "$new" update "$@"
  follow_setup update
  # The image of the version that does not run goes away. Exit code 3: the person can
  # start the same update again.
  case "$code" in 0) image="$old" ;; 1) image="$new" ;; *) image="" ;; esac
  [ -z "$image" ] || [ "$image" = "$(setup_image)" ] || docker rmi "$image" >/dev/null 2>&1 || true
  exit "$code"
}

not_running() { die "Groundcrew does not run. Start it: $(tell install)"; }

# in_container runs the command groundcrew in the container, and sets $code.
in_container() {
  terminal=""
  ! on_terminal || terminal=-t
  code=0
  # shellcheck disable=SC2086 # No word, or one.
  docker exec $terminal "$container" groundcrew "$@" </dev/null || code=$?
}

host_open() {
  check_broker
  if [ "${1:-}" = --code ]; then
    [ $# -eq 2 ] && [ -n "$2" ] || usage_error "usage: groundcrew open [--code CODE]"
    in_broker /usr/local/bin/sandbox-broker approve "$2" </dev/null
    return
  fi
  [ $# -eq 0 ] || usage_error "usage: groundcrew open [--code CODE]"
  link="$(in_broker /usr/local/bin/sandbox-broker portal-link </dev/null)" || die "The broker gave no link."
  echo "$link"
  if [ -n "${SSH_CONNECTION:-}" ]; then
    port="${link#*://*:}"
    ssh_hint "${port%%/*}"
  else
    open_browser "$link" || true
  fi
  if on_terminal; then
    in_broker /usr/local/bin/sandbox-broker portal-link --qr-only </dev/null 2>/dev/null || true
    if [ -t 0 ]; then
      in_broker_i /usr/local/bin/sandbox-broker approve || true
    fi
  fi
}

host_info() {
  if [ "$*" = --json ]; then
    in_folder status
    return
  fi
  [ $# -eq 0 ] || usage_error "usage: groundcrew info [--json]"
  echo "Groundcrew $(installed_version)"
  echo "Folder: $PWD"
  echo "Portal: http://localhost:$(page_port) (a new link: $(tell open))"
  [ "$(setup_state)" != running ] || echo "An install or update runs. To see it: $(tell install)"
  c="$(broker_container)"
  if [ -z "$c" ]; then
    echo "It does not run. Start it: $(tell install)"
    return
  fi
  case "$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{end}}' "$c" 2>/dev/null)" in
    healthy) echo "It runs." ;;
    starting) echo "It starts." ;;
    *) echo "It runs, but it is not healthy. Its log: $(tell logs)" ;;
  esac
}

# of_service prints the containers of the service $1, also when they do not run.
of_service() {
  docker ps -a -q --filter "label=com.docker.compose.service=$1" --filter label=com.docker.compose.oneoff=False \
    --filter "label=com.docker.compose.project.working_dir=$PWD"
}

host_logs() {
  c="$(of_service "${1:-broker}" | head -n 1)"
  if [ -z "$c" ]; then
    services="$(docker ps -a --filter label=com.docker.compose.oneoff=False --filter "label=com.docker.compose.project.working_dir=$PWD" \
      --format '{{.Label "com.docker.compose.service"}}' | sort | tr '\n' ' ')"
    die "There is no service ${1:-broker}. The services: ${services% }"
  fi
  docker logs --tail 200 "$c"
}

# repository_logs shows the log of a service of an installation from the repository.
repository_logs() {
  check_broker
  docker compose logs --no-color --tail 200 "${1:-broker}"
}

host_uninstall() {
  case "$*" in "" | --delete-data) ;; *) usage_error "usage: groundcrew uninstall [--delete-data]" ;; esac
  if [ -n "$container" ] && ! container_there; then
    remove_command
    echo "The container $container is not there any more. The command groundcrew is deleted. The volume of the container can be there still: docker volume ls"
    return
  fi
  [ "$(setup_state)" != running ] || die "An install or update runs. Wait until it is done."
  if [ -n "$(broker_container)" ] && [ "${1:-}" != --delete-data ]; then
    active="$(in_broker /usr/local/bin/sandbox-broker update-state </dev/null 2>/dev/null | cut -d ' ' -f 1)" || active=""
    case "${active:-0}" in 0) ;; *) die "$active task(s) are active. Stop them first (groundcrew status), or wait until they are done." ;; esac
  fi
  if [ "${1:-}" = --delete-data ]; then
    printf 'This deletes Groundcrew with its settings, its sign-ins and the work of all tasks. Nothing brings them back.\nTo continue, type groundcrew: '
    IFS= read -r answer || true
    [ "$answer" = groundcrew ] || die "Nothing was deleted."
  fi
  if [ -n "$container" ]; then
    remove_container "$@"
    return
  fi
  image="$(setup_image)"
  in_folder uninstall "$@" || die "The uninstall is not complete. The lines above tell the cause. Run it again."
  docker rm "$setup" >/dev/null 2>&1 || true
  docker rmi "$image" >/dev/null 2>&1 || true
  remove_launcher
  if [ "${1:-}" = --delete-data ]; then
    rmdir "$PWD" 2>/dev/null || true
    echo "Groundcrew and its data are deleted."
  else
    echo "Groundcrew is uninstalled. The settings, the sign-ins and the work of the tasks are there still: a new install uses them."
  fi
}

# remove_command removes the command for the one container, and nothing else that is in
# the folder.
remove_command() {
  remove_launcher
  rm -rf images.env release.env scripts skills
  rmdir "$PWD" 2>/dev/null || true
}

# remove_container removes the container that has all of Groundcrew and the command here.
# With --delete-data it removes also the volume.
remove_container() {
  volume="$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Name}}{{end}}{{end}}' "$container")"
  image="$(docker inspect -f '{{.Config.Image}}' "$container")"
  docker stop -t 30 "$container" >/dev/null && docker rm "$container" >/dev/null || die "The container $container is there still. The line above tells the cause."
  docker rmi "$image" >/dev/null 2>&1 || true
  remove_command
  if [ "${1:-}" = --delete-data ]; then
    docker volume rm "$volume" >/dev/null || die "The volume $volume is there still. The line above tells the cause."
    echo "Groundcrew and its data are deleted."
  else
    echo "Groundcrew is uninstalled. The settings, the sign-ins and the work of the tasks are in the volume $volume still: a new container with this volume uses them."
  fi
}

host_help() {
  cat >&2 <<'EOF'

The installation on this computer:
  groundcrew open [--code CODE]
                           a new sign-in link and QR code, or approve a code
  groundcrew info [--json] the version, the folder, the address and the state
  groundcrew install [--port N]
                           starts or repairs it. It changes nothing when all is good
  groundcrew update        gets the newest version. The tasks continue
  groundcrew network open | close
                           opens or closes the portal in your home network
  groundcrew logs [SERVICE]
  groundcrew platform list | add NAME | remove NAME
  groundcrew mac-join NAME a join command for a Mac or a Linux machine
  groundcrew wait [--minutes N]
                           waits until a step of the setup changes
  groundcrew uninstall [--delete-data]
EOF
}

repository_help() {
  cat >&2 <<'EOF'

The installation on this computer:
  groundcrew open [--code CODE]
                           a new sign-in link and QR code, or approve a code
  groundcrew install | update [--restart-now]
                           starts or repairs it, or builds the version of the repository
  groundcrew network open | close
                           opens or closes the portal in your home network
  groundcrew logs [SERVICE]
  groundcrew platform list | add NAME | remove NAME
  groundcrew mac-join NAME a join command for a Mac or a Linux machine
  groundcrew wait [--minutes N]
                           waits until a step of the setup changes
EOF
}

# Extract only the five regular files. Never let tar choose a destination on the host.
copy_command() (
  tmp="$(mktemp -d .command.XXXXXX)" || exit 1
  trap 'rm -rf "$tmp"' EXIT
  docker exec "$container" gc-setup command-files > "$tmp/files" || exit 1
  tar -tf "$tmp/files" > "$tmp/names" && tar -tvf "$tmp/files" > "$tmp/types" || exit 1
  ! grep -q '^[^-d]' "$tmp/types" || exit 1
  files="scripts/lib.sh scripts/lib-host.sh skills/groundcrew/SKILL.md scripts/groundcrew images.env"
  for dir in scripts skills skills/groundcrew; do [ ! -L "$dir" ] && [ -d "$dir" ] || exit 1; done
  while IFS= read -r entry; do
    case "${entry#./}" in
      ""|scripts/|skills/|skills/groundcrew/|scripts/groundcrew|scripts/lib.sh|scripts/lib-host.sh|skills/groundcrew/SKILL.md|images.env) ;;
      *) exit 1 ;;
    esac
  done < "$tmp/names"
  for file in $files; do
    [ ! -L "$file" ] && [ -f "$file" ] || exit 1
    entry="$(grep -Fx -e "$file" -e "./$file" "$tmp/names")" || exit 1
    [ "$entry" = "$file" ] || [ "$entry" = "./$file" ] || exit 1
    tar -xOf "$tmp/files" "$entry" > "$tmp/${file##*/}" && [ -s "$tmp/${file##*/}" ] || exit 1
  done
  grep -Eq '^GC_VERSION=[0-9]+\.[0-9]+\.[0-9]+$' "$tmp/images.env" || exit 1
  chmod 755 "$tmp/groundcrew" || exit 1
  for file in $files; do mv "$tmp/${file##*/}" "$file" || exit 1; done
)

# get_skill_scripts gets the scripts of the skill from the one container. They are not in
# the files of copy_command: a command of an older version refuses a file that it does not
# know, and then it stays old.
get_skill_scripts() {
  [ -n "$container" ] || return 0
  (
    tmp="$(mktemp -d .command.XXXXXX)" || exit 1
    trap 'rm -rf "$tmp"' EXIT
    docker exec "$container" gc-setup skill-files > "$tmp/files" </dev/null || exit 1
    [ ! -L skills ] && [ ! -L skills/groundcrew ] && mkdir -p skills/groundcrew || exit 1
    # shellcheck disable=SC2086,SC2154 # scripts/lib.sh has the names. They have no space.
    for name in $skill_scripts; do
      tar -xOf "$tmp/files" "skills/groundcrew/$name" > "$tmp/$name" && [ -s "$tmp/$name" ] || exit 1
    done
    for name in $skill_scripts; do mv "$tmp/$name" "skills/groundcrew/$name" || exit 1; done
  ) || die "The container did not give the scripts of the skill. The line above tells the cause. Nothing was changed."
}

sync_command() {
  [ -n "$container" ] && [ -z "${GC_SYNCED:-}" ] || return 0
  remote="$(docker exec "$container" cat /data/groundcrew/images.env 2>/dev/null | sed -n 's/^GC_VERSION=//p')"
  [ "$remote" != "$(installed_version)" ] || return 0
  if [ -n "$remote" ] && copy_command; then
    command_path="$PWD/scripts/groundcrew"
    # shellcheck disable=SC2154 # scripts/groundcrew remembers the caller directory.
    cd "$start_dir" || exit 1
    GC_SYNCED=1 exec sh "$command_path" "$@"
  fi
  echo "Cannot sync groundcrew. Continuing with the local command." >&2
}
