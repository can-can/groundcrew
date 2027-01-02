#!/bin/sh
#
# onboard.sh: installs Groundcrew, tells the status of the installation and
# gives a sign-in link for the portal. It needs only docker (and git when it
# is there, for the commit).
#
#   sh scripts/onboard.sh install [--restart-now]
#   sh scripts/onboard.sh update [--restart-now]
#   sh scripts/onboard.sh status
#   sh scripts/onboard.sh wait [--minutes N]
#   sh scripts/onboard.sh portal-link
#   sh scripts/onboard.sh network open | close
#   sh scripts/onboard.sh mac-join NAME
#   sh scripts/onboard.sh platform list | add NAME | remove NAME
#   sh scripts/onboard.sh cli
#
#   install      writes the local settings, builds the images, starts the
#                services and prints a one-time link to the portal. A second
#                run on a complete installation changes nothing.
#                --restart-now  start the broker (and the service of an adapter
#                               with tasks inside) again also when runs are
#                               active (this ends them)
#   update       gives an installation the version of this folder (after "git
#                pull") while runs are active: they continue. When a run does
#                not come back, the old version starts again (exit code 1).
#                --restart-now  also when a run cannot continue
#   status       prints the status of the steps as JSON: the core part, and then
#                the optional parts (Multica, a Mac)
#   wait         waits until a step changes, at most N minutes (default 5),
#                then prints the status
#   portal-link  prints a new one-time link to the portal
#   network      opens or closes the portal in the home network (0.0.0.0 or 127.0.0.1)
#                without stopping active runs
#   mac-join     prints a new join command for the Mac NAME, which the person
#                added in the portal. Run the command on that Mac. It has a
#                one-time code (30 minutes)
#   platform     adds or removes the adapter of a task platform (a folder of
#                adapters/), or lists them. For an adapter with a relay the broker
#                starts again, and its runs continue
#   cli          installs the command groundcrew for this user
#
# install and update also start the setup helper: a container that adds and removes the
# adapters when the owner clicks in the portal (lib-helper.sh).
#
# In an installation from a release, the command groundcrew runs this script in a
# container of the setup image (install/start.sh). It has two more commands there:
#
#   install --port N         the port of the portal
#   uninstall [--delete-data]
#
# Exit codes: 0 done, 1 failed, 2 wrong usage, 3 install or
# update stopped, because a new start would end runs. It prints no key and
# no token.
set -eu

# With the default attestations of BuildKit, a build from the cache can give an
# image a new ID. Then each install starts the broker again.
export BUILDX_NO_DEFAULT_ATTESTATIONS=1

cd "$(dirname "$0")/.."

script_name=onboard
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib.sh
. scripts/lib.sh

execd_image=opensandbox-execd:stdin-close
sandbox_image=groundcrew-sandbox:dev
broker_image=groundcrew-broker:dev
relay_image=groundcrew-relay:dev
artifacts_image=groundcrew-artifacts:dev
broker_bin=/usr/local/bin/sandbox-broker
# shellcheck source=scripts/lib-platform.sh
. scripts/lib-platform.sh
# shellcheck source=scripts/lib-tunnel.sh
. scripts/lib-tunnel.sh
# shellcheck source=scripts/lib-update.sh
. scripts/lib-update.sh
# shellcheck source=scripts/lib-helper.sh
. scripts/lib-helper.sh
# shellcheck source=scripts/lib-unlock.sh
[ ! -f scripts/lib-unlock.sh ] || . scripts/lib-unlock.sh
# shellcheck source=scripts/lib-release.sh
. scripts/lib-release.sh
. scripts/lib-programs.sh
GC_PROGRAMS="$state_dir/current"
export GC_PROGRAMS
# A release has no version from before the adapter for Multica.
moving=0
multica_inside() { false; }
multica_forget() { :; }
# shellcheck source=adapters/multica/from-inside.sh
[ ! -f adapters/multica/from-inside.sh ] || . adapters/multica/from-inside.sh

