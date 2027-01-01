#!/bin/bash
#
# join.sh: adds this Mac to a Groundcrew. The portal of the Groundcrew gives the
# full command, with a one-time code. Run it ON the Mac, as the user who will own
# the Tart VMs (not as root):
#
#   curl ... https://<Docker host>:8093/join.sh | bash -s -- CODE
#
# Options after the code:
#   --replace           replace the host agent of a different Groundcrew
#   --base-image NAME   the name of the Tart VM image for the jobs
#
# A Mac that joins the same Groundcrew again keeps its settings: the VM image,
# TART_HOME, the Tart program and the log folder. An option and the TART_HOME of
# the environment win.
#
# The broker gives this file and fills in the three values below. The script
# first checks the Mac. Then it gets the host agent and its install script from
# the same broker, changes the code for the token of this Mac, and installs the
# host agent as a service of the user. It needs no admin password. A code is
# good one time; a check that fails does not use it.
set -euo pipefail

# The address of the broker, the SHA-256 of its public key (for curl), and the
# SHA-256 of its certificate (for the host agent).
address='__ADDRESS__'
pin='__PIN__'
cert='__CERT__'
# The same values as BASE_IMAGE and LABEL in macos/install-host-agent.sh.
default_base=groundcrew-macos-base
label=dev.groundcrew.gc-host
# The same values as SOURCE_IMAGE and MIN_FREE_GB of the image build
# (sandbox/internal/hostlink/vmimage/config.env).
source_image=ghcr.io/cirruslabs/macos-tahoe-xcode:latest
disk_least=110
# Free disk space in GB: what is good for the VM image and the build VMs, and the
# limit of the build when the source image is on the Mac.
disk_good=150
disk_no_download=20
image_re='^[A-Za-z0-9][A-Za-z0-9._-]*$'
# The install script writes a path with no escape.
path_re='^/[^"\\<>&]+$'
# The same script as in sandbox/internal/hostcmd/token.go: is the keychain open?
keychain_state='ObjC.import("Security"); ObjC.import("Foundation");
var p = ObjC.unwrap($.NSProcessInfo.processInfo.environment.objectForKey("GC_KEYCHAIN"));
var kc = Ref(), st = Ref();
var rc = $.SecKeychainOpen(p, kc);
if (rc === 0) rc = $.SecKeychainGetStatus(kc[0], st);
rc !== 0 ? "unknown" : ((st[0] & 1) === 1 ? "unlocked" : "locked");'
# The files of the host agent that is installed.
config="$HOME/.config/gc-host/config.json"
plist="$HOME/Library/LaunchAgents/$label.plist"

die() { echo "join: $*" >&2; exit 1; }

# ask gets a path of the broker. curl checks the public key of the broker (the
# pin) also with -k, which stops only the check of the name and the authority. A
# transfer that stalls for 30 s ends.
ask() {
  local path="$1"
  shift
  curl -q -sSk --proto '=https' --noproxy '*' --connect-timeout 15 --speed-limit 1000 --speed-time 30 --pinnedpubkey "sha256//$pin" "$@" "https://$address$path"
}

check_mac() {
  local macos
  [ "$(uname -s)" = Darwin ] || die "this command is for a Mac"
  [ "$(id -u)" != 0 ] || die "do not run this as root or with sudo; run it as the user who will own the Tart VMs"
  [ "$(uname -m)" = arm64 ] || die "Tart needs a Mac with Apple silicon, and this shell says $(uname -m). If this Mac has Apple silicon, open the terminal without Rosetta"
  macos="$(sw_vers -productVersion)"
  [ "${macos%%.*}" -ge 13 ] || die "Tart needs macOS 13 or later; this Mac has $macos"
}

check_tart() {
  [ ! -x "$tart" ] || return 0 # the one of the configuration
  tart="$(command -v tart || true)"
  if [ -z "$tart" ] && [ -x /opt/homebrew/bin/tart ]; then tart=/opt/homebrew/bin/tart; fi
  [ -n "$tart" ] || die "Tart is not on this Mac. Install it, then run the join command again:

  brew install cirruslabs/cli/tart
"
}

# check_service checks that a service of this user can start.
check_service() {
  launchctl print "gui/$(id -u)" >/dev/null 2>&1 ||
    die "the host agent is a service of your user, and it needs your session. Sign in on the screen of this Mac as $(id -un), then run the join command again"
  [ ! -f "/Library/LaunchDaemons/$label.plist" ] ||
    die "this Mac has the host agent as a system service. Remove it first, in the copy of the repository on this Mac: bash macos/install-host-agent.sh --uninstall. This also removes its settings: if it has a VM image with its own name, give --base-image to the join command. If it has its own TART_HOME, run \"export TART_HOME=...\" before the join command"
}

