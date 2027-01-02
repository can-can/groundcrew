# shellcheck shell=sh
#
# lib.sh: the functions that scripts/onboard.sh and scripts/groundcrew share.
# A script reads it with "." after it sets $script_name and goes to the
# repository root.
: "${script_name:?}"

die() { echo "$script_name: $*" >&2; exit 1; }

# alpine:3.22, for the small steps in a container
helper_image=alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f

# is_release is true in the folder of an installation that has no repository. Its
# images come ready from a registry (lib-release.sh).
is_release() { [ -f images.env ]; }

# env_value prints the value of the name $1 in .env.
env_value() { [ ! -f .env ] || sed -n "s/^$1=//p" .env | tail -n 1; }

# container is the name of the container that has all of Groundcrew, when this folder has
# only the command for it (install/install.sh). Empty: the services are in the Docker of
# this computer.
container="$([ ! -f release.env ] || sed -n 's/^GC_CONTAINER=//p' release.env)"
# container_folder is the path of this repository in $container (find_container in
# lib-host.sh). Empty: the container has a release, with its command groundcrew.
container_folder=""

# is_one is true in the container that has all of Groundcrew (install/start.sh).
is_one() { [ -f .groundcrew/one ]; }

# installed_version prints the version of this folder: its number, or the commit.
installed_version() {
  if is_release; then sed -n 's/^GC_VERSION=//p' images.env; else git rev-parse --short HEAD 2>/dev/null || true; fi
}

# own_command prints how a person calls the command groundcrew of this repository from
# each folder. It prints nothing when it knows no such command.
own_command() {
  if [ -f "${GC_CONTAINER_MARK:-/.dockerenv}" ]; then
    # Docker gives a container its short ID as the name.
    id="$(uname -n)"
    case "$id" in *[!0-9a-f]*) ;; ????????????) echo "docker exec $id groundcrew" ;; esac
    return 0
  fi
  file="$PWD/scripts/groundcrew" start=""
  # shellcheck disable=SC2088 # The shell of the person opens it.
  case "$file" in "${HOME:-/nowhere}"/*) start="~/" file="${file#"$HOME"/}" ;; esac
  case "$file" in
    *[\"\$\`\\\#\'!]*) ;; # these do not stay the same in .env and in each shell
    *[!A-Za-z0-9_./-]*) echo "sh $start\"$file\"" ;;
    *) echo "sh $start$file" ;;
  esac
}

# tell prints a command for the person. $1 is a command of onboard.sh, or "logs".
tell() {
  command="$(env_value GC_COMMAND)"
  if is_release || [ -n "$command" ]; then
    echo "${command:-groundcrew} $*"
  elif [ "$1" = logs ]; then
    shift
    echo "docker compose logs $*"
  else
    echo "sh scripts/onboard.sh $*"
  fi
}

# container_command FLAG WORDS...: runs the command groundcrew that is in $container. FLAG is
# one flag of "docker exec", or empty.
container_command() {
  flag="$1"
  shift
  if [ -n "$container_folder" ]; then
    set -- sh "$container_folder/scripts/groundcrew" "$@"
  else
    set -- groundcrew "$@"
  fi
  # shellcheck disable=SC2086 # No word, or one.
  docker exec $flag "$container" "$@"
}

# broker_container prints the ID of the broker container that runs, or nothing. The
# computer of a release has no Docker Compose.
broker_container() {
  if [ -n "$container" ]; then
    [ "$(docker inspect -f '{{.State.Running}}' "$container" 2>/dev/null)" != true ] || echo "$container"
  elif is_release; then
    docker ps -q --filter label=com.docker.compose.service=broker --filter label=com.docker.compose.oneoff=False \
      --filter "label=com.docker.compose.project.working_dir=$PWD" 2>/dev/null | head -n 1
  else
    docker compose ps -q broker 2>/dev/null || true
  fi
}

# in_broker runs a program in the broker container.
in_broker() {
  if [ -n "$container" ]; then container_command "" in-broker "$@"
  elif is_release; then docker exec "$(broker_container)" "$@"; else docker compose exec -T broker "$@"; fi
}

# in_broker_i runs a program in the broker container with stdin connected (for
# interactive code approval on a terminal).
in_broker_i() {
  if [ -n "$container" ]; then container_command -i in-broker-i "$@"
  elif is_release; then docker exec -i "$(broker_container)" "$@"; else docker compose exec -T broker "$@"; fi
}

# open_browser opens URL $1 in the desktop browser of this computer when this is
# not an SSH session. Returns 0 when it launched a browser.
open_browser() {
  [ -z "${SSH_CONNECTION:-}" ] || return 1
  if [ "$(uname -s)" = Darwin ] && command -v open >/dev/null 2>&1; then
    open "$1" >/dev/null 2>&1
  elif [ -n "${DISPLAY:-}${WAYLAND_DISPLAY:-}" ] && command -v xdg-open >/dev/null 2>&1; then
    xdg-open "$1" >/dev/null 2>&1
  else
    return 1
  fi
}

# page_port prints the port of the portal. The folder of the command for $container has no
# .env: there the port is a setting of the container, and with no answer of Docker it fails.
page_port() {
  if [ -n "$container" ] && [ -z "$container_folder" ]; then
    port="$(docker container inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$container" 2>/dev/null)" || return 1
    port="$(printf '%s\n' "$port" | sed -n 's/^GC_PAGE_PORT=//p' | tail -n 1)"
  else
    port="$(env_value GC_PAGE_PORT)"
  fi
  case "$port" in ""|*[!0-9]*) port=3200 ;; esac
  echo "$port"
}

# ssh_hint [PORT] tells how the browser of a different computer gets to the portal. The
# third field of SSH_CONNECTION is the address of this computer.
ssh_hint() {
  port="${1:-$(page_port)}"
  echo "From another computer, first run: ssh -N -L $port:127.0.0.1:$port ${GC_HOST_USER:-${USER:-$(id -un)}}@$(echo "$SSH_CONNECTION" | awk '{print $3}')"
}

# default_interface prints the network interface of the default route. It sends
# nothing.
default_interface() {
  if [ "$(uname -s)" = Darwin ]; then
    route -n get default 2>/dev/null | sed -n 's/^ *interface: *//p' | head -n 1
  else
    ip -4 route show default 2>/dev/null | sed -n 's/.* dev \([^ ]*\).*/\1/p' | head -n 1
  fi
}