usage() {
  if is_release; then
    echo "This argument is not correct. The commands: $(tell help)" >&2
    exit 2
  fi
  echo "usage: sh scripts/onboard.sh install [--restart-now] | update [--restart-now] | status | wait [--minutes N] | portal-link | network open | network close | mac-join NAME | platform list | platform add NAME | platform remove NAME | cli" >&2
  exit 2
}

# json_escape prints $1 as the content of a JSON string.
json_escape() {
  printf '%s' "$1" | awk '
    BEGIN { for (i = 1; i < 32; i++) code[sprintf("%c", i)] = i }
    {
      if (NR > 1) printf "\\n"
      for (i = 1; i <= length($0); i++) {
        c = substr($0, i, 1)
        if (c == "\\" || c == "\"") printf "\\%s", c
        else if (c in code) printf "\\u%04x", code[c]
        else printf "%s", c
      }
    }'
}

image_id() { docker image inspect -f '{{.Id}}' "$1" 2>/dev/null; }

# short_id prints the first 12 characters of an image ID.
short_id() { image_id "$1" | sed 's/^sha256://' | cut -c1-12; }

# broker_cmd runs a subcommand of the broker in its container.
broker_cmd() { docker compose exec -T broker "$broker_bin" "$@"; }

# broker_health prints "healthy", "starting", "unhealthy" or nothing.
broker_health() {
  c="$(broker_container)"
  [ -n "$c" ] || return 0
  docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{end}}' "$c" 2>/dev/null || true
}

# compose_files uses the compose files of the installation and tells their names.
compose_files() {
  use_compose_files
  find_agent
  [ -z "$compose_names" ] || echo "This installation uses these compose files:$compose_names" >&2
}

# check_engine sets $engine_error: empty when Docker and Docker Compose answer.
check_engine() {
  engine_error=""
  if ! err="$(docker version 2>&1 >/dev/null)"; then
    engine_error="Docker does not answer: $(printf '%s\n' "$err" | head -n 1)"
  elif ! err="$(docker compose version 2>&1 >/dev/null)"; then
    engine_error="Docker Compose does not answer: $(printf '%s\n' "$err" | head -n 1)"
  fi
}

engine_tested() {
  [ -f scripts/tested-engines.txt ] || return 1
  while IFS= read -r line; do
    case "$line" in ""|"#"*) continue ;; esac
    case "$1" in *"$line"*) return 0 ;; esac
  done < scripts/tested-engines.txt
  return 1
}

settings_done() {
  [ -f .env ] && grep -q '^GC_GATEWAY=' .env && [ -d secrets ] &&
    [ -s opensandbox/sandbox.toml.local ]
}

# image_current is true when the image $1 (execd, relay, artifacts or agent) is there and its
# label has the checksum of the inputs of this repository. An image with no
# label is not current.
image_current() {
  build="scripts/build-$1.sh"
  case "$1" in execd) image="$execd_image" ;; relay) image="$relay_image" ;; artifacts) image="$artifacts_image" ;; agent) image="$agent_image" build="$agent_folder/build.sh" ;; esac
  has="$(docker image inspect -f "{{index .Config.Labels \"groundcrew.$1-inputs\"}}" "$image" 2>/dev/null || true)"
  [ -n "$has" ] && [ "$has" = "$(sh "$build" --checksum)" ]
}

images_done() {
  if is_release; then
    release_images_done
    return
  fi
  for image in "$execd_image" "$relay_image" "$artifacts_image" "$broker_image" $(platform_images); do
    image_id "$image" >/dev/null || return 1
  done
  # As build-sandbox.sh writes it.
  [ "$(short_id "$sandbox_image")-$(short_id "$execd_image")" = "$(env_value GC_SANDBOX_REV)" ]
}

# add_step adds one step to $steps: ID, state, detail, and the text for the
# person when the step has one. The first step that is not done is $next.
add_step() {
  todo=""
  if [ "$2" != "done" ]; then
    todo=",\"do\":\"$(json_escape "$(tell install)")\""
    [ -z "${4:-}" ] || todo=",\"say\":\"$(json_escape "$4")\"$todo"
    [ -n "$next" ] || next="$1"
  fi
  steps="$steps${steps:+,}{\"id\":\"$1\",\"part\":\"core\",\"who\":\"terminal\",\"state\":\"$2\",\"detail\":\"$(json_escape "$3")\"$todo}"
}

