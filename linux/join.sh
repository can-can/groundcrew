#!/bin/bash
#
# join.sh: adds this Linux machine to a Groundcrew. The portal of the Groundcrew
# gives the full command, with a one-time code. Run it ON the machine, as the
# user who will run the jobs (not as root):
#
#   curl ... https://<Docker host>:8093/join-linux.sh | bash -s -- CODE
#
# Use a computer or a virtual machine that has no other work: the jobs of all
# agents run in it as this user, and this user can use Docker.
#
# Option after the code:
#   --replace    replace the host agent of a different Groundcrew
#
# Later, on the same machine:
#   bash ~/.config/gc-host/join.sh --status       show the service
#   bash ~/.config/gc-host/join.sh --uninstall    stop and remove the host agent
#
# The broker gives this file and fills in the three values below. The script
# first checks the machine. Then it gets the host agent from the same broker,
# changes the code for the token of this machine, and installs the host agent as
# a service of the user (systemd). It uses sudo for two steps only, if it must:
# the service has to run also when the user is not signed in, and a TPM is only for
# root. A code is good one time; a check that fails does not use it.
#
# The token is never in a file on the disk. With a TPM (a chip that keeps keys), the
# token is encrypted for this TPM, and a system service puts it into /run (memory) at
# each start of the machine. With no TPM, the token is only in memory: after a restart,
# the machine asks for a new one, and you select Allow in the portal. The file "ask"
# lets this machine ask. It gives no access.
set -euo pipefail

# The address of the broker, the SHA-256 of its public key (for curl), and the
# SHA-256 of its certificate (for the host agent).
address='__ADDRESS__'
pin='__PIN__'
cert='__CERT__'
unit=gc-host.service
dir="$HOME/.config/gc-host"
config="$dir/config.json"
program="$HOME/.local/bin/gc-host"
service="$HOME/.config/systemd/user/$unit"
uid="$(id -u)"
# The token in memory, and the parts of a machine with a TPM.
token_file="${XDG_RUNTIME_DIR:-/run/user/$uid}/gc-host/token"
etc=/etc/groundcrew
tpm_unit="gc-host-token-$uid.service"
tpm_service="/etc/systemd/system/$tpm_unit"
# Free disk space in GB that is good for the images of the jobs.
disk_good=30

die() { echo "join: $*" >&2; exit 1; }

# ask gets a path of the broker. curl checks the public key of the broker (the
# pin) also with -k, which stops only the check of the name and the authority. A
# transfer that stalls for 30 s ends.
ask() {
  local path="$1"
  shift
  curl -q -sSk --proto '=https' --noproxy '*' --connect-timeout 15 --speed-limit 1000 --speed-time 30 --pinnedpubkey "sha256//$pin" "$@" "https://$address$path"
}

# user_systemd finds the systemd of the user also in a shell with no session (sudo -u, su).
user_systemd() {
  export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
  systemctl --user show-environment >/dev/null 2>&1
}

# lingers tells if the services of the user run also with no session.
lingers() { [ "$(loginctl show-user "$(id -un)" --property=Linger --value 2>/dev/null)" = yes ]; }

check_machine() {
  local program free
  [ "$(uname -s)" = Linux ] || die "this command is for a Linux machine. For a Mac, use \"Add a Mac\" in the portal"
  [ "$(id -u)" != 0 ] || die "do not run this as root or with sudo; run it as the user who will run the jobs"
  case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) die "Groundcrew has no host agent for $(uname -m)" ;;
  esac
  for program in curl git tar awk find systemctl loginctl; do
    command -v "$program" >/dev/null || die "the program $program is not on this machine. Install it, then run the join command again"
  done
  command -v docker >/dev/null || die "Docker is not on this machine. Install it (https://docs.docker.com/engine/install/), then run the join command again"
  docker version >/dev/null 2>&1 </dev/null ||
    die "this user cannot use Docker. Start Docker, and add the user to its group: sudo usermod -aG docker $(id -un). Then sign out, sign in, and run the join command again"
  free="$(df -Pk "$HOME" | awk 'NR == 2 { print int($4 / 1048576) }')"
  [ "$free" -ge "$disk_good" ] ||
    echo "== NOTE: this machine has $free GB of free disk space. The images of the jobs can need more: $disk_good GB is better."
}