# interface_addresses prints "interface address" for each IPv4 address.
interface_addresses() {
  if [ "$(uname -s)" = Darwin ]; then
    ifconfig 2>/dev/null | awk '
      /^[^ \t]/ { dev = $1; sub(/:$/, "", dev) }
      $1 == "inet" { print dev, $2 }'
  else
    ip -4 -o addr show 2>/dev/null | awk '$3 == "inet" { sub(/\/.*/, "", $4); print $2, $4 }'
  fi
}

# lan_list prints the LAN addresses of this computer, one on each line, the one of the
# default route first. A Mac joins with one of them. Networks of containers, VMs and
# VPNs do not count.
lan_list() {
  interface_addresses | awk -v first="$(default_interface)" '
    $1 ~ /^(lo|docker|br-|veth|virbr|bridge|vmnet|utun|tun|tap|wg|tailscale|zt|cni|flannel)/ { next }
    $2 !~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$/ || $2 ~ /^(127|169\.254)\./ || ($2 in seen) { next }
    { seen[$2] = 1; if ($1 == first) best = best $2 "\n"; else rest = rest $2 "\n" }
    END { printf "%s%s", best, rest }'
}

# cli_folder prints the first folder for the command that is in the PATH and
# that the person can write.
cli_folder() {
  for d in "$HOME/.local/bin" "$HOME/bin" /usr/local/bin; do
    case ":$PATH:" in *":$d:"*) ;; *) continue ;; esac
    if [ -d "$d" ] && [ -w "$d" ]; then
      printf '%s\n' "$d"
      return 0
    fi
  done
}