# list_steps sets $steps and $next from the results of the checks.
list_steps() {
  steps=""
  next=""
  add_step engine "$engine_state" "$engine_detail"
  add_step settings "$settings_state" "$settings_detail"
  add_step images "$images_state" "$images_detail"
  add_step services "$services_state" "$services_detail" "$services_say"
}

# lan_addresses prints the LAN addresses of this computer as the content of a JSON
# list. In a release, this script runs in a container, and $GC_LAN has them.
lan_addresses() {
  if is_release; then printf '%s\n' "${GC_LAN:-}" | tr ' ' '\n'; else lan_list; fi |
    sed -n 's/^\([0-9.][0-9.]*\)$/"\1"/p' | tr '\n' ',' | sed 's/,$//'
}

# host_checks checks this computer. It sets $engine_json, $repo_json, $steps,
# $next and the result of each check.
host_checks() {
  name=""
  tested=false
  check_engine
  if [ -z "$engine_error" ]; then
    name="$(docker info --format '{{.OperatingSystem}} {{.ServerVersion}}' 2>/dev/null || true)"
    if engine_tested "$name"; then tested=true; fi
    engine_state="done" engine_detail="Docker and Docker Compose answer."
  else
    engine_state=failed engine_detail="$engine_error"
  fi
  if settings_done; then
    settings_state="done" settings_detail="The local settings and the key files are there."
  else
    settings_state=todo settings_detail="The local settings or the key files are not there."
  fi
  if [ -z "$engine_error" ] && images_done; then
    images_state="done" images_detail="The images are there."
  else
    images_state=todo images_detail="An image is not there or is not current."
  fi
  health=""
  [ -n "$engine_error" ] || health="$(broker_health)"
  case "$health" in
    healthy) services_state="done" services_detail="The broker is healthy." ;;
    starting) services_state=running services_detail="The broker starts." ;;
    *) services_state=todo services_detail="The broker does not run or is not healthy." ;;
  esac
  services_say=""
  list_steps
  download="" missing=""
  if is_release; then missing="$(missing_programs)"; fi
  [ -z "$missing" ] || missing=",\"missing\":[$missing]"
  engine_json="{\"name\":\"$(json_escape "$name")\",\"tested\":$tested}"
  repo_json="\"$(json_escape "$(installed_version)")\""
}

# send_host_checks gives the host checks to the broker. It prints the status
# that the broker answers.
send_host_checks() {
  printf '{"engine":%s,"repo":%s,"steps":[%s],"addresses":[%s]%s%s}\n' "$engine_json" "$repo_json" "$steps" "$(lan_addresses)" "$missing" "$download" |
    broker_cmd onboarding --host-json - 2>/dev/null
}

# other_version is true when $1 and $2 are two different versions, as
# otherVersion of the broker (onboarding.go). One of them can be the short form
# of the other.
# The number of a version has points, and it counts as a whole.
other_version() {
  [ -n "$1" ] && [ -n "$2" ] && [ "$2" != dev ] || return 1
  case "$1$2" in *.*)
    [ "$1" != "$2" ]
    return ;;
  esac
  case "$1" in "$2"*) return 1 ;; esac
  case "$2" in "$1"*) return 1 ;; esac
}

no_status_text="The broker runs, but it does not give the status."

# no_status changes the steps when all host checks are done and the broker does
# not give the status. So the installation is not complete. The cause can be a
# broker from before an update, or a portal that is off.
no_status() {
  version="$(docker inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$(broker_container)" 2>/dev/null || true)"
  commit="$(installed_version)"
  if other_version "$commit" "$version"; then
    images_state=old
    images_detail="The images are from the commit $version. The repository folder is at the commit $commit."
    ! is_release || images_detail="The images are from the version $version. The folder has the version $commit."
  else
    services_state=failed
    services_detail="$no_status_text"
    services_say="Look at the log of the broker on the Docker host: $(tell logs broker)"
  fi
  list_steps
}

