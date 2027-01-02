#!/bin/sh
#
# release_test.sh: tests scripts/onboard.sh in a release folder (the folder of an
# installation with no repository) with a fake docker and a fake curl. It starts no
# container. Run it in a container, from the repository root:
#
#   docker run --rm --network none -v "$PWD":/gc:ro alpine:3 sh /gc/scripts/test/release_test.sh
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
cp "$src/scripts/test/fake-docker" "$tmp/bin/docker"
cp "$src/scripts/test/fake-pull" "$tmp/bin/curl"
# The fake sleep does not wait. The setup helper sleeps 3 seconds while there is no
# broker, and stops after 5 minutes: here each such sleep is 100 seconds of the fake date.
cat > "$tmp/bin/sleep" <<'END'
#!/bin/sh
echo "sleep $*" >> "$FAKE_DOCKER/log"
[ "$1" != 3 ] || echo x >> "$FAKE_DOCKER/no_broker"
[ "$1" != 1 ] || exec /bin/sleep 0.1
END
cat > "$tmp/bin/date" <<'END'
#!/bin/sh
[ "$*" = +%s ] || exec /bin/date "$@"
echo $(($(/bin/date +%s) + 100 * $(cat "$FAKE_DOCKER/no_broker" 2>/dev/null | wc -l)))
END
chmod +x "$tmp/bin/"*
PATH="$tmp/bin:$PATH"
export PATH

fails=0 cases=0 case_name=""
fail() { fails=$((fails + 1)); echo "FAIL $case_name: $1"; }
eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }
has() { cat "$tmp/out" "$tmp/err" | grep -qF -- "$1" || fail "no text \"$1\" in the output"; }
has_not() { ! cat "$tmp/out" "$tmp/err" | grep -qF -- "$1" || fail "the text \"$1\" in the output"; }
calls() { grep -cE -- "$1" "$FAKE_DOCKER/log"; }
called() { [ "$(calls "$1")" -gt 0 ] || fail "no call \"$1\""; }
not_called() { [ "$(calls "$1")" = 0 ] || fail "a call \"$1\""; }
setting() { sed -n "s/^$1=//p" "$folder/.env"; }
onboard() { (cd "$tmp" && sh "$folder/scripts/onboard.sh" "$@" > "$tmp/out" 2> "$tmp/err" < /dev/null); code=$?; }

r=registry.example/gc
# digest prints a digest that starts with $1.
digest() { printf 'sha256:%s\n' "$(printf '%s0000000000000000000000000000000000000000000000000000000000000000' "$1" | cut -c 1-64)"; }

# release writes the files of the version $1 into $folder. $2 is a hexadecimal
# digit: it makes the images of the broker and of the sandbox different.
release() {
  mkdir -p "$folder/scripts" "$folder/opensandbox" "$folder/adapters/github-issues" "$folder/adapters/multica"
  for f in onboard.sh lib.sh lib-update.sh lib-unlock.sh lib-platform.sh lib-tunnel.sh lib-release.sh lib-programs.sh lib-helper.sh setup.sh tested-engines.txt; do
    cp "$src/scripts/$f" "$folder/scripts/" 2>/dev/null
  done
  cp "$src/compose.yml" "$src/compose.tunnel.yml" "$folder/"
  cp "$src/opensandbox/sandbox.toml" "$folder/opensandbox/"
  cp "$src/adapters/github-issues/compose.yml" "$src/adapters/github-issues/manifest.json" "$folder/adapters/github-issues/"
  cp "$src/adapters/multica/compose.yml" "$src/adapters/multica/manifest.json" "$src/adapters/multica/update.sh" "$folder/adapters/multica/"
  {
    echo "GC_VERSION=$1"
    echo "GC_IMAGE_BROKER=$r/groundcrew-broker@$(digest "b0$2")"
    echo "GC_IMAGE_RELAY=$r/groundcrew-relay@$(digest e1)"
    echo "GC_IMAGE_ARTIFACTS=$r/groundcrew-artifacts@$(digest a1)"
    echo "GC_IMAGE_EXECD=$r/groundcrew-execd@$(digest ec)"
    echo "GC_IMAGE_SANDBOX=$r/groundcrew-sandbox@$(digest "5a$2")"
    echo "GC_IMAGE_GITHUB_ISSUES=$r/groundcrew-github-issues@$(digest 91)"
    echo "GC_IMAGE_MULTICA=$r/groundcrew-multica@$(digest "3c$2")"
  } > "$folder/images.env"
  # One layer of 1000 bytes for each image, and 100 for the other processor.
  { sed -n 's/^GC_IMAGE_[A-Z_]*=//p' "$folder/images.env"
    sed -n 's/.*image[: =]*"*\([a-z0-9./-]*@sha256:[0-9a-f]*\).*/\1/p' "$folder/compose.yml" "$folder/compose.tunnel.yml" "$folder/opensandbox/sandbox.toml" | sort -u
  } | while read -r image; do
    layer="$(printf '%s' "$image" | sha256sum | cut -c 1-12)"
    echo "amd64 $image $layer 1000"
    echo "arm64 $image $layer 100"
  done > "$folder/layers.txt"
  # The programs of other companies: a script in their place.
  cat > "$folder/scripts/programs.txt" <<'END'
claude amd64 100 aaa1 - https://example.com/claude
agy    amd64 100 bbb1 - https://example.com/agy
grok   amd64 100 ccc1 - https://example.com/grok
END
  cat > "$folder/scripts/programs.sh" <<'END'
case "$1" in
  --newer) cat "$2"; exit ;;
  --sizes) echo 300; exit ;;
  --list) echo claude; echo agy; echo grok; exit ;;
  --rows) if [ -s "${GC_PROGRAMS:-}" ]; then cat "$GC_PROGRAMS"; exit; fi
    awk -v a="$2" '$2 == a { print $1, "1.0", $3, $4 }' "$(dirname "$0")/programs.txt"; exit ;;
