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
    [ "$code" != 0 ] || host_unlock_auto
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
  [ "$code" != 0 ] || host_unlock_auto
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
    [ "$code" != 0 ] || host_unlock_auto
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
  [ "$code" != 0 ] || host_unlock_auto
  exit "$code"
}

not_running() { die "Groundcrew does not run. Start it: $(tell install)"; }

# in_container runs the command groundcrew in the container, and sets $code.
in_container() {
  terminal=""
  ! on_terminal || terminal=-t
  code=0
  container_command "$terminal" "$@" </dev/null || code=$?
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
    remove_unlock_service "${1:-}"
    remove_container "$@"
    return
  fi
  image="$(setup_image)"
  in_folder uninstall "$@" || die "The uninstall is not complete. The lines above tell the cause. Run it again."
  docker rm "$setup" >/dev/null 2>&1 || true
  docker rmi "$image" >/dev/null 2>&1 || true
  remove_unlock_service "${1:-}"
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
  groundcrew unlock [--setup | --passphrase | --recovery]
                           unlocks the secret store or moves its key off the disk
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
  groundcrew unlock [--setup | --passphrase | --recovery]
                           unlocks the secret store or moves its key off the disk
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

# ---- Host unlock service and master key custody ----
#
# Moves the built-in secret store master key into macOS Keychain (via built-in
# /usr/bin/security) or Linux TPM2 (via systemd-creds --with-key=tpm2), and
# unlocks the broker over its local Unix socket via stdin (never CLI args).

# find_container sets $container and $container_folder when this repository is in a container
# that has its own Docker engine, with the broker in it. Nobody writes its name down: it is
# the container that has this folder as a mount and a broker of this folder in its engine.
# $container_down tells the person what to do when it does not run.
find_container() {
  container_down=""
  [ -z "$container" ] && ! is_release && [ ! -f "${GC_CONTAINER_MARK:-/.dockerenv}" ] || return 0
  service="--filter label=com.docker.compose.service=broker --filter label=com.docker.compose.oneoff=False"
  # shellcheck disable=SC2086 # Four words.
  [ -z "$(docker ps -q $service --filter "label=com.docker.compose.project.working_dir=$PWD" 2>/dev/null)" ] || return 0
  all="$(docker ps -a -q 2>/dev/null)" || return 0
  [ -n "$all" ] || return 0
  # shellcheck disable=SC2086 # One word for each container.
  places="$(docker container inspect -f '{{range .Mounts}}{{if eq .Type "bind"}}{{$.Name}}{{"\t"}}{{$.State.Running}}{{"\t"}}{{$.HostConfig.Privileged}}{{"\t"}}{{.Destination}}{{"\t"}}{{.Source}}{{"\n"}}{{end}}{{end}}' $all 2>/dev/null)" || true
  real="$(pwd -P)" found=""
  while IFS="$(printf '\t')" read -r name runs rights at source; do
    # Docker Desktop can show a folder of the Mac with the path in its VM.
    case "$source" in "$PWD" | "$real" | "/host_mnt$PWD" | "/host_mnt$real") ;; *) continue ;; esac
    name="${name#/}"
    # shellcheck disable=SC2016 # The shell in the container opens them.
    if [ "$runs" = true ] && [ -n "$(docker exec "$name" sh -c '[ -f "$1/scripts/groundcrew" ] && docker ps -q '"$service"' --filter "label=com.docker.compose.project.working_dir=$1"' _ "$at" </dev/null 2>/dev/null)" ]; then
      found="$found $name"
      container="$name" container_folder="$at"
    elif [ "$rights" != true ]; then
      : # No engine runs in it. A container of a setup step has this folder too.
    elif [ "$runs" = true ]; then
      container_down="Groundcrew does not run in its container $name. Start it: docker exec $name sh \"$at/scripts/onboard.sh\" install"
    else
      container_down="Groundcrew does not run. Start its container: docker start $name"
    fi
  done <<EOF
$places
EOF
  case "${found# }" in
    "") ;;
    *" "*) container="" container_down="More than one container has this folder and a broker:$found. Stop the one that you do not use, then run the command again." ;;
    *) container_down="" ;;
  esac
}

