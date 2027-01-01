#!/bin/sh
#
# start.sh: the program of the setup image (gc-setup). With no arguments, it is the
# program of one container that has all of Groundcrew: see "The one container" below.
# With arguments, it does one step of an installation. The command groundcrew
# (scripts/groundcrew) starts it on the Docker host so:
#
#   docker run -d --name groundcrew-setup --label groundcrew.setup=1 \
#     -v /var/run/docker.sock:/var/run/docker.sock -v "$folder:$folder" \
#     -e GC_FOLDER="$folder" -e GC_LAN="ADDRESSES" -e GC_BUSY_PORTS="PORTS" \
#     -e GC_HOST_USER -e SSH_CONNECTION IMAGE install|update [ARGUMENTS]
#
# This call never changes: the command of an old version starts each later image.
#
#   check    tells if an install is possible here. It changes nothing
#   files    writes the files of this version into the folder
#   install  check, files, and the install (scripts/onboard.sh install)
#   update   gives the installation this version, or puts the old files back
#   do ...   runs one command of scripts/onboard.sh in the folder
#   newest   prints release.env of the newest version
#
# The exit codes are those of onboard.sh.
set -eu

tree="${GC_TREE:-/opt/groundcrew}"
data="${GC_DATA:-/data}" # the volume of the one container
folder="${GC_FOLDER:-$data/groundcrew}"
state="$folder/.groundcrew"
run="${GC_RUN:-/run}"    # for the files of one run of the one container
proc="${GC_PROC:-/proc}"
verify_bin="${GC_VERIFY_BIN:-/usr/local/bin/gc-verify}"
min_gb=10
login_store=groundcrew-login-store # compose.yml

die() { echo "groundcrew: $*" >&2; exit 1; }

# check prints one line when an install is possible here, and stops when it is not.
check() {
  err="$(docker version --format '{{.Server.Version}}' 2>&1)" || die "Docker does not answer: $(printf '%s\n' "$err" | tail -n 1)"
  there=0
  for c in $(docker ps -a -q --filter label=com.docker.compose.project=groundcrew \
    --filter label=com.docker.compose.service=broker --filter label=com.docker.compose.oneoff=False); do
    from="$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' "$c")"
    [ "$from" = "$folder" ] || die "This Docker has a Groundcrew already, from the folder $from. One Docker can have one Groundcrew. To update that one, use its folder. To add a second one, put it into one container: https://ez2.dev/groundcrew"
    there=1
  done
  # The volume of an installation is of no use without its keys, and "uninstall
  # --delete-data" would delete it. install.sh tells ($GC_KEPT) when the settings of an
  # earlier installation are in the folder: this container does not always see them.
  if [ ! -f "$folder/.env" ] && [ -z "${GC_KEPT:-}" ]; then
    kept="$(docker volume ls -q --filter "name=^$login_store\$")"
    [ -z "$kept" ] || die "The volume $login_store is there, but the folder $folder does not have its keys. It is the data of a different installation of Groundcrew: use the folder of that one, or put this one into one container (https://ez2.dev/groundcrew). When you do not need its data: docker volume rm $login_store"
  fi
  # The disk of a container is the disk of Docker. The one container has its volume.
  # Without -P, a long name of a disk has a line of its own.
  if is_one; then disk="$data"; else disk=/; fi
  kb="$(df -Pk "$disk" 2>/dev/null | awk 'NR == 2 { print $4 }')"
  case "$kb" in
    "" | *[!0-9]*) space="" ;; # not known
    *)
      free=$((kb / 1048576))
      space=", $free GB free"
      # An install that stopped has a part of the images, so it needs less: it can continue.
      if [ "$there" = 0 ] && [ ! -f "$state/files" ] && [ "$free" -lt "$min_gb" ]; then
        die "Docker has $free GB of free space. Groundcrew needs $min_gb GB."
      fi ;;
  esac
  echo "Docker answers ($(docker info --format '{{.OperatingSystem}}')$space)."
}

# take_lock stops when a different install or update runs. The lock is for the
# scripts of the folder too (lib-update.sh).
take_lock() {
  mkdir -p "$state"
  exec 9> "$state/lock.file"
  flock -n 9 || die "A different install or update runs. Wait until it is done."
  export GC_LOCKED=1
}