esac
folder="$1"; shift 2
echo "programs $*" >> "$FAKE_DOCKER/log"
mkdir -p "$folder/usr/local/bin"
for name in "$@"; do
  if [ -f "$FAKE_DOCKER/no_$name" ]; then echo "$name failed: the server gave the error 404"; bad=1
  elif [ -f "$folder/usr/local/bin/$name" ]; then echo "$name ok"; echo "kept $name" >> "$FAKE_DOCKER/log"
  else echo "$name ${GC_PORTAL:-new}" > "$folder/usr/local/bin/$name"; echo "$name ok"; fi
done
exit "${bad:-0}"
END
}

# new_case makes a computer with a release folder and nothing else.
new_case() {
  case_name="$1"
  cases=$((cases + 1))
  folder="$tmp/home$cases/.groundcrew"
  FAKE_DOCKER="$tmp/fake$cases"
  export FAKE_DOCKER
  mkdir -p "$folder" "$FAKE_DOCKER"
  : > "$FAKE_DOCKER/log"
  touch "$FAKE_DOCKER/real_images"
  echo "Alpine Linux v3.25 (containerized) 29.1.0" > "$FAKE_DOCKER/engine_name"
  echo "http://localhost:3200/#link=abc" > "$FAKE_DOCKER/link"
  echo '{"next":""}' > "$FAKE_DOCKER/answer"
  echo h-broker > "$FAKE_DOCKER/hash_broker"
  echo h-broker > "$FAKE_DOCKER/new_container_hash"
  echo "$folder/compose.yml" > "$FAKE_DOCKER/new_config_files"
  # The OpenSandbox server runs after the first start.
  touch "$FAKE_DOCKER/new_server"
  echo 2026-12-27T10:00:00Z > "$FAKE_DOCKER/server_started"
  unset SSH_CONNECTION COMPOSE_FILE GC_LAN GC_BUSY_PORTS GC_LOCKED
  release 0.1.0 1
  export FAKE_SETUP=release
}

# installed makes an installation of the version 0.1.0 that is complete.
installed() {
  onboard install
  eq "$code" 0 "exit code of the first install"
  echo "0 0 0 0 0" > "$FAKE_DOCKER/numbers"
  echo '{"sandboxes":[]}' > "$FAKE_DOCKER/state"
  echo 0 > "$FAKE_DOCKER/runs"
  : > "$FAKE_DOCKER/log"
}

new_case "install: it gets the images and builds nothing"
onboard install
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
not_called "^(build|compose build|compose --profile)"
not_called "^pull .*groundcrew"
for name in groundcrew-broker groundcrew-relay groundcrew-artifacts groundcrew-execd groundcrew-sandbox opensandbox/server opensandbox/egress open-connector; do
  eq "$(calls "^get .*$name@sha256:")" 1 "the downloads of $name"
done
not_called "^get .*groundcrew-github-issues"
for name in groundcrew-broker_dev groundcrew-relay_dev groundcrew-artifacts_dev opensandbox-execd_stdin-close groundcrew-sandbox_dev; do
  [ -f "$FAKE_DOCKER/image_$name" ] || fail "no image $name"
done
has "http://localhost:3200/#link=abc"

new_case "install: the broker starts one time, before the sandbox is there"
onboard install
eq "$(calls '^compose up -d')" 1 "the starts"
rev="$(setting GC_SANDBOX_REV)"
printf '%s\n' "$rev" | grep -qxE '[0-9a-f]{12}-ec0000000000' || fail "the revision is \"$rev\""
eq "$(sed -n 's/^at up: //p' "$FAKE_DOCKER/log")" "$rev" "the revision at the start"
up="$(grep -n '^compose up -d' "$FAKE_DOCKER/log" | cut -d : -f 1)"
get="$(grep -n '^get .*groundcrew-sandbox@' "$FAKE_DOCKER/log" | cut -d : -f 1)"
[ "$up" -lt "$get" ] || fail "the sandbox came before the services"
[ -f "$FAKE_DOCKER/image_groundcrew-sandbox_${rev%%-*}" ] || fail "no image with the revision as its tag"

new_case "install: the progress"
onboard install
has "The services download: 100%"
has "The sandbox downloads: 100%"
eq "$(cat "$tmp/out" | grep -c 'downloads*: 100%')" 2 "the lines with 100%"
has_not "GC_"

