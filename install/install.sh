#!/bin/sh
#
# install.sh: installs Groundcrew on this computer. It needs Docker and nothing else.
#
#   curl -fsSL https://ez2.dev/groundcrew/install.sh | sh
#   curl -fsSL https://ez2.dev/groundcrew/install.sh | sh -s -- --port 3300
#
# It writes the folder ~/.groundcrew and the command ~/.local/bin/groundcrew, and it
# starts the services in Docker. "groundcrew uninstall" takes it all away. When
# Groundcrew is here already, it completes or repairs the installation; "groundcrew
# update" gets a new version.
set -eu

release_url="${GC_RELEASE_URL:-https://ez2.dev/groundcrew/release.env}"
folder="$HOME/.groundcrew"

die() { echo "groundcrew: $*" >&2; exit 1; }

get() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --connect-timeout 10 --max-time 30 "$1" 2>&1
  else
    wget -q -T 30 -O - "$1" 2>&1
  fi
}

check_docker() {
  command -v docker >/dev/null 2>&1 ||
    die "Groundcrew needs Docker. Install it, then run the command again. Linux: https://docs.docker.com/engine/install  Mac: https://orbstack.dev"
  host="${DOCKER_HOST:-$(docker context inspect -f '{{.Endpoints.docker.Host}}' 2>/dev/null || true)}"
  case "$host" in tcp://* | ssh://* | http*) die "Docker is on a different computer ($host). Run this command on that computer." ;; esac
  if ! arch="$(docker version --format '{{.Server.Arch}}' 2>&1)"; then
    case "$arch" in
      *"permission denied"*) die "Your user cannot use Docker. Add it to the group docker: sudo usermod -aG docker $(id -un)
Then sign out and in again, and run the command again." ;;
      *"annot connect"* | *"no such file"* | *refused*) die "Docker does not run. Start it, then run the command again." ;;
      *) die "Docker does not answer: $(printf '%s\n' "$arch" | tail -n 1)" ;;
    esac
  fi
  case "$arch" in amd64 | arm64) ;; *) die "There are no images for the processor $arch. Groundcrew needs amd64 or arm64." ;; esac
}

# one_container prints the name of the container that has all of Groundcrew, or nothing.
# Each container of our setup image that has no arguments is one.
one_container() {
  if [ -n "${GC_CONTAINER:-}" ]; then
    echo "$GC_CONTAINER"
    return
  fi
  names="" first=""
  for c in $(docker ps -a -q --filter label=groundcrew.image=setup); do
    names="$names$(docker inspect -f '{{len .Config.Cmd}} {{.Name}}' "$c" | sed -n 's|^0 /| |p')"
    first="${first:-${names# }}"
  done
  case "${names# }" in
    *" "*) die "This Docker has more than one container with Groundcrew:$names. Select the one for the command groundcrew, for example: curl -fsSL https://ez2.dev/groundcrew/install.sh | GC_CONTAINER=$first sh" ;;
  esac
  echo "${names# }"
}

# only_command stops when the folder has more than the command. A direct installation
# that was uninstalled leaves its keys here, and its data has no use without them.
only_command() {
  [ -e "$folder/.env" ] || [ -e "$folder/secrets" ] || return 0
  die "The folder $folder has the settings and the keys of a direct installation. The command for the container $1 needs this folder. To keep them, move the folder first: mv \"$folder\" \"$folder.old\""
}

# use_container installs only the command groundcrew, for the container $1.
use_container() {
  only_command "$1"
  [ "$(docker inspect -f '{{.State.Running}}' "$1")" = true ] || docker start "$1" >/dev/null || die "The container $1 does not start."
  mkdir -p "$folder"
  chmod 0700 "$folder"
  # Not with a pipe: some versions of tar have no fault when nothing comes.
  if ! { docker exec "$1" gc-setup command-files > "$folder/command.tar" && tar -x -f "$folder/command.tar" -C "$folder"; }; then
    rm -f "$folder/command.tar"
    die "The container $1 does not give the command groundcrew. The line above tells the cause."
  fi
  rm "$folder/command.tar"
  echo "GC_CONTAINER=$1" > "$folder/release.env"
}

