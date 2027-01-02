#!/bin/sh
#
# start_test.sh: tests install/start.sh, the program of the setup image, with a fake
# docker. It starts no container. Run it in a container, from the repository root:
#
#   docker run --rm --network none -v "$PWD":/gc:ro alpine:3 sh /gc/scripts/test/start_test.sh
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
# This fake docker has only the answers that start.sh needs.
cat > "$tmp/bin/docker" <<'END'
#!/bin/sh
f="$FAKE_DOCKER"
echo "$*" >> "$f/log"
case "$*" in
  "version --format "*) [ ! -f "$f/no_engine" ] || { echo "Cannot connect to the Docker daemon" >&2; exit 1; }; echo 29.1.0 ;;
  "info --format "*) echo "Ubuntu 24.04.5 LTS" ;;
  "ps -a -q --filter label=com.docker.compose.project=groundcrew --filter label=com.docker.compose.service=broker") cat "$f/broker" 2>/dev/null || true ;;
  "ps -a -q --filter label=com.docker.compose.project=groundcrew "*) [ ! -f "$f/other" ] || echo o1 ;;
  "inspect -f "*"working_dir"*) cat "$f/other" ;;
  "volume ls -q --filter name=^groundcrew-login-store\$") cat "$f/volume" 2>/dev/null || true ;;
  "ps -q --filter label=com.docker.compose.project=groundcrew --filter label=com.docker.compose.service=broker") cat "$f/runs" 2>/dev/null || true ;;
  "inspect -f {{.Config.Image}} "*) [ ! -f "$f/no_self" ] || exit 1; echo registry.example/gc/groundcrew@sha256:1234 ;;
  *) echo "unknown call: $*" >&2; exit 64 ;;
esac
END
# As the df of BusyBox: without -P, a long name of the disk has a line of its own.
cat > "$tmp/bin/df" <<'END'
#!/bin/sh
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
[ ! -f "$FAKE_DOCKER/no_df" ] || exit 1
case " $* " in *" -Pk "*) line=" " ;; *) line="
                     " ;; esac
echo "/dev/mapper/ubuntu--vg-ubuntu--lv${line}100000000 1 $(cat "$FAKE_DOCKER/free" 2>/dev/null || echo 50000000) 1% /"
END
cat > "$tmp/bin/curl" <<'END'
#!/bin/sh
echo "curl $*" >> "$FAKE_DOCKER/log"
[ ! -f "$FAKE_DOCKER/no_net" ] || { echo "curl: (6) Could not resolve host: ez2.dev" >&2; exit 6; }
cat "$FAKE_DOCKER/release"
END
# The engine of the one container. It runs until it gets a signal.
cat > "$tmp/bin/dockerd-entrypoint.sh" <<'END'
#!/bin/sh
echo "engine $*" >> "$FAKE_DOCKER/log"
echo "time=1 level=info msg=starts"
if [ -f "$FAKE_DOCKER/engine_fails" ]; then echo "failed to start daemon: no space left on device"; exit 1; fi
trap 'echo "the engine ends" >> "$FAKE_DOCKER/log"; exit 0' TERM
while [ ! -f "$FAKE_DOCKER/engine_ends" ]; do /bin/sleep 0.1; done
echo "fatal: the engine fell"
END
printf '#!/bin/sh\necho "sleep $*" >> "$FAKE_DOCKER/log"\n[ "$1" = infinity ] || exec /bin/sleep 0.1\n' > "$tmp/bin/sleep"
cat > "$tmp/bin/gc-verify" <<'END'
#!/bin/sh
echo "gc-verify $*" >> "$FAKE_DOCKER/log"
if [ -f "$FAKE_DOCKER/verify_exit" ]; then
  cat "$FAKE_DOCKER/verify_err" >&2 2>/dev/null || true
  exit "$(cat "$FAKE_DOCKER/verify_exit")"
