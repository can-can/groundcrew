#!/bin/bash
#
# join_test.sh: tests macos/join.sh and the part of macos/install-host-agent.sh
# that it uses, with fake programs of macOS. It installs nothing and needs no
# network. Run it in a container with the bash of macOS (3.2), from the
# repository root:
#
#   docker run --rm --network none -v "$PWD":/gc:ro bash:3.2 bash /gc/scripts/test/join_test.sh
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

code=K7QF-2M9D
token=00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff
pin=abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ=
cert=ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100
address=192.0.2.20:8093
system_plist=/Library/LaunchDaemons/dev.groundcrew.gc-host.plist

mkdir "$tmp/bin"
# fake NAME writes a fake program. Its script comes from stdin.
fake() { { echo '#!/usr/bin/env bash'; cat; } > "$tmp/bin/$1"; chmod +x "$tmp/bin/$1"; }
# Each fake reads its answer from a file of the case.
fake uname <<'END'
case "$1" in -s) cat "$FAKE/system" ;; -m) cat "$FAKE/machine" ;; esac
END
fake id <<'END'
case "$1" in -u) cat "$FAKE/uid" ;; -un) echo person ;; esac
END
fake sw_vers <<'END'
cat "$FAKE/macos"
END
fake df <<'END'
echo "df $*" >> "$FAKE/log"
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
echo "/dev/disk3s5 999999999 1 $(($(cat "$FAKE/free_gb") * 1048576)) 1% /System/Volumes/Data"
END
fake launchctl <<'END'
echo "launchctl $*" >> "$FAKE/log"
case "$1 $2" in
  "print gui/501") [ ! -f "$FAKE/no_screen" ] ;;
  "print "*) [ -f "$FAKE/service" ] ;;
  "bootout "*)
    # The signals of a person or of the end of a session go to join.sh, to the
    # install script and to its commands.
    if [ -f "$FAKE/signals" ]; then
      join=""
      [ "${GC_JOIN:-}" != 1 ] || join="$(sed -n 's/^PPid:[[:space:]]*//p' "/proc/$PPID/status")"
      for s in $(cat "$FAKE/signals"); do kill "-$s" $join "$PPID" "$$"; done
    fi
    [ ! -f "$FAKE/slow" ] || /bin/sleep 1
    rm -f "$FAKE/service"
    echo "bootout is complete" >> "$FAKE/log" ;;
  "bootstrap "*)
    touch "$FAKE/service"
    echo "host agent: connected to the broker at x as air" >> "$HOME/Library/Logs/groundcrew/gc-host.log" ;;
esac
END
fake codesign <<'END'
echo "codesign $*" >> "$FAKE/log"
[ ! -f "$FAKE/codesign_fails" ]
END
fake sleep <<'END'
:
END
# The keychains are the files login and system. The program reads commands from stdin
# with -i, as the real one. Nothing with the token can be in the arguments.
fake security <<'END'
echo "security $*" >> "$FAKE/log"
file() { case "$1" in /Library/Keychains/System.keychain) echo "$FAKE/system_chain" ;; "$HOME/Library/Keychains/login.keychain-db") echo "$FAKE/login_chain" ;; *) echo "$FAKE/no_chain" ;; esac; }
case "$1" in
  login-keychain) echo "    \"$HOME/Library/Keychains/login.keychain-db\"" ;;
  -i) read -r line; [ ! -f "$FAKE/locked" ] || exit 0
    chain="$(sed 's/.* "\([^"]*\)"$/\1/' <<<"$line")"; service="$(sed 's/.* -s "\([^"]*\)".*/\1/' <<<"$line")"
    value="$(sed 's/.* -w "*\([^" ]*\)"* .*/\1/' <<<"$line")"; f="$(file "$chain")"
    case "$line" in *"dev.groundcrew.host-token"*) case "$line" in *" -T /usr/bin/security "*) ;; *) exit 1 ;; esac ;; esac
    [ "$f" != "$FAKE/system_chain" ] || [ -n "${AS_ROOT:-}" ] || exit 1
    touch "$f"; grep -v "^$service " "$f" > "$f.new"; echo "$service $value" >> "$f.new"; mv "$f.new" "$f" ;;
  find-generic-password | delete-generic-password)
    [ ! -f "$FAKE/locked" ] || exit 36
    for last in "$@"; do :; done
    f="$(file "$last")"; [ "$2" = -s ] || exit 2
    grep -q "^$3 " "$f" 2>/dev/null || exit 44
    if [ "$1" = delete-generic-password ]; then grep -v "^$3 " "$f" > "$f.new"; mv "$f.new" "$f"; exit 0; fi
    case " $* " in *" -w "*) sed -n "s/^$3 //p" "$f" ;; esac ;;
