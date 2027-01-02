#!/bin/sh
#
# install_test.sh: tests the parts of a release that run on the computer of the person:
# install/install.sh, and the command groundcrew (scripts/groundcrew, lib-host.sh). It
# has a fake docker, and it starts no container. Run it in a container, from the
# repository root, also with bash 3.2, which is /bin/sh of macOS:
#
#   docker run --rm --network none -v "$PWD":/gc:ro alpine:3 sh /gc/scripts/test/install_test.sh
#   docker run --rm --network none -v "$PWD":/gc:ro bash:3.2 bash -c 'ln -sf /usr/local/bin/bash /bin/sh; sh /gc/scripts/test/install_test.sh'
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
if [ ! -f /.dockerenv ] && [ ! -f /run/.containerenv ]; then
  echo "install_test: run this script only in a container." >&2
  exit 1
fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
cat > "$tmp/bin/docker" <<'END'
#!/bin/sh
# Each call goes to the log, with "|" between the arguments.
f="$FAKE"
printf '%s' "$1" >> "$f/log"; first="$1"; shift; for a in "$@"; do printf '|%s' "$a" >> "$f/log"; done; echo >> "$f/log"
set -- "$first" "$@"
engine() { [ ! -f "$f/no_engine" ] || { cat "$f/no_engine" >&2; exit 1; }; }
image=registry.example/gc/groundcrew
for last in "$@"; do :; done
case "$*" in
  "version --format {{.Server.Arch}}") engine; cat "$f/arch" 2>/dev/null || echo amd64 ;;
  version*) engine; echo 29.1.0 ;;
  "context inspect "*) cat "$f/context" 2>/dev/null || echo unix:///var/run/docker.sock ;;
  "info --format "*) engine; cat "$f/system" 2>/dev/null || echo "Ubuntu 24.04.5 LTS" ;;
  "image inspect "*"$image@"*) [ -f "$f/image_${last##*@sha256:}" ] ;;
  "pull "*) [ ! -f "$f/no_net" ] || { echo "no such host" >&2; exit 1; }; touch "$f/image_${last##*@sha256:}" ;;
  "rmi "*) rm "$f/image_${last##*@sha256:}" ;;
  "run --rm "*" check")
    [ ! -f "$f/check_fails" ] || { cat "$f/check_fails" >&2; exit 1; }
    echo "Docker answers (Ubuntu 24.04.5 LTS, 47 GB free)." ;;
  "run --rm "*" newest")
    [ ! -f "$f/no_net" ] || { echo "groundcrew: The newest version is not known: Could not resolve host: ez2.dev" >&2; exit 1; }
    cat "$f/newest" ;;
  "run --rm "*" files")
    while [ "$1" != -v ] || [ "$2" = /var/run/docker.sock:/var/run/docker.sock ]; do shift; done
    folder="${2%%:*}"
    [ -d "$folder" ] || { echo "Docker made the folder as root" >&2; exit 9; }
    mkdir -p "$folder/scripts" "$folder/skills/groundcrew"
    for n in groundcrew lib.sh lib-host.sh; do cp "$SRC/scripts/$n" "$folder/scripts/"; done
    cp "$SRC/skills/groundcrew/SKILL.md" "$folder/skills/groundcrew/"
    echo GC_VERSION=0.1.0 > "$folder/images.env"
    cat "$f/newest" > "$folder/release.env" ;;
  "run --rm "*" do uninstall --delete-data")
    while [ "$1" != -v ] || [ "$2" = /var/run/docker.sock:/var/run/docker.sock ]; do shift; done
    rm -rf "${2%%:*}"/* "${2%%:*}"/.[!.]* ;;
  "run --rm "*) cat "$f/do_out" 2>/dev/null; exit "$(cat "$f/do_exit" 2>/dev/null || echo 0)" ;;
  "run -d --name groundcrew-setup "*)
    [ ! -f "$f/setup" ] || { echo 'Conflict. The container name "/groundcrew-setup" is already in use' >&2; exit 125; }
    echo running > "$f/setup" ;;
  "ps -a --filter name=^/groundcrew-setup\$ --format {{.State}}") cat "$f/setup" 2>/dev/null || true ;;
  "logs -f groundcrew-setup")
    [ ! -f "$f/ctrl_c" ] || { kill -INT 0; sleep 1; }
    cat "$f/setup_out" 2>/dev/null
    echo exited > "$f/setup" ;;
  "wait groundcrew-setup") cat "$f/setup_exit" 2>/dev/null || echo 0 ;;
  "rm groundcrew-setup" | "rm -f groundcrew-setup") rm -f "$f/setup" ;;
  "ps -q --filter label=com.docker.compose.service=broker "*) cat "$f/broker" 2>/dev/null || true ;;
  "ps -a -q --filter label=com.docker.compose.service=nothing "*) : ;;
  "ps -a -q --filter label=com.docker.compose.service="*) echo x1 ;;
  "ps -a --filter "*" --format {{.Label \"com.docker.compose.service\"}}") printf 'broker\nrelay\n' ;;
  "inspect -f {{if .State.Health}}"*) cat "$f/health" 2>/dev/null || echo healthy ;;
  "exec b1 /usr/local/bin/sandbox-broker portal-link") echo "http://localhost:3200/#link=abc" ;;
  "exec b1 /usr/local/bin/sandbox-broker approve "*) echo "Edge on Windows is signed in." ;;
  "exec b1 /usr/local/bin/sandbox-broker update-state") cat "$f/numbers" 2>/dev/null || echo "0 0 0 0 0" ;;
  "exec b1 /usr/local/bin/groundcrew "*) echo "program: $*" ;;
  "logs --tail 200 x1") echo "a log line" ;;
  # The containers that have all of Groundcrew: one file "one_NAME" for each.
  "ps -a -q --filter label=groundcrew.image=setup") cd "$f" && ls | sed -n 's/^one_/id-/p' ;;
  "inspect -f {{len .Config.Cmd}} {{.Name}} "*) echo "0 /${last#id-}" ;;
  "container inspect -f {{index .Config.Labels \"groundcrew.image\"}} "*)
    engine
    [ -f "$f/one_$last" ] || { echo "Error response from daemon: No such container: $last" >&2; exit 1; }
    cat "$f/label_$last" 2>/dev/null || echo setup ;;
  "container inspect -f {{range .Config.Env}}{{println .}}{{end}} "*)
    engine
    [ -f "$f/one_$last" ] || { echo "Error response from daemon: No such container: $last" >&2; exit 1; }
    printf 'PATH=/bin\n'; cat "$f/env_$last" 2>/dev/null || true ;;
  "inspect -f {{.State.Running}} "*) cat "$f/one_$last" ;;
  "inspect -f "*"/data"*) echo "volume-$last" ;;
  "inspect -f {{.Config.Image}} "*) echo "$image@sha256:$(printf '%064d' 1)" ;;
  "start "*) echo true > "$f/one_$2" ;;
  "stop -t "*) echo false > "$f/one_$4" ;;
  "rm gc2" | "rm groundcrew") rm "$f/one_$2" ;;
  "volume rm "*) : ;;
  "run -d --name groundcrew --privileged "*)
    for port in $(cat "$f/ports_used" 2>/dev/null); do
      case "$*" in *[:\ ]"$port:$port "*) echo "Bind for 127.0.0.1:$port failed: port is already allocated" >&2; echo false > "$f/one_groundcrew"; exit 125 ;; esac
    done
    echo true > "$f/one_groundcrew" ;;
  "exec "*" cat /data/groundcrew/images.env") echo "GC_VERSION=$(cat "$f/one_version" 2>/dev/null || echo 0.1.0)" ;;
  "exec "*" gc-setup command-files")
    [ ! -f "$f/no_files" ] || { echo "the container does not answer" >&2; exit 1; }
    mkdir -p "$f/tree/scripts" "$f/tree/skills/groundcrew"
    for n in groundcrew lib.sh lib-host.sh; do cp "$SRC/scripts/$n" "$f/tree/scripts/"; done
    cp "$SRC/skills/groundcrew/SKILL.md" "$f/tree/skills/groundcrew/"
    echo "GC_VERSION=$(cat "$f/one_version" 2>/dev/null || echo 0.1.0)" > "$f/tree/images.env"
    tar -c -f - -C "$f/tree" . ;;
  "exec "*" gc-setup skill-files")
    [ ! -f "$f/no_files" ] || { echo "the container does not answer" >&2; exit 1; }
    tar -c -f - -C "$SRC" skills/groundcrew/api.sh skills/groundcrew/send.sh ;;
  "exec "*" groundcrew in-broker /usr/local/bin/sandbox-broker portal-link") echo "http://localhost:3300/#link=abc" ;;
  "exec "*" groundcrew in-broker /usr/local/bin/sandbox-broker update-state") cat "$f/numbers" 2>/dev/null || echo "0 0 0 0 0" ;;
  "exec "*" groundcrew "*) echo "in the container: $*"; exit "$(cat "$f/one_exit" 2>/dev/null || echo 0)" ;;
  *) echo "fake docker: unknown call: $*" >&2; exit 64 ;;
esac
END
# In the one container, the setup program is there and not an image.
cat > "$tmp/bin/gc-setup" <<'END'
#!/bin/sh
printf 'gc-setup' >> "$FAKE/log"; for a in "$@"; do printf '|%s' "$a" >> "$FAKE/log"; done; echo "|$GC_FOLDER|${GC_LAN:-}" >> "$FAKE/log"
case "$1" in newest) cat "$FAKE/newest" ;; *) exit "$(cat "$FAKE/setup_exit" 2>/dev/null || echo 0)" ;; esac
END
cat > "$tmp/bin/curl" <<'END'
#!/bin/sh
echo "curl $*" >> "$FAKE/log"
[ ! -f "$FAKE/no_net" ] || { echo "curl: (6) Could not resolve host: ez2.dev" >&2; exit 6; }
cat "$FAKE/newest"
END
printf '#!/bin/sh\necho "opened $*" >> "$FAKE/log"\n' > "$tmp/bin/xdg-open"
chmod +x "$tmp/bin/"*
export SRC="$src"
clean_path="$tmp/bin:$PATH"

fails=0 cases=0 case_name=""
fail() { fails=$((fails + 1)); echo "FAIL $case_name: $1"; }
eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }
has() { cat "$tmp/out" "$tmp/err" | grep -qF -- "$1" || fail "no text \"$1\" in the output: $(cat "$tmp/out" "$tmp/err" | head -n 5)"; }
has_not() { ! cat "$tmp/out" "$tmp/err" | grep -qF -- "$1" || fail "the text \"$1\" in the output"; }
called() { grep -qF -- "$1" "$FAKE/log" || fail "no call \"$1\""; }
not_called() { ! grep -qF -- "$1" "$FAKE/log" || fail "a call \"$1\""; }

a1="$(printf '%064d' 1)" a2="$(printf '%064d' 2)"
newest() { printf 'GC_VERSION=%s\nGC_SETUP_IMAGE=registry.example/gc/groundcrew@sha256:%s\n' "$1" "$2" > "$FAKE/newest"; }

# new_case makes a home folder with a space in its name and no Groundcrew.
new_case() {
  case_name="$1"
  cases=$((cases + 1))
  HOME="$tmp/my home $cases"
  FAKE="$tmp/fake$cases"
  folder="$HOME/.groundcrew"
  export HOME FAKE
  mkdir -p "$HOME/.local/bin" "$FAKE" "$tmp/work"
  : > "$FAKE/log"
  newest 0.1.0 "$a1"
  PATH="$HOME/.local/bin:$clean_path"
  export PATH
  unset SSH_CONNECTION DISPLAY DOCKER_HOST GC_RELEASE_URL WAYLAND_DISPLAY
}
# install runs install.sh as the person does: the script comes on stdin.
install() { (cd "$tmp/work" && sh -s -- "$@" < "$src/install/install.sh" > "$tmp/out" 2> "$tmp/err"); code=$?; }
gc() { (cd "$tmp/work" && groundcrew "$@" > "$tmp/out" 2> "$tmp/err" < /dev/null); code=$?; }
installed() { install; eq "$code" 0 "exit code of the install"; echo b1 > "$FAKE/broker"; : > "$FAKE/log"; }

new_case "install.sh: a new computer"
printf 'line 1\nThe services download: 50%%\nThe services download: 100%%\nhttp://localhost:3200/#link=abc\n' > "$FAKE/setup_out"
install --port 3300
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
has "The services download: 50%"
has "http://localhost:3200/#link=abc"
called "run|-d|--name|groundcrew-setup|--label|groundcrew.setup=1|-v|/var/run/docker.sock:/var/run/docker.sock|-v|$folder:$folder|-e|GC_FOLDER=$folder|"
called "|registry.example/gc/groundcrew@sha256:$a1|install|--port|3300"
[ -x "$HOME/.local/bin/groundcrew" ] || fail "no command groundcrew"
[ ! -f "$FAKE/setup" ] || fail "the container of the install is there still"
eq "$(stat -c %a "$folder")" 700 "the mode of the folder"

new_case "install.sh: no Docker"
PATH=/usr/bin:/bin
install
eq "$code" 1 "exit code"
has "Groundcrew needs Docker"
[ ! -e "$folder" ] || fail "the folder is there"

new_case "install.sh: Docker does not run"
echo "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?" > "$FAKE/no_engine"
install
eq "$code" 1 "exit code"
has "Docker does not run. Start it, then run the command again."
[ ! -e "$folder" ] || fail "the folder is there"

new_case "install.sh: this user cannot use Docker"
echo "permission denied while trying to connect to the Docker daemon socket" > "$FAKE/no_engine"
install
eq "$code" 1 "exit code"
has "Your user cannot use Docker. Add it to the group docker: sudo usermod -aG docker "
has "Then sign out and in again"

new_case "install.sh: Docker on a different computer"
for host in tcp://10.0.0.2:2375 ssh://me@server; do
  echo "$host" > "$FAKE/context"
  install
  eq "$code" 1 "exit code"
  has "Docker is on a different computer ($host). Run this command on that computer."
done

new_case "install.sh: a processor with no images"
echo riscv64 > "$FAKE/arch"
install
eq "$code" 1 "exit code"
has "There are no images for the processor riscv64"

new_case "install.sh: a check that fails leaves nothing"
echo "groundcrew: Docker has 8 GB of free space. Groundcrew needs 10 GB." > "$FAKE/check_fails"
install
eq "$code" 1 "exit code"
has "Docker has 8 GB of free space. Groundcrew needs 10 GB."
[ ! -e "$folder" ] || fail "the folder is there"
[ ! -e "$HOME/.local/bin/groundcrew" ] || fail "the command is there"
eq "$(find "$FAKE" -name 'image_*')" "" "the images"

new_case "install.sh: a check that fails keeps an image that was there"
echo "groundcrew: no" > "$FAKE/check_fails"
touch "$FAKE/image_$a1"
install
eq "$code" 1 "exit code"
[ -f "$FAKE/image_$a1" ] || fail "the image is not there"

new_case "install.sh: no connection"
touch "$FAKE/no_net"
install
eq "$code" 1 "exit code"
has "The newest version is not known: Could not resolve host: ez2.dev"
[ ! -e "$folder" ] || fail "the folder is there"

new_case "install.sh: the address gives a different page"
echo "<html>Sign in to the hotel network</html>" > "$FAKE/newest"
install
eq "$code" 1 "exit code"
has "The newest version is not known"
not_called "pull"

new_case "install.sh: an installation is there, and a newer version"
installed
newest 0.2.0 "$a2"
install
eq "$code" 0 "exit code"
called "|registry.example/gc/groundcrew@sha256:$a1|install"
not_called "$a2"
not_called "|files"

new_case "install.sh: the install fails"
echo 1 > "$FAKE/setup_exit"
echo "onboard: The download is not complete." > "$FAKE/setup_out"
install
eq "$code" 1 "exit code"
has "The download is not complete."

new_case "install.sh: a different program with the name groundcrew"
echo "other program" > "$HOME/.local/bin/groundcrew"
chmod +x "$HOME/.local/bin/groundcrew"
install
eq "$code" 1 "exit code"
has "$HOME/.local/bin/groundcrew is a different program."
eq "$(cat "$HOME/.local/bin/groundcrew")" "other program" "the file"
not_called "run|-d"

new_case "install.sh: the folder of the command is not in the PATH"
PATH="$clean_path"
rmdir "$HOME/.local/bin"
# /usr/local/bin of this container is in the PATH, and root can write it.
PATH="$(printf '%s' "$PATH" | tr ':' '\n' | grep -v '^/usr/local/bin$' | tr '\n' ':' | sed 's/:$//')"
ln -sf "$(command -v sh)" "$tmp/bin/sh"
install
eq "$code" 0 "exit code"
has 'export PATH="$HOME/.local/bin:$PATH"'
rm "$tmp/bin/sh"

new_case "install: Docker stops before the end"
installed
: > "$FAKE/setup_exit"
gc install
eq "$code" 1 "exit code"
has "The install stopped, because Docker does not answer. When Docker runs again: groundcrew install"

new_case "install: a second terminal shows the same install"
installed
echo running > "$FAKE/setup"
echo "The sandbox downloads: 40%" > "$FAKE/setup_out"
gc install
eq "$code" 0 "exit code"
has "An install or update runs already"
has "The sandbox downloads: 40%"
not_called "run|-d"

new_case "install: the container of an install that ended is there still"
installed
echo exited > "$FAKE/setup"
gc install
eq "$code" 0 "exit code"
called "run|-d|--name|groundcrew-setup"

new_case "install: Ctrl-C leaves the container on"
installed
touch "$FAKE/ctrl_c"
(cd "$tmp/work" && setsid groundcrew install > "$tmp/out" 2> "$tmp/err" < /dev/null); code=$?
eq "$code" 130 "exit code"
has "The install continues. To see it again: groundcrew install"
eq "$(cat "$FAKE/setup")" running "the container"

new_case "update: a new version"
installed
newest 0.2.0 "$a2"
gc update
eq "$code" 0 "exit code"
called "pull|-q|registry.example/gc/groundcrew@sha256:$a2"
called "|registry.example/gc/groundcrew@sha256:$a2|update"

new_case "update: the image of the old version goes away after a good update"
installed
newest 0.2.0 "$a2"
# The setup container writes release.env at the end of a good update.
cat > "$tmp/bin/after" <<END
cp "$FAKE/newest" "$folder/release.env"
END
sed -i 's|^  "wait groundcrew-setup")|  "wait groundcrew-setup") [ ! -f "$f/good" ] \|\| sh "${0%/*}/after";|' "$tmp/bin/docker"
touch "$FAKE/good"
gc update
eq "$code" 0 "exit code"
called "rmi|registry.example/gc/groundcrew@sha256:$a1"
not_called "rmi|registry.example/gc/groundcrew@sha256:$a2"

new_case "update: the image of a new version that is not good goes away"
installed
newest 0.2.0 "$a2"
echo 1 > "$FAKE/setup_exit"
gc update
eq "$code" 1 "exit code"
called "rmi|registry.example/gc/groundcrew@sha256:$a2"
not_called "rmi|registry.example/gc/groundcrew@sha256:$a1"
echo 3 > "$FAKE/setup_exit"
: > "$FAKE/log"
gc update
eq "$code" 3 "exit code with an active run"
not_called "rmi|"

new_case "update: no connection"
installed
touch "$FAKE/no_net"
before="$(cd "$folder" && find . -type f -exec cksum {} + | sort)"
gc update
eq "$code" 1 "exit code"
has "The newest version is not known: Could not resolve host: ez2.dev"
eq "$(wc -l < "$tmp/err" | tr -d ' ')" 1 "the lines of the text"
not_called "run|-d"
eq "$(cd "$folder" && find . -type f -exec cksum {} + | sort)" "$before" "the files"

new_case "open: a new link, and the browser"
installed
gc open
eq "$code" 0 "exit code"
eq "$(cat "$tmp/out")" "http://localhost:3200/#link=abc" "the output"
not_called "opened"
DISPLAY=:0
export DISPLAY
gc open
called "opened http://localhost:3200/#link=abc"
: > "$FAKE/log"
SSH_CONNECTION="10.0.0.9 50000 10.0.0.2 22"
export SSH_CONNECTION
gc open
not_called "opened"
has "ssh -N -L 3200:127.0.0.1:3200 $(id -un)@10.0.0.2"

new_case "open: Groundcrew does not run"
installed
rm "$FAKE/broker"
gc open
eq "$code" 1 "exit code"
has "Groundcrew does not run. Start it: groundcrew install"

new_case "info"
installed
echo GC_PAGE_PORT=3207 > "$folder/.env"
gc info
eq "$code" 0 "exit code"
has "Groundcrew 0.1.0"
has "$folder"
has "http://localhost:3207"
has "It runs."
rm "$FAKE/broker"
gc info
has "It does not run. Start it: groundcrew install"
echo '{"next":null}' > "$FAKE/do_out"
gc info --json
eq "$(cat "$tmp/out")" '{"next":null}' "the JSON"
called "|do|status"
echo healthy > "$FAKE/broker"
echo running > "$FAKE/setup"
gc info
has "An install or update runs. To see it: groundcrew install"

new_case "logs"
installed
gc logs
has "a log line"
called "label=com.docker.compose.service=broker"
gc logs relay
called "label=com.docker.compose.service=relay"
gc logs nothing
eq "$code" 1 "exit code of an unknown service"
has "The services: broker relay"

new_case "platform, mac-join and wait: they run in the folder"
installed
gc platform add github-issues
called "|do|platform|add|github-issues"
gc mac-join mini-1
called "|do|mac-join|mini-1"
echo 2 > "$FAKE/do_exit"
gc wait --minutes 100
called "|do|wait|--minutes|100"
eq "$code" 2 "exit code"

new_case "run and status: the program of the broker, with no Compose"
installed
gc run --no-repo "Fix it"
eq "$code" 0 "exit code"
has "program: exec b1 /usr/local/bin/groundcrew run Fix it"
gc status
has "program: exec b1 /usr/local/bin/groundcrew status"
not_called "compose|exec"
not_called "compose|ps"

new_case "uninstall: the services, the images and the command go away, and the settings stay"
installed
mkdir "$folder/secrets"
echo GC_X=1 > "$folder/.env"
gc uninstall
eq "$code" 0 "exit code"
called "|do|uninstall"
called "rmi|registry.example/gc/groundcrew@sha256:$a1"
[ ! -e "$HOME/.local/bin/groundcrew" ] || fail "the command is there still"
[ -f "$folder/.env" ] || fail "the settings are gone"
has "The settings, the sign-ins and the work of the tasks are there still"

new_case "uninstall: tasks are active"
installed
echo "2 0 0 0 0" > "$FAKE/numbers"
gc uninstall
eq "$code" 1 "exit code"
has "2 task(s) are active"
not_called "|do|uninstall"

new_case "uninstall --delete-data: it asks for the name"
installed
(cd "$tmp/work" && echo no | groundcrew uninstall --delete-data > "$tmp/out" 2> "$tmp/err"); code=$?
eq "$code" 1 "exit code"
has "Nothing was deleted."
not_called "|do|uninstall"
(cd "$tmp/work" && echo groundcrew | groundcrew uninstall --delete-data > "$tmp/out" 2> "$tmp/err"); code=$?
eq "$code" 0 "exit code with the name"
called "|do|uninstall|--delete-data"
[ ! -e "$folder" ] || fail "the folder is there still: $(ls -A "$folder")"

new_case "on a Mac: the ports of other programs, and the addresses"
cat > "$tmp/bin/uname" <<'END'
#!/bin/sh
[ "$*" = -s ] && echo Darwin || /bin/uname "$@"
END
printf '#!/bin/sh\n[ "$5" = 3200 ] || [ "$5" = 8094 ]\n' > "$tmp/bin/nc"
printf '#!/bin/sh\necho "  interface: en0"\n' > "$tmp/bin/route"
printf '#!/bin/sh\nprintf "utun1: flags\\n\\tinet 100.64.0.2\\nen1: flags\\n\\tinet 10.0.0.7 netmask\\nen0: flags\\n\\tinet 192.0.2.5 netmask\\n"\n' > "$tmp/bin/ifconfig"
chmod +x "$tmp/bin/"*
install
called "|-e|GC_LAN=192.0.2.5 10.0.0.7|-e|GC_BUSY_PORTS=3200 8094|"
rm "$tmp/bin/uname" "$tmp/bin/nc" "$tmp/bin/route" "$tmp/bin/ifconfig"

new_case "the bars on a terminal"
# shellcheck disable=SC2016
printf 'line 1\nThe sandbox downloads: 40%%\nThe sandbox downloads: 100%%\nThe disk: x%%\n' |
  (cd "$src" && sh -c 'script_name=t; . scripts/lib.sh; . scripts/lib-host.sh; on_terminal() { :; }; bars') | tr '\r' '\n' > "$tmp/out"
eq "$(cat "$tmp/out")" "line 1

The sandbox downloads            ########............  40%
The sandbox downloads            #################### 100%
The disk: x%" "the lines"

# ---- All of Groundcrew in one container ----

# in_one makes the folder as it is in the container gc2, with the command in it.
in_one() {
  installed
  mkdir -p "$folder/.groundcrew"
  touch "$folder/.groundcrew/one"
  printf 'GC_VERSION=0.1.0\nGC_SETUP_IMAGE=\n' > "$folder/release.env"
  printf 'GC_COMMAND=docker exec gc2 groundcrew\nGC_PAGE_PORT=3300\n' > "$folder/.env"
  rm "$HOME/.local/bin/groundcrew"
}
inner() { (cd "$tmp/work" && sh "$folder/scripts/groundcrew" "$@" > "$tmp/out" 2> "$tmp/err" < /dev/null); code=$?; }

new_case "in the container: the image has no address before the first update"
in_one
inner install
eq "$code" 0 "exit code"
called "gc-setup|install|$folder|"
[ ! -e "$HOME/.local/bin/groundcrew" ] || fail "a launcher in the container"
GC_LAN=192.0.2.5
export GC_LAN
inner platform list
unset GC_LAN
called "gc-setup|do|platform|list|$folder|192.0.2.5"
not_called "run|"
echo 3 > "$FAKE/setup_exit"
inner install
eq "$code" 3 "exit code of an install that fails"
rm "$FAKE/setup_exit"
newest 0.2.0 "$a2"
inner update
eq "$code" 0 "exit code of the update"
called "gc-setup|newest|"
called "|registry.example/gc/groundcrew@sha256:$a2|update"
not_called "rmi|"
inner install --port 3400
eq "$code" 2 "exit code of --port"
has "The port of this container"

new_case "in the container: the texts have the command of the Docker host"
in_one
rm "$FAKE/broker"
inner open
has "Start it: docker exec gc2 groundcrew install"
echo b1 > "$FAKE/broker"
inner in-broker /usr/local/bin/groundcrew status t1
has "program: exec b1 /usr/local/bin/groundcrew status t1"

new_case "install.sh: a container is there: it installs only the command"
echo true > "$FAKE/one_gc2"
install
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
eq "$(cat "$folder/release.env")" "GC_CONTAINER=gc2" "release.env"
has "in the container: exec gc2 groundcrew install"
[ -x "$HOME/.local/bin/groundcrew" ] || fail "no command groundcrew"
not_called "curl"
not_called "pull|"
not_called "run|"
gc run --no-repo "Fix it"
has "in the container: exec gc2 groundcrew in-broker /usr/local/bin/groundcrew run Fix it"
gc info
has "in the container: exec gc2 groundcrew info"
gc open
has "http://localhost:3300/#link=abc"
SSH_CONNECTION="10.0.0.9 50000 10.0.0.2 22"
export SSH_CONNECTION
gc open
has "ssh -N -L 3300:127.0.0.1:3300 $(id -un)@10.0.0.2"
unset SSH_CONNECTION
echo 2 > "$FAKE/one_exit"
gc wait --minutes 100
has "in the container: exec gc2 groundcrew wait --minutes 100"
eq "$code" 2 "exit code of wait"
rm "$FAKE/one_exit"
echo 0.1.1 > "$FAKE/one_version"
gc info
eq "$(cat "$folder/images.env")" GC_VERSION=0.1.1 "the command follows a portal update"
echo 0.2.0 > "$FAKE/one_version"
gc update
eq "$code" 0 "exit code of the update"
eq "$(cat "$folder/images.env")" GC_VERSION=0.2.0 "the version of the command after the update"
gc install --port 3400
eq "$code" 2 "exit code of --port"
# The scripts of the skill come from the container, and not with the files of the command.
[ ! -e "$folder/skills/groundcrew/api.sh" ] || fail "the files of the command have the scripts of the skill"
gc skill install
eq "$code" 0 "exit code of skill install"
for name in SKILL.md api.sh send.sh; do
  cmp -s "$src/skills/groundcrew/$name" "$HOME/.claude/skills/groundcrew/$name" || fail "the installed $name is different"
done
gc skill status
has "Claude Code: installed"
touch "$FAKE/no_files"
gc skill install
eq "$code" 1 "exit code of skill install with no answer of the container"
has "The container did not give the scripts of the skill"
gc skill status
has "Claude Code: installed"
rm "$FAKE/no_files"
# The port is a setting of the container: this folder has no .env.
saved="$HOME/.claude/skills/groundcrew/address"
eq "$(cat "$saved")" "http://localhost:3200" "the address with no setting"
echo GC_PAGE_PORT=3300 > "$FAKE/env_gc2"
gc skill status
has "Claude Code: old"
gc skill install
eq "$(cat "$saved")" "http://localhost:3300" "the address with the port of the container"
gc skill status
has "Claude Code: installed"
# With no answer of Docker the port is not known, and the skill is not "old" for that.
echo "Cannot connect to the Docker daemon" > "$FAKE/no_engine"
gc skill status
has "Claude Code: installed"
rm "$FAKE/no_engine"

new_case "install.sh: the container does not run"
echo false > "$FAKE/one_gc2"
install
eq "$code" 0 "exit code"
called "start|gc2"
echo false > "$FAKE/one_gc2"
gc status
eq "$code" 1 "exit code of status"
has "Groundcrew does not run. Start it: groundcrew install"

new_case "install.sh: the kept settings of an earlier installation"
mkdir -p "$folder"
touch "$folder/.env"
install
eq "$code" 0 "exit code"
called "|-e|GC_KEPT=1|"

new_case "install.sh: two containers are there"
echo true > "$FAKE/one_gc2"
echo true > "$FAKE/one_test"
install
eq "$code" 1 "exit code"
has "This Docker has more than one container with Groundcrew: gc2 test"
has "GC_CONTAINER=gc2"
[ ! -e "$folder" ] || fail "the folder is there"
GC_CONTAINER="test"
export GC_CONTAINER
install
unset GC_CONTAINER
eq "$code" 0 "exit code with a name"
eq "$(cat "$folder/release.env")" "GC_CONTAINER=test" "release.env"

new_case "install.sh: Docker Desktop: all in one container"
echo "Docker Desktop" > "$FAKE/system"
printf '3200\n8093\n' > "$FAKE/ports_used"
install
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
has "Docker Desktop"
called "run|-d|--name|groundcrew|--privileged|--restart|unless-stopped|-p|127.0.0.1:3201:3201|-e|GC_PAGE_PORT=3201|-p|8094:8094|-e|GC_MACOS_PORT=8094|-v|groundcrew:/data|registry.example/gc/groundcrew@sha256:$a1"
eq "$(cat "$folder/release.env")" "GC_CONTAINER=groundcrew" "release.env"
has "in the container: exec groundcrew groundcrew install"

new_case "install.sh: Docker Desktop with --port"
echo "Docker Desktop" > "$FAKE/system"
install --port 3300
eq "$code" 0 "exit code"
called "|-p|127.0.0.1:3300:3300|"
rm -rf "$folder" "$FAKE/one_groundcrew"
echo 3300 > "$FAKE/ports_used"
install --port 3300
eq "$code" 1 "exit code of a port that is in use"
has "The port 3300 is in use on this computer. Choose a different one."
[ ! -e "$folder" ] && [ ! -e "$FAKE/one_groundcrew" ] || fail "something is there"

new_case "uninstall: the container goes away, and its volume stays"
echo true > "$FAKE/one_gc2"
install
gc uninstall
eq "$code" 0 "exit code"
called "stop|-t|30|gc2"
called "rm|gc2"
not_called "volume|rm"
has "volume-gc2"
[ ! -e "$folder" ] && [ ! -e "$HOME/.local/bin/groundcrew" ] || fail "the command is there still"
echo true > "$FAKE/one_gc2"
install
(cd "$tmp/work" && echo groundcrew | groundcrew uninstall --delete-data > "$tmp/out" 2> "$tmp/err"); code=$?
eq "$code" 0 "exit code with --delete-data"
called "volume|rm|volume-gc2"

new_case "install.sh for a container: the kept data of a direct installation stays"
echo true > "$FAKE/one_gc2"
mkdir -p "$folder/secrets"
echo GC_X=1 > "$folder/.env"
echo key > "$folder/secrets/store_key"
export GC_CONTAINER=gc2
install
unset GC_CONTAINER
eq "$code" 1 "exit code"
has "The folder $folder has the settings and the keys of a direct installation."
has "mv \"$folder\" \"$folder.old\""
eq "$(cat "$folder/secrets/store_key")" key "the key"
[ ! -e "$folder/release.env" ] || fail "release.env is there"
echo "Docker Desktop" > "$FAKE/system"
rm "$FAKE/one_gc2"
install
eq "$code" 1 "exit code on Docker Desktop"
not_called "run|-d|--name|groundcrew|"

new_case "install.sh: the kept settings of a direct installation, and a container is there too"
echo true > "$FAKE/one_gc2"
mkdir -p "$folder/secrets"
echo GC_X=1 > "$folder/.env"
echo key > "$folder/secrets/store_key"
install
eq "$code" 0 "exit code"
eq "$(sed -n 's/=.*//p' "$folder/release.env" | tr '\n' ' ')" "GC_VERSION GC_SETUP_IMAGE " "release.env"
eq "$(cat "$folder/secrets/store_key")" key "the key"

