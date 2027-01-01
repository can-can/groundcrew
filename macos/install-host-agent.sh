#!/bin/bash
#
# install-host-agent.sh: adds this Mac to a Groundcrew. Run it ON the Mac, as
# the user who owns the Tart VMs (not as root), in a copy of this repository:
#
#   bash macos/install-host-agent.sh <join file> [--broker host:port]
#        [--binary /path/to/gc-host] [--tart-bin /path/to/tart]
#        [--base-image name] [--log-dir /path] [--user-service] [--print]
#   bash macos/install-host-agent.sh --status
#   bash macos/install-host-agent.sh --uninstall
#
#   <join file>     the file secrets/mac_<name>.join that scripts/add-mac.sh
#                   made on the Docker host. It has the name of this Mac, the
#                   broker address, the certificate fingerprint and the token.
#   --broker        the address of the broker as this Mac sees it, if the join
#                   file has none, or to use a different one.
#   --binary        a program gc-host that is built already. Without it the
#                   script uses sandbox/bin/gc-host, or builds it (with
#                   Docker, or with Go if this Mac has no Docker).
#   --tart-bin      the tart program (default: found in the PATH).
#   --base-image    the Tart VM image for the jobs (default: the value of
#                   BASE_IMAGE below; see macos/vm-image).
#   --log-dir       the folder for the logs of the VMs and of the image build
#                   (default: ~/Library/Logs/groundcrew).
#   --user-service  make a service of the user (LaunchAgent), not a system
#                   service. It needs no admin password, but it starts only
#                   when the user signs in, and macOS stops its connection to
#                   a broker on the LAN until you permit "Groundcrew Host" on
#                   the screen of the Mac (the question "find devices on local
#                   networks", or System Settings, Privacy & Security, Local
#                   Network). For this permission the program is in the app
#                   ~/Applications/Groundcrew Host.app: macOS does not keep
#                   the permission of a program that is not in an app.
#   --print         show the configuration and the service file; change nothing.
#
# A new install writes the default of each option that you do not give. The join
# command of the portal (macos/join.sh) gives the options of the install before.
#
# Default: a system service (LaunchDaemon) that runs as this user. It starts
# when the Mac starts. The script asks for the admin password (sudo) for this
# step only.
#
# It writes: ~/.local/bin/gc-host, ~/.config/gc-host/config.json, the service file,
# and the log ~/Library/Logs/groundcrew/gc-host.log. The token goes into the keychain,
# never into a file and never on a command line: into the login keychain for a service
# of the user, and into the system keychain for a system service, which starts before
# the user signs in.
# It also keeps a copy of itself in ~/.config/gc-host/, for --status and
# --uninstall on a Mac with no copy of the repository.
#
# macos/join.sh runs this script with --user-service and a join file that it
# removes. It sets GC_JOIN=1 (only for some texts).
set -euo pipefail

# ---- Values you can change ----
# The name of the launchd service.
LABEL=dev.groundcrew.gc-host
# The Tart VM image that the build VMs are clones of (macos/vm-image).
BASE_IMAGE=groundcrew-macos-base
# The name of the token in the keychain (sandbox/internal/hostcmd/token.go).
KEYCHAIN_SERVICE=dev.groundcrew.host-token
# The Go image for the build; the same as in broker.Dockerfile (golang:1.26.12).
GO_IMAGE=golang@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f
# ---- End of the values ----

die() { echo "install-host-agent: $*" >&2; exit 1; }
usage() { sed -n '3,41p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/.." && pwd)"
cfgdir="$HOME/.config/gc-host"
bindir="$HOME/.local/bin"
# The app of the user service (see --user-service).
appdir="$HOME/Applications/Groundcrew Host.app"
# The copy of this script on the Mac.
self="$cfgdir/install-host-agent.sh"
logdir="$HOME/Library/Logs/groundcrew"
log="$logdir/gc-host.log"
aplist="$HOME/Library/LaunchAgents/$LABEL.plist"
dplist="/Library/LaunchDaemons/$LABEL.plist"

mode=install; joinf=""; broker=""; binary=""; tartbin=""; base="$BASE_IMAGE"; vmlogs="$logdir"; usersvc=0; print=0
while [ $# -gt 0 ]; do
  case "$1" in
    --status) mode=status ;;
    --uninstall) mode=uninstall ;;
    --user-service) usersvc=1 ;;
    --print) print=1 ;;
    --broker) [ $# -ge 2 ] || usage; broker="$2"; shift ;;
    --binary) [ $# -ge 2 ] || usage; binary="$2"; shift ;;
    --tart-bin) [ $# -ge 2 ] || usage; tartbin="$2"; shift ;;
    --base-image) [ $# -ge 2 ] || usage; base="$2"; shift ;;
    --log-dir) [ $# -ge 2 ] || usage; vmlogs="$2"; shift ;;
    -h|--help) usage ;;
    -*) echo "install-host-agent: unknown option $1" >&2; usage ;;
    *) [ -z "$joinf" ] || usage; joinf="$1" ;;
  esac
  shift