new_case "install: the portal knows the download of the sandbox"
# The commit of the sandbox image waits for a report of the complete download.
echo '"download":{"done":3300,"total":3300,"stopped":false}' > "$FAKE_DOCKER/commit_waits"
onboard install
eq "$code" 0 "exit code"
hosts="$FAKE_DOCKER/hosts"
head -n 1 "$hosts" | grep -F '"download":{"done":0,"total":0,"stopped":false}' | grep -qF '"id":"images","part":"core","who":"terminal","state":"todo"' || fail "the first report: $(head -n 1 "$hosts")"
grep -qF "$(cat "$FAKE_DOCKER/commit_waits")" "$hosts" || fail "no report while the image is made"
tail -n 1 "$hosts" | grep -F '"id":"images","part":"core","who":"terminal","state":"done"' | grep -qv '"download"' || fail "the last report: $(tail -n 1 "$hosts")"
: > "$hosts"
onboard install
! grep -q '"download"' "$hosts" || fail "a download in the second run: $(cat "$hosts")"

new_case "install: the portal knows that the download stopped"
echo 99 > "$FAKE_DOCKER/get_fails_groundcrew-sandbox"
onboard install
eq "$code" 1 "exit code"
tail -n 1 "$FAKE_DOCKER/hosts" | grep -F '"id":"images","part":"core","who":"terminal","state":"todo"' | grep -qE '"download":\{"done":[1-9][0-9]*,"total":3300,"stopped":true\}' || fail "the last report: $(tail -n 1 "$FAKE_DOCKER/hosts")"

new_case "install: the second run gets nothing and starts nothing"
installed
onboard install
eq "$code" 0 "exit code"
not_called "^(get|programs|tag|commit) "
eq "$(calls '^compose up -d')" 1 "the starts"
eq "$(sed -n 's/^at up: //p' "$FAKE_DOCKER/log")" "$(cat "$FAKE_DOCKER/container_rev")" "the revision"
not_called "--force-recreate"

new_case "install: one program cannot be downloaded"
touch "$FAKE_DOCKER/no_grok"
onboard install
eq "$code" 0 "exit code"
has "Grok is not in the sandbox: the server gave the error 404"
tail -n 1 "$FAKE_DOCKER/hosts" | grep -qF '"missing":["grok"]' || fail "the last report: $(tail -n 1 "$FAKE_DOCKER/hosts")"
has "groundcrew update"
eq "$(ls "$FAKE_DOCKER/programs")" "agy
claude" "the programs in the image"

new_case "install: a missing program comes later"
touch "$FAKE_DOCKER/no_grok"
installed
before="$(setting GC_SANDBOX_REV)"
onboard install
eq "$code" 0 "exit code with the program missing still"
eq "$(setting GC_SANDBOX_REV)" "$before" "the revision with the program missing still"
not_called "^commit "
: > "$FAKE_DOCKER/log"
rm "$FAKE_DOCKER/no_grok"
onboard install
eq "$code" 0 "exit code"
called "^programs grok$"
not_called "^get "
[ "$(setting GC_SANDBOX_REV)" != "$before" ] || fail "the revision did not change"
eq "$(sed -n 's/^at up: //p' "$FAKE_DOCKER/log")" "$(setting GC_SANDBOX_REV)" "the revision at the start"
eq "$(ls "$FAKE_DOCKER/programs" | tr '\n' ' ')" "agy claude grok " "the programs in the image"

new_case "install: a download stops, and continues"
echo 2 > "$FAKE_DOCKER/get_fails_groundcrew-artifacts"
onboard install
eq "$code" 0 "exit code"
eq "$(calls '^get .*groundcrew-artifacts')" 3 "the tries"

new_case "install: Docker stopped after an image came: the uninstall knows the image"
installed
sed -i '/^opensandbox.server@/d' "$folder/.groundcrew/images"
onboard install
eq "$code" 0 "exit code"
grep -q '^opensandbox.server@' "$folder/.groundcrew/images" || fail "the image is not in the list: $(cat "$folder/.groundcrew/images")"

new_case "install: no connection"
for name in groundcrew-broker groundcrew-relay groundcrew-artifacts; do echo 99 > "$FAKE_DOCKER/get_fails_$name"; done
onboard install
eq "$code" 1 "exit code"
eq "$(calls '^get .*groundcrew-artifacts')" 5 "the tries"
has "dial tcp: lookup registry.example: no such host"
has "groundcrew install"
[ -s "$folder/.env" ] || fail "the settings are not there"
not_called "^compose up"

new_case "install: an image that is not in the registry fails at once"
echo "manifest unknown" > "$FAKE_DOCKER/get_error_groundcrew-relay"
onboard install
eq "$code" 1 "exit code"
eq "$(calls '^get .*groundcrew-relay')" 1 "the tries"

new_case "install: two at the same time"
mkdir -p "$folder/.groundcrew"
(
  flock 9
  onboard install
  eq "$code" 1 "exit code"
  has "A different install or update runs."
  not_called "^(get|run|compose up) "
  exit "$fails"
) 9> "$folder/.groundcrew/lock.file"
fails=$?
onboard install
eq "$code" 0 "exit code after the other one"