unlock_os() { printf '%s\n' "${GC_UNLOCK_OS:-$(uname -s)}"; }

unlock_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    printf '%s' "$1" | sha256sum | cut -d ' ' -f 1
  else
    printf '%s' "$1" | shasum -a 256 | cut -d ' ' -f 1
  fi
}

unlock_inst_id() {
  if [ -n "${GC_UNLOCK_ID:-}" ]; then
    printf '%s\n' "$GC_UNLOCK_ID"
    return 0
  fi
  # A repository keeps its ID when its container gets a new name.
  if [ -n "${container:-}" ] && [ -z "$container_folder" ]; then
    printf '%s\n' "$container" | tr -cd 'A-Za-z0-9._-' | cut -c 1-32
    return 0
  fi
  unlock_sha256 "$PWD" | cut -c 1-12
}

unlock_rand_hex() {
  head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'
}

unlock_valid_hex() {
  [ "${#1}" -eq 64 ] || return 1
  case "$1" in *[!0-9a-fA-F]*) return 1 ;; esac
  return 0
}

unlock_security_bin() { printf '%s\n' "${GC_SECURITY_BIN:-/usr/bin/security}"; }

unlock_keychain_service() { printf '%s\n' "${GC_KEYCHAIN_SERVICE:-dev.groundcrew.store-key}"; }

unlock_keychain_account() { printf 'groundcrew-%s\n' "$(unlock_inst_id)"; }

has_mac_keychain() {
  [ "$(unlock_os)" = Darwin ] && [ -x "$(unlock_security_bin)" ]
}

mac_keychain_put() {
  unlock_valid_hex "$1" || return 1
  sec="$(unlock_security_bin)"
  svc="$(unlock_keychain_service)"
  acct="$(unlock_keychain_account)"
  # Pass the key on stdin to `security -i`, never as a CLI argument.
  # -T /usr/bin/security restricts non-interactive reads to built-in security.
  if [ -n "${GC_KEYCHAIN_FILE:-}" ]; then
    printf 'add-generic-password -U -s "%s" -a "%s" -T /usr/bin/security -w "%s" "%s"\n' \
      "$svc" "$acct" "$1" "$GC_KEYCHAIN_FILE" | "$sec" -i >/dev/null
  else
    printf 'add-generic-password -U -s "%s" -a "%s" -T /usr/bin/security -w "%s"\n' \
      "$svc" "$acct" "$1" | "$sec" -i >/dev/null
  fi
}

# mac_keychain_is_unlocked returns 0 if the target macOS keychain is unlocked
# and 1 if it is locked, without ever triggering an interactive unlock dialog.
# Calling `/usr/bin/security find-generic-password -w` directly on a locked
# keychain inside a macOS GUI (Aqua) LaunchAgent pops up a blocking dialog.
mac_keychain_is_unlocked() {
  [ "${GC_SECURITY_BIN:-/usr/bin/security}" = /usr/bin/security ] || return 0
  [ -x /usr/bin/osascript ] || return 0
  st="$(GC_KC_CHECK_PATH="${GC_KEYCHAIN_FILE:-}" /usr/bin/osascript -l JavaScript -e '
    ObjC.import("Security");
    ObjC.import("Foundation");
    var env = $.NSProcessInfo.processInfo.environment;
    var p = ObjC.unwrap(env.objectForKey("GC_KC_CHECK_PATH")) || "";
    var st = Ref();
    var rc;
    if (p) {
      var kc = Ref();
      rc = $.SecKeychainOpen(p, kc);
      if (rc === 0) rc = $.SecKeychainGetStatus(kc[0], st);
    } else {
      rc = $.SecKeychainGetStatus(null, st);
    }
    if (rc !== 0) { "unknown"; } else { ((st[0] & 1) === 1) ? "unlocked" : "locked"; }
  ' 2>/dev/null || echo "unknown")"
  case "$st" in
    locked) return 1 ;;
    *) return 0 ;;
  esac
}