# check_service makes sure that a service of this user can start and can stay.
check_service() {
  if ! lingers; then
    echo "== the host agent must run also when $(id -un) is not signed in: loginctl enable-linger"
    loginctl enable-linger "$(id -un)" >/dev/null 2>&1 </dev/null || sudo loginctl enable-linger "$(id -un)" ||
      die "cannot permit this. Run: sudo loginctl enable-linger $(id -un). Then run the join command again"
  fi
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    ! user_systemd || return 0
    sleep 1
  done
  die "the systemd of the user $(id -un) does not answer. Sign in on this machine as this user (not with su), then run the join command again"
}

# check_memory makes sure that the token can stay in memory.
check_memory() {
  [ "$(stat -f -c %T "$XDG_RUNTIME_DIR" 2>/dev/null)" = tmpfs ] ||
    die "$XDG_RUNTIME_DIR is not a folder in memory on this machine, and the token must not be on a disk"
}

# has_tpm tells if this machine has a TPM 2 that systemd can use.
has_tpm() {
  { [ -c /dev/tpmrm0 ] || [ -c /dev/tpm0 ] || [ -n "${GC_FAKE_TPM:-}" ]; } &&
    command -v systemd-creds >/dev/null && systemd-creds has-tpm2 -q >/dev/null 2>&1
}

# get_ask puts the key with which this machine can ask for a token into $tmp/ask. A
# machine that joins again keeps its key: the old host agent can need it until the end.
get_ask() {
  if [ "$(tr -d '0-9a-f\n' < "$dir/ask" 2>/dev/null | wc -c)" = 0 ] && [ "$(tr -d '\n' < "$dir/ask" 2>/dev/null | wc -c)" = 64 ]; then
    tr -d '\n' < "$dir/ask" > "$tmp/ask"
  else
    head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$tmp/ask"
  fi
  ask_sum="$(sha256sum < "$tmp/ask" | cut -d ' ' -f 1)"
  [[ "$ask_sum" =~ ^[0-9a-f]{64}$ ]] || die "sha256sum does not work on this machine"
}

# text KEY gives a text value of the configuration.
text() { sed -n "s/.*\"$1\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" "$config" | head -n 1; }

# check_agent looks for a host agent that is installed already.
check_agent() {
  local other
  [ -f "$config" ] || return 0
  if grep -qF "\"$cert\"" "$config"; then
    echo "== this machine has a host agent for this Groundcrew. The new one replaces it. Until then, the old one works."
    return 0
  fi
  other="$(text broker_addr)"
  if [ "$replace" = 1 ]; then
    echo "== the host agent for $other is replaced"
  elif [ "$other" = "$address" ]; then
    die "the Groundcrew at $address has a new certificate, and the host agent on this machine knows the old one. If you know the cause (a new installation), add --replace at the end of the join command"
  else
    die "this machine has the host agent of a different Groundcrew ($other). A machine can be in one Groundcrew only. To replace it, add --replace at the end of the join command"
  fi
}

get_files() {
  local no="The code is not used: run the same command again"
  echo "== get the host agent from $address"
  ask "/v1/join/gc-host-linux-$arch" -f -o "$tmp/gc-host" </dev/null || die "cannot get the host agent. $no"
  # This file, for --status and --uninstall: bash reads it from a pipe now.
  ask /join-linux.sh -f -o "$tmp/join.sh" </dev/null || die "cannot get the join script. $no"
  chmod 755 "$tmp/gc-host"
  "$tmp/gc-host" version >/dev/null 2>&1 </dev/null || die "the host agent does not run on this machine. $no"
}

