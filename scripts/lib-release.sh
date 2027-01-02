# shellcheck shell=sh
# shellcheck disable=SC2034,SC2154 # onboard.sh and lib-update.sh share names with it.
#
# lib-release.sh: the part of scripts/onboard.sh for a release folder: the folder of an
# installation that has no repository (images.env is there). The script then runs in a
# container of the setup image. It gets each image from its address in images.env,
# and gives it the name that a build has. So the update and the return to the old
# version are the same for the two ways.
#
# The folder .groundcrew/ has more files then:
#   lock.file   one install or update at a time
#   images      the images that came: "NAME ADDRESS ID"
#   sandbox     the sandbox image: "KEY NUMBER ID", and the programs that did not come
#               at the last try: "NAME=missing", or "NAME=old" for its old version
#   programs/   the downloads of the programs of other companies
: "${script_name:?}"

docker_socket=/var/run/docker.sock
sandbox_name="${sandbox_image%:*}"

if is_release; then
  # shellcheck source=/dev/null
  . ./images.env
  # Compose tells only its faults. The person sees the steps of this script.
  export COMPOSE_PROGRESS=quiet
fi

# set_env gives the name $1 the value $2 in .env. The owner of the file stays.
set_env() {
  [ "$(env_value "$1")" != "$2" ] || return 0
  { [ ! -f .env ] || grep -v "^$1=" .env || true; echo "$1=$2"; } > .env.new
  cat .env.new > .env
  rm -f .env.new
}

sha12() { sha256sum | cut -c 1-12; }

engine_arch() { docker version --format '{{.Server.Arch}}'; }

# ---- Images ----

# other_images prints the addresses of the official images in the file $1.
other_images() { sed -n 's/.*image[: =]*"*\([a-z0-9./-]*@sha256:[0-9a-f]*\).*/\1/p' "$1" | sort -u; }

# adapter_address prints the address of the image of the adapter $1.
adapter_address() { sed -n "s/^GC_IMAGE_$(printf %s "$1" | tr 'a-z-' 'A-Z_')=//p" images.env; }

# service_images prints the images that the services need, as NAME=ADDRESS.
service_images() {
  echo "$broker_image=$GC_IMAGE_BROKER"
  echo "$relay_image=$GC_IMAGE_RELAY"
  echo "$artifacts_image=$GC_IMAGE_ARTIFACTS"
  { other_images compose.yml; ! tunnel_added || other_images "$tunnel_file"; } | sed 's/\(.*\)/\1=\1/'
  for name in $(platforms); do echo "groundcrew-$name-adapter:dev=$(adapter_address "$name")"; done
}

# own_image prints the image of this container: the setup image.
own_image() { docker inspect -f '{{.Config.Image}}' "$(uname -n)" 2>/dev/null || true; }

# sandbox_images prints the images that only a sandbox needs.
sandbox_images() {
  echo "$execd_image=$GC_IMAGE_EXECD"
  other_images opensandbox/sandbox.toml | sed 's/\(.*\)/\1=\1/'
}

# image_there is true when the image $1 (NAME=ADDRESS) is there and in our list. The
# uninstall deletes the images of the list.
#
# An image of a different company can be there with no line in the list. When we asked for
# it, Docker stopped after it came: we get it again, which takes a moment. When we did
# not, it was there before this installation, and it stays at the uninstall.
image_there() {
  there="$(image_id "${1%%=*}")" || return 1
  ! grep -qxF "${1%%=*} ${1#*=} $there" "$state_dir/images" 2>/dev/null || return 0
  [ "${1%%=*}" = "${1#*=}" ] && ! grep -qxF "${1#*=}" "$state_dir/asked" 2>/dev/null
}

# ask_image writes that we get the image from the address $1.
ask_image() {
  mkdir -p "$state_dir"
  grep -qxF "$1" "$state_dir/asked" 2>/dev/null || echo "$1" >> "$state_dir/asked"
}

images_there() {
  for pair in "$@"; do image_there "$pair" || return 1; done
}

# note_image writes that the image $1 came from the address $2.
note_image() {
  line="$1 $2 $(image_id "$1")"
  grep -qxF "$line" "$state_dir/images" 2>/dev/null || echo "$line" >> "$state_dir/images"
}

