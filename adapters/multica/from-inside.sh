# shellcheck shell=sh
# shellcheck disable=SC2034 # onboard.sh and lib-update.sh read $moving.
#
# from-inside.sh: the part of scripts/onboard.sh for an installation whose version has
# Multica inside the broker (all versions before the adapters). An install or an update
# then adds the adapter by itself, with the settings that the broker has. The broker
# keeps its copy until the next update, so that the old version can come back.
#
#   multica_inside   is such a version there?
#   multica_add      puts the adapter in COMPOSE_FILE. $moving is 1 from here on
#   multica_import   copies the settings, starts the adapter, and looks if it gets to
#                    Multica as the broker does. The broker and its runs continue
#   multica_undo     takes it all back, when the new version does not start or stay
#   multica_forget   deletes the copy that the broker has
: "${script_name:?}"

moving=0

multica_inside() {
  c="$(broker_container)"
  if [ -n "$c" ]; then
    files="$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.config_files"}}' "$c" 2>/dev/null || true)"
    case "$(real_compose_files "$files")," in *adapters/multica/compose.yml,*) return 1 ;; esac
  else
    ! platform_added multica || return 1
  fi
  [ -n "$(docker ps -a -q --filter label=com.docker.compose.service=multica-agent \
    --filter label=com.docker.compose.oneoff=False \
    --filter "label=com.docker.compose.project.working_dir=$PWD" 2>/dev/null)" ]
}

multica_add() {
  moving=1
  old_list="$(compose_list | grep -vxF "$(platform_file multica)")"
  save_compose_list "$(printf '%s\n' "$old_list"; platform_file multica)"
  find_agent
}

# multica_check prints what the proxy to Multica says. $1 is its URL (default: the
# one of the adapter).
multica_check() { docker compose exec -T multica-adapter /usr/local/bin/multica-adapter check ${1:+"$1"} </dev/null; }

multica_import() {
  COMPOSE_FILE="$COMPOSE_FILE:adapters/multica/import.yml" docker compose run --rm --no-deps -T multica-import </dev/null ||
    die "The Multica settings of the broker cannot be copied to the adapter. No service was changed."
  docker compose up -d --no-deps multica-adapter ||
    die "The adapter for Multica does not start. The lines above tell the cause. No other service was changed."
  [ "$(broker_health)" = healthy ] || return 0
  tries=1
  until now="$(multica_check 2>&1)"; do
    [ "$tries" -lt 5 ] || break
    tries=$((tries + 1))
    sleep 2
  done
  was="$(multica_check http://broker:8094 2>&1)" ||
    die "Multica does not answer the version that runs ($was), so a check of the new version is not possible. Run the command again when Multica answers, or remove its connection in the portal. No other service was changed."
  [ "$was" = "$now" ] ||
    die "The adapter for Multica does not get the same answer as the version that runs. No other service was changed.
The broker: $was
The adapter: $now"
}

multica_undo() {
  moving=0
  apart docker compose rm -s -f multica-adapter >/dev/null 2>&1 || true
  # The events that the new broker kept for the adapter. The old version has them too.
  docker run --rm --network none -v groundcrew-key-homes:/h "$helper_image" rm -rf /h/.adapters/multica || true
  save_compose_list "$old_list"
}

multica_forget() {
  platform_added multica || return 0
  docker run --rm --network none -v groundcrew-key-homes:/h -v groundcrew-login-store:/l "$helper_image" \
    rm -f /h/.settings/multica.json /h/.settings/skills.json /l/secrets/multica_daemon_token /l/secrets/multica_broker_token ||
    echo "The old copy of the Multica tokens is in the volume groundcrew-login-store still." >&2
}