esac
END
fake osascript <<'END'
if [ -f "$FAKE/locked" ]; then echo locked; else echo unlocked; fi
END
fake sudo <<'END'
echo "sudo $*" >> "$FAKE/log"
[ ! -f "$FAKE/no_password" ] || exit 1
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
  https://192.0.2.20:8093/v1/join/gc-host) [ ! -f "$FAKE/no_program" ] || exit 22; cat "$FAKE/gc-host" > "$out" ;;
  https://192.0.2.20:8093/v1/join/install.sh) cat "$FAKE/install.sh" > "$out" ;;
  https://192.0.2.20:8093/v1/join) cat > "$FAKE/sent"; cat "$FAKE/answer" ;;
  *) exit 6 ;;
esac
END
cat > "$tmp/tart" <<'END'
#!/usr/bin/env bash
echo "tart $* TART_HOME=${TART_HOME:-}" >> "$FAKE/log"
case " $* " in *" oci "*) cat "$FAKE/oci" 2>/dev/null ;; *) cat "$FAKE/vms" ;; esac
END
chmod +x "$tmp/tart"
PATH="$tmp/bin:$PATH"
export PATH

fails=0; cases=0; case_name=""
fail() { fails=$((fails + 1)); echo "FAIL $case_name: $1"; }
# in_chain gives the token in the keychain login or system.
in_chain() { sed -n 's/^dev.groundcrew.host-token //p' "$FAKE/$1_chain" 2>/dev/null; }
# no_token_on_disk checks the files of the person.
no_token_on_disk() { eq "$(grep -rlF "$1" "$HOME" 2>/dev/null)" "" "the files with the token"; [ ! -e "$HOME/.config/gc-host/token" ] || fail "a token file"; }
eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }
has() { grep -qF -- "$1" <<<"$out" || fail "no text \"$1\" in: $out"; }
has_not() { ! grep -qF -- "$1" <<<"$out" || fail "the text \"$1\" is in the output"; }
called() { grep -qF -- "$1" "$FAKE/log" || fail "no call \"$1\""; }
not_called() { ! grep -qF -- "$1" "$FAKE/log" || fail "a call \"$1\""; }

# new_case starts a case with a good Mac that did not join.
new_case() {
  case_name="$1"
  cases=$((cases + 1))
  FAKE="$tmp/fake$cases"; HOME="$tmp/home$cases"; TMPDIR="$tmp/tmp$cases"
  export FAKE HOME TMPDIR
  unset TART_HOME
  mkdir -p "$FAKE" "$HOME" "$TMPDIR"
  cp "$tmp/tart" "$tmp/bin/tart"
  rm -f "$system_plist"
  : > "$FAKE/log"
  echo Darwin > "$FAKE/system"; echo arm64 > "$FAKE/machine"; echo 501 > "$FAKE/uid"
  echo 15.5 > "$FAKE/macos"; echo 500 > "$FAKE/free_gb"; echo other-vm > "$FAKE/vms"; echo "$pin" > "$FAKE/pin"
  printf '#!/usr/bin/env bash\necho abc1234\n' > "$FAKE/gc-host"
  printf '{"cert_sha256":"%s","name":"air","token":"%s"}\n\n200' "$cert" "$token" > "$FAKE/answer"
  # The fake install script keeps what it gets.
  cat > "$FAKE/install.sh" <<'END'
echo "install $*" >> "$FAKE/log"
cp "$1" "$FAKE/join_file"; stat -c %a "$1" > "$FAKE/join_mode"
cat > "$FAKE/install_stdin"
[ ! -f "$FAKE/install_fails" ]
END
}