fi
cat "$FAKE_DOCKER/release"
END
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH"
export GC_VERIFY_BIN="$tmp/bin/gc-verify"

fails=0 cases=0 case_name=""
fail() { fails=$((fails + 1)); echo "FAIL $case_name: $1"; }
eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }
# The output of the one container goes through "tee", which can be later than the end of the
# work. So a text has 5 seconds to come.
has() {
  n=0
  until cat "$tmp/out" "$tmp/err" | grep -qF -- "$1"; do
    [ "$n" -lt 50 ] || break
    n=$((n + 1))
    /bin/sleep 0.1
  done
  cat "$tmp/out" "$tmp/err" | grep -qF -- "$1" || fail "no text \"$1\" in the output: $(cat "$tmp/out" "$tmp/err")"
}

has_not() { ! cat "$tmp/out" "$tmp/err" | grep -qF -- "$1" || fail "the text \"$1\" is in the output: $(cat "$tmp/out" "$tmp/err")"; }

# tree writes the files of the version $1 of the setup image.
tree() {
  rm -rf "$tmp/tree"
  mkdir -p "$tmp/tree/scripts" "$tmp/tree/skills/groundcrew"
  printf 'GC_VERSION=%s\nGC_IMAGE_BROKER=registry.example/gc/groundcrew-broker@sha256:1\n' "$1" > "$tmp/tree/images.env"
  echo "compose $1" > "$tmp/tree/compose.yml"
  echo "skill $1" > "$tmp/tree/skills/groundcrew/SKILL.md"
  echo "echo \"groundcrew $1: \$* in \$PWD\" >> \"\$FAKE_DOCKER/log\"; [ ! -f \"\$FAKE_DOCKER/groundcrew_fails\" ]" > "$tmp/tree/scripts/groundcrew"
  # In place of the real script: it tells its call, and ends as the case wants it.
  cat > "$tmp/tree/scripts/onboard.sh" <<END
echo "onboard $1: \$* in \$PWD" >> "\$FAKE_DOCKER/log"
[ "\$1" != install ] || [ ! -f "\$FAKE_DOCKER/on_install" ] || . "\$FAKE_DOCKER/on_install"
exit "\$(cat "\$FAKE_DOCKER/onboard_exit" 2>/dev/null || echo 0)"
END
}

new_case() {
  case_name="$1"
  cases=$((cases + 1))
  FAKE_DOCKER="$tmp/fake$cases"
  folder="$tmp/home $cases/.groundcrew"
  export FAKE_DOCKER GC_TREE="$tmp/tree"
  mkdir -p "$FAKE_DOCKER" "$folder"
  : > "$FAKE_DOCKER/log"
  tree 0.1.0
}
start() { GC_FOLDER="$folder" sh "$src/install/start.sh" "$@" > "$tmp/out" 2> "$tmp/err" < /dev/null; code=$?; }
version() { sed -n 's/^GC_VERSION=//p' "$folder/images.env"; }

new_case "check: all is good"
start check
eq "$code" 0 "exit code"
has "Docker answers (Ubuntu 24.04.5 LTS, 47 GB free)"
eq "$(ls -A "$folder")" "" "the files in the folder"

new_case "check: Docker does not answer"
touch "$FAKE_DOCKER/no_engine"
start check
eq "$code" 1 "exit code"
has "Docker does not answer: Cannot connect to the Docker daemon"

new_case "check: not enough space"
echo 9000000 > "$FAKE_DOCKER/free"
start check
eq "$code" 1 "exit code"
has "Docker has 8 GB of free space. Groundcrew needs 10 GB."
# An install that stopped has parts of the download already, so it can continue.
mkdir -p "$folder/.groundcrew"
echo compose.yml > "$folder/.groundcrew/files"
start check
eq "$code" 0 "exit code of an install that continues"

new_case "check: the free space is not known"
touch "$FAKE_DOCKER/no_df"
start check
eq "$code" 0 "exit code"
has "Docker answers (Ubuntu 24.04.5 LTS)."

