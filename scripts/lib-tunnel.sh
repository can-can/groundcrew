# shellcheck shell=sh
# shellcheck disable=SC2034,SC2154 # onboard.sh and the other lib-*.sh share the names.
#
# lib-tunnel.sh: the part of scripts/onboard.sh that starts and removes the tunnel of the
# remote entry (compose.tunnel.yml). Only the setup helper runs it, after the owner opened
# or closed the remote entry in the portal. The broker has the key of the tunnel and gives
# it to the container in memory: this script does not see it.
: "${script_name:?}"

tunnel_file=compose.tunnel.yml
tunnel_network=groundcrew-tunnel # compose.tunnel.yml

tunnel_added() { compose_list | grep -qxF "$tunnel_file"; }

# with_tunnel prints the compose files of the installation with the one of the tunnel.
with_tunnel() {
  compose_list
  tunnel_added || echo "$tunnel_file"
}

tunnel_cmd() {
  compose_files
  check_engine
  [ -z "$engine_error" ] || die "$engine_error"
  [ -n "$(broker_container)" ] || die "The broker does not run. Run: $(tell install)"
  lock
  "tunnel_$1"
}

# tunnel_open changes no setting and no service before the image is there.
tunnel_open() {
  phase "Getting the tunnel"
  # An engine from before the mode "isolated" can ignore it, and then the tunnel could reach
  # the open ports of this computer.
  major="$(docker version --format '{{.Server.Version}}' 2>/dev/null | sed 's/[^0-9].*//')"
  [ "${major:-0}" -ge 28 ] || die "The remote entry needs Docker Engine 28 or newer. Update Docker and try again."
  wanted="$(with_tunnel)"
  image="$(other_images "$tunnel_file")"
  if is_release; then
    get_images "The tunnel downloads" "" "$image=$image"
  elif ! image_id "$image" >/dev/null; then
    cause="$(docker pull -q "$image" 2>&1 >/dev/null)" || { echo "$cause" >&2; die "The download of the tunnel failed: ${cause##*: }."; }
  fi
  phase "Starting the tunnel"
  save_compose_list "$wanted"
  # A container that runs already has the old key.
  docker compose up -d --no-deps --force-recreate door tunnel || die "The tunnel did not start. The lines above tell the cause."
  # So a return to the version that runs now has the tunnel too.
  [ ! -d "$running" ] || cp "$tunnel_file" "$running/tunnel.yml"
}

# tunnel_close is good also when there is no tunnel.
tunnel_close() {
  phase "Removing the tunnel"
  wanted="$(compose_list | grep -vxF "$tunnel_file")"
  use_compose_list "$(with_tunnel)"
  docker compose rm -s -f door tunnel || die "The tunnel did not stop. The lines above tell the cause."
  docker network rm "$tunnel_network" >/dev/null 2>&1 || true
  save_compose_list "$wanted"
  drop_running "$tunnel_file" tunnel
}