# join runs the script as the join command does: from a pipe.
join() {
  out="$(sed -e "s|__ADDRESS__|$address|" -e "s|__PIN__|$pin|" -e "s|__CERT__|$cert|" "$src/macos/join.sh" | bash -s -- "$@" 2>&1)"
  status=$?
  has_not "$token"
  ! grep -qF "$token" "$FAKE/log" || fail "a command line has the token"
  ! grep "^curl" "$FAKE/log" | grep -qF "$code" || fail "a command line has the code"
  eq "$(ls -A "$TMPDIR")" "" "the temporary folder"
}

# refused checks that the script stopped before it asked the broker.
refused() {
  eq "$status" 1 "exit code"
  not_called curl
  not_called "install /"
}

new_case "a new Mac"
join "$code"
eq "$status" 0 "exit code"
eq "$(cat "$FAKE/sent")" "{\"code\":\"$code\"}" "the body"
eq "$(cat "$FAKE/join_file")" "name=air
broker=$address
cert_sha256=$cert
token=$token" "the join file"
eq "$(cat "$FAKE/join_mode")" 600 "the mode of the join file"
eq "$(cat "$FAKE/install_stdin")" "" "the input of the install script"
grep -Eq '^install [^ ]*/mac\.join --user-service --binary [^ ]*/gc-host$' "$FAKE/log" || fail "the install command: $(grep '^install' "$FAKE/log")"
not_called "NO -q"
eq "$(grep '^curl' "$FAKE/log" | grep -c -- ' --speed-limit [0-9]* --speed-time [0-9]* ')" 3 "the calls with an end for a transfer that stalls"
has_not "NOTE"
# The code is the last thing that goes out.
eq "$(grep '^curl' "$FAKE/log" | grep -o 'https://.*' | tr '\n' ' ')" "https://$address/v1/join/gc-host https://$address/v1/join/install.sh https://$address/v1/join " "the order"

new_case "a Mac that is not good"
echo Linux > "$FAKE/system"; join "$code"; refused; has "for a Mac"; echo Darwin > "$FAKE/system"
echo x86_64 > "$FAKE/machine"; join "$code"; refused; has "Apple silicon"; echo arm64 > "$FAKE/machine"
echo 0 > "$FAKE/uid"; join "$code"; refused; has "root"; echo 501 > "$FAKE/uid"
echo 12.7.1 > "$FAKE/macos"; join "$code"; refused; has "macOS 13 or later"; has "12.7.1"; echo 13.0 > "$FAKE/macos"
touch "$FAKE/no_screen"; join "$code"; refused; has "Sign in on the screen"; rm "$FAKE/no_screen"
touch "$FAKE/locked"; join "$code"; refused; has "security unlock-keychain"; has "The code is not used"; rm "$FAKE/locked"
! grep -q "^security .*\(-i\|password\)" "$FAKE/log" || fail "security opens a window for a locked keychain"
join; refused; has "code"
join "$code; id"; refused
join "$code" --bad; refused
join "$code"
eq "$status" 0 "exit code at the end"

new_case "no Tart"
rm "$tmp/bin/tart"
join "$code"
refused
has "brew install cirruslabs/cli/tart"

new_case "the disk"
echo 109 > "$FAKE/free_gb"; join "$code"; refused; has "has 109 GB"; has "needs 110 GB"
echo 110 > "$FAKE/free_gb"; join "$code"; eq "$status" 0 "110 GB"; has "NOTE"; has "110 GB"
echo 149 > "$FAKE/free_gb"; join "$code"; eq "$status" 0 "149 GB"; has "NOTE"
echo 150 > "$FAKE/free_gb"; join "$code"; eq "$status" 0 "150 GB"; has_not "NOTE"
called "df -Pk $HOME"
export TART_HOME="$HOME/disk2/tart"
mkdir "$HOME/disk2"
join "$code"
called "df -Pk $HOME/disk2"

new_case "the disk: the image is there"
echo 5 > "$FAKE/free_gb"
printf 'other-vm\ngroundcrew-macos-base\n' > "$FAKE/vms"
join "$code"
eq "$status" 0 "exit code"
not_called "df "
has_not "NOTE"