new_case "check: the data of a different installation is there"
echo groundcrew-login-store > "$FAKE_DOCKER/volume"
start check
eq "$code" 1 "exit code"
has "The volume groundcrew-login-store is there, but the folder $folder does not have its keys."
start install
eq "$code" 1 "exit code of the install"
eq "$(ls -A "$folder")" "" "the files in the folder"
GC_KEPT=1
export GC_KEPT
start check
unset GC_KEPT
eq "$code" 0 "exit code when install.sh tells that the settings are there"
touch "$folder/.env"
start check
eq "$code" 0 "exit code with the settings of this folder"

new_case "check: an installation from a repository is there"
echo "/home/a b/groundcrew" > "$FAKE_DOCKER/other"
start check
eq "$code" 1 "exit code"
has "This Docker has a Groundcrew already, from the folder /home/a b/groundcrew."

new_case "check: this installation is there, and the space is small"
echo "$folder" > "$FAKE_DOCKER/other"
echo 5000000 > "$FAKE_DOCKER/free"
start check
eq "$code" 0 "exit code"

new_case "files: the folder has the files, and the owner of the folder has them"
chown 1234:2345 "$folder"
start files
eq "$code" 0 "exit code"
eq "$(version)" 0.1.0 "the version"
eq "$(cat "$folder/release.env")" "GC_VERSION=0.1.0
GC_SETUP_IMAGE=registry.example/gc/groundcrew@sha256:1234" "release.env"
eq "$(stat -c %u:%g "$folder/compose.yml" "$folder/scripts/onboard.sh" "$folder/scripts" "$folder/release.env" "$folder/.groundcrew" | sort -u)" 1234:2345 "the owner"
eq "$(find "$folder" -name '*.new')" "" "files that stay"

new_case "files: a file that the new version does not have goes away, and the files of the person stay"
echo old > "$tmp/tree/scripts/old.sh"
start files
[ -f "$folder/scripts/old.sh" ] || fail "no file old.sh"
echo GC_X=1 > "$folder/.env"
mkdir "$folder/secrets"; echo k > "$folder/secrets/broker_token"
tree 0.2.0
start files
eq "$(version)" 0.2.0 "the version"
[ ! -e "$folder/scripts/old.sh" ] || fail "the file old.sh is there still"
eq "$(cat "$folder/.env" "$folder/secrets/broker_token" | tr '\n' ' ')" "GC_X=1 k " "the files of the person"

new_case "install: the files, and then the install in the folder"
start install --port 3300
eq "$code" 0 "exit code"
eq "$(grep '^onboard' "$FAKE_DOCKER/log")" "onboard 0.1.0: install --port 3300 in $folder" "the call"

new_case "install: a check that fails writes nothing"
echo 9000000 > "$FAKE_DOCKER/free"
start install
eq "$code" 1 "exit code"
eq "$(ls -A "$folder")" "" "the files in the folder"

new_case "update: the new files, and then the update"
start files
tree 0.2.0
start update
eq "$code" 0 "exit code"
eq "$(grep '^onboard' "$FAKE_DOCKER/log")" "onboard 0.2.0: update in $folder" "the call"
eq "$(version) $(sed -n 's/^GC_VERSION=//p' "$folder/release.env")" "0.2.0 0.2.0" "the version"
[ ! -e "$folder/.groundcrew/before" ] || fail "the copy of the old files is there still"

new_case "update: the update fails, and the old files come back"
echo old > "$tmp/tree/scripts/old.sh"
start files
before="$(cd "$folder" && find . -type f ! -path './.groundcrew/*' -exec cksum {} + | sort)"
tree 0.2.0
echo new > "$tmp/tree/scripts/new.sh"
echo 1 > "$FAKE_DOCKER/onboard_exit"
start update
eq "$code" 1 "exit code"
eq "$(cd "$folder" && find . -type f ! -path './.groundcrew/*' -exec cksum {} + | sort)" "$before" "the files"
eq "$(cat "$folder/.groundcrew/release-skip")" "0.2.0" "failed version recorded in release-skip"
rm "$FAKE_DOCKER/onboard_exit"
start update
eq "$code" 0 "exit code after retry succeeds"
[ ! -e "$folder/.groundcrew/release-skip" ] || fail "release-skip should clear after successful update"