# run_container starts one container with all of Groundcrew. A direct installation needs
# a port at an address in the network of Docker. Docker Desktop does not give that.
run_container() {
  image="$1" port="$2"
  only_command groundcrew
  echo "This is Docker Desktop. All of Groundcrew goes into one container, which has its own Docker engine."
  page="${port:-3200}" macs=8093
  while ! fault="$(docker run -d --name groundcrew --privileged --restart unless-stopped \
    -p "127.0.0.1:$page:$page" -e "GC_PAGE_PORT=$page" -p "$macs:$macs" -e "GC_MACOS_PORT=$macs" \
    -v groundcrew:/data "$image" 2>&1)"; do
    case "$fault" in
      *":$page"*"allocated"* | *":$page"*"in use"* | *":$page"*"not available"*)
        docker rm groundcrew >/dev/null 2>&1 || true
        [ -z "$port" ] || die "The port $port is in use on this computer. Choose a different one."
        page=$((page + 1)) ;;
      *":$macs"*"allocated"* | *":$macs"*"in use"* | *":$macs"*"not available"*)
        docker rm groundcrew >/dev/null 2>&1 || true
        macs=$((macs + 1)) ;;
      *) die "The container does not start: $(printf '%s\n' "$fault" | tail -n 1)" ;;
    esac
    [ "$page" -lt 3220 ] || [ -n "$port" ] || die "The ports 3200 to 3219 are in use."
    [ "$macs" -lt 8113 ] || die "The ports 8093 to 8112 are in use."
  done
}

main() {
  check_docker
  one=""
  # The command can be for a container that is not there any more. Then this starts again.
  gone="$(sed -n 's/^GC_CONTAINER=//p' "$folder/release.env" 2>/dev/null || true)"
  if [ -n "$gone" ] && ! docker container inspect -f '{{index .Config.Labels "groundcrew.image"}}' "$gone" >/dev/null 2>&1; then
    rm "$folder/release.env"
  fi
  # The settings that an uninstall kept are those of a direct installation. So a container
  # that is there too is a second Groundcrew.
  if [ ! -f "$folder/release.env" ] && { [ -n "${GC_CONTAINER:-}" ] || [ ! -f "$folder/.env" ]; }; then
    one="$(one_container)" || exit 1
    [ -z "$one" ] || use_container "$one"
  fi
  if [ ! -f "$folder/release.env" ]; then
    release="$(get "$release_url")" ||
      die "The newest version is not known: $(printf '%s\n' "$release" | tail -n 1 | sed 's/^curl: ([0-9]*) //')"
    image="$(printf '%s\n' "$release" | sed -n 's/^GC_SETUP_IMAGE=\([A-Za-z0-9.\/:_-]*@sha256:[0-9a-f]\{64\}\)$/\1/p')"
    [ -n "$image" ] || die "The newest version is not known: $release_url has a different content."

    here=1
    if ! docker image inspect "$image" >/dev/null 2>&1; then
      here=0
      echo "Groundcrew $(printf '%s\n' "$release" | sed -n 's/^GC_VERSION=\([0-9.]*\)$/\1/p') downloads."
      docker pull -q "$image" >/dev/null || die "The registry does not answer. The line above tells the cause."
    fi
    kept=""
    [ ! -f "$folder/.env" ] || kept=1
    if ! docker run --rm -v /var/run/docker.sock:/var/run/docker.sock -e GC_FOLDER="$folder" -e "GC_KEPT=$kept" "$image" check; then
      [ "$here" = 1 ] || docker rmi "$image" >/dev/null 2>&1 || true
      exit 1
    fi
    case "$(docker info --format '{{.OperatingSystem}}' 2>/dev/null)" in
      *"Docker Desktop"*)
        port=""
        if [ $# -gt 0 ]; then
          case "$1:$#:${2:-}" in --port:2:*[!0-9]* | --port:2: | --port:1:) ;; --port:2:*) port="$2" ;; esac
          [ -n "$port" ] || die "usage: install.sh [--port N]"
          shift 2
        fi
        run_container "$image" "$port"
        use_container groundcrew
        exec sh "$folder/scripts/groundcrew" install ;;
    esac
    # This user makes the folder. If not, Docker makes it, and it belongs to root.
    mkdir -p "$folder"
    chmod 0700 "$folder"
    docker run --rm -v /var/run/docker.sock:/var/run/docker.sock -v "$folder:$folder" -e GC_FOLDER="$folder" "$image" files
  fi
  exec sh "$folder/scripts/groundcrew" install "$@"
}

# The shell reads this script from a pipe. So nothing runs before the last line is
# here, and no command below reads the pipe.
main "$@" </dev/null