# The build needs no download then: it stops below 20 GB (build-image.sh).
source_image=ghcr.io/cirruslabs/macos-tahoe-xcode:latest
new_case "the disk: the source image is there"
echo 20 > "$FAKE/free_gb"
echo "$source_image" > "$FAKE/oci"
join "$code"
eq "$status" 0 "20 GB"
has "NOTE"
echo 19 > "$FAKE/free_gb"; : > "$FAKE/log"; join "$code"; refused; has "needs 20 GB"
echo "$source_image-2" > "$FAKE/oci"; echo 109 > "$FAKE/free_gb"; join "$code"; refused; has "needs 110 GB"

new_case "the disk: the person has settings for the image"
mkdir -p "$HOME/.config/gc-host"
printf 'echo text\nSOURCE_IMAGE="my source"\n' > "$HOME/.config/gc-host/vm-image.env"
printf 'other-vm\nmy source\n' > "$FAKE/vms"
echo 20 > "$FAKE/free_gb"; join "$code"; eq "$status" 0 "a source image of the person"
# The service of the host agent does not have the environment of this shell.
export SOURCE_IMAGE=other-vm MIN_FREE_GB=1
echo "$source_image" > "$FAKE/oci"
echo 'VM_CPU=6' > "$HOME/.config/gc-host/vm-image.env"
echo 19 > "$FAKE/free_gb"; : > "$FAKE/log"; join "$code"; refused; has "needs 20 GB"
unset SOURCE_IMAGE MIN_FREE_GB
rm "$FAKE/oci"
echo 'MIN_FREE_GB=70' > "$HOME/.config/gc-host/vm-image.env"
echo 69 > "$FAKE/free_gb"; join "$code"; refused; has "needs 70 GB"
echo 70 > "$FAKE/free_gb"; join "$code"; eq "$status" 0 "a limit of the person"

new_case "the disk: join.sh has the values of the build"
settings="$src/sandbox/internal/hostlink/vmimage/config.env"
eq "$(sed -n 's/^source_image=//p' "$src/macos/join.sh")" "$(sed -n 's/^SOURCE_IMAGE="${SOURCE_IMAGE:-\(.*\)}"$/\1/p' "$settings")" "the source image"
eq "$(sed -n 's/^disk_least=//p' "$src/macos/join.sh")" "$(sed -n 's/^MIN_FREE_GB="${MIN_FREE_GB:-\(.*\)}"$/\1/p' "$settings")" "the limit"

new_case "a code that is not good"
printf '{"error":"x"}\n\n403' > "$FAKE/answer"
join "$code"
eq "$status" 1 "exit code"
has "wrong, was used, is too old (30 minutes), or ended after too many bad codes"
not_called "install /"

new_case "the broker has a fault"
printf '{"error":"x"}\n\n500' > "$FAKE/answer"
join "$code"
eq "$status" 1 "exit code"
has "HTTP 500"
not_called "install /"

new_case "a different certificate in the answer"
printf '{"cert_sha256":"%s","name":"air","token":"%s"}\n\n200' "$token" "$token" > "$FAKE/answer"
join "$code"
eq "$status" 1 "exit code"
not_called "install /"

new_case "a download that fails does not use the code"
touch "$FAKE/no_program"
join "$code"
eq "$status" 1 "exit code"
has "The code is not used"
[ ! -f "$FAKE/sent" ] || fail "the code was sent"

new_case "a program that does not run does not use the code"
printf '#!/usr/bin/env bash\nexit 1\n' > "$FAKE/gc-host"
join "$code"
eq "$status" 1 "exit code"
[ ! -f "$FAKE/sent" ] || fail "the code was sent"

new_case "the install fails"
touch "$FAKE/install_fails"
join "$code"
eq "$status" 1 "exit code"
has "The code is used"