# get_helper gets the image for the small steps.
get_helper() {
  ! image_id "$helper_image" >/dev/null || return 0
  ask_image "$helper_image"
  docker pull -q "$helper_image" >/dev/null || die "The registry does not answer. The lines above tell the cause."
  note_image "$helper_image" "$helper_image"
}

# pull_once gets the image $1, and writes the bytes that are there to $2.bytes. The
# Docker API tells the bytes; "docker pull" tells them only on a terminal. It prints
# the cause when the image does not come.
pull_once() {
  curl -sS -N --unix-socket "$docker_socket" -X POST "http://docker/images/create?fromImage=${1%@*}&tag=${1#*@}" 2>&1 |
    awk -v image="$1" -v out="$2.bytes" '
      function value(name) {
        if (!match($0, "\"" name "\":\"([^\"\\\\]|\\\\.)*\"")) return ""
        return substr($0, RSTART + length(name) + 4, RLENGTH - length(name) - 5)
      }
      FILENAME == "layers.txt" { if ($2 == image) size[$3] = $4; next }
      /^curl: / { cause = $0 }
      /"message":/ { cause = value("message") }
      { id = value("id") }
      !(id in size) { next }
      {
        n = 0
        if (value("status") == "Downloading") {
          if (match($0, /"current":[0-9]+/)) n = substr($0, RSTART + 10, RLENGTH - 10) + 0
        } else if (value("status") ~ /^(Already exists|Verifying Checksum|Download complete|Extracting|Pull complete)$/) n = size[id] + 0
        if (n <= have[id] + 0) next
        sum += n - have[id]
        have[id] = n
        printf "%.0f\n", sum > out
        close(out)
      }
      END { gsub(/\\"/, "\"", cause); if (cause != "") print cause }' layers.txt -
}

# pull gets the image $1. After a fault of the network it tries again: the parts that
# are there stay. The cause of a failure goes to $2.cause.
pull() {
  tries=1
  while :; do
    cause="$(pull_once "$1" "$2")"
    [ -n "$cause" ] || ! image_id "$1" >/dev/null || return 0
    case "$cause" in *"not found"* | *unknown* | *denied* | *unauthorized* | *"no space left"*) tries=5 ;; esac
    [ "$tries" -lt 5 ] || break
    sleep $((tries * 5))
    tries=$((tries + 1))
  done
  echo "${cause:-the image did not come}" > "$2.cause"
  return 1
}