# install_launcher writes the launcher of the command groundcrew, and sets $file to its
# path. A launcher that is correct does not change.
install_launcher() {
  # These characters have a meaning between double quotes.
  path="$(printf '%s' "$PWD" | sed 's/[\\"$`]/\\&/g')"
  launcher="#!/bin/sh
exec sh \"$path/scripts/groundcrew\" \"\$@\""
  folder="$(cli_folder)"
  if [ -z "$folder" ]; then
    folder="$HOME/.local/bin"
    mkdir -p "$folder"
    case ":$PATH:" in
      *":$folder:"*) ;;
      *)
        echo "The folder of the command is not in your PATH. Run this line, and add it to the start file of your shell:"
        printf '%s\n' 'export PATH="$HOME/.local/bin:$PATH"' ;;
    esac
  fi
  file="$folder/groundcrew"
  if [ -e "$file" ] && ! grep -q '^exec sh ".*/scripts/groundcrew" "[$]@"$' "$file"; then
    die "$file is a different program. Move it, then run the command again."
  fi
  if [ ! -x "$file" ] || [ "$(cat "$file")" != "$launcher" ]; then
    printf '%s\n' "$launcher" > "$file"
    chmod 0755 "$file"
  fi
}

# remove_launcher removes the launchers of this folder.
remove_launcher() {
  for d in "$HOME/.local/bin" "$HOME/bin" /usr/local/bin; do
    ! grep -qxF "exec sh \"$PWD/scripts/groundcrew\" \"\$@\"" "$d/groundcrew" 2>/dev/null || rm -f "$d/groundcrew"
  done
}

# real_compose_files prints the compose files $1 of a container (with commas).
# After an update that went back, a container has the copies of the files in
# .groundcrew/running/. Then it prints the files that the copies come from.
real_compose_files() {
  case "$1" in
    */.groundcrew/running/*.yml*) tr '\n' ',' < .groundcrew/running/files | sed 's/,$//' ;;
    *) printf '%s\n' "$1" ;;
  esac
}

# use_compose_files sets COMPOSE_FILE to the compose files of the installation,
# so that a script does not make the broker again without a module
# (compose.macos.yml). It does nothing when the caller or .env sets the name.
# The list of the files comes from the label of the broker container, which can
# also be stopped. A container of "docker compose run" (oneoff) does not count.
# $compose_names gets the names of the files, or is empty. A script can set
# $compose_hint, the correction when a file is not there.
use_compose_files() {
  compose_names=""
  [ -z "${COMPOSE_FILE+set}" ] || return 0
  { [ ! -f .env ] || ! grep -q '^COMPOSE_FILE=' .env; } || return 0
  c="$(docker ps -a -q --filter label=com.docker.compose.service=broker \
    --filter label=com.docker.compose.oneoff=False \
    --filter "label=com.docker.compose.project.working_dir=$PWD" 2>/dev/null | head -n 1)"
  [ -n "$c" ] || return 0
  label="$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.config_files"}}' "$c" 2>/dev/null || true)"
  label="$(real_compose_files "$label")"
  case "$label" in ""|"$PWD/compose.yml") return 0 ;; esac
  files=""
  set -f
  old_ifs="$IFS"
  IFS=,
  for path in $label; do
    [ -f "$path" ] || die "The broker was started with a compose file that is not there now: $path. ${compose_hint:-Set COMPOSE_FILE} and run the command again."
    files="$files${files:+:}$path"
    compose_names="$compose_names ${path##*/}"
  done
  IFS="$old_ifs"
  set +f
  export COMPOSE_FILE="$files"
}

# The skill groundcrew for the coding agent of the person: its text, and its two scripts.
skill_scripts="api.sh send.sh"
skill_file=skills/groundcrew/SKILL.md
claude_skill="${HOME-}/.claude/$skill_file"
codex_skill="${HOME-}/.codex/$skill_file"

# skill_version prints the value of "version:" in the front matter of the file
# $1, or nothing.
skill_version() {
  [ ! -f "$1" ] || awk '
    NR == 1 { if ($0 != "---") exit; next }
    $0 == "---" { exit }
    sub(/^version:[ \t]*/, "") { print; exit }' "$1"
}

# report_client tells the broker which command and which skill are on this
# computer, for the Start page. A failure is not an error of the command. So it
# runs in a subshell, where "die" ends only the report.
report_client() {
  commit="$(installed_version)"
  installed="$claude_skill"
  [ -f "$installed" ] || installed="$codex_skill"
  (
    use_compose_files
    in_broker /usr/local/bin/groundcrew report-client \
      --cli "${commit:-dev}" --skill "$(skill_version "$installed")" \
      --skill-current "$(skill_version "$skill_file")"
  ) </dev/null >/dev/null 2>&1 || true
}