# check_keychain checks that the login keychain is open in this session, before the code
# is used: the install script puts the token into it. In an SSH session it is locked.
# First it asks for the state: the program security opens a window for a locked keychain,
# and waits for the password with no end.
check_keychain() {
  local item="$label.join-check" keychain got=""
  keychain="$(security login-keychain </dev/null 2>/dev/null | sed -n 's/^[[:space:]]*"\(.*\)"[[:space:]]*$/\1/p' || true)"
  keychain="${keychain:-$HOME/Library/Keychains/login.keychain-db}"
  if [ "$(GC_KEYCHAIN="$keychain" osascript -l JavaScript -e "$keychain_state" 2>/dev/null </dev/null || true)" != locked ]; then
    printf 'add-generic-password -U -s "%s" -a check -w check "%s"\n' "$item" "$keychain" | security -i >/dev/null 2>&1 || true
    got="$(security find-generic-password -s "$item" -w "$keychain" 2>/dev/null </dev/null || true)"
    security delete-generic-password -s "$item" "$keychain" >/dev/null 2>&1 </dev/null || true
  fi
  [ "$got" = check ] ||
    die "the keychain of this Mac is locked in this session, and the token must go into it. Run \"security unlock-keychain\" with the password of this user, then run the join command again. Or run the join command in the terminal on the screen of this Mac. The code is not used"
}

# has_key KEY: the configuration has this value.
has_key() { grep -q "\"$1\"[[:space:]]*:" "$config"; }

# text KEY gives a text value of the configuration ("": none that is a text).
text() {
  sed -n "s/.*\"$1\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" "$config" | head -n 1
}

cannot_read() { die "cannot read $1 in $2, and a new install would lose it. Correct this file, then run the join command again. The code is not used"; }

# keep_settings takes the settings of the host agent that is installed.
keep_settings() {
  local dir
  if [ -z "$base" ]; then
    base=gc-base # what the host agent uses when the configuration has no name
    if has_key base_image; then base="$(text base_image)"; fi
    [[ "$base" =~ $image_re ]] || cannot_read base_image "$config"
    options+=(--base-image "$base")
  fi
  if [ -z "${TART_HOME:-}" ] && [ -f "$plist" ] && grep -q TART_HOME "$plist"; then
    dir="$(LC_ALL=C tr -d '\n' < "$plist" | LC_ALL=C sed -n 's/.*<key>TART_HOME<\/key>[[:space:]]*<string>\([^<]*\)<\/string>.*/\1/p')"
    [[ "$dir" =~ $path_re ]] || cannot_read TART_HOME "$plist"
    export TART_HOME="$dir" # for tart and for the install script
  fi
  if has_key tart_bin; then
    tart="$(text tart_bin)"
    [[ "$tart" =~ $path_re ]] || cannot_read tart_bin "$config"
    [ ! -x "$tart" ] || options+=(--tart-bin "$tart")
  fi
  if has_key log_dir; then
    dir="$(text log_dir)"
    [[ "$dir" =~ $path_re ]] || cannot_read log_dir "$config"
    options+=(--log-dir "$dir")
  fi
  echo "== it uses the VM image $base${TART_HOME:+ and TART_HOME=$TART_HOME}, as before or as you said."
}

# check_agent looks for a host agent that is installed already.
check_agent() {
  local other
  [ -f "$config" ] || return 0
  other="$(text broker_addr)"
  if grep -qF "\"$cert\"" "$config"; then
    echo "== this Mac has a host agent for this Groundcrew. The new one replaces it. Until then, the old one works."
    keep_settings
  elif [ "$other" = "$address" ]; then
    [ "$replace" = 1 ] || die "the Groundcrew at $address has a new certificate, and the host agent on this Mac knows the old one. If you know the cause (a new installation, or scripts/add-mac.sh made a certificate), add --replace at the end of the join command"
    keep_settings
  elif [ "$replace" = 0 ]; then
    [[ "$other" =~ ^[A-Za-z0-9._:-]+$ ]] || other="address not known"
    die "this Mac has the host agent of a different Groundcrew ($other). A Mac can be in one Groundcrew only. To replace it, add --replace at the end of the join command"
  else
    echo "== the host agent of a different Groundcrew is replaced. Its settings are not kept: if this Mac needs a different VM image or TART_HOME, give them to the join command."
  fi
  ! has_key mesh || echo "== NOTE: the host agent on this Mac uses a mesh network. The new one does not: it connects to $address over the LAN."
}

# image_setting NAME gives a value of vm-image.env, the settings of the person for
# the image build ("": none). The environment of this shell does not count: the
# service of the host agent does not have it.
image_setting() {
  local name="$1" file="$HOME/.config/gc-host/vm-image.env"
  [ -f "$file" ] || return 0
  # shellcheck source=/dev/null
  (unset "$name"; set +eu; . "$file" </dev/null >/dev/null 2>&1; printf '%s' "${!name:-}")
}

