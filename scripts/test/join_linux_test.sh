#!/bin/bash
#
# join_linux_test.sh: tests linux/join.sh with fake programs. It installs nothing
# and needs no network. Run it in a container, from the repository root:
#
#   docker run --rm --network none -v "$PWD":/gc:ro bash:3.2 bash /gc/scripts/test/join_linux_test.sh
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

code=K7QF-2M9D
token=00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff
pin=abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ=
cert=ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100
address=192.0.2.20:8093

mkdir "$tmp/bin"
# fake NAME writes a fake program. Its script comes from stdin.
fake() { { echo '#!/usr/bin/env bash'; cat; } > "$tmp/bin/$1"; chmod +x "$tmp/bin/$1"; }
fake uname <<'END'
case "$1" in -s) cat "$FAKE/system" ;; -m) cat "$FAKE/machine" ;; esac
END
fake id <<'END'
case "$1" in -u) cat "$FAKE/uid" ;; -un) echo person ;; esac
END
fake df <<'END'
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
echo "/dev/sda1 999999999 1 $(($(cat "$FAKE/free_gb") * 1048576)) 1% /"
END
fake docker <<'END'
[ ! -f "$FAKE/no_docker" ]
END
fake git <<'END'
:
END
fake sleep <<'END'
:
END
fake systemctl <<'END'
echo "systemctl $*" >> "$FAKE/log"
case "$*" in
  *show-environment) [ ! -f "$FAKE/no_systemd" ] ;;
  # The service of the TPM runs its command.
  "restart gc-host-token-"*) sh -c "$(sed -n 's/^ExecStart=\/bin\/sh -c "\(.*\)"$/\1/p' "/etc/systemd/system/$2")" ;;