new_case "install: the settings of this computer"
GC_LAN="192.0.2.5 10.0.0.7" onboard install
eq "$code" 0 "exit code"
eq "$(setting GC_PAGE_PORT) $(setting GC_MACOS_PORT) $(setting GC_RELAY_PORT) $(setting GC_COMMAND)" "3200 8093 18081 groundcrew" "the settings"
grep -qF '"addresses":["192.0.2.5","10.0.0.7"]' "$FAKE_DOCKER/host.json" || fail "the addresses: $(cat "$FAKE_DOCKER/host.json")"

new_case "install: a port that is in use"
printf '3201\n18081\n' > "$FAKE_DOCKER/ports_used"
GC_BUSY_PORTS="3200 8093" onboard install
eq "$code" 0 "exit code"
eq "$(setting GC_PAGE_PORT) $(setting GC_MACOS_PORT) $(setting GC_RELAY_PORT)" "3202 8094 18082" "the ports"
has "The port 3200 is in use. The portal has the port 3202."
# The port of an installation stays, also when its own broker has it.
echo 3202 >> "$FAKE_DOCKER/ports_used"
echo 0.0.0.0:8094 > "$FAKE_DOCKER/broker_port"
echo 8094 > "$FAKE_DOCKER/macs_port"
GC_BUSY_PORTS="3202 8094" onboard install
eq "$code" 0 "exit code of the second install"
eq "$(setting GC_PAGE_PORT)" 3202 "the port after the second install"
has_not "is in use"

new_case "install: --port"
onboard install --port 3300
eq "$code" 0 "exit code"
eq "$(setting GC_PAGE_PORT)" 3300 "the port"
for wrong in abc 0 70000 ""; do
  onboard install --port "$wrong"
  eq "$code" 2 "exit code of the port \"$wrong\""
done

new_case "install: --port with a port that is in use"
GC_BUSY_PORTS=3300 onboard install --port 3300
eq "$code" 1 "exit code"
has "The port 3300 is in use on this computer. Choose a different one."
not_called "^compose up"

new_case "uninstall: the services, the sandboxes, the images and the files go away"
installed
printf 'compose.yml\nimages.env\nscripts/onboard.sh\n' > "$folder/.groundcrew/files"
echo x > "$folder/release.env"
echo s1 > "$FAKE_DOCKER/sandboxes"
echo token > "$folder/secrets/multica_token"
onboard uninstall
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
called "^compose down --remove-orphans$"
called "^rm -f s1 e1$"
called "^volume rm opensandbox-runtime-id-1$"
called "^rmi $r/groundcrew-broker@"
called "^rmi groundcrew-broker:dev"
called "^rmi groundcrew-sandbox:dev$"
called "^rmi opensandbox/server@"
not_called "^volume rm .*groundcrew"
[ -f "$folder/.env" ] && [ -s "$folder/secrets/multica_token" ] || fail "the settings are gone"
[ ! -e "$folder/compose.yml" ] && [ ! -e "$folder/release.env" ] && [ ! -e "$folder/.groundcrew" ] || fail "files of the version are there still"

new_case "uninstall: the images that were there before the install stay"
installed
cp "$FAKE_DOCKER"/image_*server* "$FAKE_DOCKER"/image_*open-connector* "$tmp/"
onboard uninstall
release 0.1.0 1
mv "$tmp"/image_* "$FAKE_DOCKER/"
: > "$FAKE_DOCKER/log"
onboard install
eq "$code" 0 "exit code"
not_called '^get .*opensandbox/server'
not_called '^get .*open-connector'
eq "$(calls '^get .*opensandbox/egress')" 1 "the downloads of an image that was not there"
onboard uninstall
eq "$code" 0 "exit code of the uninstall"
not_called '^rmi .*opensandbox/server'
not_called '^rmi .*open-connector'
called '^rmi .*opensandbox/egress'

new_case "uninstall --delete-data: all goes away"
installed
echo compose.yml > "$folder/.groundcrew/files"
onboard uninstall --delete-data
eq "$code" 0 "exit code"
called "^compose down --remove-orphans --volumes$"
eq "$(ls -A "$folder")" "" "the files in the folder"

new_case "update: the new version comes, and the old images stay until it is good"
installed
old="$(setting GC_SANDBOX_REV)"
release 0.2.0 2
onboard update
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
has "The new version (0.2.0) runs."
eq "$(calls '^get ')" 2 "the downloads"
called "^get $r/groundcrew-broker@$(digest b02)"
called "^get $r/groundcrew-sandbox@$(digest 5a2)"
not_called "^programs "
eq "$(ls "$FAKE_DOCKER/programs" | tr '\n' ' ')" "agy claude grok " "the programs in the new image"
[ "$(setting GC_SANDBOX_REV)" != "$old" ] || fail "the revision did not change"
cmp -s "$FAKE_DOCKER/image_groundcrew-sandbox_previous" "$FAKE_DOCKER/image_groundcrew-sandbox_${old%%-*}" || fail "the old sandbox image is not \"previous\""
not_called "^rmi .*$(digest b01)"
not_called "^rmi groundcrew-sandbox:"

new_case "update: the images of two versions before go away"
installed
first="$(setting GC_SANDBOX_REV)"
for n in 2 3; do
  release "0.$n.0" "$n"
    onboard update
  eq "$code" 0 "exit code of the update $n"