new_case "update: stopped for the runs: the old files come back, with the same exit code"
start files
tree 0.2.0
echo 3 > "$FAKE_DOCKER/onboard_exit"
start update
eq "$code" 3 "exit code"
eq "$(version)" 0.1.0 "the version"
[ ! -e "$folder/.groundcrew/release-skip" ] || fail "exit 3 for active runs must not add version to release-skip"

new_case "update: the computer stopped in the last one"
start files
tree 0.2.0
echo 1 > "$FAKE_DOCKER/onboard_exit"
sed -i 's/^exit.*/kill -9 $PPID/' "$tmp/tree/scripts/onboard.sh"
start update
eq "$(version)" 0.2.0 "the version after the stop"
rm "$FAKE_DOCKER/onboard_exit"
# The services can have the old or the new version now. The update runs again.
tree 0.2.0
start update
eq "$code" 0 "exit code"
eq "$(version)" 0.2.0 "the version"
[ ! -e "$folder/.groundcrew/before" ] || fail "the copy of the old files is there still"

new_case "two at the same time: the second one changes no file"
start files
tree 0.2.0
(
  flock 9
  start update
  eq "$code" 1 "exit code"
  has "A different install or update runs."
  eq "$(version)" 0.1.0 "the version"
  exit "$fails"
) 9> "$folder/.groundcrew/lock.file"
fails=$?

new_case "do: a command of the folder"
start files
start "do" platform list
eq "$(grep '^onboard' "$FAKE_DOCKER/log")" "onboard 0.1.0: platform list in $folder" "the call"

new_case "newest: delegates to gc-verify with current version and preserves exit codes"
printf 'GC_VERSION=0.3.0\nGC_SETUP_IMAGE=ghcr.io/can-can/groundcrew@sha256:%064d\n' 7 > "$FAKE_DOCKER/release"
start newest --auto --skip-file /tmp/skip
eq "$code" 0 "exit code"
eq "$(cat "$tmp/out")" "$(cat "$FAKE_DOCKER/release")" "the output"
grep -q '^gc-verify --current 0.1.0 --auto --skip-file /tmp/skip$' "$FAKE_DOCKER/log" || fail "unexpected gc-verify args: $(cat "$FAKE_DOCKER/log")"

new_case "newest: signature refusal, downgrade, decision needed, and temp errors preserve exit codes"
for pair in "10:signature refused" "11:version is not newer" "12:requires owner decision" "13:temporary check failure"; do
  want="${pair%%:*}"
  msg="${pair#*:}"
  echo "$want" > "$FAKE_DOCKER/verify_exit"
  echo "groundcrew: $msg" > "$FAKE_DOCKER/verify_err"
  start newest
  eq "$code" "$want" "exit code for $msg"
  has "$msg"
done

# ---- The one container: gc-setup with no arguments ----