new_case "uninstall for a container: only the files of the command go away"
echo true > "$FAKE/one_gc2"
install
mkdir "$folder/secrets"
echo key > "$folder/secrets/store_key"
gc uninstall
eq "$code" 0 "exit code"
eq "$(cd "$folder" && find . -type f)" "./secrets/store_key" "the files that stay"

new_case "the container is not there any more"
echo true > "$FAKE/one_gc2"
install
rm "$FAKE/one_gc2"
gc install
eq "$code" 1 "exit code of install"
has "The container gc2 is not there."
has "curl -fsSL https://ez2.dev/groundcrew/install.sh | sh"
gc uninstall
eq "$code" 0 "exit code of uninstall"
has "The container gc2 is not there any more. The command groundcrew is deleted."
[ ! -e "$folder" ] && [ ! -e "$HOME/.local/bin/groundcrew" ] || fail "the command is there still"
echo true > "$FAKE/one_gc2"
install
rm "$FAKE/one_gc2"
install
eq "$code" 0 "exit code of install.sh again"
called "run|-d|--name|groundcrew-setup|"

new_case "the container is not there, and Docker does not run"
echo true > "$FAKE/one_gc2"
install
rm "$FAKE/one_gc2"
echo "Cannot connect to the Docker daemon" > "$FAKE/no_engine"
gc uninstall
eq "$code" 1 "exit code"
has "Docker does not answer"
[ -e "$folder/release.env" ] || fail "the command is not there"