done

[ "$(uname -s)" = Darwin ] || die "this script is for a Mac"
[ "$(id -u)" != 0 ] || die "do not run this as root; run it as the user who owns the Tart VMs"
uid="$(id -u)"
user="$(id -un)"

# state shows the service and the last log lines.
state() {
  local found=0 dom
  for dom in system "gui/$uid"; do
    if launchctl print "$dom/$LABEL" >/dev/null 2>&1; then
      found=1
      echo "service $dom/$LABEL:"
      launchctl print "$dom/$LABEL" | grep -E '^[[:space:]]*(state|pid|last exit code) =' || true
    fi
  done
  [ "$found" = 1 ] || echo "service $LABEL: not installed"
  if [ -f "$log" ]; then
    echo "-- the last log lines ($log):"
    tail -n 5 "$log"
  fi
}

# login_keychain gives the path of the login keychain of the user.
login_keychain() {
  local path
  path="$(security login-keychain | sed -n 's/^[[:space:]]*"\(.*\)"[[:space:]]*$/\1/p' || true)"
  printf '%s\n' "${path:-$HOME/Library/Keychains/login.keychain-db}"
}
system_keychain=/Library/Keychains/System.keychain

# save_token puts the token into the keychain $1, and reads it back. "security -i"
# reads its command from stdin, so the token is not on a command line. Only the program
# security can read the item with no question to the user.
save_token() {
  local as=()
  [ "$1" != "$system_keychain" ] || as=(sudo)
  printf 'add-generic-password -U -s "%s" -a "%s" -D "Groundcrew token" -T /usr/bin/security -w "%s" "%s"\n' "$KEYCHAIN_SERVICE" "$name" "$token" "$1" |
    ${as[@]+"${as[@]}"} security -i >/dev/null 2>&1 || true
  [ "$(security find-generic-password -s "$KEYCHAIN_SERVICE" -a "$name" -w "$1" 2>/dev/null </dev/null)" = "$token" ]
}

# forget_tokens removes the tokens of the host agent from the keychain $1.
forget_tokens() {
  local as=()
  [ "$1" != "$system_keychain" ] || as=(sudo)
  while security find-generic-password -s "$KEYCHAIN_SERVICE" "$1" >/dev/null 2>&1 </dev/null; do
    ${as[@]+"${as[@]}"} security delete-generic-password -s "$KEYCHAIN_SERVICE" "$1" >/dev/null 2>&1 </dev/null || return 1
  done
}

# wait_gone waits until launchd has no service with the label in a domain.
# The old program stops its commands in the VMs first (up to 30 s).
wait_gone() {
  for _ in $(seq 1 40); do
    launchctl print "$1/$LABEL" >/dev/null 2>&1 || return 0
    sleep 1
  done
  return 0
}

if [ "$mode" = status ]; then
  state
  exit 0
fi