# computer makes the files of /proc for a container. $1 has the rights of --privileged
# or not, and $2 is the name of the volume, or is empty.
computer() {
  data="$tmp/data$cases" GC_PROC="$tmp/proc$cases"
  folder="$data/groundcrew"
  export GC_PROC GC_DATA="$data" GC_RUN="$tmp/run$cases"
  mkdir -p "$data" "$GC_PROC/self" "$GC_RUN"
  touch "$FAKE_DOCKER/no_self" # the engine in the container does not know the container
  if [ "$1" = privileged ]; then caps=000001ffffffffff; else caps=00000000a80425fb; fi
  printf 'Name:\tsh\nCapEff:\t%s\n' "$caps" > "$GC_PROC/self/status"
  echo "36 35 8:1 / / rw - overlay overlay rw" > "$GC_PROC/self/mountinfo"
  [ ! -f "$FAKE_DOCKER/id" ] || echo "38 36 8:1 /var/lib/docker/containers/$(cat "$FAKE_DOCKER/id")/hostname /etc/hostname rw - ext4 /dev/vda1 rw" >> "$GC_PROC/self/mountinfo"
  [ -z "$2" ] || echo "37 36 8:1 /var/lib/docker/volumes/$2/_data $data rw - ext4 /dev/vda1 rw" >> "$GC_PROC/self/mountinfo"
}
# start_one starts the container, and waits until its work is done. stop_one sends the
# signal of "docker stop".
start_one() {
  env -u GC_FOLDER "$@" sh "$src/install/start.sh" > "$tmp/out" 2> "$tmp/err" < /dev/null &
  pid=$!
  n=0
  while [ ! -f "$GC_RUN/groundcrew.code" ] && kill -0 "$pid" 2>/dev/null && [ "$n" -lt 50 ]; do n=$((n + 1)); /bin/sleep 0.1; done
}
stop_one() { kill -TERM "$pid" 2>/dev/null; wait "$pid"; code=$?; }
# The setup helper starts at some moment after the work, so its case has its own check.
calls() { grep -E '^(onboard|groundcrew|engine)' "$FAKE_DOCKER/log" | grep -v ': helper in ' | sed "s|$data|/data|g"; }
setting() { sed -n "s/^$1=//p" "$folder/.env"; }

new_case "one container: the first start installs"
computer privileged gc2
start_one
stop_one
eq "$code" 0 "exit code after docker stop"
eq "$(calls)" "engine dockerd --host=unix:///var/run/docker.sock --data-root=/data/docker --shutdown-timeout=8
onboard 0.1.0: install in /data/groundcrew" "the calls"
eq "$(tail -n 1 "$FAKE_DOCKER/log")" "the engine ends" "the last call"
eq "$(setting GC_COMMAND)|$(setting GC_BIND_ADDR)|$(setting GC_PAGE_PORT)|$(setting GC_MACOS_PORT)" "docker exec gc2 groundcrew|0.0.0.0|3200|8093" "the settings"
eq "$(cat "$folder/release.env")" "GC_VERSION=0.1.0
GC_SETUP_IMAGE=" "release.env"
[ -f "$folder/.groundcrew/one" ] || fail "no mark of the one container"

new_case "one container: the setup helper starts when the broker runs, before the end of the install"
computer privileged groundcrew
cat > "$FAKE_DOCKER/on_install" <<'END'
echo b1 > "$FAKE_DOCKER/runs"
n=0
until grep -q ": helper in " "$FAKE_DOCKER/log" || [ "$n" -ge 30 ]; do n=$((n + 1)); /bin/sleep 0.1; done
echo "onboard: the end of the install" >> "$FAKE_DOCKER/log"
END
start_one
stop_one
eq "$(grep '^onboard' "$FAKE_DOCKER/log" | sed "s|^onboard 0.1.0: \\([a-z]*\\) .*|\\1|" | uniq | head -n 3 | tr '\n' ,)" "install,helper,onboard: the end of the install," "the order"

new_case "one container: the setup helper starts after the install, and again after its end"
computer privileged groundcrew
start_one
helpers() { grep -c "^onboard 0.1.0: helper in $data/groundcrew\$" "$FAKE_DOCKER/log"; }
n=0
while [ "$(helpers)" -lt 2 ] && [ "$n" -lt 50 ]; do n=$((n + 1)); /bin/sleep 0.1; done
[ "$(helpers)" -ge 2 ] || fail "the helper started $(helpers) times"
eq "$(grep '^onboard' "$FAKE_DOCKER/log" | head -n 1 | cut -d ' ' -f 3)" install "the first call"
stop_one
eq "$code" 0 "exit code after docker stop"
last="$(helpers)"
/bin/sleep 0.5
eq "$(helpers)" "$last" "the starts of the helper after docker stop"