# write_files gives the folder the files of this image. The files that only the old
# version had go away. Each file comes with a rename, so no program reads a half file.
write_files() {
  owner="$(stat -c %u:%g "$folder")"
  mkdir -p "$state"
  (cd "$tree" && find . -type d) | while IFS= read -r d; do
    mkdir -p "$folder/$d"
    chown "$owner" "$folder/$d"
  done
  (cd "$tree" && find . -type f | sed 's|^\./||' | sort) > "$state/files.new"
  while IFS= read -r f; do
    cp "$tree/$f" "$folder/$f.new"
    chown "$owner" "$folder/$f.new"
    mv "$folder/$f.new" "$folder/$f"
  done < "$state/files.new"
  [ ! -f "$state/files" ] || remove_files "$state/files" "$state/files.new"
  mv "$state/files.new" "$state/files"
  chown "$owner" "$state" "$state/files"
}

# remove_files removes the files of the list $1 that are not in the list $2.
remove_files() {
  grep -vxFf "$2" "$1" | while IFS= read -r f; do rm -f "$folder/$f"; done
}

# write_release writes the version and the address of this image. The command
# groundcrew starts this image for its next call. The one container cannot know its own
# image. Then the address is empty, and the command calls gc-setup in the container.
write_release() {
  address="$(docker inspect -f '{{.Config.Image}}' "$(hostname)" 2>/dev/null)" || is_one ||
    die "Docker does not tell the image of this container."
  {
    sed -n '/^GC_VERSION=/p' "$tree/images.env"
    echo "GC_SETUP_IMAGE=$address"
  } > "$folder/release.env.new"
  chown "$(stat -c %u:%g "$folder")" "$folder/release.env.new"
  mv "$folder/release.env.new" "$folder/release.env"
}

# keep_files copies the files of the version that is there to .groundcrew/before, and
# put_back gives them back.
keep_files() {
  rm -rf "$state/before.new"
  mkdir "$state/before.new"
  (cd "$folder" && tar -c -f - -T .groundcrew/files) | tar -x -C "$state/before.new" -f -
  cp "$state/files" "$state/before.new/.files"
  mv "$state/before.new" "$state/before"
}
put_back() {
  (cd "$state/before" && tar -c -f - -T .files) | tar -x -C "$folder" -f -
  remove_files "$state/files" "$state/before/.files"
  cp "$state/before/.files" "$state/files"
  rm -rf "$state/before"
}

onboard() { (cd "$folder" && exec sh scripts/onboard.sh "$@"); }

update() {
  [ -f "$state/files" ] || die "There is no Groundcrew in $folder."
  take_lock
  if [ -d "$state/before" ]; then
    # The last update stopped before its end. When it did not start the new services,
    # the old version runs. Then its files are the correct ones.
    if [ -f "$state/updating" ]; then rm -rf "$state/before"; else put_back; fi
  fi
  # Keep the installed program pins when a release ships newer defaults.
  if [ ! -s "$state/current" ] && [ -f "$folder/scripts/programs.txt" ] && grep -q '^codex ' "$folder/scripts/programs.txt"; then
    sh "$folder/scripts/programs.sh" --rows "$(docker version --format '{{.Server.Arch}}')" > "$state/current.new"
    mv "$state/current.new" "$state/current"
  fi
  if [ -n "${GC_PORTAL:-}" ]; then
    newer "$(version_in "$tree")" "$(version_in "$folder")" || die "The release is not newer."
  fi
  keep_files
  write_files
  code=0
  onboard update "$@" || code=$?
  if [ "$code" != 0 ]; then
    put_back
    if [ "$code" = 1 ]; then
      failed_ver="$(version_in "$tree")"
      if [ -n "$failed_ver" ]; then
        mkdir -p "$state"
        { grep -vxF "$failed_ver" "$state/release-skip" 2>/dev/null || true; printf '%s\n' "$failed_ver"; } > "$state/release-skip.new"
        mv "$state/release-skip.new" "$state/release-skip"
      fi
    fi
    exit "$code"
  fi
  rm -f "$state/release-skip"
  write_release
  rm -rf "$state/before"
}

# ---- The one container ----
#
#   docker run -d --name groundcrew --privileged --restart unless-stopped \
#     -p 127.0.0.1:3200:3200 -v groundcrew:/data IMAGE
#
# gc-setup starts a Docker engine in the container, and installs Groundcrew there. All
# data is in the volume: a new container with the same volume continues. A newer image
# updates it. "docker exec groundcrew groundcrew ..." is the command groundcrew.

# is_one is true for an installation that is in one container.
is_one() { [ -f "$state/one" ]; }

# data_volume prints the name of the volume at /data, or what is there in its place, or
# nothing.
data_volume() { awk -v at="$data" '$5 == at { print $4 }' "$proc/self/mountinfo" | tail -n 1 | sed 's|.*/volumes/\([^/]*\)/_data$|\1|'; }