done
called "^rmi $r/groundcrew-broker@$(digest b01)"
called "^rmi $r/groundcrew-sandbox@$(digest 5a1)"
called "^rmi groundcrew-sandbox:${first%%-*}"
not_called "^rmi .*$(digest b02)"
not_called "^rmi .*$(digest b03)"
not_called "^rmi .*(relay|artifacts|execd|server|egress|connector)"
not_called "prune"

new_case "update: a new version that is not good goes back"
installed
old="$(setting GC_SANDBOX_REV)"
release 0.2.0 2
echo unhealthy > "$FAKE_DOCKER/new_health"
echo healthy > "$FAKE_DOCKER/old_health"
echo 9 > "$FAKE_DOCKER/new_restarts"
echo 0 > "$FAKE_DOCKER/old_restarts"
onboard update
eq "$code" 1 "exit code"
has "The old version runs again."
has "$folder/.groundcrew/update-failed.log"
eq "$(setting GC_SANDBOX_REV)" "$old" "the revision"
eq "$(cat "$FAKE_DOCKER/image_groundcrew-broker_dev")" "$(digest b01)" "the image of the broker"
not_called "^rmi"
# The person has the old files again, and nothing is open.
release 0.1.0 1
rm "$FAKE_DOCKER/answer"
onboard status
eq "$(grep -o '"id":"images"[^}]*"state":"[a-z]*"' "$tmp/out" | sed 's/.*"state"://')" '"done"' "the images in the status"

new_case "update: with no connection nothing changes"
installed
old="$(setting GC_SANDBOX_REV)"
release 0.2.0 2
echo 99 > "$FAKE_DOCKER/get_fails_groundcrew-broker"
onboard update
eq "$code" 1 "exit code"
not_called "^compose up"
eq "$(cat "$FAKE_DOCKER/image_groundcrew-broker_dev")" "$(digest b01)" "the image of the broker"

new_case "install: the programs that came before a stop do not come again"
echo 99 > "$FAKE_DOCKER/get_fails_groundcrew-sandbox"
onboard install
[ "$code" != 0 ] || fail "the sandbox came"
rm "$FAKE_DOCKER/get_fails_groundcrew-sandbox"
onboard install
eq "$code" 0 "exit code"
eq "$(calls '^kept ')" 3 "the programs that stayed"
eq "$(ls "$FAKE_DOCKER/programs" | tr '\n' ' ')" "agy claude grok " "the programs in the image"
# Those of a different version go away.
new_case "install: the programs of a different version do not stay"
echo 99 > "$FAKE_DOCKER/get_fails_groundcrew-sandbox"
onboard install
echo "0 0 0 0 0" > "$FAKE_DOCKER/numbers"
echo '{"sandboxes":[]}' > "$FAKE_DOCKER/state"
echo 0 > "$FAKE_DOCKER/runs"
rm "$FAKE_DOCKER/get_fails_groundcrew-sandbox"
sed -i 's/ccc1/ccc2/' "$folder/scripts/programs.txt"
onboard install
eq "$code" 0 "exit code"
not_called "^kept "

new_case "update: a new program that cannot be downloaded: the old one stays"
installed
release 0.2.0 2
sed -i 's/ccc1/ccc2/' "$folder/scripts/programs.txt"
touch "$FAKE_DOCKER/no_grok"
onboard update
eq "$code" 0 "exit code"
called "^programs grok$"
has "Grok stays at its old version: the server gave the error 404"
eq "$(ls "$FAKE_DOCKER/programs" | tr '\n' ' ')" "agy claude grok " "the programs in the new image"

new_case "status: the versions 0.1.1 and 0.1.10 are different"
installed
rm "$FAKE_DOCKER/answer"
sed -i 's/^GC_VERSION=.*/GC_VERSION=0.1.10/' "$folder/images.env"
echo 0.1.1 > "$FAKE_DOCKER/broker_version"
onboard status
has '"next":"images"'
has "The images are from the version 0.1.1. The folder has the version 0.1.10."
has '"do":"groundcrew install"'

new_case "status: an image is not there"
installed
rm "$FAKE_DOCKER/answer" "$FAKE_DOCKER/image_groundcrew-relay_dev"
onboard status
has '"next":"images"'

new_case "platform add: with no connection, it tells its own command"
installed
echo 99 > "$FAKE_DOCKER/get_fails_groundcrew-github-issues"
onboard platform add github-issues
eq "$code" 1 "exit code"
has "To continue, run: groundcrew platform add github-issues"

new_case "a wrong argument: the text has the command of a release"
onboard install --wrong
eq "$code" 2 "exit code"
has "This argument is not correct. The commands: groundcrew help"
has_not "scripts/onboard.sh"

new_case "install: the setup helper is a container of the setup image"
echo "$r/groundcrew@$(digest 5e)" > "$FAKE_DOCKER/setup_image"
onboard install
eq "$code" 0 "exit code"
called "^inspect -f \{\{.Config.Image\}\} $(uname -n)\$"
called "^run -d --name groundcrew-helper .* --network none .* -v $folder:$folder -w $folder -e GC_FOLDER=$folder .* $r/groundcrew@$(digest 5e) do helper\$"
: > "$FAKE_DOCKER/log"
onboard uninstall
eq "$code" 0 "exit code of uninstall"
eq "$(grep -nE '^(rm -f groundcrew-helper|compose down)' "$FAKE_DOCKER/log" | sed 's/^[0-9]*://' | head -n 2 | tr '\n' ,)" "rm -f groundcrew-helper,compose down --remove-orphans," "the order of uninstall"