# get_token changes the code for the token. No command line has the code or the
# token: printf is a part of bash.
get_token() {
  local answer status
  local name_re='"name":"([a-z0-9][a-z0-9-]{0,30})"' token_re='"token":"([0-9a-f]{64})"'
  answer="$(printf '{"code":"%s","os":"linux","ask":"%s"}' "$code" "$ask_sum" | ask /v1/join -H 'Content-Type: application/json' --data-binary @- -w '\n%{http_code}')" ||
    die "the broker did not answer. Make a new join command in the portal"
  status="${answer##*$'\n'}"
  case "$status" in
    200) ;;
    403) die "this code is wrong, was used, is too old (30 minutes), or ended after too many bad codes. Make a new join command in the portal. Nothing on this machine changed" ;;
    409) die "this code is for a Mac. In the portal, use \"Add a Linux machine\". Nothing on this machine changed" ;;
    *) die "the broker answered HTTP $status. Make a new join command in the portal" ;;
  esac
  [[ "$answer" =~ $name_re ]] || die "the answer of the broker has no name"
  name="${BASH_REMATCH[1]}"
  [[ "$answer" =~ $token_re ]] || die "the answer of the broker has no token"
  token="${BASH_REMATCH[1]}"
  [[ "$answer" == *"\"cert_sha256\":\"$cert\""* ]] || die "the answer of the broker is for a different certificate"
}

# save_in_tpm encrypts the token for the TPM of this machine, and installs the system
# service that reads it at each start. The token goes in on stdin.
save_in_tpm() {
  local cred="$etc/host-token-$uid.cred" name="gc-host-token-$uid" run="/run/gc-host-$uid"
  echo "== this machine has a TPM. It keeps the token, so the machine connects by itself after a restart. This needs sudo one time."
  # shellcheck disable=SC2016
  printf '%s\n' "$token" | sudo sh -c '
    set -eu; umask 077
    etc="$1" cred="$2" name="$3" run="$4" owner="$5" service="$6" unit="$7"
    IFS= read -r token
    mkdir -p "$etc"
    printf "%s\n" "$token" | systemd-creds encrypt --with-key=tpm2 --name="$name" - "$cred.new"
    [ "$(systemd-creds decrypt --name="$name" "$cred.new" -)" = "$token" ]
    mv "$cred.new" "$cred"
    # With a fault of the TPM, the folder is still of the user: the host agent asks the
    # broker for a new token and keeps it there.
    cat > "$service.new" <<UNIT
[Unit]
Description=The token of the Groundcrew host agent, from the TPM

[Service]
Type=oneshot
RemainAfterExit=yes
UMask=0077
ExecStart=/bin/sh -c "mkdir -p $run && chmod 700 $run && if systemd-creds decrypt --name=$name $cred $run/token.new; then chown -R $owner $run && mv $run/token.new $run/token; else rm -f $run/token.new; chown -R $owner $run; exit 1; fi"

[Install]
WantedBy=multi-user.target
UNIT
    chmod 644 "$service.new"
    mv "$service.new" "$service"
    systemctl daemon-reload
    systemctl enable "$unit" >/dev/null 2>&1
    systemctl restart "$unit"
  ' sh "$etc" "$cred" "$name" "$run" "$uid:$(id -g)" "$tpm_service" "$tpm_unit" &&
    [ "$(cat "$run/token" 2>/dev/null)" = "$token" ]
}

# remove_from_tpm removes what save_in_tpm made.
remove_from_tpm() {
  [ -f "$tpm_service" ] || return 0
  echo "== remove the token from the TPM service (this needs sudo)"
  # shellcheck disable=SC2016
  sudo sh -c 'systemctl disable --now "$1" >/dev/null 2>&1; rm -f "$2" "$3"; rm -rf "$4"; systemctl daemon-reload' \
    sh "$tpm_unit" "$tpm_service" "$etc/host-token-$uid.cred" "/run/gc-host-$uid"
}