# status prints the status of the broker. When the broker does not answer, it
# prints the host checks in the same form. It returns 1 when the broker runs
# and does not give the status.
status() {
  host_checks
  if [ -z "$engine_error" ] && answer="$(send_host_checks)" && [ -n "$answer" ]; then
    printf '%s\n' "$answer"
    return 0
  fi
  result=0
  if [ -z "$next" ]; then
    no_status
    result=1
  fi
  # A step is not done here, so next always has a value.
  printf '{"version":"","engine":%s,"next":"%s","steps":[%s]}\n' "$engine_json" "$next" "$steps"
  return "$result"
}

build_failed() {
  drop_bases
  die "The build failed. The lines above tell the cause."
}

# stop_for_runs ends the command with exit code 3 when a new start of the
# broker would end runs, or when the number of runs is not known. $update_hint is
# a hint of install.
update_hint=""
stop_for_runs() {
  if state="$(broker_cmd status </dev/null)" &&
    runs="$(printf '%s\n' "$state" | docker run --rm -i --entrypoint "$broker_bin" "$broker_image" count-runs)"; then
    case "$runs" in ""|*[!0-9]*) runs="" ;; esac
  else
    runs=""
  fi
  if [ -z "$runs" ]; then
    echo "The number of active runs is not known. A new start of the broker can end them. Run the command again, or with --restart-now." >&2
  else
    [ "$runs" -gt 0 ] || return 0
    echo "$runs run(s) are active. A new start of the broker ends them. Run the command again when they are done, or with --restart-now.$update_hint" >&2
  fi
  exit 3
}

# service_hash prints the configuration hash of the service $1.
service_hash() {
  hash="$($compose_cmd config --hash "$1" 2>/dev/null)" || return 1
  printf '%s\n' "${hash#"$1 "}"
}

# same_start is true when "docker compose up" keeps the container $2 of the
# service $1: the container has the image $3 and the configuration of the
# compose files. When a value is not there, the answer is false.
same_start() {
  [ "$(docker inspect -f '{{.Image}}' "$2")" = "$(image_id "$3")" ] || return 1
  want="$(service_hash "$1")" || return 1
  has="$(docker inspect -f '{{index .Config.Labels "com.docker.compose.config-hash"}}' "$2" 2>/dev/null)" || return 1
  [ -n "$want" ] && [ "$has" = "$want" ]
}

# broker_same is true when "up" keeps the broker container $1.
broker_same() {
  same_start broker "$1" "$broker_image" || return 1
  has="$(broker_rev "$1")"
  [ -z "$has" ] || [ "$has" = "$(env_value GC_SANDBOX_REV)" ]
}

# new_start_necessary is true when "up" starts the broker or $agent_service
# again: a new image, a changed configuration, or for the broker an old sandbox
# image ID. $1 is GC_SANDBOX_REV from before the build.
new_start_necessary() {
  c="$(broker_container)"
  [ -n "$c" ] || return 1
  # The new start of the service with tasks inside also ends runs.
  a="$(agent_container "docker compose")"
  [ -z "$a" ] || agent_same "$a" || return 0
  [ "$(env_value GC_SANDBOX_REV)" = "$1" ] || return 0
  # An install that stopped before the new start wrote .env already. So the ID
  # that the broker has counts too.
  ! broker_same "$c"
}

# healthy_soon waits at most 120 seconds until the broker is healthy. A broker
# that ends again and again fails at once.
healthy_soon() {
  tries=0
  while [ "$(broker_health)" != healthy ]; do
    [ "$tries" -lt 60 ] || return 1
    starts="$(docker inspect -f '{{.RestartCount}}' "$(broker_container)" 2>/dev/null || true)"
    case "$starts" in ""|*[!0-9]*) starts=0 ;; esac
    [ "$starts" -lt 3 ] || return 1
    tries=$((tries + 1))
    sleep 2
  done
}

wait_healthy() {
  healthy_soon && return 0
  docker compose logs --no-color --tail 20 broker >&2 || true
  die "The broker is not healthy. The lines above are the end of its log."
}