new_case "install: all of Groundcrew is in one container, which has the helper"
mkdir -p "$folder/.groundcrew"
: > "$folder/.groundcrew/one"
onboard install
eq "$code" 0 "exit code"
not_called "^run -d --name groundcrew-helper"

new_case "the setup helper: a download has its progress, and a new version ends the helper"
installed
printf 'broker\ngithub-issues-adapter\n' > "$FAKE_DOCKER/services"
echo connected > "$FAKE_DOCKER/state_github-issues"
cp "$FAKE_DOCKER/new_config_files" "$FAKE_DOCKER/config_files"
printf '%s\n' "add github-issues" - > "$FAKE_DOCKER/jobs"
# The wait after the job is the time of the update.
sed 's|"exec -i c1 /usr/local/bin/sandbox-broker helper-wait")|&\n    [ "$(cat "$f/jobs")" != - ] \|\| sed -i s/^GC_VERSION=.*/GC_VERSION=0.2.0/ images.env|' "$src/scripts/test/fake-docker" > "$tmp/bin/docker"
echo 1 > "$FAKE_DOCKER/get_fails_groundcrew-github-issues"
onboard helper
cat "$src/scripts/test/fake-docker" > "$tmp/bin/docker"
eq "$code" 0 "exit code"
eq "$(tail -n 1 "$FAKE_DOCKER/notes" | cut -d , -f 1-3)" '{"action":"add","platform":"github-issues","state":"done"' "the last note"
grep -q '"text":"Getting the adapter","output":"","done":[0-9]*,"total":1000}' "$FAKE_DOCKER/notes" || fail "no progress in the notes: $(cat "$FAKE_DOCKER/notes")"
not_called "^rm -f groundcrew-helper"

new_case "the setup helper: a click during the install waits for its end"
installed
printf 'broker\ngithub-issues-adapter\n' > "$FAKE_DOCKER/services"
echo connected > "$FAKE_DOCKER/state_github-issues"
cp "$FAKE_DOCKER/new_config_files" "$FAKE_DOCKER/config_files"
printf 'add github-issues\nadd github-issues\n' > "$FAKE_DOCKER/jobs" # the broker gives it again after "waiting"
(
  flock 9
  touch "$FAKE_DOCKER/locked"
  n=0
  until grep -q "Waiting for" "$FAKE_DOCKER/notes" 2>/dev/null || [ "$n" -ge 100 ]; do n=$((n + 1)); /bin/sleep 0.1; done
) 9> "$folder/.groundcrew/lock.file" &
while [ ! -f "$FAKE_DOCKER/locked" ]; do /bin/sleep 0.1; done
onboard helper
wait
grep -q '"state":"waiting","text":"Waiting for the end of the install or update"' "$FAKE_DOCKER/notes" || fail "no wait in the notes: $(cat "$FAKE_DOCKER/notes")"
eq "$(tail -n 1 "$FAKE_DOCKER/notes" | cut -d , -f 1-3)" '{"action":"add","platform":"github-issues","state":"done"' "the last note"

new_case "platform add: it gets the image of the adapter"
installed
echo connected > "$FAKE_DOCKER/state_github-issues"
printf 'broker\ngithub-issues-adapter\n' > "$FAKE_DOCKER/services"
onboard platform add github-issues
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
eq "$(calls "^get $r/groundcrew-github-issues@")" 1 "the downloads"
not_called "^compose build"
[ -f "$FAKE_DOCKER/image_groundcrew-github-issues-adapter_dev" ] || fail "no image of the adapter"

# with_multica adds the adapter for Multica, with its daemon a1.
with_multica() {
  echo connected > "$FAKE_DOCKER/state_multica"
  printf 'broker\nmultica-adapter\nmultica-relay\nmultica-agent\n' > "$FAKE_DOCKER/services"
  echo "$folder/compose.yml,$folder/adapters/multica/compose.yml" | tee "$FAKE_DOCKER/new_config_files" > "$FAKE_DOCKER/config_files"
  echo h-agent > "$FAKE_DOCKER/hash_multica-agent"
  onboard platform add multica
  eq "$code" 0 "exit code of platform add multica"
  [ "$code" = 0 ] || cat "$tmp/err"
  echo a1 > "$FAKE_DOCKER/agent_container"
  echo h-agent > "$FAKE_DOCKER/agent_container_hash"
  cp "$FAKE_DOCKER/image_groundcrew-multica-agent_dev" "$FAKE_DOCKER/agent_container_image"
}

new_case "platform add multica: the daemon has the sandbox image of this computer, with the files of the adapter"
installed
with_multica
eq "$(grep '^get ' "$FAKE_DOCKER/log")" "get $r/groundcrew-multica@$(digest 3c1)" "the downloads"
not_called "^(build|compose build|programs)"
eq "$(cat "$FAKE_DOCKER/agent_files")" "tar of /opt/agent/. to /" "the files"
eq "$(sed -n 's/^commit \(.*\)groundcrew.agent-inputs=[0-9a-f]\{12\} \(.*\)/\1\2/p' "$FAKE_DOCKER/log")" \
  '-c USER 1000:1000 -c WORKDIR /home/node -c ENV HOME=/home/node -c CMD ["/usr/bin/tini", "--", "/usr/local/bin/multica-supervisor"] -c LABEL old1 groundcrew-multica-agent:dev' "the image"