# install_agent puts the files in their places and starts the service. mv changes
# a program that runs.
install_agent() {
  local since store=memory
  mkdir -p "$dir" "$HOME/.local/bin" "$(dirname "$service")"
  chmod 700 "$dir"
  if has_tpm; then
    if save_in_tpm; then
      store=tpm token_file="/run/gc-host-$uid/token"
    else
      echo "== NOTE: the TPM does not work here. The token stays only in memory."
    fi
  fi
  if [ "$store" = memory ]; then
    remove_from_tpm || true
    (umask 077; mkdir -p "${token_file%/*}"; printf '%s\n' "$token" > "$token_file.new")
    mv -f "$token_file.new" "$token_file"
  fi
  (umask 077; cp "$tmp/ask" "$dir/ask.new")
  chmod 600 "$dir/ask.new"
  printf '{\n  "name": "%s",\n  "broker_addr": "%s",\n  "cert_sha256": "%s",\n  "token_store": "%s",\n  "token_file": "%s",\n  "ask_file": "%s"\n}\n' "$name" "$address" "$cert" "$store" "$token_file" "$dir/ask" > "$dir/config.json.new"
  cp "$tmp/gc-host" "$program.new"
  chmod 755 "$program.new"
  mv -f "$program.new" "$program"
  mv -f "$dir/ask.new" "$dir/ask"
  mv -f "$dir/config.json.new" "$config"
  rm -f "$dir/token" # an older version had the token in this file
  cp "$tmp/join.sh" "$dir/join.sh"
  # KillMode: a job is a process of the host agent, and it continues when the
  # host agent starts again. %h is the home folder.
  cat > "$service" <<UNIT
[Unit]
Description=Groundcrew host agent
After=default.target

[Service]
ExecStart=%h/.local/bin/gc-host -config %h/.config/gc-host/config.json
Restart=always
RestartSec=5
KillMode=process

[Install]
WantedBy=default.target
UNIT
  since="$(date +%s)"
  systemctl --user daemon-reload
  systemctl --user enable "$unit" >/dev/null 2>&1
  systemctl --user restart "$unit"
  echo "== the host agent is installed. It connects to $address"
  for _ in $(seq 1 30); do
    if journalctl --user -u "$unit" --since "@$since" --no-pager 2>/dev/null | grep "connected to the broker" >/dev/null; then
      echo "== connected. $name is in Groundcrew. See its check on the page Machines of the portal."
      [ "$store" = tpm ] ||
        echo "== this machine has no TPM, so its token is only in memory. After a restart of the machine, open the page Machines and select Allow."
      return 0
    fi
    sleep 1
  done
  echo "join: the host agent did not connect in 30 seconds. It tries again by itself. Its log: journalctl --user -u $unit" >&2
  return 1
}

uninstall() {
  user_systemd || true
  systemctl --user disable --now "$unit" >/dev/null 2>&1 || true
  rm -f "$service" "$program" "$config" "$dir/token" "$dir/ask" "$dir/join.sh" "$token_file"
  remove_from_tpm || echo "== NOTE: the service $tpm_unit is there still. Remove it with sudo." >&2
  rmdir "$dir" 2>/dev/null || true
  systemctl --user daemon-reload >/dev/null 2>&1 || true
  echo "== the host agent is removed. The folder ~/gc-jobs with the work folders of the jobs stays: delete it if you do not need it. Remove the machine in the portal too."
}

main() {
  code=""; replace=0; arch=""; name=""; token=""; ask_sum=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --replace) replace=1 ;;
      --status) user_systemd || true; systemctl --user status "$unit" --no-pager; return ;;
      --uninstall) uninstall; return ;;
      -*) die "unknown option $1" ;;
      *) [ -z "$code" ] || die "give one code only"; code="$1" ;;
    esac
    shift
  done
  [[ "$address" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?:[0-9]{1,5}$ && "$pin" =~ ^[A-Za-z0-9+/]{43}=$ && "$cert" =~ ^[0-9a-f]{64}$ ]] ||
    die "this file has no broker in it. Use the join command of the portal"
  [[ "$code" =~ ^[0-9A-Za-z]{4}-[0-9A-Za-z]{4}$ ]] || die "give the join code of the portal, for example: bash -s -- ABCD-2345"

  check_machine
  check_agent
  check_service
  check_memory
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/groundcrew-join.XXXXXX")"
  trap 'rm -rf "$tmp"' EXIT
  get_files
  get_ask
  get_token
  install_agent
}

# At the end of the file: a download that stops half-way runs nothing.
main "$@"