new_case "a Mac that has a host agent"
mkdir -p "$HOME/.config/gc-host"
printf '{\n  "broker_addr": "%s",\n  "cert_sha256": "%s"\n}\n' "$address" "$cert" > "$HOME/.config/gc-host/config.json"
join "$code"
eq "$status" 0 "exit code"
has "has a host agent for this Groundcrew"
# A different Groundcrew: only when the person says so.
sed -i "s/$cert/$(printf '%064d' 1)/; s/$address/other.local:8093/" "$HOME/.config/gc-host/config.json"
: > "$FAKE/log"
join "$code"
refused
has "a different Groundcrew"
has "other.local:8093"
has "--replace"
join "$code" --replace --base-image my-image
eq "$status" 0 "exit code with --replace"
has "are not kept"
grep -q ' --base-image my-image$' "$FAKE/log" || fail "no --base-image"
# The same Groundcrew with a new certificate.
sed -i "s/other.local:8093/$address/" "$HOME/.config/gc-host/config.json"
: > "$FAKE/log"
join "$code"
refused
has "has a new certificate"
has "--replace"
has_not "a different Groundcrew"
join "$code" --replace
eq "$status" 0 "exit code with --replace and the same address"
has_not "are not kept"
has_not "mesh"
# A mesh build.
sed -i 's/^{/{\n  "mesh": {"hostname": "air", "tags": []},/' "$HOME/.config/gc-host/config.json"
join "$code" --replace
eq "$status" 0 "exit code with a mesh build"
has "NOTE: the host agent on this Mac uses a mesh network"

new_case "a system service"
mkdir -p "${system_plist%/*}"; touch "$system_plist"
join "$code"
refused
has "system service"
has "--base-image"
has "TART_HOME"
rm "$system_plist"

# From here on, the real install script runs.
new_case "the real install script"
cp "$src/macos/install-host-agent.sh" "$FAKE/install.sh"
join "$code"
eq "$status" 0 "exit code"
has "The Mac air is connected to the broker"
has_not "Delete the join file"
has_not "macos/install-host-agent.sh"
# Groundcrew builds the image after a join. The person does not do it.
has 'Tart has no local VM "groundcrew-macos-base" yet. Groundcrew builds it itself'
has "page Setup"
has_not "Jobs fail"
has_not "build-image.sh"
eq "$(in_chain login)" "$token" "the token"
no_token_on_disk "$token"
grep -qF "\"token_store\": \"keychain\"" "$HOME/.config/gc-host/config.json" || fail "the store in the configuration"
grep -qF "\"keychain\": \"$HOME/Library/Keychains/login.keychain-db\"" "$HOME/.config/gc-host/config.json" || fail "the keychain in the configuration"
eq "$(wc -l < "$FAKE/login_chain" | tr -d ' ')" 1 "the items in the keychain"
grep -qF "\"broker_addr\": \"$address\"" "$HOME/.config/gc-host/config.json" || fail "the address in the configuration"
[ -x "$HOME/Applications/Groundcrew Host.app/Contents/MacOS/gc-host" ] || fail "no app"
not_called "bootstrap system"
# A copy of the script is on the Mac, for a Mac with no repository.
out="$(bash "$HOME/.config/gc-host/install-host-agent.sh" --status 2>&1)"
has "service gui/501/dev.groundcrew.gc-host"

# The second install fails: the files of the host agent that works stay.
new_token="$(printf '%064d' 7)"
printf '{"cert_sha256":"%s","name":"air","token":"%s"}\n\n200' "$cert" "$new_token" > "$FAKE/answer"
echo "# old" >> "$HOME/Applications/Groundcrew Host.app/Contents/MacOS/gc-host"
touch "$FAKE/codesign_fails"
: > "$FAKE/log"
join "$code"
eq "$status" 1 "exit code of an install that fails"
eq "$(in_chain login)" "$token" "the token after an install that failed"
grep -q "# old" "$HOME/Applications/Groundcrew Host.app/Contents/MacOS/gc-host" || fail "the app was replaced"
not_called bootout
[ -f "$FAKE/service" ] || fail "the service stopped"
rm "$FAKE/codesign_fails"
echo "$token" > "$HOME/.config/gc-host/token" # an older version had this file
join "$code"
eq "$status" 0 "exit code of the next install"
eq "$(in_chain login)" "$new_token" "the new token"
no_token_on_disk "$new_token"
! grep -q "# old" "$HOME/Applications/Groundcrew Host.app/Contents/MacOS/gc-host" || fail "the app is the old one"
eq "$(ls -A "$HOME/Applications")" "Groundcrew Host.app" "the folder of the app"
out="$(bash "$HOME/.config/gc-host/install-host-agent.sh" --uninstall 2>&1)"
[ ! -e "$HOME/.config/gc-host" ] && [ ! -e "$HOME/Applications/Groundcrew Host.app" ] || fail "the uninstall left files"
eq "$(in_chain login)" "" "the token after the uninstall"