# container_id prints the ID of this container, or nothing. Docker gives the container
# its file /etc/hostname from a folder that has this ID.
container_id() { awk '$5 == "/etc/hostname" { print $4 }' "$proc/self/mountinfo" | sed -n 's|.*/\([0-9a-f]\{12\}\)[0-9a-f]\{52\}/.*|\1|p'; }

no_name() { printf '%s\n' "$1" | grep -qxE '[0-9a-f]{64}'; }

# read_one sets $name, $id and $port of this container. A container does not know its
# name. In our commands, the volume has the same one. A command that deletes has $id: the
# name can be that of a different container.
read_one() {
  volume="$(data_volume)"
  name="${GC_NAME:-$volume}"
  case "$name" in "" | *[!A-Za-z0-9_.-]*) name=groundcrew ;; esac
  ! no_name "$name" || name=groundcrew
  id="$(container_id)"
  id="${id:-$name}"
  port="${GC_PAGE_PORT:-3200}"
}

# one_fault prints why this container cannot work and the correct command, or nothing.
one_fault() {
  rights="$(sed -n 's/^CapEff:[[:space:]]*//p' "$proc/self/status")"
  if [ $((0x$rights >> 21 & 1)) = 0 ]; then # CAP_SYS_ADMIN
    why="This container has no --privileged, so it cannot start its Docker engine."
  elif [ -z "$volume" ]; then
    why="This container has no volume, so its data would go away with it."
  else
    return 0
  fi
  with=""
  [ "$port" = 3200 ] || with=" -e GC_PAGE_PORT=$port"
  image="$(sed -n 's/^GC_IMAGE_BROKER=\(.*\)-broker@.*/\1/p' "$tree/images.env")"
  echo "$why Delete it, and make it again:"
  echo "  docker rm -f $id"
  echo "  docker run -d --name $name --privileged --restart unless-stopped -p 127.0.0.1:$port:$port$with -v $name:/data $image"
}

# engine_ended ends the container: Docker starts it again.
engine_ended() {
  echo "The Docker engine of this container does not run. Its last lines:" >&2
  tail -n 5 "$run/dockerd.log" >&2
  exit 1
}

# start_engine starts the engine and waits for it. "docker stop" waits 10 seconds, so
# the engine gives its containers 8.
start_engine() {
  dockerd-entrypoint.sh dockerd --host=unix:///var/run/docker.sock --data-root="$data/docker" --shutdown-timeout=8 > "$run/dockerd.log" 2>&1 &
  engine=$!
  seconds=0
  until docker version --format '{{.Server.Version}}' > /dev/null 2>&1; do
    kill -0 "$engine" 2>/dev/null || engine_ended
    [ "$seconds" -lt 120 ] || engine_ended
    seconds=$((seconds + 1))
    sleep 1
  done
}

stop_one() {
  trap '' TERM INT
  [ -z "$helper" ] || kill "$helper" 2>/dev/null || true
  [ -z "$engine" ] || kill -TERM "$engine" 2>/dev/null || true
  [ -z "$engine" ] || wait "$engine" || true
  exit 0
}

# set_value writes the setting $1 with the value $2 to .env.
set_value() {
  { grep -v "^$1=" "$folder/.env" 2>/dev/null || true; echo "$1=$2"; } > "$folder/.env.new"
  mv "$folder/.env.new" "$folder/.env"
}

version_in() { sed -n 's/^GC_VERSION=//p' "$1/images.env"; }

# newer is true when the version $1 is newer than $2.
newer() { echo "$1.$2" | awk -F. '{ for (i = 1; i <= 3; i++) if ($i != $(i + 3)) exit !($i + 0 > $(i + 3) + 0); exit 1 }'; }

# one_work installs, updates or repairs. The person reads it with "docker logs".
one_work() {
  mkdir -p "$state"
  : > "$state/one"
  # A new container can have a different name and different ports.
  set_value GC_COMMAND "docker exec $name groundcrew"
  set_value GC_BIND_ADDR 0.0.0.0
  set_value GC_PAGE_PORT "$port"
  set_value GC_MACOS_PORT "${GC_MACOS_PORT:-8093}"
  set_value GC_ONE_CONTAINER 1
  code=0
  if [ ! -f "$state/files" ]; then
    sh "$0" install || code=$?
  elif newer "$(version_in "$tree")" "$(version_in "$folder")"; then
    # The services start with the engine. With no broker there is nothing to update, and
    # the install takes the new version.
    if [ -n "$(docker ps -a -q --filter label=com.docker.compose.project=groundcrew --filter label=com.docker.compose.service=broker)" ]; then
      # A version that does not run gives its place back to the old one, and tells why.
      sh "$0" update || true
      sh "$folder/scripts/groundcrew" install || code=$?
    else
      sh "$0" install || code=$?
    fi
  else
    sh "$folder/scripts/groundcrew" install || code=$?
  fi
  [ "$code" = 0 ] || echo "Groundcrew is not complete. The lines above tell the cause. To try again: docker exec $name groundcrew install"
  echo "$code" > "$run/groundcrew.code"
}

