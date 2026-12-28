#!/bin/bash
#
# build-image.sh: builds the Tart VM image for the macOS jobs. It runs ON the
# Mac with Tart, as the user who owns the VMs. The host agent has this folder
# in its program and starts the script when the broker asks for the image. To
# start it by hand:
#
#   bash macos/vm-image/build-image.sh
#
# The settings and versions are in config.env, next to this file. To change
# them on one Mac, write them in ~/.config/gc-host/vm-image.env (NAME=VALUE
# lines). A value from the environment wins over the two files.
# Steps: clone SOURCE_IMAGE to a build VM, start it, run provision.sh in it,
# start it again and run the checks, stop it. Then the build VM gets the name
# BASE_IMAGE; the old image stays as <BASE_IMAGE>-prev.
# The host agent shows the last line that starts with "== " as the progress.
#
# macOS permits two macOS VMs at the same time on one Mac: one place must be
# free. The first clone of a remote image downloads many GB.
# Build VMs that the broker made before keep the old image.
set -euo pipefail
export PATH="/opt/homebrew/bin:$PATH"
DIR="$(cd "$(dirname "$0")" && pwd)"
if [ -f "$HOME/.config/gc-host/vm-image.env" ]; then
  environment="$(export -p)"
  # shellcheck source=/dev/null
  . "$HOME/.config/gc-host/vm-image.env"
  eval "$environment"
fi
# shellcheck source-path=SCRIPTDIR source=config.env
. "$DIR/config.env"
# The tart program. The host agent gives the one of its configuration.
TART="${TART_BIN:-tart}"
# Before a download, Tart deletes old images from its cache when it thinks that
# the disk is too small. They can be images of the person.
export TART_NO_AUTO_PRUNE=1

die() { echo "build-image: $*" >&2; exit 1; }
[ "$(uname -s)" = Darwin ] || die "this script is for a Mac"
command -v "$TART" >/dev/null 2>&1 || die "no tart program (brew install cirruslabs/cli/tart)"
[[ "$BASE_IMAGE" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || die "BASE_IMAGE must be a plain name"
# These checks come before the long download.
[ "$(uname -m)" = arm64 ] || die "Tart needs a Mac with Apple silicon"
macos="$(sw_vers -productVersion)"
[ "${macos%%.*}" -ge 13 ] || die "Tart needs macOS 13 or later; this Mac has $macos"
if [ -n "$MAESTRO_VERSION" ] && [[ " $BREW_FORMULAE" != *" openjdk"* ]]; then
  die "Maestro needs Java: add openjdk@17 to BREW_FORMULAE, or set MAESTRO_VERSION= (no Maestro)"
fi

BUILD="${BASE_IMAGE}-build"
LOG="${TMPDIR:-/tmp}/$BUILD.log"
store="${TART_HOME:-$HOME/.tart}"

# One build at a time: the host agent and a person use the same build VM. The
# lock is a folder with the process ID (imagebuild.go reads it also). A lock
# whose process is not a build is from a build that was killed.
LOCK="$store/$BUILD.lock"
mkdir -p "$store"
if ! mkdir "$LOCK" 2>/dev/null; then
  pid="$(cat "$LOCK/pid" 2>/dev/null || true)"
  # A build that starts at this moment has no process ID in its lock yet.
  [ -n "$pid" ] || { sleep 1; pid="$(cat "$LOCK/pid" 2>/dev/null || true)"; }
  case "$(ps -ww -o args= -p "${pid:-0}" 2>/dev/null || true)" in
    *build-image.sh*) die "a build of this image runs already (process $pid)" ;;
  esac
  rm -rf "$LOCK"
  mkdir "$LOCK" 2>/dev/null || die "a build of this image runs already"
fi
booted=""
finish() {
  [ -z "$booted" ] || "$TART" stop "$BUILD" >/dev/null 2>&1 || true
  rm -rf "$LOCK"
}
trap finish EXIT
echo $$ > "$LOCK/pid"

# The VM of a build that failed uses many GB: delete it before the disk check.
"$TART" stop "$BUILD" >/dev/null 2>&1 || true
"$TART" delete "$BUILD" >/dev/null 2>&1 || true
need="$MIN_FREE_GB"
images="$("$TART" list --source local --quiet; "$TART" list --source oci --quiet)"
if grep -qxF -- "$SOURCE_IMAGE" <<<"$images" && [ "$need" -gt 20 ]; then
  need=20 # no download: a clone uses space only for what changes
fi
free="$(df -Pk "$store" | awk 'NR == 2 { print int($4 / 1048576) }')"
[ "$free" -ge "$need" ] || die "this Mac has $free GB of free disk space; the image needs $need GB or more (MIN_FREE_GB in ~/.config/gc-host/vm-image.env changes this limit)"

# An empty value goes to the VM as "-": an empty argument can get lost.
arg() { if [ -n "$1" ]; then printf '%s' "$1"; else printf '%s' -; fi; }

VM_PID=""
wait_agent() {
  local try
  # The tries are counted, not the time: the Mac can sleep.
  for ((try = 0; try < 150; try++)); do
    if "$TART" exec "$BUILD" /usr/bin/true >/dev/null 2>&1; then return 0; fi
    kill -0 "$VM_PID" 2>/dev/null || die "the VM did not start: $(tail -c 400 "$LOG" | tr '\n' ' ')"
    sleep 2
  done
  die "the guest agent in the VM did not answer in 5 minutes (see $LOG). SOURCE_IMAGE must have the Tart guest agent"
}
boot() {
  booted=1
  # No nohup: on macOS it fails when there is no console session. The VM only
  # ignores the end of the terminal of a person.
  (trap '' HUP; exec caffeinate -i "$TART" run "$BUILD" --no-graphics --no-audio --no-clipboard) >"$LOG" 2>&1 </dev/null &
  VM_PID=$!
  wait_agent
}
halt() { "$TART" exec "$BUILD" /bin/sync; "$TART" stop --timeout 120 "$BUILD"; booted=""; }

echo "== clone $SOURCE_IMAGE -> $BUILD"
"$TART" clone "$SOURCE_IMAGE" "$BUILD"
"$TART" set "$BUILD" --cpu "$VM_CPU" --memory "$VM_MEMORY_MB"
boot
"$TART" exec -i "$BUILD" /bin/bash -s -- provision "$(arg "$BREW_FORMULAE")" "$(arg "$MAESTRO_VERSION")" \
  "$(arg "$MAESTRO_SHA256")" "$(arg "$DOWNLOAD_PLATFORMS")" < "$DIR/provision.sh"
halt
boot
"$TART" exec -i "$BUILD" /bin/bash -s -- check "$(arg "$BREW_FORMULAE")" "$(arg "$MAESTRO_VERSION")" < "$DIR/provision.sh"
halt
vms="$("$TART" list --source local --quiet)"
if grep -qx "$BASE_IMAGE" <<<"$vms"; then
  "$TART" delete "${BASE_IMAGE}-prev" >/dev/null 2>&1 || true
  "$TART" rename "$BASE_IMAGE" "${BASE_IMAGE}-prev"
fi
"$TART" rename "$BUILD" "$BASE_IMAGE"
echo "== done: $BASE_IMAGE"
"$TART" list --source local