# downloaded prints the bytes of the download in the folder $1.
downloaded() {
  {
    cat "$1"/*.bytes 2>/dev/null
    [ ! -f "$1/programs" ] || cat "$state_dir"/programs/.downloads/* "$state_dir"/programs/usr/local/bin/* 2>/dev/null | wc -c
  } | awk '{ n += $1 } END { printf "%.0f\n", n }'
}

# tell_progress prints "$1: N%" for each new tenth of the $2 bytes, until the file
# $3/end is there. (A signal can get lost at the start of a process.) The file progress
# has the numbers for the portal.
tell_progress() {
  shown=-1
  while [ ! -f "$3/end" ]; do
    bytes="$(downloaded "$3")"
    echo "$bytes $2" > "$progress_file"
    tenth=$((bytes * 10 / $2))
    [ "$tenth" -lt 10 ] || tenth=9
    if [ "$tenth" -gt "$shown" ]; then
      shown="$tenth"
      echo "$1: $((tenth * 10))%"
    fi
    sleep 1
  done
}

# get_images gets the images $3... (NAME=ADDRESS) that are not there, all at the same
# time. $1 is the text for the progress. $2 has the names of the programs that come at
# the same time, or is empty; $program_results gets their results. The processes in the
# background do not keep the lock (9>&-).
get_images() {
  text="$1" with="$2"
  shift 2
  work="$(mktemp -d)"
  arch="$(engine_arch)"
  mkdir -p "$state_dir"
  pids="" n=0
  : > "$work/list"
  for pair in "$@"; do
    ! image_there "$pair" || continue
    n=$((n + 1))
    echo "$n $pair" >> "$work/list"
    ask_image "${pair#*=}"
    pull "${pair#*=}" "$work/$n" 9>&- &
    pids="$pids $!"
  done
  total="$(awk -v a="$arch" 'NR == FNR { sub(/^[^=]*=/, ""); want[$0] = 1; next } $1 == a && $2 in want { n += $4 } END { printf "%.0f\n", n }' "$work/list" layers.txt)"
  if [ -n "$with" ]; then
    total=$((total + $(sh scripts/programs.sh --sizes "$arch")))
    # shellcheck disable=SC2086 # One word for each name.
    sh scripts/programs.sh "$state_dir/programs" "$arch" $with > "$work/programs" 2>/dev/null 9>&- &
    programs_pid=$!
  fi
  watcher=""
  if [ "$total" -gt 0 ]; then
    tell_progress "$text" "$total" "$work" 9>&- &
    watcher=$!
  fi
  bad=0
  for pid in $pids; do wait "$pid" || bad=1; done
  # The exit code tells only that a program did not come.
  [ -z "$with" ] || wait "$programs_pid" || true
  : > "$work/end"
  [ -z "$watcher" ] || wait "$watcher"
  while read -r n pair; do
    if [ -f "$work/$n.cause" ]; then
      echo "This image did not come: ${pair#*=}: $(cat "$work/$n.cause")" >&2
      continue
    fi
    [ "${pair%%=*}" = "${pair#*=}" ] || docker tag "${pair#*=}" "${pair%%=*}"
    note_image "${pair%%=*}" "${pair#*=}"
  done < "$work/list"
  program_results="$(cat "$work/programs" 2>/dev/null || true)"
  rm -rf "$work"
  if [ "$bad" != 0 ]; then
    [ -z "${GC_HELPER:-}" ] || die "The download is not complete. The parts that came stay."
    die "The download is not complete. The parts that came stay. To continue, run: $(tell "$cmd")"
  fi
  if [ -n "$watcher" ]; then
    echo "$total $total" > "$progress_file"
    echo "$text: 100%"
  fi
}

# ---- The sandbox image ----

# program_sum prints the checksum of the program $1 in programs.txt.
program_sum() { sh scripts/programs.sh --rows "$(engine_arch)" | awk -v n="$1" '$1 == n { print $4 }'; }

program_title() { case "$1" in claude) echo "Claude Code" ;; codex) echo Codex ;; agy) echo Antigravity ;; grok) echo Grok ;; *) echo "$1" ;; esac; }

# read_sandbox sets $key for this version, and $number, $id and $late from the file
# sandbox. For a different version, these are 0 and empty.
read_sandbox() {
  key="$({ echo "$GC_IMAGE_SANDBOX"; sh scripts/programs.sh --rows "$(engine_arch)"; } | sha12)"
  number=0 id="" late=""
  if read -r has has_number has_id has_late 2>/dev/null < "$state_dir/sandbox" && [ "$has" = "$key" ]; then
    number="$has_number" id="$has_id" late="$has_late"
  fi
}

# sandbox_there is true when the sandbox image of this version is there, also with a
# program that did not come.
sandbox_there() {
  read_sandbox
  [ -n "$id" ] && [ "$(image_id "$sandbox_image")" = "$id" ]
}

# sandbox_revision prints GC_SANDBOX_REV. It is known before the download, so the
# broker starts one time. The number changes when a program came later.
sandbox_revision() {
  read_sandbox
  echo "$(printf '%s %s' "$key" "$number" | sha12)-$(printf '%s' "${GC_IMAGE_EXECD##*sha256:}" | cut -c 1-12)"
}

# get_sandbox gets all that a sandbox needs, and makes the sandbox image: our public
# image with the programs of other companies. A program that is the same in the image
# that is there comes from it. A program that does not come does not stop the install.
get_sandbox() {
  if sandbox_there; then
    before="$late"
    # shellcheck disable=SC2046 # One word for each image.
    [ -n "$late" ] || images_there $(sandbox_images) || get_images "The sandbox downloads" "" $(sandbox_images)
    [ -n "$late" ] || return 0
  else
    before=new
  fi
  sums="$(docker image inspect -f '{{index .Config.Labels "groundcrew.programs"}}' "$sandbox_image" 2>/dev/null || true)"
  # The programs that came before a stop are there still. Those of a different version go.
  [ "$(cat "$state_dir/programs/key" 2>/dev/null)" = "$key" ] || rm -rf "$state_dir/programs"
  mkdir -p "$state_dir/programs/usr/local/bin"
  echo "$key" > "$state_dir/programs/key"
  want="" same=""
  for name in $(sh scripts/programs.sh --list); do
    case " $sums " in *" $name=$(program_sum "$name") "*) same="$same $name" ;; *) want="$want $name" ;; esac
  done
  # shellcheck disable=SC2046 # One word for each image.
  get_images "The sandbox downloads" "$want" "$GC_IMAGE_SANDBOX=$GC_IMAGE_SANDBOX" $(sandbox_images)

  late="" labels=""
  for name in $same; do labels="$labels $name=$(program_sum "$name")"; done
  for name in $want; do
    result="$(printf '%s\n' "$program_results" | sed -n "s/^$name //p")"
    if [ "$result" = ok ]; then
      labels="$labels $name=$(program_sum "$name")"
      continue
    fi
    cause="${result#failed: }"
    case " $sums" in
      *" $name="*)
        same="$same $name" late="$late $name=old"
        labels="$labels $(printf '%s\n' "$sums" | tr ' ' '\n' | grep "^$name=")"
        echo "$(program_title "$name") stays at its old version: $cause. To try again: $(tell update)" >&2 ;;
      *)
        late="$late $name=missing"
        echo "$(program_title "$name") is not in the sandbox: $cause. To try again: $(tell update)" >&2 ;;
    esac
  done
  late="${late# }"
  [ "$late" != "$before" ] || return 0

  # Docker compresses the programs. On an old computer this takes minutes.
  echo "The programs go into the sandbox."
  if [ -n "$same" ]; then
    c="$(docker create "$sandbox_image")"
    for name in $same; do
      docker cp "$c:/usr/local/bin/$name" "$state_dir/programs/usr/local/bin/$name" >/dev/null
      # The name of a program with a folder is a link to it.
      [ ! -L "$state_dir/programs/usr/local/bin/$name" ] || {
        mkdir -p "$state_dir/programs/usr/local/lib"
        docker cp "$c:/usr/local/lib/$name" "$state_dir/programs/usr/local/lib/" >/dev/null
      }
    done
    docker rm -f "$c" >/dev/null
  fi
  # "docker cp" makes root the owner of the files.
  c="$(docker create "$GC_IMAGE_SANDBOX")"
  docker cp "$state_dir/programs/usr/local/." "$c:/usr/local/" >/dev/null
  docker commit -c "LABEL groundcrew.programs=\"${labels# }\"" "$c" "$sandbox_image" >/dev/null
  docker rm -f "$c" >/dev/null
  rm -rf "$state_dir/programs/usr"
  [ "$before" = new ] || number=$((number + 1))
  echo "$key $number $(image_id "$sandbox_image") $late" > "$state_dir/sandbox"
  rev="$(sandbox_revision)"
  docker tag "$sandbox_image" "$sandbox_name:${rev%%-*}"
  note_image "$sandbox_image" "$sandbox_name:${rev%%-*}"
}

# ---- The image of the service with tasks inside ----

agent_inputs() { printf '%s %s' "$(adapter_address "${agent_folder#adapters/}")" "$(image_id "$sandbox_image")" | sha12; }

agent_current() {
  [ -z "$agent_image" ] || [ "$(docker image inspect -f '{{index .Config.Labels "groundcrew.agent-inputs"}}' "$agent_image" 2>/dev/null)" = "$(agent_inputs)" ]
}

# release_agent makes the image of the service with tasks inside: the sandbox image of
# this computer, which has the agent programs, with the folder /opt/agent of the image of
# the adapter (adapters/multica/Dockerfile).
release_agent() {
  ! agent_current || return 0
  inputs="$(agent_inputs)"
  part="$(mktemp)"
  from="$(docker create "groundcrew-${agent_folder#adapters/}-adapter:dev")"
  to="$(docker create "$sandbox_image")"
  made=0
  if docker cp "$from:/opt/agent/." - > "$part" && docker cp - "$to:/" < "$part" && docker commit \
    -c "USER 1000:1000" -c "WORKDIR /home/node" -c "ENV HOME=/home/node" \
    -c 'CMD ["/usr/bin/tini", "--", "/usr/local/bin/multica-supervisor"]' \
    -c "LABEL groundcrew.agent-inputs=$inputs" "$to" "$agent_image" >/dev/null; then made=1; fi
  docker rm -f "$from" "$to" >/dev/null || true
  rm -f "$part"
  [ "$made" = 1 ] || die "The image $agent_image was not made. The lines above tell the cause."
  docker tag "$agent_image" "${agent_image%:*}:$inputs"
  note_image "$agent_image" "${agent_image%:*}:$inputs"
}

# missing_programs prints the programs that did not come, as names in JSON.
missing_programs() {
  read_sandbox
  for name in $late; do
    case "$name" in *=missing) printf '"%s"\n' "${name%=missing}" ;; esac
  done | paste -s -d , -
}

# download_check sets $download for the host checks: the portal shows how far the
# download of the sandbox is. $1 is true when the download stopped.
download_check() {
  if ! read -r bytes all < "$state_dir/progress" || [ -z "$all" ]; then return 0; fi
  download=",\"download\":{\"done\":$bytes,\"total\":$all,\"stopped\":$1}"
}

# tell_portal sends the download to the portal each 3 seconds, until the file
# progress.end is there.
tell_portal() {
  seconds=0
  while [ ! -f "$state_dir/progress.end" ]; do
    if [ $((seconds % 3)) = 0 ]; then
      download_check false
      send_host_checks >/dev/null || true
    fi
    seconds=$((seconds + 1))
    sleep 1
  done
}

stop_telling() {
  : > "$state_dir/progress.end"
  wait "$teller" || true
}

# sandbox_stopped tells the portal that the download stopped. It runs at the end of the
# script when get_sandbox did not complete.
sandbox_stopped() {
  stop_telling
  download_check true
  send_host_checks >/dev/null || true
}

# sandbox_later gets the sandbox image while the services run. The person can start in
# the portal.
sandbox_later() {
  echo "== The sandbox (you can start in the portal now) =="
  rm -f "$state_dir/progress.end"
  tell_portal 9>&- &
  teller=$!
  trap sandbox_stopped EXIT
  trap 'exit 1' HUP INT TERM
  get_sandbox
  trap - EXIT HUP INT TERM
  stop_telling
  # The server read no execd before: there was no sandbox. So it does not start again.
  server_state > "$state_dir/server-start" || rm -f "$state_dir/server-start"
  host_checks
  send_host_checks >/dev/null || true
  echo "The sandbox is ready."
}

release_images_done() {
  # shellcheck disable=SC2046 # One word for each image.
  images_there $(service_images) $(sandbox_images) && sandbox_there && agent_current
}

# release_images gets the images before the services start. The sandbox comes later
# when it is not there and $1 is "services". But a service with tasks inside needs it. It
# sets $commit.
release_images() {
  commit="$(installed_version)"
  # shellcheck disable=SC2046 # One word for each image.
  get_images "The services download" "" $(service_images)
  if [ "$1" = all ] || sandbox_there || [ -n "$agent_image" ]; then get_sandbox; fi
  release_agent
  set_env GC_SANDBOX_REV "$(sandbox_revision)"
}

# clean_images deletes the images that are not of this version and not the ones with
# the tag "previous". An image that a sandbox uses still stays until the next update.
clean_images() {
  keep="$(for name in $images $(platform_images); do image_id "$name"; image_id "${name%:*}:previous"; done || true)"
  now="$({ service_images; sandbox_images; echo "=$GC_IMAGE_SANDBOX"; } | sed 's/^[^=]*=//')"
  while read -r name address id; do
    if ! printf '%s\n' "$keep" | grep -qxF "$id" && ! printf '%s\n' "$now" | grep -qxF "$address"; then
      docker rmi "$address" >/dev/null 2>&1 || ! image_id "$address" >/dev/null || echo "$name $address $id"
    else
      echo "$name $address $id"
    fi
  done < "$state_dir/images" > "$state_dir/images.new"
  mv "$state_dir/images.new" "$state_dir/images"
}

# ---- The settings of this computer ----

# port_free is true when a new service can have the port $2 at the address $1. $GC_BUSY_PORTS
# has the ports of the programs of a Mac: Docker does not see them there.
port_free() {
  case " ${GC_BUSY_PORTS:-} " in *" $2 "*) return 1 ;; esac
  docker run --rm -p "$1:$2:$2" "$helper_image" true >/dev/null 2>&1
}

# choose_port writes the first free port from $3 on to .env, with the name $1. $2 is
# the address, and $4 is what has the port. A port that is in .env already stays.
choose_port() {
  [ -z "$(env_value "$1")" ] || return 0
  port="$3"
  while ! port_free "$2" "$port"; do
    port=$((port + 1))
    [ "$port" -lt $(($3 + 20)) ] || die "The ports $3 to $((port - 1)) are in use. $4 needs one of them."
  done
  [ "$port" = "$3" ] || echo "The port $3 is in use. $4 has the port $port."
  set_env "$1" "$port"
}

# release_settings writes the settings that a release needs. $1 is the port of the
# portal that the person wants, or is empty.
release_settings() {
  [ -n "$(env_value GC_COMMAND)" ] || set_env GC_COMMAND groundcrew
  bind="$(env_value GC_BIND_ADDR)"
  if [ -n "$1" ] && [ "$1" != "$(env_value GC_PAGE_PORT)" ]; then
    port_free "${bind:-127.0.0.1}" "$1" || die "The port $1 is in use on this computer. Choose a different one."
    set_env GC_PAGE_PORT "$1"
  fi
  choose_port GC_PAGE_PORT "${bind:-127.0.0.1}" 3200 "The portal"
  bind="$(env_value GC_MACOS_BIND)"
  choose_port GC_MACOS_PORT "${bind:-0.0.0.0}" 8093 "The connection of the Macs"
  choose_port GC_RELAY_PORT "$(env_value GC_GATEWAY)" 18081 "The relay of the sandboxes"
  ! platform_added multica || choose_port GC_MULTICA_RELAY_PORT "$(env_value GC_GATEWAY)" 18080 "The relay of Multica"
}

# ---- Uninstall ----

# remove_sandboxes removes the sandboxes of this installation with their volumes. They
# are not in the compose files.
remove_sandboxes() {
  instance="$(env_value GC_INSTANCE)"
  for c in $(docker ps -a -q --filter "label=gc.instance=${instance:-main}"); do
    id="$(docker inspect -f '{{index .Config.Labels "opensandbox.io/id"}}' "$c")"
    # shellcheck disable=SC2046 # One word for each container.
    docker rm -f "$c" $(docker ps -a -q --filter "label=opensandbox.io/egress-sidecar-for=$id") >/dev/null || return 1
    docker volume rm "opensandbox-runtime-$id" >/dev/null 2>&1 || true
  done
}

# uninstall removes the services, the sandboxes, the images that came and the files of
# the version. With --delete-data it removes also the volumes, the settings and the keys.
uninstall() {
  check_engine
  [ -z "$engine_error" ] || die "$engine_error"
  compose_files
  lock
  stop_helper
  stop_agent_wait || true
  if [ "$1" = --delete-data ]; then docker compose down --remove-orphans --volumes; else docker compose down --remove-orphans; fi ||
    die "The services did not stop. The lines above tell the cause."
  remove_sandboxes || die "A sandbox is there still. The lines above tell the cause."
  while read -r name address _; do
    case "$name" in *@*) ;; *) printf '%s\n%s\n' "$name" "${name%:*}:previous" ;; esac
    echo "$address"
  done < "$state_dir/images" | sort -u | while IFS= read -r name; do docker rmi "$name" >/dev/null 2>&1 || true; done
  if [ "$1" = --delete-data ]; then
    find . -mindepth 1 -delete
  else
    [ ! -f "$state_dir/files" ] || tr '\n' '\0' < "$state_dir/files" | xargs -0 rm -f
    rm -rf release.env "$state_dir"
    find . -mindepth 1 -depth -type d -exec rmdir {} \; 2>/dev/null || true
  fi
}
