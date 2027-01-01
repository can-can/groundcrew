# shellcheck shell=sh
#
# lib-platform.sh: the part of scripts/onboard.sh that adds and removes the adapter of
# a task platform. An adapter is a folder adapters/NAME/ with manifest.json, compose.yml
# and an image. Its service has the name NAME-adapter. COMPOSE_FILE in .env has the
# compose files of the installation.
#
# An adapter can have a service with tasks inside: NAME-agent. A new container ends
# these tasks, so it must wait for a moment with no task. Such an adapter has two more
# files: build.sh for the image groundcrew-NAME-agent:dev, and update.sh for the wait. In a
# release, release_agent makes this image. One adapter of an installation can have it.
: "${script_name:?}"

platform_file() { printf 'adapters/%s/compose.yml\n' "$1"; }

# platform_names prints the adapters of this repository.
platform_names() {
  for file in adapters/*/compose.yml; do
    [ -f "$file" ] || continue
    file="${file#adapters/}"
    printf '%s\n' "${file%/compose.yml}"
  done
}

# is_platform is true when $1 is the name of an adapter of this repository.
is_platform() {
  # For grep, a line break makes two names.
  case "$1" in "" | *[!a-z0-9-]*) return 1 ;; esac
  platform_names | grep -qxF -- "$1"
}

# compose_list prints the compose files of the installation, one on each line. Run
# compose_files before it.
compose_list() {
  list="${COMPOSE_FILE:-$(env_value COMPOSE_FILE)}"
  printf '%s\n' "${list:-compose.yml}" | tr ':' '\n' | while IFS= read -r file; do printf '%s\n' "${file#"$PWD/"}"; done
}

platform_added() { compose_list | grep -qxF "$(platform_file "$1")"; }

# platforms prints the adapters of the installation.
platforms() {
  for name in $(platform_names); do
    if platform_added "$name"; then printf '%s\n' "$name"; fi
  done
}

# platform_images prints the images that only the adapters of the installation have.
platform_images() {
  for name in $(platforms); do
    sed -n "s/^ *image: *\(groundcrew-$name-[^ ]*\).*/\1/p" "$(platform_file "$name")"
  done
}

# platform_services sets $services to the services in the compose file of the adapter $1.
# The broker is one of them when the file changes its configuration.
platform_services() {
  services="$(awk '/^[^ #]/ { on = ($1 == "services:") } on && /^  [a-z0-9-]+:/ { sub(/:.*/, ""); print $1 }' "$(platform_file "$1")")"
  # With no name, "docker compose rm" and "up" take all services.
  printf '%s\n' "$services" | grep -qxF "$1-adapter" || die "$(platform_file "$1") has no service $1-adapter."
}

# find_agent sets $agent_service, $agent_image and $agent_folder: the service with
# tasks inside. They are empty when no adapter of the installation has one.
find_agent() {
  agent_service="" agent_image="" agent_folder=""
  for name in $(platforms); do
    [ -f "adapters/$name/update.sh" ] || continue
    agent_service="$name-agent" agent_image="groundcrew-$name-agent:dev" agent_folder="adapters/$name"
  done
}

# agent_container prints the ID of the container of $agent_service, or nothing. $1 is
# the command for docker compose.
agent_container() { [ -z "$agent_service" ] || $1 ps -q "$agent_service" 2>/dev/null || true; }

# save_compose_list writes the compose files $1, one on each line, to .env and uses
# them. Do not use it after a "|": the script would not get the new value.
save_compose_list() {
  use_compose_list "$1"
  {
    [ ! -f .env ] || grep -v '^COMPOSE_FILE=' .env || true
    [ "$list" = compose.yml ] || printf 'COMPOSE_FILE=%s\n' "$list"
    echo "# end"
  } > .env.new || true
  # With a full disk, .env must stay as it is.
  [ "$(tail -n 1 .env.new 2>/dev/null)" = "# end" ] || { rm -f .env.new; die "The settings in .env did not change: the file .env.new is not complete."; }
  sed '$d' .env.new > .env # the owner of the file stays
  rm -f .env.new
}

# use_compose_list uses the compose files $1 for this command only.
use_compose_list() {
  list="$(printf '%s' "$1" | tr '\n' ':')"
  export COMPOSE_FILE="$list"
}