# macs_port prints "address:port", where the compose files open the port for the
# Macs on this computer.
macs_port() {
  docker compose config broker 2>/dev/null | awk '
    /^ *- / { ip = ""; target = ""; sub(/- /, "") }
    { value = $2; gsub(/["\047]/, "", value) }
    $1 == "host_ip:" { ip = value }
    $1 == "target:" { target = value }
    $1 == "published:" && target == 8093 {
      if (ip ~ /:/) ip = "[" ip "]"
      print ip (ip == "" ? "" : ":") value
      exit
    }'
}

# check_macs_port stops the install when the port for the Macs is not free. "up"
# stops the old broker before the new one gets its ports, so there would be no
# broker. A port that the running broker has for the Macs is free for the new one.
check_macs_port() {
  bind="$(macs_port)"
  [ -n "$bind" ] || return 0
  c="$(broker_container)"
  if [ -n "$c" ] && docker port "$c" 8093/tcp 2>/dev/null | grep -q ":${bind##*:}\$"; then
    return 0
  fi
  # The setup step used this image, so it is on this computer.
  err="$(docker run --rm -p "$bind:8093" "$helper_image" true 2>&1)" && return 0
  printf '%s\n' "$err" | grep -i error >&2 || printf '%s\n' "$err" >&2
  die "Docker cannot open the port for the Macs ($bind). The line above tells the cause. If the port is in use, stop the other program, or write a line GC_MACOS_PORT=<free port> into .env. If the address is not one of this computer, correct GC_MACOS_BIND in .env. Then run the command again. No service was started or stopped."
}

portal_link() { broker_cmd portal-link </dev/null; }

# write_settings writes the local settings.
write_settings() {
  ! is_release || get_helper
  said="$(docker run --rm --network bridge -v "$PWD":/gc -w /gc "$helper_image" sh scripts/setup.sh)" ||
    die "The setup failed. The lines above tell the cause."
  if is_release; then
    release_settings "${wanted_port:-}"
  else
    printf '%s\n' "$said"
    # The folders and the name of the setup helper are not those of the person.
    [ -n "${GC_HELPER:-}" ] || command_setting
  fi
}

# command_setting writes how the texts of the portal and of the scripts call the command
# groundcrew. A value that a person wrote stays.
command_setting() {
  if ! env_value GC_COMMAND | grep -vqE '^(docker exec [0-9a-f]{12} groundcrew|sh .*/scripts/groundcrew"?)?$'; then
    set_env GC_COMMAND "$(own_command)"
  fi
  # In a container, no person installs the command.
  [ ! -f "${GC_CONTAINER_MARK:-/.dockerenv}" ] || (install_launcher) || true
}

# build_agent builds the image of the service with tasks inside when its inputs changed.
build_agent() {
  ! is_release || return 0
  [ -z "$agent_service" ] || image_current agent || sh "$agent_folder/build.sh" || build_failed
}

# build_images builds the images with changed inputs, or gets the ones of a release
# (lib-release.sh). $1 is "services" when the services can start before the sandbox image
# of a release is there, or "all". It sets $commit.
build_images() {
  if is_release; then
    release_images "$1"
    return
  fi
  for name in execd relay artifacts; do
    image_current "$name" || sh "scripts/build-$name.sh" || build_failed
  done
  GC_NO_HINT=1 sh scripts/build-sandbox.sh || build_failed
  commit="$(installed_version)"
  BROKER_VERSION="${commit:-dev}" docker compose build || build_failed
  build_agent
}

install() {
  restart_now="$1"
  check_engine
  [ -z "$engine_error" ] || die "$engine_error"
  compose_files
  lock
  if multica_inside; then multica_add; fi

  echo "== 1/4 Settings =="
  write_settings

  if is_release; then echo "== 2/4 Images =="; else echo "== 2/4 Images (the first build takes some minutes) =="; fi
  old_rev="$(env_value GC_SANDBOX_REV)"
  build_images services

  echo "== 3/4 Services =="
  check_macs_port
  if [ "$restart_now" = 0 ] && new_start_necessary "$old_rev"; then
    update_hint=" To update while they continue, run: $(tell update)"
    stop_for_runs
  fi

  [ "$moving" = 0 ] || multica_import
  moving=0
  # A wait for a moment with no task has no use now.
  waited=0
  if stop_agent_wait; then waited=1; fi
  start_services new-agent || die "The services did not start. The lines above tell the cause."
  wait_healthy
  save_running
  [ "$waited" = 0 ] || tell_page '{"agent":"done"}'
  start_helper
  if ! is_release && [ -z "${GC_PORTAL:-}" ] && [ -z "${GC_HELPER:-}" ] && [ ! -f "${GC_CONTAINER_MARK:-/.dockerenv}" ] && [ -f scripts/groundcrew ]; then
    sh scripts/groundcrew unlock --setup --auto || true
  fi

  # So the page shows the engine, the version and the download.
  host_checks
  later=""
  if is_release && ! images_done; then
    later=1
    echo "0 0" > "$state_dir/progress"
    download_check false
  fi
  send_host_checks >/dev/null || true

  echo "== 4/4 Portal link =="
  link="$(portal_link)" || die "The broker gave no link. The lines above tell the cause."
  if open_browser "$link"; then
    echo "Groundcrew runs. The portal opens in your browser."
    echo "$link"
    echo "Not open? Run: $(tell open)"
  else
    echo "Groundcrew runs. Open this link in a browser on this computer (one time, 30 minutes):"
    echo "$link"
    [ -z "${SSH_CONNECTION:-}" ] || ssh_hint
  fi
  [ -z "$later" ] || sandbox_later
}

# network_cmd opens or closes the portal port on the home network without
# stopping active runs. $1 must be "open" or "close".
network_cmd() {
  mode="$1"
  ! is_one || die "This container sets its ports in \"docker run\" (-p and GC_PAGE_PORT)."
  case "$mode" in
    open) new_bind=0.0.0.0 ;;
    close) new_bind=127.0.0.1 ;;
    *) usage ;;
  esac
  compose_files
  check_engine
  [ -z "$engine_error" ] || die "$engine_error"
  [ -n "$(broker_container)" ] || die "The broker does not run. Run: $(tell install)"
  lock
  old_bind="$(env_value GC_BIND_ADDR)"
  phase "Updating the network setting"
  set_env GC_BIND_ADDR "$new_bind"
  phase "Restarting the broker"
  if ! docker compose up -d --no-deps broker || ! healthy_soon; then
    if [ -n "$old_bind" ]; then
      set_env GC_BIND_ADDR "$old_bind"
    elif [ -f .env ]; then
      grep -v '^GC_BIND_ADDR=' .env > .env.new && mv .env.new .env || true
    fi
    docker compose up -d --no-deps broker >/dev/null 2>&1 || true
    die "The broker did not start with GC_BIND_ADDR=$new_bind. The old setting is kept."
  fi
  save_running
  host_checks
  send_host_checks >/dev/null || true
  if [ "$mode" = open ]; then
    echo "Your home network can open the portal now. The tasks continue."
  else
    echo "This portal now opens only on this computer. The tasks continue."
  fi
}