new_case "one container: a new start repairs, with the settings of the new container"
computer privileged groundcrew
start_one
stop_one
echo GC_X=1 >> "$folder/.env"
: > "$FAKE_DOCKER/log"
rm "$GC_RUN/groundcrew.code"
start_one GC_PAGE_PORT=3300 GC_NAME=other
stop_one
eq "$(calls | tail -n 1)" "groundcrew 0.1.0: install in $PWD" "the call"
eq "$(setting GC_COMMAND)|$(setting GC_PAGE_PORT)|$(setting GC_X)" "docker exec other groundcrew|3300|1" "the settings"
eq "$(grep -c '^GC_PAGE_PORT=' "$folder/.env")" 1 "the lines of the port"

new_case "one container: a newer image updates, and an older image does not"
computer privileged groundcrew
start_one
stop_one
rm "$GC_RUN/groundcrew.code"
echo b1 > "$FAKE_DOCKER/broker"
tree 0.10.0
start_one
stop_one
# The install after the update gives the link.
eq "$(calls | tail -n 2)" "onboard 0.10.0: update in /data/groundcrew
groundcrew 0.10.0: install in $PWD" "the calls of the newer image"
eq "$(version)" 0.10.0 "the version"
rm "$GC_RUN/groundcrew.code"
tree 0.9.0
start_one
stop_one
eq "$(calls | tail -n 1)" "groundcrew 0.10.0: install in $PWD" "the call of the older image"
eq "$(version)" 0.10.0 "the version with the older image"
# The command groundcrew of the folder calls this.
start install
eq "$code" 0 "exit code of the install with the older image"
eq "$(calls | tail -n 1)" "onboard 0.10.0: install in /data/groundcrew" "the install of the older image"
eq "$(version)" 0.10.0 "the version after the install with the older image"

new_case "one container: a newer image that does not run, so the old version continues"
computer privileged groundcrew
start_one
stop_one
rm "$GC_RUN/groundcrew.code"
echo b1 > "$FAKE_DOCKER/broker"
echo 1 > "$FAKE_DOCKER/onboard_exit"
tree 0.2.0
start_one
stop_one
eq "$(calls | tail -n 2)" "onboard 0.2.0: update in /data/groundcrew
groundcrew 0.1.0: install in $PWD" "the calls"
eq "$(version)" 0.1.0 "the version"
has_not "Groundcrew is not complete."

new_case "one container: a newer image, and the first install stopped before the services"
computer privileged groundcrew
start_one
stop_one
rm "$GC_RUN/groundcrew.code"
tree 0.2.0
start_one
stop_one
eq "$(calls | tail -n 1)" "onboard 0.2.0: install in /data/groundcrew" "the call"
eq "$(version)" 0.2.0 "the version"

new_case "one container: an install that fails keeps the container, and tells the command"
computer privileged groundcrew
echo 1 > "$FAKE_DOCKER/onboard_exit"
start_one
kill -0 "$pid" 2>/dev/null || fail "the container ended"
has "To try again: docker exec groundcrew groundcrew install"
stop_one

new_case "one container: a first start with not enough space, then a new try"
computer privileged groundcrew
echo 9000000 > "$FAKE_DOCKER/free"
start_one
has "Docker has 8 GB of free space. Groundcrew needs 10 GB."
has "To try again: docker exec groundcrew groundcrew install"
start command status
eq "$code" 1 "exit code of a different command"
has "Groundcrew is not complete. To try again: docker exec groundcrew groundcrew install"
rm "$FAKE_DOCKER/free"
start command install
eq "$code" 0 "exit code of the new try"
eq "$(calls | tail -n 1)" "onboard 0.1.0: install in /data/groundcrew" "the call"
stop_one