if [ "$mode" = uninstall ]; then
  if launchctl print "gui/$uid/$LABEL" >/dev/null 2>&1; then
    launchctl bootout "gui/$uid/$LABEL" 2>/dev/null || true
    wait_gone "gui/$uid"
  fi
  rm -f "$aplist"
  if [ -f "$dplist" ] || launchctl print "system/$LABEL" >/dev/null 2>&1; then
    echo "== remove the system service (this needs the admin password)"
    sudo launchctl bootout "system/$LABEL" 2>/dev/null || true
    wait_gone system
    sudo rm -f "$dplist"
  fi
  rm -f "$bindir/gc-host"
  rm -rf "$appdir"
  # The folder had the token of this Mac in an older version.
  rm -rf "$cfgdir"
  forget_tokens "$system_keychain" || echo "   NOTE: the token is in the system keychain still. Delete \"$KEYCHAIN_SERVICE\" in the program Keychain Access." >&2
  forget_tokens "$(login_keychain)" || echo "   NOTE: the token is in the login keychain still. Delete \"$KEYCHAIN_SERVICE\" in the program Keychain Access." >&2
  echo "== the host agent is removed from this Mac."
  echo "   The logs stay in $logdir, and the VMs stay in Tart. A VM that is on stays on."
  echo "   To see the VMs: tart list. To remove one: tart stop <name>; tart delete <name>."
  echo "   Remove the Mac from the broker also: in the portal, or with scripts/add-mac.sh --remove <name> (docs/macos.md)"
  exit 0
fi

# ---- Install ----
[ -n "$joinf" ] || usage
[ -f "$joinf" ] || die "no join file $joinf (make it on the Docker host: scripts/add-mac.sh <name>)"

# Read the join file as data. It is never run as a script.
name=""; jbroker=""; fp=""; token=""
while IFS= read -r line || [ -n "$line" ]; do
  case "$line" in
    name=*) name="${line#name=}" ;;
    broker=*) jbroker="${line#broker=}" ;;
    cert_sha256=*) fp="${line#cert_sha256=}" ;;
    token=*) token="${line#token=}" ;;
  esac
done < "$joinf"
[ -n "$broker" ] || broker="$jbroker"