config=.config/gc-host/config.json
plist=Library/LaunchAgents/dev.groundcrew.gc-host.plist
new_case "a second join keeps the settings of the Mac"
cp "$src/macos/install-host-agent.sh" "$FAKE/install.sh"
mkdir -p "$HOME/disk 2" "$HOME/opt"
export TART_HOME="$HOME/disk 2/tart"
join "$code" --base-image my-image
eq "$status" 0 "exit code of the first join"
unset TART_HOME
# The person also changed two paths.
cp "$tmp/tart" "$HOME/opt/tart"
sed -i -e "s|\"tart_bin\": .*|\"tart_bin\": \"$HOME/opt/tart\",|" -e "s|\"log_dir\": .*|\"log_dir\": \"$HOME/my logs\"|" "$HOME/$config"
cp "$HOME/$config" "$FAKE/config"; cp "$HOME/$plist" "$FAKE/plist"
grep -q '"base_image": "my-image"' "$FAKE/config" || fail "the first join has the wrong image"
grep -qF "<string>$HOME/disk 2/tart</string>" "$FAKE/plist" || fail "the first join has no TART_HOME"
# 40 GB are sufficient, because the image is there.
echo 40 > "$FAKE/free_gb"; printf 'other-vm\nmy-image\n' > "$FAKE/vms"
: > "$FAKE/log"
join "$code"
eq "$status" 0 "exit code of the second join"
has "my-image"
has "$HOME/disk 2/tart"
has_not "NOTE"
eq "$(cat "$HOME/$config")" "$(cat "$FAKE/config")" "the configuration"
eq "$(cat "$HOME/$plist")" "$(cat "$FAKE/plist")" "the service file"
called "tart list --source local --quiet TART_HOME=$HOME/disk 2/tart"
# An option and the environment win.
export TART_HOME="$HOME/disk3"
printf 'my-image\nnew-image\n' > "$FAKE/vms"
join "$code" --base-image new-image
unset TART_HOME
eq "$status" 0 "exit code with an option"
grep -q '"base_image": "new-image"' "$HOME/$config" || fail "--base-image did not win"
grep -qF "<string>$HOME/disk3</string>" "$HOME/$plist" || fail "TART_HOME of the environment did not win"
# The Tart program of the configuration is not there now: the one of the PATH.
rm "$HOME/opt/tart"
join "$code"
eq "$status" 0 "exit code with no saved Tart program"
grep -qF "\"tart_bin\": \"$tmp/bin/tart\"" "$HOME/$config" || fail "the wrong Tart program: $(cat "$HOME/$config")"

new_case "settings that the script cannot read are not lost"
cp "$src/macos/install-host-agent.sh" "$FAKE/install.sh"
join "$code"
cp "$HOME/$config" "$FAKE/config"
cannot_read() { # KEY VALUE
  sed "s|\"$1\": \"[^\"]*\"|\"$1\": $2|" "$FAKE/config" > "$HOME/$config"
  : > "$FAKE/log"
  join "$code"
  refused
  has "$1"
}
cannot_read base_image '"a; b"'
cannot_read base_image 7
cannot_read tart_bin '"tart"'
cannot_read log_dir '"/a\\u0020b"'
cp "$FAKE/config" "$HOME/$config"
printf 'bplist00 TART_HOME \377 /x' > "$HOME/$plist"
: > "$FAKE/log"
join "$code"
refused
has "TART_HOME"