# one_helper runs the setup helper: "Add adapter" in the portal (scripts/lib-helper.sh).
# It ends after an update, and starts again with the new files. At the first start it waits
# for the broker, and not for the end of the install: the portal is open before.
one_helper() {
  while :; do
    [ ! -f "$run/groundcrew.code" ] && [ -z "$(docker ps -q --filter label=com.docker.compose.project=groundcrew --filter label=com.docker.compose.service=broker 2>/dev/null)" ] ||
      onboard helper > "$run/helper.log" 2>&1 || true
    sleep 5
  done
}

one() {
  engine="" helper=""
  trap stop_one TERM INT
  read_one
  rm -f "$run/groundcrew.code"
  fault="$(one_fault)"
  if [ -n "$fault" ]; then
    echo "$fault" >&2
    # After an end, Docker starts the container again and again.
    sleep infinity &
    wait $!
    return
  fi
  ! no_name "$volume" || echo "The volume of this container has no name, so a new container does not find the data. Use -v $name:/data."
  : > "$run/groundcrew.log"
  start_engine
  one_work 2>&1 | tee "$run/groundcrew.log" &
  one_helper &
  helper=$!
  wait "$engine" || true
  kill "$helper" 2>/dev/null || true
  engine_ended
}

# one_command is the command groundcrew in the container.
one_command() {
  read_one
  fault="$(one_fault)"
  [ -z "$fault" ] || die "$fault"
  if [ "${1:-}" = install ] && [ -f "$run/groundcrew.log" ] && [ ! -f "$run/groundcrew.code" ]; then
    # The start of the container installs now. This shows its work.
    tail -n +1 -f "$run/groundcrew.log" &
    shows=$!
    while [ ! -f "$run/groundcrew.code" ]; do sleep 1; done
    sleep 1
    kill "$shows"
    exit "$(cat "$run/groundcrew.code")"
  fi
  [ "${1:-}" != uninstall ] ||
    die "Groundcrew is this container and its volume. To delete it, run on the Docker host: docker rm -f $id. The sign-ins and the work of the tasks are in the volume: docker volume rm $volume"
  if [ ! -f "$folder/scripts/groundcrew" ]; then
    [ -f "$run/groundcrew.code" ] || die "Groundcrew starts. Its progress: docker logs -f $name"
    # The first start stopped before it wrote the files.
    [ "${1:-}" = install ] || die "Groundcrew is not complete. To try again: docker exec $name groundcrew install"
    exec sh "$0" "$@"
  fi
  exec sh "$folder/scripts/groundcrew" "$@"
}

command="${1:-}"
[ $# -eq 0 ] || shift
case "$command" in
  "") one ;;
  command) one_command "$@" ;;
  command-files)
    # The files of the command groundcrew, for the computer that has the container.
    if [ -f "$state/files" ]; then from="$folder"; else from="$tree"; fi
    # Do not add a file here: a command of an older version refuses it, and stays old.
    tar -c -f - -C "$from" images.env scripts/groundcrew scripts/lib.sh scripts/lib-host.sh skills/groundcrew/SKILL.md ;;
  skill-files)
    if [ -f "$state/files" ]; then from="$folder"; else from="$tree"; fi
    tar -c -f - -C "$from" skills/groundcrew/api.sh skills/groundcrew/send.sh ;;
  check) check ;;
  files)
    write_files
    write_release ;;
  install)
    check > /dev/null
    take_lock
    # The one container can have an image that is older than its volume. Then the files
    # of the volume stay: only "update" changes a version, and it can go back.
    if [ ! -f "$state/files" ] || ! newer "$(version_in "$folder")" "$(version_in "$tree")"; then
      write_files
      write_release
    fi
    onboard install "$@" ;;
  update) update "$@" ;;
  do) onboard "$@" ;;
  newest)
    cur_ver="$(version_in "$folder" 2>/dev/null || true)"
    [ -n "$cur_ver" ] || cur_ver="$(version_in "$tree" 2>/dev/null || true)"
    if [ -n "$cur_ver" ]; then exec "$verify_bin" --current "$cur_ver" "$@"; fi
    exec "$verify_bin" "$@" ;;
  *)
    echo "usage: gc-setup check | files | install | update | do COMMAND | newest" >&2
    exit 2 ;;
esac