called "^compose up -d --no-deps multica-adapter multica-relay multica-agent broker$"
eq "$(setting GC_MULTICA_RELAY_PORT)" 18080 "the port of the relay of Multica"
[ -e "$folder/secrets/bot_multica_pat" ] || [ "$FAKE_SETUP" = release ] || fail "no file for the token"
: > "$FAKE_DOCKER/log"
onboard platform add multica
eq "$code" 0 "exit code of the second time"
not_called "^(get|create|commit|cp) "

new_case "platform add multica: the port of the relay is in use"
echo 18080 > "$FAKE_DOCKER/ports_used"
installed
with_multica
eq "$(setting GC_MULTICA_RELAY_PORT)" 18081 "the port of the relay of Multica"

new_case "platform add multica: the sandbox did not come before"
echo 99 > "$FAKE_DOCKER/get_fails_groundcrew-sandbox"
onboard install
eq "$code" 1 "exit code of the install"
rm "$FAKE_DOCKER/get_fails_groundcrew-sandbox"
with_multica
[ -f "$FAKE_DOCKER/image_groundcrew-sandbox_dev" ] || fail "no sandbox image"
[ -f "$FAKE_DOCKER/image_groundcrew-multica-agent_dev" ] || fail "no image of the daemon"

new_case "platform add multica: the image cannot be made, and nothing is changed"
installed
before="$(cat "$folder/.env")"
touch "$FAKE_DOCKER/agent_commit_fails"
onboard platform add multica
eq "$code" 1 "exit code"
has "The image groundcrew-multica-agent:dev was not made. The lines above tell the cause."
has "no space left on device"
eq "$(cat "$folder/.env")" "$before" ".env"
called "^rm -f ad1 old1$"
not_called "^compose up"

new_case "update with Multica: the daemon gets the new sandbox image when no task is active"
echo "$r/groundcrew@$(digest 5e)" > "$FAKE_DOCKER/setup_image"
installed
with_multica
old="$(cat "$FAKE_DOCKER/image_groundcrew-multica-agent_dev")"
: > "$FAKE_DOCKER/log"
release 0.2.0 2
onboard update
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
[ "$(cat "$FAKE_DOCKER/image_groundcrew-multica-agent_dev")" != "$old" ] || fail "the image of the daemon is the same"
eq "$(cat "$FAKE_DOCKER/image_groundcrew-multica-agent_previous")" "$old" "the image before"
called "^run -d --name groundcrew-agent-update .* --entrypoint sh $r/groundcrew@$(digest 5e) .groundcrew/running/agent-update.sh h-agent$"
has "The service multica-agent has a new version too."
# In one container, the inner engine does not have the setup image.
: > "$folder/.groundcrew/one"
: > "$FAKE_DOCKER/log"
release 0.3.0 3
onboard update
eq "$code" 0 "exit code in one container"
called "^run -d --name groundcrew-agent-update .* --entrypoint sh docker@sha256:[0-9a-f]* .groundcrew/running/agent-update.sh h-agent$"

new_case "install with Multica in the settings: the sandbox comes before the services"
installed
with_multica
onboard uninstall
eq "$code" 0 "exit code of uninstall"
called "^rmi groundcrew-multica-agent:dev$"
called "^rmi $r/groundcrew-multica@"
rm -f "$FAKE_DOCKER"/image_* "$FAKE_DOCKER/container" "$FAKE_DOCKER/agent_container" "$FAKE_DOCKER/config_files"
release 0.1.0 1
: > "$FAKE_DOCKER/log"
onboard install
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
[ "$(grep -n '^commit .*groundcrew-multica-agent:dev' "$FAKE_DOCKER/log" | cut -d : -f 1)" -lt "$(grep -n '^compose up -d' "$FAKE_DOCKER/log" | head -n 1 | cut -d : -f 1)" ] || fail "the services started before the image was there"

new_case "programs: keep a failed program, return one and skip that version until retry"
installed
export GC_PORTAL=1
printf 'claude 2.0 100 aaa2\nagy 2.0 100 bbb2\n' > "$FAKE_DOCKER/list"
onboard change-programs programs ""
eq "$code" 0 "programs"
[ "$code" = 0 ] || cat "$tmp/err"
eq "$(cat "$FAKE_DOCKER/programs/claude")" "claude 1" "the accepted program"
eq "$(cat "$FAKE_DOCKER/programs/agy")" "agy new" "the failed program"
eq "$(cat "$folder/.groundcrew/program-report")" "claude local
agy failed" "the program checks"
onboard change-programs return claude
eq "$code" 0 "return"
eq "$(cat "$FAKE_DOCKER/programs/claude")" "claude new" "the old files"
eq "$(cat "$folder/.groundcrew/programs-skip")" "claude 2.0" "the skip list"
onboard change-programs return claude
[ "$code" != 0 ] || fail "a second return was allowed"
echo 'claude 2.0 100 aaa2' > "$FAKE_DOCKER/list"
onboard change-programs programs ""
[ "$code" != 0 ] || fail "the returned version came back"
onboard change-programs retry claude
eq "$code" 0 "retry"
onboard change-programs works claude
eq "$code" 0 "works"
[ ! -d "$folder/.groundcrew/programs-prev/claude" ] || fail "the old copy is still there"
unset GC_PORTAL