new_case "uninstall: a different container has the name now"
echo true > "$FAKE/one_gc2"
install
echo "<no value>" > "$FAKE/label_gc2"
(cd "$tmp/work" && echo groundcrew | groundcrew uninstall --delete-data > "$tmp/out" 2> "$tmp/err"); code=$?
has "The container gc2 is not there any more."
not_called "stop|"
not_called "volume|rm"

new_case "install.sh: the container does not give the command"
echo true > "$FAKE/one_gc2"
touch "$FAKE/no_files"
install
eq "$code" 1 "exit code"
has "The container gc2 does not give the command groundcrew."
[ ! -e "$folder/release.env" ] || fail "release.env is there"

new_case "install: opens browser on desktop, not over SSH"
printf '== 4/4 Portal link ==\nhttp://localhost:3200/#link=abc\n' > "$FAKE/setup_out"
DISPLAY=:0
export DISPLAY
install
eq "$code" 0 "exit code on desktop"
called "opened http://localhost:3200/#link=abc"
has "Not open? Run: groundcrew open"
: > "$FAKE/log"
SSH_CONNECTION="10.0.0.9 50000 10.0.0.2 22"
export SSH_CONNECTION
install
eq "$code" 0 "exit code over SSH"
not_called "opened"
unset DISPLAY SSH_CONNECTION

new_case "open --code: approves a 6-character code"
installed
gc open --code K4T9MX
eq "$code" 0 "exit code"
has "Edge on Windows is signed in."
called "exec|b1|/usr/local/bin/sandbox-broker|approve|K4T9MX"

new_case "help: the commands of an installation"
installed
gc help
has "groundcrew update"
has "groundcrew uninstall"

echo "$cases cases, $fails failures"
[ "$fails" = 0 ]