esac
END
fake stat <<'END'
[ "$1" = -f ] || exec "$REAL_STAT" "$@"
cat "$FAKE/fs"
END
# The fake TPM "encrypts" with a prefix.
fake systemd-creds <<'END'
echo "systemd-creds $*" >> "$FAKE/log"
[ ! -f "$FAKE/bad_tpm" ] || [ "$1" = has-tpm2 ] || exit 1
for last in "$@"; do :; done
case "$1" in
  has-tpm2) [ -f "$FAKE/tpm" ] ;;
  encrypt) { printf 'sealed:'; tr '0-9a-f' 'g-v'; } > "$last" ;;
  decrypt) for f in "$@"; do case "$f" in /*) in="$f"; break ;; esac; done
    sed 's/^sealed://' "$in" | tr 'g-v' '0-9a-f' | if [ "$last" = - ]; then cat; else cat > "$last"; fi ;;
esac
END
fake chown <<'END'
echo "chown $*" >> "$FAKE/log"
END
fake journalctl <<'END'
[ -f "$FAKE/no_connection" ] || echo "gc-host: connected to the broker at x as tests-1"
END
fake loginctl <<'END'
echo "loginctl $*" >> "$FAKE/log"
case "$1" in
  show-user) if [ -f "$FAKE/linger" ]; then echo yes; else echo no; fi ;;
  enable-linger) [ ! -f "$FAKE/linger_needs_root" ] || [ -n "${AS_ROOT:-}" ] || exit 1; touch "$FAKE/linger" ;;
esac
END
fake sudo <<'END'
echo "sudo $*" >> "$FAKE/log"
[ ! -f "$FAKE/no_sudo" ] || exit 1
AS_ROOT=1 exec "$@"
END
# The fake curl is the broker. It writes its arguments to the log.
fake curl <<'END'
echo "curl $*" >> "$FAKE/log"
[ "$1" = -q ] || echo "NO -q" >> "$FAKE/log"
case " $* " in *" --pinnedpubkey sha256//$(cat "$FAKE/pin") "*) ;; *) exit 90 ;; esac
out=""; url=""
while [ $# -gt 0 ]; do
  case "$1" in -o) out="$2"; shift ;; https://*) url="$1" ;; esac
  shift
done
case "$url" in
  https://192.0.2.20:8093/v1/join/gc-host-linux-*) [ ! -f "$FAKE/no_program" ] || exit 22; printf '#!/usr/bin/env bash\necho %s\n' "${url##*-}" > "$out" ;;
  https://192.0.2.20:8093/join-linux.sh) cat "$FAKE/join.sh" > "$out" ;;
  https://192.0.2.20:8093/v1/join) cat > "$FAKE/sent"; cat "$FAKE/answer" ;;
  *) exit 6 ;;
esac
END
REAL_STAT="$(command -v stat)"
export REAL_STAT
PATH="$tmp/bin:$PATH"
export PATH

fails=0; cases=0; case_name=""
fail() { fails=$((fails + 1)); echo "FAIL $case_name: $1"; }
eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }
has() { grep -qF -- "$1" <<<"$out" || fail "no text \"$1\" in: $out"; }
has_not() { ! grep -qF -- "$1" <<<"$out" || fail "the text \"$1\" is in the output"; }
called() { grep -qF -- "$1" "$FAKE/log" || fail "no call \"$1\""; }
not_called() { ! grep -qF -- "$1" "$FAKE/log" || fail "a call \"$1\""; }
nothing_installed() { eq "$(cd "$HOME" && find . -type f)" "" "the files of the home folder"; not_called "https://$address/v1/join "; }

# new_case starts a case with a good machine that did not join.
new_case() {
  case_name="$1"
  cases=$((cases + 1))
  FAKE="$tmp/fake$cases"; HOME="$tmp/home$cases"; TMPDIR="$tmp/tmp$cases"
  XDG_RUNTIME_DIR="$tmp/run$cases"
  export FAKE HOME TMPDIR XDG_RUNTIME_DIR
  unset GC_FAKE_TPM
  mkdir -p "$FAKE" "$HOME" "$TMPDIR" "$XDG_RUNTIME_DIR"
  echo tmpfs > "$FAKE/fs"
  : > "$FAKE/log"; touch "$FAKE/linger"
  echo Linux > "$FAKE/system"; echo x86_64 > "$FAKE/machine"; echo 1000 > "$FAKE/uid"; echo 500 > "$FAKE/free_gb"; echo "$pin" > "$FAKE/pin"
  sed -e "s|__ADDRESS__|$address|" -e "s|__PIN__|$pin|" -e "s|__CERT__|$cert|" "$src/linux/join.sh" > "$FAKE/join.sh"
  printf '{"cert_sha256":"%s","name":"tests-1","token":"%s"}\n\n200' "$cert" "$token" > "$FAKE/answer"
}

# join runs the script as the join command does: from a pipe.
join() {
  out="$(bash -s -- "$@" < "$FAKE/join.sh" 2>&1)"
  status=$?
  has_not "$token"
  ! grep -qF "$token" "$FAKE/log" || fail "a command line has the token"
  ! grep "^curl" "$FAKE/log" | grep -qF "$code" || fail "a command line has the code"
  eq "$(grep -rlF "$token" "$HOME" /etc/groundcrew /etc/systemd/system 2>/dev/null)" "" "the files on the disk with the token"
  eq "$(ls -A "$TMPDIR")" "" "the temporary folder"
}

new_case "a new machine"
join "$code"
eq "$status" 0 "the exit code"
has "connected. tests-1 is in Groundcrew"
key="$(cat "$HOME/.config/gc-host/ask")"
eq "${#key}" 64 "the length of the key for a question"
eq "$(cat "$FAKE/sent")" "{\"code\":\"$code\",\"os\":\"linux\",\"ask\":\"$(printf %s "$key" | sha256sum | cut -d ' ' -f 1)\"}" "the request"
has "this machine has no TPM"
eq "$("$HOME/.local/bin/gc-host" version)" amd64 "the program"
mem="$XDG_RUNTIME_DIR/gc-host/token"
eq "$(cat "$mem")" "$token" "the token"
eq "$(stat -c %a "$mem")" 600 "the mode of the token"
eq "$(stat -c %a "${mem%/*}")" 700 "the mode of its folder"
eq "$(stat -c %a "$HOME/.config/gc-host/ask")" 600 "the mode of the key for a question"
eq "$(stat -c %a "$HOME/.config/gc-host")" 700 "the mode of the folder"
eq "$(tr -d ' \n' < "$HOME/.config/gc-host/config.json")" \
  "{\"name\":\"tests-1\",\"broker_addr\":\"$address\",\"cert_sha256\":\"$cert\",\"token_store\":\"memory\",\"token_file\":\"$mem\",\"ask_file\":\"$HOME/.config/gc-host/ask\"}" "the configuration"
unit="$HOME/.config/systemd/user/gc-host.service"
grep -qxF "KillMode=process" "$unit" || fail "the jobs stop with the service"
grep -qxF "ExecStart=%h/.local/bin/gc-host -config %h/.config/gc-host/config.json" "$unit" || fail "the command of the service"
called "systemctl --user enable gc-host.service"; called "systemctl --user restart gc-host.service"
not_called sudo; not_called "NO -q"
cmp -s "$FAKE/join.sh" "$HOME/.config/gc-host/join.sh" || fail "the copy of the script"
# The same machine joins again, then it leaves. An older version had a file with the token.
echo old > "$HOME/.config/gc-host/token"
join "$code"
eq "$status" 0 "the second join"
[ ! -e "$HOME/.config/gc-host/token" ] || fail "the file with the old token is there"
eq "$(cat "$HOME/.config/gc-host/ask")" "$key" "the key for a question after the second join"
has "The new one replaces it"
out="$(bash "$HOME/.config/gc-host/join.sh" --uninstall 2>&1)"; eq "$?" 0 "--uninstall"
called "systemctl --user disable --now gc-host.service"
eq "$(cd "$HOME" && find . -type f)" "" "the files after --uninstall"
[ ! -e "$mem" ] || fail "the token is in memory after --uninstall"

new_case "a machine with a TPM"
export GC_FAKE_TPM=1; touch "$FAKE/tpm"; mkdir -p /etc/systemd/system
join "$code"
eq "$status" 0 "the exit code"; has "this machine has a TPM"; has_not "has no TPM"
cred=/etc/groundcrew/host-token-1000.cred
eq "$(cat /run/gc-host-1000/token)" "$token" "the token from the TPM"
grep -q '^sealed:' "$cred" || fail "no encrypted token"
eq "$(stat -c %a "$cred")" 600 "the mode of the encrypted token"
grep -qF '"token_store": "tpm"' "$HOME/.config/gc-host/config.json" || fail "the configuration"
grep -qF '"token_file": "/run/gc-host-1000/token"' "$HOME/.config/gc-host/config.json" || fail "the place of the token"
[ ! -e "$XDG_RUNTIME_DIR/gc-host" ] || fail "a second token in memory"
called "systemd-creds encrypt --with-key=tpm2 --name=gc-host-token-1000 "
called "systemctl enable gc-host-token-1000.service"
called "chown -R 1000:"
# A start of the machine: /run is empty, and the service writes the token again.
rm -r /run/gc-host-1000
systemctl restart gc-host-token-1000.service
eq "$(cat /run/gc-host-1000/token)" "$token" "the token after a start of the machine"
# The disk is in a different computer: no token, and the folder is of the user.
rm -r /run/gc-host-1000; : > "$FAKE/log"; touch "$FAKE/bad_tpm"
! systemctl restart gc-host-token-1000.service || fail "a fault of the TPM is no fault of the service"
eq "$(ls -A /run/gc-host-1000)" "" "the files after a fault of the TPM"
called "chown -R 1000:"
rm "$FAKE/bad_tpm"
out="$(bash "$HOME/.config/gc-host/join.sh" --uninstall 2>&1)"; eq "$?" 0 "--uninstall"
eq "$(ls -d "$cred" /etc/systemd/system/gc-host-token-1000.service /run/gc-host-1000 2>/dev/null)" "" "the files of the TPM after --uninstall"

new_case "a TPM that does not work"
export GC_FAKE_TPM=1; touch "$FAKE/tpm" "$FAKE/bad_tpm"
join "$code"
eq "$status" 0 "the exit code"; has "The token stays only in memory"
eq "$(cat "$XDG_RUNTIME_DIR/gc-host/token")" "$token" "the token"
grep -qF '"token_store": "memory"' "$HOME/.config/gc-host/config.json" || fail "the configuration"
unset GC_FAKE_TPM

new_case "arm64 and little disk"
echo aarch64 > "$FAKE/machine"; echo 12 > "$FAKE/free_gb"
join "$code"
eq "$status" 0 "the exit code"; has "12 GB of free disk space"
eq "$("$HOME/.local/bin/gc-host" version)" arm64 "the program"

new_case "the service must stay: loginctl is sufficient"
rm "$FAKE/linger"
join "$code"
eq "$status" 0 "the exit code"; called "loginctl enable-linger person"; not_called sudo

new_case "the service must stay: sudo"
rm "$FAKE/linger"; touch "$FAKE/linger_needs_root"
join "$code"
eq "$status" 0 "the exit code"; called "sudo loginctl enable-linger person"

new_case "no sudo"
rm "$FAKE/linger"; touch "$FAKE/linger_needs_root" "$FAKE/no_sudo"
join "$code"
eq "$status" 1 "the exit code"; has "Run: sudo loginctl enable-linger person"; nothing_installed

# A check that fails does not use the code.
bad() { new_case "$1"; "$2"; join "$code"; eq "$status" 1 "the exit code"; has "$3"; nothing_installed; }
is_mac() { echo Darwin > "$FAKE/system"; }
is_root() { echo 0 > "$FAKE/uid"; }
is_old() { echo i686 > "$FAKE/machine"; }
no_docker() { touch "$FAKE/no_docker"; }
no_systemd() { touch "$FAKE/no_systemd"; }
no_memory() { echo ext2/ext3 > "$FAKE/fs"; }
no_program() { touch "$FAKE/no_program"; }
bad "a Mac" is_mac "this command is for a Linux machine"
bad "root" is_root "do not run this as root"
bad "a different processor" is_old "no host agent for i686"
bad "Docker is not for this user" no_docker "sudo usermod -aG docker person"
bad "no systemd of the user" no_systemd "does not answer"
bad "no folder in memory" no_memory "is not a folder in memory"
bad "no host agent at the broker" no_program "The code is not used"

new_case "the code of a Mac"
printf '{"error":"x"}\n409' > "$FAKE/answer"
join "$code"
eq "$status" 1 "the exit code"; has "this code is for a Mac"; eq "$(find "$HOME" -type f)" "" "the files"

new_case "a bad code"
printf '{"error":"x"}\n403' > "$FAKE/answer"
join "$code"
eq "$status" 1 "the exit code"; has "this code is wrong, was used"

new_case "the certificate of a different broker"
printf '{"cert_sha256":"%s","name":"tests-1","token":"%s"}\n\n200' "${cert/ff/00}" "$token" > "$FAKE/answer"
join "$code"
eq "$status" 1 "the exit code"; has "a different certificate"; eq "$(find "$HOME" -type f)" "" "the files"

new_case "a different Groundcrew"
mkdir -p "$HOME/.config/gc-host"
printf '{\n  "name": "x",\n  "broker_addr": "other.local:8093",\n  "cert_sha256": "00"\n}\n' > "$HOME/.config/gc-host/config.json"
join "$code"
eq "$status" 1 "the exit code"; has "a different Groundcrew (other.local:8093)"; not_called "https://$address"
join "$code" --replace
eq "$status" 0 "--replace"; grep -qF "$address" "$HOME/.config/gc-host/config.json" || fail "the configuration is old"

new_case "no connection"
touch "$FAKE/no_connection"
join "$code"
eq "$status" 1 "the exit code"; has "It tries again by itself"

for args in "" "bad" "$code $code" "$code --no"; do
  new_case "arguments: $args"
  # shellcheck disable=SC2086
  join $args
  eq "$status" 1 "the exit code"; eq "$(cat "$FAKE/log")" "" "the calls"
done

new_case "half of the file"
out="$(head -c 6000 "$FAKE/join.sh" | bash -s -- "$code" 2>&1)"
eq "$(cat "$FAKE/log")" "" "the calls"

[ "$fails" = 0 ] || { echo "$fails check(s) failed in $cases cases"; exit 1; }
echo "PASS $cases cases"