[[ "$name" =~ ^[a-z0-9][a-z0-9-]{0,30}$ ]] || die "the join file has no good name"
[[ "$fp" =~ ^[0-9a-f]{64}$ ]] || die "the join file has no good certificate fingerprint"
[[ "$token" =~ ^[0-9a-f]{64}$ ]] || die "the join file has no good token"
[ -n "$broker" ] || die "no broker address: give --broker host:port (the address of the Docker host as this Mac sees it, and the port for the Macs, usually 8093)"
[[ "$broker" =~ ^[A-Za-z0-9._-]+:[0-9]{1,5}$ ]] || die "the broker address must be host:port, for example docker-host.local:8093"
[[ "$base" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || die "--base-image must be the name of a local Tart VM"
[[ "$user" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ ]] || die "the user name $user has a character that is not permitted here"

if [ -z "$tartbin" ]; then
  tartbin="$(command -v tart || true)"
  if [ -z "$tartbin" ] && [ -x /opt/homebrew/bin/tart ]; then tartbin=/opt/homebrew/bin/tart; fi
fi
if [ -z "$tartbin" ] && [ "$print" = 1 ]; then tartbin=/opt/homebrew/bin/tart; fi
[ -n "$tartbin" ] || die "no tart program on this Mac. Install Tart (brew install cirruslabs/cli/tart), or give --tart-bin"
[ "$print" = 1 ] || [ -x "$tartbin" ] || die "$tartbin is not a program"
tart_home="${TART_HOME:-}"
# The values go into a JSON file and an XML file with no escape.
if [ "$usersvc" = 1 ]; then keychain="$(login_keychain)"; else keychain="$system_keychain"; fi
for v in "$tartbin" "$HOME" "$tart_home" "$vmlogs" "$keychain"; do
  case "$v" in
    *[\"\\\<\>\&]*|*$'\n'*) die "a path has a character that is not permitted: $v" ;;
  esac
done

config="$(cat <<JSON
{
  "name": "$name",
  "broker_addr": "$broker",
  "cert_sha256": "$fp",
  "token_store": "keychain",
  "keychain": "$keychain",
  "tart_bin": "$tartbin",
  "base_image": "$base",
  "log_dir": "$vmlogs"
}
JSON
)"

# The program of the service: the app for a user service.
prog="$bindir/gc-host"
[ "$usersvc" = 1 ] && prog="$appdir/Contents/MacOS/gc-host"
userkey=""
[ "$usersvc" = 1 ] || userkey="  <key>UserName</key>
  <string>$user</string>
"
# Tart keeps its VMs in TART_HOME when it is set (for example on a second disk).
tartkey=""
[ -z "$tart_home" ] || tartkey="    <key>TART_HOME</key>
    <string>$tart_home</string>
"
plist="$(cat <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- The host agent of Groundcrew on a Mac with Tart. Made by
     macos/install-host-agent.sh; a new install writes this file again. -->
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>$LABEL</string>
$userkey  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>$HOME</string>
$tartkey  </dict>
  <key>ProgramArguments</key>
  <array>
    <string>$prog</string>
    <string>--config</string>
    <string>$cfgdir/config.json</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <!-- Start again after each exit, not more than one time in 30 seconds. -->
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>30</integer>
  <!-- The program stops its commands in the VMs before it exits. -->
  <key>ExitTimeOut</key>
  <integer>30</integer>
  <!-- A VM ("tart run") is a child of the program. A restart of the program
       must leave the VMs on. -->
  <key>AbandonProcessGroup</key>
  <true/>
  <key>ProcessType</key>
  <string>Interactive</string>
  <key>StandardOutPath</key>
  <string>$log</string>
  <key>StandardErrorPath</key>
  <string>$log</string>
</dict>
</plist>
PLIST
)"

if [ "$print" = 1 ]; then
  echo "== $cfgdir/config.json"
  echo "$config"
  if [ "$usersvc" = 1 ]; then echo "== $aplist"; else echo "== $dplist"; fi
  echo "$plist"
  exit 0
fi

[ "$(uname -m)" = arm64 ] || die "Tart needs a Mac with Apple silicon (arm64)"
if [ "$usersvc" = 1 ] && [ -f "$dplist" ]; then
  die "a system service is installed. Remove it first: bash macos/install-host-agent.sh --uninstall"
fi

# ---- The program ----
if [ -z "$binary" ]; then
  binary="$repo/sandbox/bin/gc-host"
  if [ ! -s "$binary" ]; then
    echo "== build gc-host (darwin/arm64)"
    if command -v docker >/dev/null 2>&1; then
      docker run --rm -v "$repo":/gc -w /gc "$GO_IMAGE" sh macos/build-host-agent.sh
    elif command -v go >/dev/null 2>&1; then
      (cd "$repo" && sh macos/build-host-agent.sh)
    else
      die "no program gc-host, and this Mac has no Docker and no Go to build it. Build it on the Docker host (see macos/build-host-agent.sh), copy sandbox/bin/gc-host to this Mac, and give --binary"
    fi
  fi
fi
[ -s "$binary" ] || die "no program at $binary"

echo "== write the files"
mkdir -p "$bindir" "$logdir"
(umask 077; mkdir -p "$cfgdir")
chmod 700 "$cfgdir"
install -m 755 "$binary" "$bindir/gc-host.new"
ver="$("$bindir/gc-host.new" version 2>/dev/null)" || { rm -f "$bindir/gc-host.new"; die "$binary does not run on this Mac (is it a darwin/arm64 build?)"; }
mv "$bindir/gc-host.new" "$bindir/gc-host"
if [ "$usersvc" = 1 ]; then
  # An app with its own identifier: macOS keeps the Local Network permission
  # for it. The signature is ad hoc (no Apple account is necessary). The new app
  # takes the place of the old one only when it is complete.
  mkdir -p "$HOME/Applications"
  newdir="$(mktemp -d "$HOME/Applications/.gc-host.XXXXXX")"
  trap 'rm -rf "$newdir"' EXIT
  newapp="$newdir/${appdir##*/}"
  mkdir -p "$newapp/Contents/MacOS"
  install -m 755 "$bindir/gc-host" "$newapp/Contents/MacOS/gc-host"
  cat > "$newapp/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>$LABEL</string>
<key>CFBundleName</key><string>Groundcrew Host</string>
<key>CFBundleExecutable</key><string>gc-host</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleVersion</key><string>1</string>
<key>CFBundleShortVersionString</key><string>1.0</string>
<key>LSUIElement</key><true/>
<key>NSLocalNetworkUsageDescription</key><string>Groundcrew Host connects to the Groundcrew broker on your network to run macOS jobs.</string>
</dict></plist>
PLIST
  codesign --force -s - "$newapp" >/dev/null 2>&1 || die "codesign could not sign the app of the host agent"
fi
(umask 077; printf '%s\n' "$config" > "$cfgdir/config.json.new")
printf '%s\n' "$plist" > "$cfgdir/$LABEL.plist"
[ "$0" -ef "$self" ] || install -m 755 "$0" "$self"
echo "   gc-host $ver, Mac $name, broker $broker, tart $tartbin"

vms="$("$tartbin" list --source local --quiet 2>/dev/null || true)"
if ! grep -qx "$base" <<<"$vms"; then
  if [ "${GC_JOIN:-}" = 1 ]; then
    echo "   Tart has no local VM \"$base\" yet. Groundcrew builds it itself when the Mac is connected: this can take an hour or more. The page Setup of the portal shows the progress."
  else
    echo "   NOTE: Tart has no local VM \"$base\". Jobs fail until you build it (macos/vm-image/build-image.sh)."
  fi
fi

# Only the log lines of this start count for the result below.
before=0
[ ! -f "$log" ] || before="$(wc -l < "$log" | tr -d ' ')"

if [ "$usersvc" = 1 ]; then
  mkdir -p "$HOME/Library/LaunchAgents"
else
  echo "== the system service needs the admin password of this Mac (sudo)"
  sudo install -o root -g wheel -m 644 "$cfgdir/$LABEL.plist" "$dplist"
fi
echo "== put the token into the keychain"
save_token "$keychain" ||
  die "the keychain $keychain did not take the token. If this is an SSH connection, run this first: security unlock-keychain. Or use the terminal on the screen of this Mac. The host agent that was here before still works"
if launchctl print "gui/$uid/$LABEL" >/dev/null 2>&1 || launchctl print "system/$LABEL" >/dev/null 2>&1; then
  echo "== the old host agent stops its work, and then the new one starts: up to 40 s. Do not stop this command."
else
  echo "== start the service"
fi

# From here to the start of the new service, a stop would leave the Mac with no
# host agent. So this shell and its commands ignore the signals of a person and
# of a terminal that closes. There is also no output: with no terminal, an echo
# fails and ends the script.
trap '' INT HUP TERM PIPE
if [ "$usersvc" = 1 ]; then
  rm -rf "$appdir"
  mv "$newapp" "$appdir"
fi
mv "$cfgdir/config.json.new" "$cfgdir/config.json"
rm -f "$cfgdir/token" # an older version had the token in this file
if [ "$usersvc" = 1 ]; then
  mv "$cfgdir/$LABEL.plist" "$aplist"
  launchctl bootout "gui/$uid/$LABEL" 2>/dev/null || true
  wait_gone "gui/$uid"
  launchctl bootstrap "gui/$uid" "$aplist"
else
  # A service of the user from an older install must not keep the name.
  if launchctl print "gui/$uid/$LABEL" >/dev/null 2>&1; then
    launchctl bootout "gui/$uid/$LABEL" 2>/dev/null || true
    wait_gone "gui/$uid"
  fi
  rm -f "$aplist"
  sudo launchctl bootout "system/$LABEL" 2>/dev/null || true
  wait_gone system
  sudo launchctl bootstrap system "$dplist"
fi
trap - INT HUP TERM PIPE

# Wait for the first result in the log: connected, or a fault.
echo "== wait for the connection to the broker (up to 30 s)"
result=""
for _ in $(seq 1 15); do
  sleep 2
  result="$(tail -n "+$((before + 1))" "$log" 2>/dev/null | grep -E 'host agent: (connected|no connection)|gc-host: ' | tail -n 1 || true)"
  case "$result" in
    *"host agent: connected"*|*"no connection to the broker"*|*"refused the name or the token"*|*"is not the configured one"*) break ;;
  esac
done
state
echo
case "$result" in
  *"host agent: connected"*)
    echo "== done. The Mac $name is connected to the broker."
    [ "${GC_JOIN:-}" = 1 ] || echo "   Delete the join file on this Mac now: rm $joinf" ;;
  *)
    echo "== the files and the service are installed, but the Mac is not connected yet."
    echo "   See the log lines above and \"Problems\" in docs/macos.md."
    echo "   The service tries again by itself. To see the state: bash $self --status" ;;
esac