in_sandbox() { ls "$FAKE_DOCKER/programs" | tr '\n' ' '; }
missing_now() { tail -n 1 "$FAKE_DOCKER/hosts" | sed -n 's/.*"missing":\[\([^]]*\)\].*/\1/p'; }

new_case "programs: one download fails, and the other programs change"
installed
export GC_PORTAL=1
touch "$FAKE_DOCKER/no_grok"
printf 'grok 2.0 100 ccc2\nclaude 2.0 100 aaa2\n' > "$FAKE_DOCKER/list"
onboard change-programs programs ""
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
eq "$(cat "$FAKE_DOCKER/programs/claude")" "claude 1" "the program that came"
eq "$(cat "$FAKE_DOCKER/programs/grok")" "grok new" "the program that did not come"
eq "$(cat "$folder/.groundcrew/program-report")" "grok download-failed the server gave the error 404
claude local" "the report"
eq "$(cut -d ' ' -f 1,2 "$folder/.groundcrew/current" | sort | tr '\n' ' ')" "agy 1.0 claude 2.0 grok 1.0 " "the versions"
rm "$FAKE_DOCKER/no_grok" "$folder/.groundcrew/program-report"
echo 'grok 2.0 100 ccc2' > "$FAKE_DOCKER/list"
onboard change-programs programs ""
eq "$code" 0 "exit code of the next try"
eq "$(cat "$FAKE_DOCKER/programs/grok")" "grok 1" "the program after the next try"
unset GC_PORTAL

new_case "programs: no download comes: nothing changes, and the text has the cause"
installed
export GC_PORTAL=1
touch "$FAKE_DOCKER/no_grok"
echo 'grok 2.0 100 ccc2' > "$FAKE_DOCKER/list"
onboard change-programs programs ""
eq "$code" 1 "exit code"
tail -n 1 "$tmp/err" | grep -qF "Grok: the server gave the error 404." || fail "the last line: $(tail -n 1 "$tmp/err")"
not_called "^(commit|compose up) "
unset GC_PORTAL

new_case "programs: a program that is not in the sandbox does not stop the others"
touch "$FAKE_DOCKER/no_grok"
installed
export GC_PORTAL=1
echo 'claude 2.0 100 aaa2' > "$FAKE_DOCKER/list"
onboard change-programs programs ""
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
eq "$(cat "$FAKE_DOCKER/programs/claude")" "claude 1" "the new program"
eq "$(in_sandbox)" "agy claude " "the programs in the image"
eq "$(missing_now)" '"grok"' "the missing programs"
unset GC_PORTAL
# The sandbox image says that it does not have the program, so the next update gets it.
rm "$FAKE_DOCKER/no_grok"
: > "$FAKE_DOCKER/log"
onboard update
eq "$code" 0 "exit code of the update"
called "^programs grok$"
eq "$(in_sandbox)" "agy claude grok " "the programs after the update"
eq "$(cat "$FAKE_DOCKER/programs/claude")" "claude 1" "the new program after the update"
eq "$(missing_now)" "" "the missing programs after the update"

new_case "programs: a newer version brings the program that was missing"
touch "$FAKE_DOCKER/no_grok" "$FAKE_DOCKER/no_agy"
installed
rm "$FAKE_DOCKER/no_grok" "$FAKE_DOCKER/no_agy"
export GC_PORTAL=1
# In this test, agy does not pass the check in the sandbox.
printf 'grok 2.0 100 ccc2\nagy 2.0 100 bbb2\n' > "$FAKE_DOCKER/list"
onboard change-programs programs ""
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
eq "$(in_sandbox)" "claude grok " "the programs in the image"
eq "$(missing_now)" '"agy"' "the missing programs"
onboard change-programs return grok
eq "$code" 1 "exit code of a return with no old version"
has "There is no previous version of Grok."
unset GC_PORTAL

new_case "update: the old version has no Grok, and the new one gets it"
touch "$FAKE_DOCKER/no_grok"
installed
eq "$(in_sandbox)" "agy claude " "the programs before"
rm "$FAKE_DOCKER/no_grok"
release 0.2.0 2
GC_PORTAL=1 onboard update
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
called "^programs grok$"
eq "$(in_sandbox)" "agy claude grok " "the programs after"
eq "$(missing_now)" "" "the missing programs"

new_case "update: a program that is missing still does not stop the new version"
touch "$FAKE_DOCKER/no_grok"
installed
release 0.2.0 2
GC_PORTAL=1 onboard update
eq "$code" 0 "exit code"
[ "$code" = 0 ] || cat "$tmp/err"
has "The new version (0.2.0) runs."
eq "$(missing_now)" '"grok"' "the missing programs"

[ -z "${KEEP-}" ] || cp -R "$tmp" "$KEEP"
echo "$cases cases, $fails failures"
[ "$fails" = 0 ]