# With no base_image, the host agent uses gc-base (hostcmd.go).
new_case "a configuration with no name of the image"
cp "$src/macos/install-host-agent.sh" "$FAKE/install.sh"
join "$code"
sed -i '/base_image/d' "$HOME/$config"
join "$code"
eq "$status" 0 "exit code"
grep -q '"base_image": "gc-base"' "$HOME/$config" || fail "the image changed"

new_case "a signal while the old host agent stops"
cp "$src/macos/install-host-agent.sh" "$FAKE/install.sh"
join "$code"
has_not "up to 40 s"
for signals in HUP INT TERM "INT HUP TERM"; do
  echo "$signals" > "$FAKE/signals"
  : > "$FAKE/log"
  join "$code"
  has "up to 40 s"
  called "bootout is complete"
  called "bootstrap gui/501"
  [ -f "$FAKE/service" ] || fail "$signals: the Mac has no host agent"
  eq "$(ls -A "$HOME/Applications")" "Groundcrew Host.app" "$signals: the folder of the app"
done
rm "$FAKE/signals"

# The end of an SSH connection: nobody reads the output, and each echo fails.
new_case "the terminal closes while the old host agent stops"
cp "$src/macos/install-host-agent.sh" "$FAKE/install.sh"
join "$code"
touch "$FAKE/slow"
: > "$FAKE/log"
sed -e "s|__ADDRESS__|$address|" -e "s|__PIN__|$pin|" -e "s|__CERT__|$cert|" "$src/macos/join.sh" > "$FAKE/join.sh"
bash "$FAKE/join.sh" "$code" 2>&1 | while read -r line; do case "$line" in *"up to 40 s"*) break ;; esac; done
called "bootout is complete"
called "bootstrap gui/501"
[ -f "$FAKE/service" ] || fail "the Mac has no host agent"

# The old way: the join file of scripts/add-mac.sh and a system service.
new_case "a system service of the install script"
printf 'name=air\nbroker=%s\ncert_sha256=%s\ntoken=%s\n' "$address" "$cert" "$token" > "$FAKE/mac.join"
mkdir -p "${system_plist%/*}"
install_system() {
  : > "$FAKE/log"
  out="$(bash "$src/macos/install-host-agent.sh" "$FAKE/mac.join" --binary "$FAKE/gc-host" 2>&1)"
  status=$?
}
install_system
eq "$status" 0 "exit code"
has "Delete the join file"
has 'NOTE: Tart has no local VM "groundcrew-macos-base". Jobs fail until you build it (macos/vm-image/build-image.sh).'
called "sudo launchctl bootstrap system $system_plist"
grep -q "<string>$HOME/.local/bin/gc-host</string>" "$system_plist" || fail "the service file"
eq "$(in_chain system)$(in_chain login)" "$token" "the token in the system keychain only"
no_token_on_disk "$token"
grep -qF '"keychain": "/Library/Keychains/System.keychain"' "$HOME/.config/gc-host/config.json" || fail "the keychain in the configuration"
echo "HUP INT TERM" > "$FAKE/signals"
sed -i "s/$token/$new_token/" "$FAKE/mac.join"
install_system
eq "$status" 0 "exit code with signals"
has "up to 40 s"
[ -f "$FAKE/service" ] || fail "the Mac has no host agent"
eq "$(in_chain system)" "$new_token" "the token"
# No admin password: the host agent that works stays.
sed -i "s/$new_token/$token/" "$FAKE/mac.join"
touch "$FAKE/no_password"
install_system
eq "$status" 1 "exit code with no password"
eq "$(in_chain system)" "$new_token" "the token after an install that failed"
[ -f "$FAKE/service" ] || fail "the service stopped"
rm "$system_plist"

new_case "the values of the scripts are the same"
eq "$(sed -n 's/^default_base=//p' "$src/macos/join.sh")" "$(sed -n 's/^BASE_IMAGE=//p' "$src/macos/install-host-agent.sh")" "the name of the VM image"
eq "$(sed -n 's/^label=//p' "$src/macos/join.sh")" "$(sed -n 's/^LABEL=//p' "$src/macos/install-host-agent.sh")" "the name of the service"

if [ "$fails" -gt 0 ]; then
  echo "join_test: $fails check(s) failed in $cases cases"
  exit 1
fi
echo "join_test: all $cases cases passed"