platform_list() {
  for name in $(platform_names); do
    state="not added"
    if platform_added "$name"; then state="added"; fi
    printf '%s\t%s\t%s\n' "$name" "$(sed -n 's/.*"title": *"\([^"]*\)".*/\1/p' "adapters/$name/manifest.json" | head -n 1)" "$state"
  done
}

# platform_add changes no file and no service before the images are there. So a fault in
# this long part changes nothing.
platform_add() {
  ! multica_inside || die "The version that runs is older than the adapters. First run: $(tell update)"
  phase "Getting the adapter"
  wanted="$(compose_list)"
  platform_added "$1" || wanted="$wanted
$(platform_file "$1")"
  use_compose_list "$wanted"
  find_agent
  platform_services "$1"
  get_adapter "$1"
  phase "Starting the adapter"
  save_compose_list "$wanted"
  write_settings # makes the empty files that the adapter mounts
  # A second "platform add" does not end the tasks inside: "update" waits for them.
  [ -z "$(agent_container "docker compose")" ] || services="$(printf '%s\n' "$services" | grep -vxF "$agent_service")"
  # shellcheck disable=SC2086 # One word for each service.
  docker compose up -d --no-deps $services || die "The adapter did not start. The lines above tell the cause."
  # So a return to the version that runs now has the adapter too.
  [ ! -d "$running" ] || cp "$(platform_file "$1")" "$running/platform-$1.yml"
  wait_healthy
  adapters_back "$1" || die "The adapter $1 runs, but it did not connect to the broker. Look at its log: $(tell logs "$1-adapter")"
  phase "The adapter answers"
  # The person who clicked is in the portal.
  [ -z "${GC_HELPER:-}" ] || return 0
  echo "The adapter $1 runs. Connect it in the portal, page Setup:"
  portal_link
}

# get_adapter gets the images of the adapter $1, or builds them. The service with tasks
# inside of a different adapter stays as it is.
get_adapter() {
  own_agent=""
  [ "$agent_folder" != "adapters/$1" ] || own_agent=1
  if is_release; then
    get_images "The adapter downloads" "" "groundcrew-$1-adapter:dev=$(adapter_address "$1")"
    [ -n "$own_agent" ] || return 0
    sandbox_there || get_sandbox
    release_agent
    return
  fi
  get_bases "adapters/$1/"*Dockerfile
  docker compose build "$1-adapter" || build_failed
  [ -z "$own_agent" ] || build_agent
  drop_bases
}

# drop_running_platform removes the compose copy of adapter $1 from $running,
# whether save_running wrote it as N.yml or platform_add wrote it as platform-NAME.yml.
drop_running_platform() {
  rm -f "$running/platform-$1.yml"
  [ -f "$running/files" ] || return 0
  rm -rf "$running.new"
  mkdir -p "$running.new"
  [ ! -f "$running/sandbox.toml" ] || cp "$running/sandbox.toml" "$running.new/sandbox.toml"
  if [ "$agent_folder" != "adapters/$1" ] && [ -f "$running/agent-update.sh" ]; then
    cp "$running/agent-update.sh" "$running.new/agent-update.sh"
  fi
  n=0 m=0
  while IFS= read -r path; do
    n=$((n + 1))
    [ "${path#"$PWD/"}" != "$(platform_file "$1")" ] || continue
    m=$((m + 1))
    [ ! -f "$running/$n.yml" ] || cp "$running/$n.yml" "$running.new/$m.yml"
    printf '%s\n' "$path" >> "$running.new/files"
  done < "$running/files"
  for f in "$running"/platform-*.yml; do
    [ -f "$f" ] || continue
    cp "$f" "$running.new/"
  done
  rm -rf "$running"
  mv "$running.new" "$running"
}

# platform_remove keeps the volume of the adapter: with "platform add", the person has
# the settings again.
platform_remove() {
  platform_added "$1" || die "The adapter $1 is not added."
  platform_services "$1"
  c="$(agent_container "docker compose")"
  if [ -n "$c" ] && [ "$agent_folder" = "adapters/$1" ] && ! sh "$agent_folder/update.sh" idle "$c"; then
    die "An agent of $1 works on a task now. Run the command again when no task is active. Nothing was changed."
  fi
  phase "Stopping the adapter"
  # shellcheck disable=SC2046 # One word for each service.
  docker compose rm -s -f $(printf '%s\n' "$services" | grep -vx broker) || die "The adapter did not stop. The lines above tell the cause."
  # So the broker can delete the sandboxes of its tasks. It needs the token for this.
  broker_cmd platform-off "$1" </dev/null || echo "The broker keeps the sandboxes of $1: it did not get the end of the connection." >&2
  # An older version kept the token of the adapter in a file. Delete it before .env
  # changes, so a second remove can finish after a fault.
  # The files in secrets/ belong to user 1000.
  docker run --rm --network none -v "$PWD/secrets":/s "$helper_image" rm -f "/s/adapter_$1_token" || die "The token of the adapter is there still: secrets/adapter_$1_token"
  save_compose_list "$(compose_list | grep -vxF "$(platform_file "$1")")"
  drop_running_platform "$1"
  if printf '%s\n' "$services" | grep -qx broker; then
    docker compose up -d --no-deps broker || die "The broker did not start again. The lines above tell the cause."
    wait_healthy
  fi
  echo "The adapter $1 is removed. Its settings are in its volume still."
}