mac_keychain_get() {
  if ! mac_keychain_is_unlocked; then
    echo "macOS keychain is locked (User interaction is not allowed)." >&2
    return 1
  fi
  sec="$(unlock_security_bin)"
  svc="$(unlock_keychain_service)"
  acct="$(unlock_keychain_account)"
  if [ -n "${GC_KEYCHAIN_FILE:-}" ]; then
    "$sec" find-generic-password -s "$svc" -a "$acct" -w "$GC_KEYCHAIN_FILE" </dev/null
  else
    "$sec" find-generic-password -s "$svc" -a "$acct" -w </dev/null
  fi
}

mac_keychain_delete() {
  sec="$(unlock_security_bin)"
  svc="$(unlock_keychain_service)"
  acct="$(unlock_keychain_account)"
  if [ -n "${GC_KEYCHAIN_FILE:-}" ]; then
    "$sec" delete-generic-password -s "$svc" -a "$acct" "$GC_KEYCHAIN_FILE" </dev/null >/dev/null 2>&1 || true
  else
    "$sec" delete-generic-password -s "$svc" -a "$acct" </dev/null >/dev/null 2>&1 || true
  fi
}

unlock_systemd_creds_bin() { printf '%s\n' "${GC_SYSTEMD_CREDS_BIN:-systemd-creds}"; }

unlock_tpm_cred_file() {
  printf '%s/store-key-%s.cred\n' "${GC_TPM_CRED_DIR:-/etc/groundcrew}" "$(unlock_inst_id)"
}

unlock_tpm_cred_name() {
  printf 'groundcrew-store-key-%s\n' "$(unlock_inst_id)"
}

# has_linux_tpm is true ONLY when Linux has a real TPM2 device and systemd-creds
# confirms TPM2 support (never falls back to host key on disk).
has_linux_tpm() {
  [ "$(unlock_os)" = Linux ] || return 1
  sc="$(unlock_systemd_creds_bin)"
  command -v "$sc" >/dev/null 2>&1 || return 1
  if [ -z "${GC_FAKE_TPM:-}" ]; then
    [ -c /dev/tpmrm0 ] || [ -c /dev/tpm0 ] || return 1
  fi
  "$sc" has-tpm2 -q >/dev/null 2>&1
}

unlock_root_cmd() {
  if [ "$(id -u)" = 0 ] || [ -n "${GC_TPM_NO_SUDO:-}" ]; then
    "$@"
  elif command -v sudo >/dev/null 2>&1; then
    sudo "$@"
  else
    "$@"
  fi
}

linux_tpm_put() {
  unlock_valid_hex "$1" || return 1
  sc="$(unlock_systemd_creds_bin)"
  cred="$(unlock_tpm_cred_file)"
  cname="$(unlock_tpm_cred_name)"
  unlock_root_cmd mkdir -p "$(dirname "$cred")"
  unlock_root_cmd chmod 0700 "$(dirname "$cred")"
  printf '%s\n' "$1" | unlock_root_cmd "$sc" encrypt --with-key=tpm2 --name="$cname" - "$cred.new" >/dev/null
  unlock_root_cmd chmod 0600 "$cred.new"
  unlock_root_cmd mv "$cred.new" "$cred"
}

linux_tpm_get() {
  sc="$(unlock_systemd_creds_bin)"
  cred="$(unlock_tpm_cred_file)"
  cname="$(unlock_tpm_cred_name)"
  [ -r "$cred" ] || [ "$(id -u)" != 0 ] || return 1
  unlock_root_cmd "$sc" decrypt --name="$cname" "$cred" - </dev/null
}

linux_tpm_delete() {
  cred="$(unlock_tpm_cred_file)"
  [ ! -e "$cred" ] || unlock_root_cmd rm -f "$cred" 2>/dev/null || true
}

unlock_host_source() {
  if has_mac_keychain; then
    echo "mac_keychain"
  elif has_linux_tpm; then
    echo "linux_tpm"
  fi
}