# check_disk checks the free space for the VM image, as build-image.sh does later.
# An image that is there needs no more space. With its source image on the Mac, the
# build downloads nothing.
check_disk() {
  local store="${TART_HOME:-$HOME/.tart}" vms images source least free
  vms="$("$tart" list --source local --quiet </dev/null 2>/dev/null || true)"
  ! grep -qxF -- "$base" <<<"$vms" || return 0
  least="$(image_setting MIN_FREE_GB)"
  [[ "$least" =~ ^[0-9]+$ ]] || least="$disk_least"
  source="$(image_setting SOURCE_IMAGE)"
  images="$vms"$'\n'"$("$tart" list --source oci --quiet </dev/null 2>/dev/null || true)"
  if [ "$least" -gt "$disk_no_download" ] && grep -qxF -- "${source:-$source_image}" <<<"$images"; then
    least="$disk_no_download"
  fi
  while [ ! -d "$store" ]; do store="$(dirname "$store")"; done
  free="$(df -Pk "$store" | awk 'NR == 2 { print int($4 / 1048576) }')"
  [ "$free" -ge "$least" ] ||
    die "this Mac has $free GB of free disk space. The VM image needs $least GB or more, and $disk_good GB is better"
  [ "$free" -ge "$disk_good" ] ||
    echo "== NOTE: this Mac has $free GB of free disk space. The build VMs can need more: $disk_good GB is better."
}

get_files() {
  local no="The code is not used: run the same command again"
  echo "== get the host agent from $address"
  ask /v1/join/gc-host -f -o "$tmp/gc-host" </dev/null || die "cannot get the host agent. $no"
  ask /v1/join/install.sh -f -o "$tmp/install.sh" </dev/null || die "cannot get the install script. $no"
  chmod 755 "$tmp/gc-host"
  "$tmp/gc-host" version >/dev/null 2>&1 </dev/null || die "the host agent does not run on this Mac. $no"
}

# get_token changes the code for the token and writes the join file. No command
# line has the code or the token: printf is a part of bash.
get_token() {
  local answer status name token
  local name_re='"name":"([a-z0-9][a-z0-9-]{0,30})"' token_re='"token":"([0-9a-f]{64})"'
  answer="$(printf '{"code":"%s"}' "$code" | ask /v1/join -H 'Content-Type: application/json' --data-binary @- -w '\n%{http_code}')" ||
    die "the broker did not answer. Make a new join command in the portal"
  status="${answer##*$'\n'}"
  case "$status" in
    200) ;;
    403) die "this code is wrong, was used, is too old (30 minutes), or ended after too many bad codes. Make a new join command in the portal. Nothing on this Mac changed" ;;
    *) die "the broker answered HTTP $status. Make a new join command in the portal" ;;
  esac
  [[ "$answer" =~ $name_re ]] || die "the answer of the broker has no name"
  name="${BASH_REMATCH[1]}"
  [[ "$answer" =~ $token_re ]] || die "the answer of the broker has no token"
  token="${BASH_REMATCH[1]}"
  [[ "$answer" == *"\"cert_sha256\":\"$cert\""* ]] || die "the answer of the broker is for a different certificate"
  (umask 077; printf 'name=%s\nbroker=%s\ncert_sha256=%s\ntoken=%s\n' "$name" "$address" "$cert" "$token" > "$tmp/mac.join")
  chmod 600 "$tmp/mac.join"
}

main() {
  [[ "$address" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?:[0-9]{1,5}$ && "$pin" =~ ^[A-Za-z0-9+/]{43}=$ && "$cert" =~ ^[0-9a-f]{64}$ ]] ||
    die "this file has no broker in it. Use the join command of the portal"
  # options is for the install script.
  code=""; replace=0; base=""; tart=""; options=()
  while [ $# -gt 0 ]; do
    case "$1" in
      --replace) replace=1 ;;
      --base-image)
        [[ "${2:-}" =~ $image_re ]] || die "--base-image needs the name of a Tart VM"
        base="$2"; options+=(--base-image "$2"); shift ;;
      -*) die "unknown option $1" ;;
      *) [ -z "$code" ] || die "give one code only"; code="$1" ;;
    esac
    shift
  done
  [[ "$code" =~ ^[0-9A-Za-z]{4}-[0-9A-Za-z]{4}$ ]] || die "give the join code of the portal, for example: bash -s -- ABCD-2345"

  check_mac
  check_service
  check_keychain
  check_agent
  check_tart
  [ -n "$base" ] || base="$default_base"
  check_disk
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/groundcrew-join.XXXXXX")"
  trap 'rm -rf "$tmp"' EXIT
  get_files
  get_token
  echo "== if macOS asks to let \"Groundcrew Host\" find devices on your local network, select Allow"
  # bash 3.2 with "set -u" has an error for an empty list with no "+".
  GC_JOIN=1 bash "$tmp/install.sh" "$tmp/mac.join" --user-service --binary "$tmp/gc-host" ${options[@]+"${options[@]}"} </dev/null ||
    die "the install failed. The code is used: make a new join command in the portal"
}

# At the end of the file: a download that stops half-way runs nothing.
main "$@"