new_case "one container: no --privileged"
computer plain gc2
start_one GC_PAGE_PORT=3300
wait "$pid"
has "--privileged"
has "docker rm -f gc2"
has "docker run -d --name gc2 --privileged --restart unless-stopped -p 127.0.0.1:3300:3300 -e GC_PAGE_PORT=3300 -v gc2:/data registry.example/gc/groundcrew"
eq "$(cat "$FAKE_DOCKER/log")" "sleep infinity" "the calls"
start command open
eq "$code" 1 "exit code of a command"
has "docker run -d --name gc2 --privileged"

new_case "one container: the command to delete it has its ID, because its name can be a different container"
printf 'ab12cd34ef56%052d' 7 > "$FAKE_DOCKER/id"
computer privileged ""
start_one
wait "$pid"
has "docker rm -f ab12cd34ef56"
computer privileged gc2
start command uninstall
has "docker rm -f ab12cd34ef56."

new_case "one container: no volume, or a volume with no name"
computer privileged ""
start_one
wait "$pid"
has "-v groundcrew:/data"
eq "$(cat "$FAKE_DOCKER/log")" "sleep infinity" "the calls"
computer privileged "$(printf '%064d' 3)"
start_one
stop_one
has "The volume of this container has no name"
eq "$(setting GC_COMMAND)" "docker exec groundcrew groundcrew" "the command"
eq "$(calls | tail -n 1)" "onboard 0.1.0: install in /data/groundcrew" "the call"

new_case "one container: the engine does not start, or ends"
computer privileged groundcrew
touch "$FAKE_DOCKER/engine_fails" "$FAKE_DOCKER/no_engine"
start_one
wait "$pid"
eq "$?" 1 "exit code"
has "failed to start daemon: no space left on device"
rm "$FAKE_DOCKER/engine_fails" "$FAKE_DOCKER/no_engine"
start_one
touch "$FAKE_DOCKER/engine_ends"
wait "$pid"
eq "$?" 1 "exit code after the end of the engine"
has "fatal: the engine fell"

new_case "one container: the command groundcrew"
computer privileged gc2
start command open
eq "$code" 1 "exit code before the start"
has "Groundcrew starts. Its progress: docker logs -f gc2"
start_one
: > "$FAKE_DOCKER/log"
start command run "two words"
eq "$code" 0 "exit code"
eq "$(calls)" "groundcrew 0.1.0: run two words in $PWD" "the call"
# "install" during the start shows the work of the start, and ends with its code.
rm "$GC_RUN/groundcrew.code"
echo "== 2/4 Images ==" > "$GC_RUN/groundcrew.log"
(/bin/sleep 0.5; echo 3 > "$GC_RUN/groundcrew.code") &
start command install
eq "$code" 3 "exit code of the install"
has "== 2/4 Images =="
stop_one
unset GC_PROC GC_DATA GC_RUN

new_case "the files of the command and of the skill"
for name in lib.sh lib-host.sh; do echo "$name" > "$tmp/tree/scripts/$name"; done
for name in api.sh send.sh; do echo "$name" > "$tmp/tree/skills/groundcrew/$name"; done
start command-files
eq "$code" 0 "exit code"
# A command that is installed on a computer takes these files and no others. With one more
# file, it refuses the new version and stays old.
eq "$(tar -t -f "$tmp/out" | sort | tr '\n' ' ')" "images.env scripts/groundcrew scripts/lib-host.sh scripts/lib.sh skills/groundcrew/SKILL.md " "the files of the command"
start skill-files
eq "$code" 0 "exit code"
eq "$(tar -t -f "$tmp/out" | sort | tr '\n' ' ')" "skills/groundcrew/api.sh skills/groundcrew/send.sh " "the files of the skill"

new_case "a wrong use"
start nothing
eq "$code" 2 "exit code"

echo "$cases cases, $fails failures"
[ "$fails" = 0 ]