# host_store_and_verify stores hex key $1 in the host's secure storage ($2) and
# reads it back byte-for-byte before returning 0.
host_store_and_verify() {
  case "$2" in
    mac_keychain)
      mac_keychain_put "$1" || return 1
      got="$(mac_keychain_get 2>/dev/null | tr -d '\r\n')" || return 1
      [ "$got" = "$1" ] || return 1
      ;;
    linux_tpm)
      linux_tpm_put "$1" || return 1
      got="$(linux_tpm_get 2>/dev/null | tr -d '\r\n')" || return 1
      [ "$got" = "$1" ] || return 1
      ;;
    *) return 1 ;;
  esac
}

unlock_launchagent_plist() {
  printf '%s/dev.groundcrew.unlock.%s.plist\n' "${GC_LAUNCH_AGENTS_DIR:-$HOME/Library/LaunchAgents}" "$(unlock_inst_id)"
}

install_unlock_service() {
  id="$(unlock_inst_id)"
  case "$1" in
    mac_keychain)
      plist="$(unlock_launchagent_plist)"
      # macOS gives the service its own PATH. The docker of OrbStack or Docker Desktop can be
      # only in the home folder.
      path=/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
      at="$(command -v docker || true)"
      case "$at" in /*) case ":$path:" in *":${at%/*}:"*) ;; *) path="$path:${at%/*}" ;; esac ;; esac
      mkdir -p "$(dirname "$plist")"
      cat > "$plist.new" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>dev.groundcrew.unlock.$id</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/sh</string>
    <string>$PWD/scripts/groundcrew</string>
    <string>unlock</string>
    <string>--service</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>$path</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>StartInterval</key>
  <integer>30</integer>
</dict>
</plist>
EOF
      chmod 0644 "$plist.new"
      mv "$plist.new" "$plist"
      if [ -z "${GC_SKIP_SERVICE_LOAD:-}" ] && command -v launchctl >/dev/null 2>&1; then
        uid="$(id -u)"
        launchctl bootout "gui/$uid" "$plist" >/dev/null 2>&1 || true
        launchctl bootstrap "gui/$uid" "$plist" >/dev/null 2>&1 || launchctl load -w "$plist" >/dev/null 2>&1 || true
      fi
      ;;
    linux_tpm)
      udir="${GC_SYSTEMD_DIR:-/etc/systemd/system}"
      svc="$udir/groundcrew-unlock-$id.service"
      tmr="$udir/groundcrew-unlock-$id.timer"
      unlock_root_cmd mkdir -p "$udir"
      tmp_s="$(mktemp "${TMPDIR:-/tmp}/gc-unlock-svc.XXXXXX")"
      tmp_t="$(mktemp "${TMPDIR:-/tmp}/gc-unlock-tmr.XXXXXX")"
      cat > "$tmp_s" <<EOF
[Unit]
Description=Groundcrew secret store unlock ($id)
After=docker.service

[Service]
Type=oneshot
ExecStart=/bin/sh "$PWD/scripts/groundcrew" unlock --service
EOF
      cat > "$tmp_t" <<EOF
[Unit]
Description=Check and unlock Groundcrew secret store ($id)

[Timer]
OnBootSec=10s
OnUnitActiveSec=30s
Unit=groundcrew-unlock-$id.service

[Install]
WantedBy=timers.target
EOF
      unlock_root_cmd cp "$tmp_s" "$svc"
      unlock_root_cmd cp "$tmp_t" "$tmr"
      rm -f "$tmp_s" "$tmp_t"
      if [ -z "${GC_SKIP_SERVICE_LOAD:-}" ] && command -v systemctl >/dev/null 2>&1; then
        unlock_root_cmd systemctl daemon-reload >/dev/null 2>&1 || true
        unlock_root_cmd systemctl enable --now "groundcrew-unlock-$id.timer" >/dev/null 2>&1 || true
      fi
      ;;
  esac
}

remove_unlock_service() {
  id="$(unlock_inst_id)"
  rm -f .unlock-move .unlock-failed
  plist="$(unlock_launchagent_plist)"
  if [ -f "$plist" ]; then
    if [ -z "${GC_SKIP_SERVICE_LOAD:-}" ] && command -v launchctl >/dev/null 2>&1; then
      launchctl bootout "gui/$(id -u)" "$plist" >/dev/null 2>&1 || launchctl unload "$plist" >/dev/null 2>&1 || true
    fi
    rm -f "$plist"
  fi
  udir="${GC_SYSTEMD_DIR:-/etc/systemd/system}"
  svc="$udir/groundcrew-unlock-$id.service"
  tmr="$udir/groundcrew-unlock-$id.timer"
  if [ -f "$svc" ] || [ -f "$tmr" ]; then
    if [ -z "${GC_SKIP_SERVICE_LOAD:-}" ] && command -v systemctl >/dev/null 2>&1; then
      unlock_root_cmd systemctl disable --now "groundcrew-unlock-$id.timer" >/dev/null 2>&1 || true
    fi
    unlock_root_cmd rm -f "$svc" "$tmr" 2>/dev/null || true
    if [ -z "${GC_SKIP_SERVICE_LOAD:-}" ] && command -v systemctl >/dev/null 2>&1; then
      unlock_root_cmd systemctl daemon-reload >/dev/null 2>&1 || true
    fi
  fi
  if [ "${1:-}" = --delete-data ]; then
    ! has_mac_keychain || mac_keychain_delete
    linux_tpm_delete
  fi
}

unlock_json_bool() {
  case "$1" in
    *"\"$2\":true"*) return 0 ;;
    *) return 1 ;;
  esac
}

unlock_json_str() {
  printf '%s' "$1" | sed -n "s/.*\"$2\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p"
}

unlock_read_hidden() {
  printf '%s' "$1" >&2
  if [ -t 0 ] && command -v stty >/dev/null 2>&1; then
    stty -echo </dev/tty 2>/dev/null || true
    IFS= read -r secret_val </dev/tty || secret_val=""
    stty echo </dev/tty 2>/dev/null || true
    printf '\n' >&2
  else
    IFS= read -r secret_val || secret_val=""
  fi
}

# move_runs is true when the process $1 is a command of Groundcrew. After a restart of the
# computer, a different program can have the number.
move_runs() {
  if [ -d /proc/self ]; then
    tr '\0' ' ' 2>/dev/null < "/proc/$1/cmdline"
  else
    ps -o args= -p "$1" 2>/dev/null
  fi | grep -q 'groundcrew\|unlock'
}

# unlock_finish_step runs container/compose-side Steps 4 & 5 (OpenConnector
# rotation, broker finalize, verified deletion of secrets/ plain files). The unlock
# service does them too after a power loss, so only one command at a time does them.
# With "now", it does not wait for a different command.
unlock_finish_step() {
  tries=0
  # The link has the number of the process: it is there from its first moment.
  until ln -s "$$" .unlock-move 2>/dev/null; do
    pid="$(readlink .unlock-move 2>/dev/null)" || continue
    if [ -z "$(find .unlock-move -prune -mmin -10 2>/dev/null)" ] || ! move_runs "$pid"; then
      rm -f .unlock-move
      continue
    fi
    [ "${1:-}" != now ] || return 0
    tries=$((tries + 1))
    [ "$tries" -le 90 ] || die "A different command finishes the move of the keys. Run this command again in some minutes."
    sleep 2
  done
  finish_code=0
  (unlock_finish_run) || finish_code=$?
  rm -f .unlock-move
  [ "$finish_code" = 0 ] || exit "$finish_code"
}

unlock_finish_run() {
  if [ -n "${container:-}" ]; then
    in_container unlock-finish
    [ "$code" = 0 ] || die "Could not finish moving the keys off the disk."
  elif is_release; then
    in_folder unlock-finish || die "Could not finish moving the keys off the disk."
  else
    sh scripts/onboard.sh unlock-finish || die "Could not finish moving the keys off the disk."
  fi
}

# host_save_key saves the key of the open store in the secure storage $1 and tells the
# broker. The key stays the same, so a recovery code stays correct.
host_save_key() {
  cur="$(in_broker /usr/local/bin/sandbox-broker unlock-key </dev/null 2>/dev/null | tr -d '\r\n')" || return 1
  host_store_and_verify "$cur" "$1" || return 1
  printf '%s\n' "$cur" | in_broker_i /usr/local/bin/sandbox-broker unlock --source "$1" >/dev/null
}

# host_has_key is true when the key in the secure storage $1 opens the store that is open.
host_has_key() {
  case "$1" in
    mac_keychain) cur="$(mac_keychain_get 2>/dev/null | tr -d '\r\n')" ;;
    *) cur="$(linux_tpm_get 2>/dev/null | tr -d '\r\n')" ;;
  esac
  unlock_valid_hex "$cur" && printf '%s\n' "$cur" | in_broker_i /usr/local/bin/sandbox-broker unlock --source "$1" >/dev/null 2>&1
}

# host_unlock_auto runs automatically on the real host at the end of install /
# update when Mac Keychain or Linux TPM is available.
host_unlock_auto() {
  if [ -z "${GC_TEST_UNLOCK:-}" ] && [ -f "${GC_CONTAINER_MARK:-/.dockerenv}" ]; then
    return 0
  fi
  src="$(unlock_host_source)"
  [ -n "$src" ] || return 0
  host_unlock --setup --auto || true
}

# host_unlock implements:
#   groundcrew unlock [--setup] [--auto] [--passphrase] [--recovery] [--service] [--remove-service]
host_unlock() {
  u_setup=0 u_auto=0 u_pass=0 u_rec=0 u_svc=0 u_rem=0
  while [ $# -gt 0 ]; do
    case "$1" in
      --setup) u_setup=1 ;;
      --auto) u_auto=1 ;;
      --passphrase) u_pass=1 ;;
      --recovery) u_rec=1 ;;
      --service) u_svc=1 ;;
      --remove-service) u_rem=1 ;;
      *) usage_error "usage: groundcrew unlock [--setup] [--passphrase] [--recovery]" ;;
    esac
    shift
  done

  if [ "$u_rem" = 1 ]; then
    remove_unlock_service
    echo "Removed the unlock service."
    return 0
  fi

  find_container
  if [ -n "$container_down" ]; then
    [ "$u_svc" = 0 ] || return 0
    die "$container_down"
  fi

  if [ "$u_svc" = 1 ]; then
    # Silent background daemon tick: exit 0 quickly if broker is stopped or already unlocked.
    if is_release; then
      [ -n "$(broker_container)" ] || return 0
    else
      use_compose_files
      [ -n "$(broker_container)" ] || return 0
    fi
    st="$(in_broker /usr/local/bin/sandbox-broker unlock-status </dev/null 2>/dev/null)" || return 0
    if unlock_json_bool "$st" host_save; then
      # After a recovery code or an empty store, only the memory has the key.
      src="$(unlock_host_source)"
      [ -z "$src" ] || host_save_key "$src" || true
      return 0
    fi
    mode="$(unlock_json_str "$st" mode)"
    if ! unlock_json_bool "$st" locked; then
      # A move that stopped in the middle, for example after a power loss. OpenConnector
      # can be stopped then. After a failure, the next try is one hour later.
      case "$mode" in mac_keychain | linux_tpm) ;; *) return 0 ;; esac
      unlock_json_bool "$st" on_disk && [ -z "$(find .unlock-failed -mmin -60 2>/dev/null)" ] || return 0
      if (unlock_finish_step now) >/dev/null; then rm -f .unlock-failed; else : > .unlock-failed; fi
      return 0
    fi
    case "$mode" in
      passphrase | needs_setup) return 0 ;;
    esac
    src="$(unlock_host_source)"
    [ -n "$src" ] || return 0
    err_file="$(mktemp "${TMPDIR:-/tmp}/gc-unlock-err.XXXXXX")"
    got=""
    if [ "$src" = mac_keychain ]; then
      got="$(mac_keychain_get 2>"$err_file" | tr -d '\r\n')" || got=""
    else
      got="$(linux_tpm_get 2>"$err_file" | tr -d '\r\n')" || got=""
    fi
    err_txt="$(head -n 1 "$err_file" 2>/dev/null || true)"
    rm -f "$err_file"
    if unlock_valid_hex "$got"; then
      printf '%s\n' "$got" | in_broker_i /usr/local/bin/sandbox-broker unlock --source "$src" >/dev/null 2>&1 || true
    else
      ecode="keychain_refused"
      if [ "$src" = linux_tpm ]; then
        ecode="tpm_failed"
      else
        case "$err_txt" in
          *"could not be found"*) ecode="keychain_missing" ;;
        esac
      fi
      in_broker /usr/local/bin/sandbox-broker unlock-host-status --error "$ecode" --detail "$err_txt" </dev/null >/dev/null 2>&1 || true
    fi
    return 0
  fi

  check_broker
  st="$(in_broker /usr/local/bin/sandbox-broker unlock-status </dev/null 2>/dev/null)" || die "The broker did not answer unlock-status."
  mode="$(unlock_json_str "$st" mode)"
  src="$(unlock_host_source)"

  if [ "$u_rec" = 1 ]; then
    unlock_read_hidden "Recovery code: "
    [ -n "$secret_val" ] || die "No recovery code given."
    if [ -n "$src" ]; then
      recovered="$(printf '%s\n' "$secret_val" | in_broker_i /usr/local/bin/sandbox-broker unlock --recovery --return-key)" ||
        die "Could not unlock with this recovery code."
      recovered="$(printf '%s' "$recovered" | tr -d '\r\n')"
      unlock_valid_hex "$recovered" || die "Broker did not return a valid master key."
      host_store_and_verify "$recovered" "$src" || die "Could not save the recovered key into $src."
      printf '%s\n' "$recovered" | in_broker_i /usr/local/bin/sandbox-broker unlock --source "$src" >/dev/null || true
      install_unlock_service "$src"
      echo "Groundcrew is unlocked and the key is saved on this computer ($src)."
    else
      printf '%s\n' "$secret_val" | in_broker_i /usr/local/bin/sandbox-broker unlock --recovery ||
        die "Could not unlock with this recovery code."
      echo "Groundcrew is unlocked."
    fi
    return 0
  fi

  if [ "$u_setup" = 1 ]; then
    # 1. Brand-new installation waiting for first-time key setup.
    if unlock_json_bool "$st" needs_setup; then
      if [ "$u_pass" = 0 ] && [ -n "$src" ]; then
        new_key="$(unlock_rand_hex)"
        host_store_and_verify "$new_key" "$src" || die "Could not store and verify the key in $src."
        install_unlock_service "$src"
        printf '%s\n' "$new_key" | in_broker_i /usr/local/bin/sandbox-broker unlock --init --source "$src" ||
          die "Could not initialize the broker secret store."
        echo "The secret store key is saved in $src (verified by reading it back)."
        return 0
      fi
      if [ "$u_auto" = 1 ]; then
        echo "This computer has no secure storage (Keychain or TPM). Open the portal to choose a passphrase."
        return 0
      fi
      unlock_read_hidden "Choose a passphrase (12 characters or more): "
      p1="$secret_val"
      [ "${#p1}" -ge 12 ] || die "Use 12 characters or more."
      unlock_read_hidden "Type the passphrase again: "
      [ "$p1" = "$secret_val" ] || die "The two passphrases do not match."
      printf '%s\n' "$p1" | in_broker_i /usr/local/bin/sandbox-broker unlock --passphrase-setup ||
        die "Could not save the passphrase."
      echo "The secret store is protected by your passphrase."
      return 0
    fi

    # 2. Existing installation with key on disk (or ephemeral after emptying store).
    if [ "$mode" = ephemeral ] && [ "$u_pass" = 0 ] && [ -n "$src" ]; then
      host_save_key "$src" || die "Could not save the key in $src."
      install_unlock_service "$src"
      echo "The key of the secret store is in $src."
      return 0
    fi
    if [ "$mode" = disk ] || [ "$mode" = ephemeral ] || [ "$mode" = unencrypted ]; then
      if [ "$u_pass" = 0 ] && [ -n "$src" ]; then
        new_key="$(unlock_rand_hex)"
        host_store_and_verify "$new_key" "$src" || die "Could not store and verify the new key in $src. Nothing was changed."
        if ! printf '%s\n' "$new_key" | in_broker_i /usr/local/bin/sandbox-broker unlock-rotate --begin --source "$src"; then
          die "Could not re-encrypt the secret store. The existing key on disk stays intact."
        fi
        # Before the first secret changes: after a power loss, the service gives the new key.
        install_unlock_service "$src"
        in_broker /usr/local/bin/sandbox-broker unlock-rotate --commit --source "$src" </dev/null ||
          die "Could not commit the key rotation."
        unlock_finish_step
        echo "The key is in $src and the plain files on the disk are deleted."
        return 0
      fi
      if [ "$u_auto" = 1 ]; then
        echo "This computer has no secure storage (Keychain or TPM). Open the portal or run 'groundcrew unlock --setup --passphrase' to move the key off the disk."
        return 0
      fi
      unlock_read_hidden "Choose a passphrase (12 characters or more): "
      p1="$secret_val"
      [ "${#p1}" -ge 12 ] || die "Use 12 characters or more."
      unlock_read_hidden "Type the passphrase again: "
      [ "$p1" = "$secret_val" ] || die "The two passphrases do not match."
      printf '%s\n' "$p1" | in_broker_i /usr/local/bin/sandbox-broker unlock --passphrase-setup ||
        die "Could not migrate the secret store to a passphrase."
      unlock_finish_step
      echo "The secret store is now protected by your passphrase and the plain files on the disk are deleted."
      return 0
    fi

    # 3. Already off disk: ensure unlock service is installed if host-managed.
    if [ -n "$src" ] && { [ "$mode" = mac_keychain ] || [ "$mode" = linux_tpm ]; }; then
      install_unlock_service "$src"
      # The folder of the installation moved, or a person deleted the entry.
      unlock_json_bool "$st" locked || host_has_key "$src" || host_save_key "$src" ||
        die "The key is not in $src, and it could not be saved there. Make a recovery code in the portal."
    fi
    # A move that stopped before its end: the old files are there still.
    if unlock_json_bool "$st" on_disk; then
      if unlock_json_bool "$st" locked; then
        [ "$u_auto" = 0 ] || return 0
        host_unlock
      fi
      unlock_finish_step
      echo "The plain files on the disk are deleted."
      return 0
    fi
    [ "$u_auto" = 1 ] || echo "The secret store key is already off the disk ($mode)."
    return 0
  fi

  # Regular `groundcrew unlock`: unlock a locked broker now.
  if ! unlock_json_bool "$st" locked; then
    echo "Groundcrew is already unlocked."
    return 0
  fi
  if unlock_json_bool "$st" needs_setup; then
    host_unlock --setup
    return $?
  fi
  if [ "$u_pass" = 1 ] || [ "$mode" = passphrase ]; then
    unlock_read_hidden "Passphrase: "
    [ -n "$secret_val" ] || die "No passphrase given."
    printf '%s\n' "$secret_val" | in_broker_i /usr/local/bin/sandbox-broker unlock --passphrase ||
      die "Could not unlock with this passphrase."
    echo "Groundcrew is unlocked."
    return 0
  fi
  [ -n "$src" ] || die "No secure storage on this computer. Use 'groundcrew unlock --passphrase' or 'groundcrew unlock --recovery'."
  got=""
  if [ "$src" = mac_keychain ]; then
    got="$(mac_keychain_get | tr -d '\r\n')" || die "Could not read the key from the macOS keychain. Unlock the keychain, or use 'groundcrew unlock --recovery'."
  else
    got="$(linux_tpm_get | tr -d '\r\n')" || die "Could not read the key from the Linux TPM. Use 'groundcrew unlock --recovery'."
  fi
  unlock_valid_hex "$got" || die "The key read from $src is not valid."
  printf '%s\n' "$got" | in_broker_i /usr/local/bin/sandbox-broker unlock --source "$src" ||
    die "The key in $src did not open the secret store."
  echo "Groundcrew is unlocked."
}