# cli installs the command groundcrew.
cli() {
  install_launcher
  echo "The command groundcrew is installed: $file"
  report_client
}

# step_marks prints the values of "next" and "state" in a status.
step_marks() {
  printf '%s\n' "$1" | grep -oE '"(next|state)"[[:space:]]*:[[:space:]]*("[^"]*"|null)' || true
}

# wait_for_change waits at most $1 minutes by the clock, so the time of the
# status calls counts too. When the broker runs and does not give the status,
# no step can change. So it ends at once and tells the cause.
wait_for_change() {
  end=$(($(date +%s) + $1 * 60))
  gives=1
  first="$(status)" || gives=0
  last="$first"
  while [ "$gives" = 1 ] && [ "$(date +%s)" -lt "$end" ]; do
    sleep 5
    last="$(status)" || gives=0
    [ "$(step_marks "$last")" = "$(step_marks "$first")" ] || break
  done
  printf '%s\n' "$last"
  [ "$gives" = 1 ] || echo "onboard: $no_status_text Look at its log: $(tell logs broker)" >&2
}

cmd="${1:-}"
[ $# -eq 0 ] || shift
case "$cmd" in
  install | update)
    restart_now=0 wanted_port=""
    while [ $# -gt 0 ]; do
      case "$1" in
        --restart-now) restart_now=1 ;;
        --port)
          # Only a release writes the ports.
          is_release && [ "$cmd" = install ] || usage
          case "${2:-}" in ""|0*|*[!0-9]*|??????*) usage ;; esac
          [ "$2" -le 65535 ] || usage
          wanted_port="$2"
          shift ;;
        *) usage ;;
      esac
      shift
    done
    "$cmd" "$restart_now"
    ;;
  status)
    [ $# -eq 0 ] || usage
    compose_files
    # The exit code of this command is 0 also when the broker gives no status.
    status || true
    ;;
  wait)
    minutes=5
    if [ $# -gt 0 ]; then
      [ $# -eq 2 ] && [ "$1" = --minutes ] || usage
      case "$2" in ""|*[!0-9]*) usage ;; esac
      minutes="$2"
      # The shell reads a number with a leading zero as octal.
      while [ "${#minutes}" -gt 1 ] && [ "${minutes#0}" != "$minutes" ]; do
        minutes="${minutes#0}"
      done
      [ "${#minutes}" -le 2 ] && [ "$minutes" -le 60 ] || usage
    fi
    compose_files
    wait_for_change "$minutes"
    ;;
  portal-link)
    [ $# -eq 0 ] || usage
    [ -n "$(broker_container)" ] || die "The broker does not run. Run: $(tell install)"
    portal_link
    ;;
  network)
    [ $# -eq 1 ] || usage
    case "$1" in open | close) ;; *) usage ;; esac
    network_cmd "$1"
    ;;
  tunnel) # only for the setup helper: the broker has the switch and the key (lib-tunnel.sh)
    [ $# -eq 1 ] || usage
    case "$1" in open | close) ;; *) usage ;; esac
    tunnel_cmd "$1"
    ;;
  mac-join)
    [ $# -eq 1 ] || usage
    # The same form as HostNameRe in the broker code.
    case "$1" in ""|-*|*[!a-z0-9-]*) usage ;; esac
    [ "${#1}" -le 31 ] || usage
    [ -n "$(broker_container)" ] || die "The broker does not run. Run: $(tell install)"
    broker_cmd mac-join "$1" </dev/null
    ;;
  platform)
    case "${1:-} $#" in "list 1" | "add 2" | "remove 2") ;; *) usage ;; esac
    [ "$1" = list ] || is_platform "$2" || die "There is no adapter $2. The adapters: $(platform_names | tr '\n' ' ')"
    compose_files
    if [ "$1" != list ]; then
      check_engine
      [ -z "$engine_error" ] || die "$engine_error"
      [ -n "$(broker_container)" ] || die "The broker does not run. Run: $(tell install)"
      lock
    fi
    cmd="platform $*" # for the texts that tell the command again
    "platform_$1" "${2:-}"
    ;;
  cli)
    [ $# -eq 0 ] || usage
    cli
    ;;
  unlock-finish)
    [ $# -eq 0 ] || usage
    unlock_finish
    ;;
  portal)
    is_release && [ "$#" = 2 ] || usage
    portal_install "$1" "$2" ;;
  change-programs)
    is_release && [ "$#" = 2 ] && program_word "$1" "$2" || usage
    program_action="$1" program_name="$2"
    if [ "$1" = works ]; then
      lock
      rm -rf "$state_dir/programs-prev/$2"
    else
      update 0
    fi ;;
  helper) # the program of the setup helper (lib-helper.sh)
    [ $# -eq 0 ] || usage
    helper_loop
    ;;
  uninstall)
    is_release || usage
    case "$*" in ""|--delete-data) ;; *) usage ;; esac
    uninstall "${1:-}"
    ;;
  *) usage ;;
esac
