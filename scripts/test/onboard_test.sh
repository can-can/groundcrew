#!/bin/sh
#
# onboard_test.sh: tests scripts/onboard.sh with a fake docker. It starts no
# container. Run it in a container, from the repository root:
#
#   docker run --rm --network bridge -v "$PWD":/gc:ro alpine:3 sh /gc/scripts/test/onboard_test.sh
#
# Run it also with bash 3.2, which is /bin/sh of macOS:
#
#   docker run --rm --network bridge -v "$PWD":/gc:ro bash:3.2 bash -c 'apk add -q git jq; ln -sf /usr/local/bin/bash /bin/sh; sh /gc/scripts/test/onboard_test.sh'
#
# The other tests: groundcrew_test.sh (the command groundcrew) and
# setup_test.sh (the owners that scripts/setup.sh gives). The first lines of
# each file have its command.
#
# onboard_case.sh copies the files that it needs to a temporary folder.
set -u

. "$(dirname "$0")/onboard_case.sh"

new_case "status: Docker does not answer"
touch "$FAKE_DOCKER/no_engine"
onboard status
eq "$code" 0 "exit code"
json .next engine
json '.steps[0].state' failed
json '.steps[0].do' "sh scripts/onboard.sh install"
json '.steps[0].detail' "Docker does not answer: Cannot connect to the Docker daemon"
json '[.steps[].id] | join(",")' "engine,settings,images,services"

new_case "status: Docker Compose does not answer"
touch "$FAKE_DOCKER/no_compose"
onboard status
eq "$code" 0 "exit code"
printf '%s' "$out" | jq -e . >/dev/null 2>&1 || fail "the status is not valid JSON"
json .next engine
json '.steps[0].state' failed
json '.steps[0].detail' "Docker Compose does not answer: docker: 'compose' is not a docker command"

new_case "status: no .env"
onboard status
eq "$code" 0 "exit code"
json .next settings
json .version ""
json 'keys | join(",")' "engine,next,steps,version"
json '.engine.name' "Alpine Linux v3.25 (containerized) 29.1.0"
json '[.steps[].state] | join(",")' "done,todo,todo,todo"
json '[.steps[].part] | unique | join(",")' core
json '[.steps[].who] | unique | join(",")' terminal
json '.steps[0] | has("do")' false
json '.steps[1].do' "sh scripts/onboard.sh install"

new_case "status: a key file is empty"
with_settings
: > "$repo/secrets/broker_token"
onboard status
json .next settings

new_case "status: settings, no images"
with_settings
onboard status
json .next images

new_case "status: the sandbox image is not the one in .env"
with_settings
with_images
echo "sha256:ffffffffffffffff" > "$FAKE_DOCKER/image_groundcrew-sandbox_dev"
onboard status
json .next images

new_case "status: files and images, no broker container"
with_settings
with_images
onboard status
json .next services
json '.steps[3].state' todo

new_case "status: the broker starts and does not answer"
with_settings
with_images
with_broker
echo starting > "$FAKE_DOCKER/health"
onboard status
json '.steps[3].state' running
json .next services

no_answer="The broker runs, but it does not give the status."

new_case "status: all done, the broker does not answer"
with_settings
with_images
with_broker
onboard status
eq "$code" 0 "exit code"
json .next services
json '[.steps[].state] | join(",")' "done,done,done,failed"
json '.steps[3].detail' "$no_answer"
json '.steps[3].say | contains("docker compose logs broker")' true

new_case "status: the broker does not answer, its images are older"
with_git abc1234
with_settings
with_images
with_broker
echo 999ffff > "$FAKE_DOCKER/broker_version"
onboard status
eq "$code" 0 "exit code"
json .next images
json '[.steps[].state] | join(",")' "done,done,old,done"
json '.steps[2].detail' "The images are from the commit 999ffff. The repository folder is at the commit abc1234."
json '.steps[2].do' "sh scripts/onboard.sh install"
# One commit can be the short form of the other. "dev" is not older.
for version in abc1234def abc12 dev ""; do
  echo "$version" > "$FAKE_DOCKER/broker_version"
  onboard status
  json .next services
done
rm "$tmp/bin/git"

new_case "wait: the broker does not give the status"
with_settings
with_images
with_broker
onboard wait
eq "$code" 0 "exit code"
json .next services
has "$no_answer Look at its log: docker compose logs broker"
not_called "sleep"

new_case "wait: the broker does not answer, its images are older"
with_git abc1234
with_settings
with_images
with_broker
echo 999ffff > "$FAKE_DOCKER/broker_version"
onboard wait
eq "$code" 0 "exit code"
json .next images
has "$no_answer"
not_called "sleep"
rm "$tmp/bin/git"

new_case "wait: the broker stops to give the status"
cat > "$FAKE_DOCKER/on_sleep" <<END
rm -f "$FAKE_DOCKER/answer"
END
with_settings
with_images
with_broker
echo '{"next":"sign_in","steps":[{"state":"todo"}]}' > "$FAKE_DOCKER/answer"
onboard wait
eq "$code" 0 "exit code"
json .next services
has "$no_answer"
eq "$(grep -c '^sleep 5$' "$FAKE_DOCKER/log")" 1 "the number of waits"

new_case "status: a healthy broker answers"
with_settings
with_images
with_broker
answer='{"version":"abc1234","next":"sign_in",  "steps":[],"note":"a\\b"}'
printf '%s\n' "$answer" > "$FAKE_DOCKER/answer"
onboard status
eq "$code" 0 "exit code"
eq "$out" "$answer" "the answer of the broker"
called "compose exec -T broker /usr/local/bin/sandbox-broker onboarding --host-json -"
out="$(cat "$FAKE_DOCKER/host.json")"
json '[.steps[].id] | join(",")' "engine,settings,images,services"
json '[.steps[].state] | unique | join(",")' "done"
json 'keys | join(",")' "addresses,engine,repo,steps"
json .repo ""

# fake_network makes this computer the system $1 with the output of its network
# programs in the files ip, ip_route, ifconfig and route.
fake_network() {
  printf '#!/bin/sh\necho %s\n' "$1" > "$tmp/bin/uname"
  cat > "$tmp/bin/ip" <<'END'
#!/bin/sh
case "$*" in *route*) cat "$FAKE_DOCKER/ip_route" ;; *) cat "$FAKE_DOCKER/ip" ;; esac
END
  for f in ifconfig route; do
    printf "#!/bin/sh\ncat \"\$FAKE_DOCKER/%s\"\n" "$f" > "$tmp/bin/$f"
  done
  chmod +x "$tmp/bin/uname" "$tmp/bin/ip" "$tmp/bin/ifconfig" "$tmp/bin/route"
}
no_fake_network() { rm "$tmp/bin/uname" "$tmp/bin/ip" "$tmp/bin/ifconfig" "$tmp/bin/route"; }

new_case "status: the addresses of a Linux computer"
with_settings
with_images
with_broker
echo '{}' > "$FAKE_DOCKER/answer"
fake_network Linux
cat > "$FAKE_DOCKER/ip" <<'END'
1: lo    inet 127.0.0.1/8 scope host lo\       valid_lft forever preferred_lft forever
2: eth0    inet 192.0.2.20/24 brd 192.0.2.255 scope global eth0\       valid_lft forever
3: wlan0    inet 198.51.100.7/24 brd 198.51.100.255 scope global wlan0\       valid_lft forever
4: docker0    inet 172.17.0.1/16 brd 172.17.255.255 scope global docker0\       valid_lft forever
5: br-0123456789ab    inet 172.18.0.1/16 scope global br-0123456789ab\       valid_lft forever
6: tailscale0    inet 100.64.0.1/32 scope global tailscale0\       valid_lft forever
END
echo "default via 198.51.100.1 dev wlan0 proto dhcp metric 600" > "$FAKE_DOCKER/ip_route"
onboard status
out="$(cat "$FAKE_DOCKER/host.json")"
json '.addresses | join(" ")' "198.51.100.7 192.0.2.20"
: > "$FAKE_DOCKER/ip_route"
onboard status
out="$(cat "$FAKE_DOCKER/host.json")"
json '.addresses | join(" ")' "192.0.2.20 198.51.100.7"
: > "$FAKE_DOCKER/ip"
onboard status
out="$(cat "$FAKE_DOCKER/host.json")"
json '.addresses | length' 0

new_case "status: the addresses of a Mac"
with_settings
with_images
with_broker
echo '{}' > "$FAKE_DOCKER/answer"
fake_network Darwin
cat > "$FAKE_DOCKER/ifconfig" <<'END'
lo0: flags=8049<UP,LOOPBACK,RUNNING,MULTICAST> mtu 16384
	inet 127.0.0.1 netmask 0xff000000
	inet6 ::1 prefixlen 128
en0: flags=8863<UP,BROADCAST,SMART,RUNNING,SIMPLEX,MULTICAST> mtu 1500
	inet6 fe80::1%en0 prefixlen 64 secured scopeid 0xe
	inet 192.0.2.20 netmask 0xffffff00 broadcast 192.0.2.255
en7: flags=8863<UP,BROADCAST,SMART,RUNNING,SIMPLEX,MULTICAST> mtu 1500
	inet 198.51.100.7 netmask 0xffffff00 broadcast 198.51.100.255
	inet 169.254.10.1 netmask 0xffff0000 broadcast 169.254.255.255
bridge100: flags=8a63<UP,BROADCAST,SMART,RUNNING,ALLMULTI,SIMPLEX,MULTICAST> mtu 1500
	inet 192.168.64.1 netmask 0xffffff00 broadcast 192.168.64.255
utun4: flags=8051<UP,POINTOPOINT,RUNNING,MULTICAST> mtu 1280
	inet 100.64.0.1 --> 100.64.0.1 netmask 0xffffffff
END
printf '   route to: default\ndestination: default\n    gateway: 198.51.100.1\n  interface: en7\n' > "$FAKE_DOCKER/route"
onboard status
eq "$code" 0 "exit code"
out="$(cat "$FAKE_DOCKER/host.json")"
json '.addresses | join(" ")' "198.51.100.7 192.0.2.20"
no_fake_network

new_case "status: the engine is tested or not, and JSON escapes"
onboard status
json .engine.tested true
printf 'A "B" \\ C\tD\001 1.0\n' > "$FAKE_DOCKER/engine_name"
onboard status
json .engine.tested false
json .engine.name "$(printf 'A "B" \\ C\tD\001 1.0')"

new_case "status: the commit of the repository"
printf '#!/bin/sh\necho abc1234\n' > "$tmp/bin/git"
chmod +x "$tmp/bin/git"
with_settings
with_images
with_broker
echo '{}' > "$FAKE_DOCKER/answer"
onboard status
out="$(cat "$FAKE_DOCKER/host.json")"
json .repo abc1234
rm "$tmp/bin/git"

new_case "install: Docker does not answer"
touch "$FAKE_DOCKER/no_engine"
onboard install
eq "$code" 1 "exit code"
has "Docker does not answer"
not_called "run "

new_case "install: a new installation"
with_settings
echo "Other OS 1.0" > "$FAKE_DOCKER/engine_name"
echo "sha256:0123456789abcdef" > "$FAKE_DOCKER/image_groundcrew-sandbox_dev"
echo "sha256:bbbb000000000000" > "$FAKE_DOCKER/image_groundcrew-broker_dev"
echo "http://localhost:3200/#link=abc" > "$FAKE_DOCKER/link"
onboard install
eq "$code" 0 "exit code"
called "--label groundcrew.execd-inputs=$(inputs_sum execd)"
called "build -q -t groundcrew-relay:dev --label groundcrew.relay-inputs=$(inputs_sum relay) -f relay.Dockerfile ."
called "build -q -t groundcrew-artifacts:dev --label groundcrew.artifacts-inputs=$(inputs_sum artifacts) -f artifacts.Dockerfile ."
not_called "groundcrew-multica-agent"
called "run --rm --network bridge -v $repo:/gc -w /gc alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f sh scripts/setup.sh"
called "build -q -t opensandbox-execd:stdin-close"
called "compose --profile build build sandbox-image"
called "BROKER_VERSION=dev BUILDX_NO_DEFAULT_ATTESTATIONS=1"
called "COMPOSE_FILE=unset for: compose build"
called "compose up -d"
not_called "count-runs"
has "Groundcrew runs. Open this link in a browser on this computer (one time, 30 minutes):"
has "http://localhost:3200/#link=abc"
! printf '%s\n' "$out" | grep -q "ssh -N" || fail "an ssh line with no SSH_CONNECTION"
eq "$(printf '%s\n' "$out" | grep '^== ')" "== 1/4 Settings ==
== 2/4 Images (the first build takes some minutes) ==
== 3/4 Services ==
== 4/4 Portal link ==" "the headings"
has "groundcrew-sandbox:dev is 0123456789ab."
! printf '%s\n' "$out" | grep -q "docker compose up" || fail "the hint of build-sandbox.sh"

new_case "install: the build gets the commit of the git clone"
with_settings
echo "sha256:0123456789abcdef" > "$FAKE_DOCKER/image_groundcrew-sandbox_dev"
echo "http://localhost:3200/#link=abc" > "$FAKE_DOCKER/link"
cat > "$tmp/bin/git" <<'END'
#!/bin/sh
[ "$*" != "rev-parse --short HEAD" ] || { echo 0123456; exit 0; }
exit 1
END
chmod +x "$tmp/bin/git"
onboard install
eq "$code" 0 "exit code"
called "BROKER_VERSION=0123456 "
rm "$tmp/bin/git"

new_case "build-sandbox.sh alone: the hint"
echo "sha256:0123456789abcdef" > "$FAKE_DOCKER/image_groundcrew-sandbox_dev"
out="$(cd "$repo" && sh scripts/build-sandbox.sh 2>"$tmp/err")"
eq "$out" "groundcrew-sandbox:dev is 0123456789ab. Run: docker compose up -d" "the output"
echo "sha256:eeee000000000000" > "$FAKE_DOCKER/image_opensandbox-execd_stdin-close"
out="$(cd "$repo" && sh scripts/build-sandbox.sh 2>"$tmp/err")"
eq "$out" "groundcrew-sandbox:dev is 0123456789ab-eeee00000000. Run: docker compose up -d" "the output with execd"

new_case "install: the same image ID, from SSH, with a different page port"
with_settings
with_images
with_broker
echo "GC_PAGE_PORT=3999" >> "$repo/.env"
SSH_CONNECTION="10.1.1.1 50000 10.2.2.2 22" USER=someone
export SSH_CONNECTION USER
onboard install
eq "$code" 0 "exit code"
not_called "count-runs"
not_called "build -q -t "
called "compose config --hash broker"
called "compose up -d"
has "From another computer, first run: ssh -N -L 3999:127.0.0.1:3999 someone@10.2.2.2"

# The fake runs the real setup.sh on the copy of the repository.
new_case "install: the setup step keeps the key files"
with_settings
with_images
with_broker
cp "$src/scripts/setup.sh" "$repo/scripts/"
cp "$src/opensandbox/sandbox.toml" "$repo/opensandbox/"
# The checks compare sums, so that a failure prints no key.
keys_sum() { (cd "$repo/secrets" && cat broker_token opensandbox.env) | sha256sum; }
all_sum() { cat "$repo/secrets/"* "$repo/.env" | sha256sum; }
before="$(keys_sum)"
FAKE_SETUP=real
export FAKE_SETUP
onboard install
eq "$code" 0 "exit code"
eq "$(keys_sum)" "$before" "the key files after install"
[ -s "$repo/secrets/connector.env" ] || fail "setup.sh did not run"
before="$(all_sum)"
onboard install
eq "$code" 0 "exit code of the second install"
eq "$(all_sum)" "$before" "secrets/ and .env after a second install"
unset FAKE_SETUP

# "up" stops the old broker before the new one gets its ports.
new_case "install: an update, and a different program has the port for the Macs"
with_settings
with_images
with_broker
echo "sha256:aaaa000000000000" > "$FAKE_DOCKER/container_image"
echo 0 > "$FAKE_DOCKER/runs"
touch "$FAKE_DOCKER/port_used"
onboard install
eq "$code" 1 "exit code"
has "0.0.0.0:8093"
has "GC_MACOS_PORT"
has "port is already allocated"
called "run --rm -p 0.0.0.0:8093:8093 alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f true"
not_called "compose up"
# The person selects a different port.
rm "$FAKE_DOCKER/port_used"
echo 8193 > "$FAKE_DOCKER/macs_port"
echo ::1 > "$FAKE_DOCKER/macs_bind"
onboard install
eq "$code" 0 "exit code with a different port"
called "run --rm -p [::1]:8193:8093 alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f true"
called "compose up -d"

new_case "install: the running broker has the port for the Macs"
with_settings
with_images
with_broker
printf '127.0.0.1:8093\n[::1]:8093\n' > "$FAKE_DOCKER/broker_port"
touch "$FAKE_DOCKER/port_used"
onboard install
eq "$code" 0 "exit code"
not_called "alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f true"
# A changed GC_MACOS_PORT.
echo 809 > "$FAKE_DOCKER/macs_port"
onboard install
eq "$code" 1 "exit code with a new port"
called "run --rm -p 0.0.0.0:809:8093 alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f true"

new_case "install: a new installation, and a different program has the port for the Macs"
with_settings
echo "sha256:0123456789abcdef" > "$FAKE_DOCKER/image_groundcrew-sandbox_dev"
touch "$FAKE_DOCKER/port_used"
onboard install
eq "$code" 1 "exit code"
has "GC_MACOS_PORT"
not_called "compose up"

new_case "install: a changed image ID and 2 active runs"
with_settings
with_images
with_broker
echo "sha256:aaaa000000000000" > "$FAKE_DOCKER/container_image"
echo 2 > "$FAKE_DOCKER/runs"
onboard install
eq "$code" 3 "exit code"
has "2 run(s) are active. A new start of the broker ends them. Run the command again when they are done, or with --restart-now."
called "count-runs"
not_called "compose up"
eq "$(cat "$FAKE_DOCKER/count.stdin")" '{"sandboxes":[]}' "the input of count-runs"

new_case "install --restart-now: a changed image ID and 2 active runs"
with_settings
with_images
with_broker
echo "sha256:aaaa000000000000" > "$FAKE_DOCKER/container_image"
echo 2 > "$FAKE_DOCKER/runs"
onboard install --restart-now
eq "$code" 0 "exit code"
called "compose up -d"

new_case "install: a changed image ID and no active run"
with_settings
with_images
with_broker
echo "sha256:aaaa000000000000" > "$FAKE_DOCKER/container_image"
echo 0 > "$FAKE_DOCKER/runs"
onboard install
eq "$code" 0 "exit code"
called "compose up -d"

new_case "install: the sandbox image changed in this run"
with_settings
with_images
with_broker
echo "sha256:cccccccccccccccc" > "$FAKE_DOCKER/image_groundcrew-sandbox_dev"
echo 1 > "$FAKE_DOCKER/runs"
onboard install
eq "$code" 3 "exit code"
not_called "compose up"
# The second try: .env has the new ID already, the broker has the old one.
onboard install
eq "$code" 3 "exit code of the second try"
not_called "compose up"

new_case "install: the number of runs is not known"
with_settings
with_images
with_broker
echo "sha256:aaaa000000000000" > "$FAKE_DOCKER/container_image"
rm "$FAKE_DOCKER/state"
onboard install
eq "$code" 3 "exit code"
has "--restart-now"
not_called "compose up"

new_case "install: the number of runs is not a number"
with_settings
with_images
with_broker
echo "sha256:aaaa000000000000" > "$FAKE_DOCKER/container_image"
for answer in "two runs" ""; do
  echo "$answer" > "$FAKE_DOCKER/runs"
  onboard install
  eq "$code" 3 "exit code with the answer \"$answer\""
  has "The number of active runs is not known."
done
not_called "compose up"

# A change in .env, a new gateway or a changed compose file: "up" makes the
# broker again, with the same image and the same sandbox image ID.
new_case "install: a changed compose configuration and 2 active runs"
with_settings
with_images
with_broker
echo h-new > "$FAKE_DOCKER/hash_broker"
echo 2 > "$FAKE_DOCKER/runs"
onboard install
eq "$code" 3 "exit code"
has "2 run(s) are active."
not_called "compose up"
onboard install --restart-now
eq "$code" 0 "exit code with --restart-now"
called "compose up -d"

# Each of these files is one side of the comparison.
for missing in hash_broker container_hash; do
  new_case "install: no value for the comparison ($missing) and 1 active run"
  with_settings
  with_images
  with_broker
  rm "$FAKE_DOCKER/$missing"
  echo 1 > "$FAKE_DOCKER/runs"
  onboard install
  eq "$code" 3 "exit code"
  not_called "compose up"
done

new_case "install: multica-agent with no change"
with_settings
with_images
with_broker
with_agent
echo 1 > "$FAKE_DOCKER/runs"
onboard install
eq "$code" 0 "exit code"
called "compose config --hash multica-agent"
not_called "count-runs"

for changed in agent_container_hash agent_container_image; do
  new_case "install: a new start of multica-agent ($changed) and 1 active run"
  with_settings
  with_images
  with_broker
  with_agent
  echo other > "$FAKE_DOCKER/$changed"
  echo 1 > "$FAKE_DOCKER/runs"
  onboard install
  eq "$code" 3 "exit code"
  has "1 run(s) are active."
  not_called "compose up"
done

# The first install after an update that brings the service: it has no
# container yet, so a new one ends no run.
new_case "install: multica-agent has no container yet and 1 active run"
with_settings
with_images
with_broker
with_agent
rm "$FAKE_DOCKER/agent_container"
echo 1 > "$FAKE_DOCKER/runs"
onboard install
eq "$code" 0 "exit code"
called "compose ps -q multica-agent"
not_called "count-runs"
called "compose up -d"

new_case "install: a new image for multica-agent"
with_settings
with_images
with_broker
with_agent
: > "$FAKE_DOCKER/agent_label"
onboard install
eq "$code" 0 "exit code"
called "build -q -t groundcrew-multica-agent:dev --label groundcrew.agent-inputs=$(inputs_sum agent) -f adapters/multica/agent.Dockerfile ."

new_case "install: the adapter for Multica is not in the installation"
with_settings
with_images
with_broker
with_agent
grep -v '^COMPOSE_FILE=' "$repo/.env" > "$tmp/env"
cat "$tmp/env" > "$repo/.env"
echo other > "$FAKE_DOCKER/agent_container_hash"
echo 1 > "$FAKE_DOCKER/runs"
onboard install
eq "$code" 0 "exit code"
not_called "count-runs"

new_case "install: an execd image with no label"
with_settings
with_images
with_broker
: > "$FAKE_DOCKER/execd_label"
onboard install
eq "$code" 0 "exit code"
called "build -q -t opensandbox-execd:stdin-close"

for input in opensandbox/UPSTREAM opensandbox/patches/new.patch scripts/build-execd.sh; do
  new_case "install: a changed input of the execd image ($input)"
  with_settings
  with_images
  with_broker
  echo "# changed" >> "$repo/$input"
  onboard install
  eq "$code" 0 "exit code"
  called "build -q -t opensandbox-execd:stdin-close"
  not_called "build -q -t groundcrew-relay:dev"
done

for input in relay.Dockerfile sandbox/cmd/gc-relay/main.go sandbox/internal/relay/new.go scripts/build-relay.sh; do
  new_case "install: a changed input of the relay image ($input)"
  with_settings
  with_images
  with_broker
  echo "# changed" >> "$repo/$input"
  onboard install
  eq "$code" 0 "exit code"
  called "build -q -t groundcrew-relay:dev"
  not_called "build -q -t opensandbox-execd:stdin-close"
done

new_case "install: the installation has a module"
with_settings
with_images
with_broker
: > "$repo/compose.yml"
: > "$repo/compose.macos.yml"
echo "$repo/compose.yml,$repo/compose.macos.yml" > "$FAKE_DOCKER/config_files"
onboard install
eq "$code" 0 "exit code"
called "label=com.docker.compose.project.working_dir=$repo"
called "COMPOSE_FILE=$repo/compose.yml:$repo/compose.macos.yml for: compose build"
called "COMPOSE_FILE=$repo/compose.yml:$repo/compose.macos.yml for: compose up -d"
called "COMPOSE_FILE=$repo/compose.yml:$repo/compose.macos.yml for: compose config --hash broker"
has "This installation uses these compose files: compose.yml compose.macos.yml"
onboard status
called "COMPOSE_FILE=$repo/compose.yml:$repo/compose.macos.yml for: compose ps -q broker"

new_case "install: the broker container with a module is stopped"
with_settings
with_images
: > "$repo/compose.yml"
: > "$repo/compose.macos.yml"
echo "$repo/compose.yml,$repo/compose.macos.yml" > "$FAKE_DOCKER/config_files"
echo "http://localhost:3200/#link=abc" > "$FAKE_DOCKER/link"
onboard install
eq "$code" 0 "exit code"
called "COMPOSE_FILE=$repo/compose.yml:$repo/compose.macos.yml for: compose up -d"

new_case "install: the broker has only the default compose file"
with_settings
with_images
with_broker
echo "$repo/compose.yml" > "$FAKE_DOCKER/config_files"
onboard install
eq "$code" 0 "exit code"
called "COMPOSE_FILE=unset for: compose up -d"

new_case "install: a compose file of the broker is not there"
with_settings
with_images
with_broker
: > "$repo/compose.yml"
echo "$repo/compose.yml,$repo/compose.gone.yml" > "$FAKE_DOCKER/config_files"
onboard install
eq "$code" 1 "exit code"
has "The broker was started with a compose file that is not there now: $repo/compose.gone.yml. Set COMPOSE_FILE and run the command again."
not_called "compose up"
not_called "setup.sh"

new_case "install: the caller sets COMPOSE_FILE"
with_settings
with_images
with_broker
echo "$repo/compose.gone.yml" > "$FAKE_DOCKER/config_files"
COMPOSE_FILE=mine.yml
export COMPOSE_FILE
onboard install
unset COMPOSE_FILE
eq "$code" 0 "exit code"
not_called "label=com.docker.compose.service=broker"
called "COMPOSE_FILE=mine.yml for: compose up -d"

new_case "install: .env sets COMPOSE_FILE"
with_settings
with_images
with_broker
echo "COMPOSE_FILE=compose.yml" >> "$repo/.env"
echo "$repo/compose.gone.yml" > "$FAKE_DOCKER/config_files"
onboard install
eq "$code" 0 "exit code"
not_called "label=com.docker.compose.service=broker"
called "COMPOSE_FILE=unset for: compose up -d"

# with_update makes an installation that runs, with a copy of its files from the
# install, and then a new version of the broker. The case tells the numbers of
# the runs: "active ending restored back lost".
with_update() {
  with_settings
  with_images
  with_broker
  with_agent
  : > "$repo/compose.yml"
  echo "$repo/compose.yml,$repo/adapters/multica/compose.yml" > "$FAKE_DOCKER/config_files"
  mkdir -p "$repo/.groundcrew/running"
  echo "old compose file" > "$repo/.groundcrew/running/1.yml"
  printf '%s\n' "$repo/compose.yml" "$repo/adapters/multica/compose.yml" > "$repo/.groundcrew/running/files"
  cp "$repo/opensandbox/sandbox.toml.local" "$repo/.groundcrew/running/sandbox.toml"
  cp "$repo/adapters/multica/update.sh" "$repo/.groundcrew/running/agent-update.sh"
  echo "sha256:aaaa000000000000" > "$FAKE_DOCKER/container_image"
  echo "$1" > "$FAKE_DOCKER/numbers"
  echo "$2" > "$FAKE_DOCKER/new_numbers"
  echo c2 > "$FAKE_DOCKER/new_container"
  echo c3 > "$FAKE_DOCKER/old_container"
}
note() { eq "$(cat "$FAKE_DOCKER/note" 2>/dev/null)" "$1" "the note for the page"; }
retag="tag groundcrew-broker:previous groundcrew-broker:dev"

new_case "update: all runs continue"
with_git 123abc0
with_update "3 0 0 0 0" "3 0 3 3 0"
echo "new" > "$repo/compose.yml"
onboard update
rm "$tmp/bin/git"
eq "$code" 0 "exit code"
eq "$(printf '%s\n' "$out" | grep '^== ')" "== 1/4 New version (the services continue) ==
== 2/4 Checks ==
== 3/4 Start (do not stop this command) ==
== 4/4 Result ==" "the headings"
has "3 run(s) are active."
has "The new version (123abc0) runs. 3 run(s) continued."
called "tag sha256:aaaa000000000000 groundcrew-broker:previous"
called "tag 0123456789ab groundcrew-sandbox:previous"
called "tag groundcrew-relay:dev groundcrew-relay:previous"
called "compose run --rm --no-deps -T broker check-state"
grep -qx "compose up -d broker" "$FAKE_DOCKER/log" || fail "multica-agent did not stay"
not_called "$retag"
not_called "run -d --name groundcrew-agent-update"
note '{"result":"done","runs":3,"version":"123abc0"}'
eq "$(cat "$repo/.groundcrew/running/1.yml")" new "the copy of the compose file"
no_lock

new_case "update: the old version has no image of the artifacts"
with_update "3 0 0 0 0" "3 0 3 3 0"
rm "$FAKE_DOCKER/image_groundcrew-artifacts_dev"
onboard update
eq "$code" 0 "exit code"
has "3 run(s) continued."
called "build -q -t groundcrew-artifacts:dev"
called "tag groundcrew-relay:dev groundcrew-relay:previous"

new_case "update: the broker starts at this moment"
with_update "1 0 0 0 0" "1 0 1 1 0"
echo starting > "$FAKE_DOCKER/health"
echo 'grep -c "^sleep 2" "$FAKE_DOCKER/log" | grep -qx 3 && echo healthy > "$FAKE_DOCKER/health"; :' > "$FAKE_DOCKER/on_sleep"
onboard update
eq "$code" 0 "exit code"
has "1 run(s) continued."

new_case "update: the broker is not healthy"
with_update "1 0 0 0 0" "1 0 1 1 0"
echo unhealthy > "$FAKE_DOCKER/health"
onboard update
eq "$code" 1 "exit code"
has "The broker does not run or is not healthy, so there is nothing to continue."
not_called "sleep"

new_case "update: a run comes back late"
with_update "2 0 0 0 0" "2 0 2 1 0"
echo 'grep -c "^sleep 2" "$FAKE_DOCKER/log" | grep -qx 5 && echo "2 0 2 2 0" > "$FAKE_DOCKER/numbers"; :' > "$FAKE_DOCKER/on_sleep"
onboard update
eq "$code" 0 "exit code"
has "2 run(s) continued."

for row in "5 0 5 4 0" "5 0 5 4 1"; do
  new_case "update: a run does not come back ($row)"
  with_update "5 0 0 0 0" "$row"
  echo "5 0 5 5 0" > "$FAKE_DOCKER/old_numbers"
  onboard update
  eq "$code" 1 "exit code"
  has "1 of 5 run(s) did not come back to the new version. The old version starts again."
  has "The old version runs again. 5 of 5 run(s) are back."
  for name in broker sandbox relay multica-agent; do
    called "tag groundcrew-$name:previous groundcrew-$name:dev"
  done
  called "tag opensandbox-execd:previous opensandbox-execd:stdin-close"
  called "compose --project-directory . -f .groundcrew/running/1.yml up -d broker"
  note '{"result":"returned","runs":5,"missing":1,"version":"dev","reason":"1 of 5 run(s) did not come back to the new version."}'
  eq "$(cat "$repo/.groundcrew/running/1.yml")" "old compose file" "the copy of the compose file"
  grep -q "broker log line" "$repo/.groundcrew/update-failed.log" || fail "no log of the new version"
  waits="$(grep -c '^sleep 2$' "$FAKE_DOCKER/log")"
  case "$row" in *1) eq "$waits" 0 "the waits" ;; *) eq "$waits" 30 "the waits" ;; esac
  no_lock
done

new_case "update: the new broker ends again and again"
with_update "1 0 0 0 0" "0 0 0 0 0"
echo starting > "$FAKE_DOCKER/new_health"
echo 3 > "$FAKE_DOCKER/new_restarts"
echo healthy > "$FAKE_DOCKER/old_health"
echo 0 > "$FAKE_DOCKER/old_restarts"
echo "1 0 1 1 0" > "$FAKE_DOCKER/old_numbers"
onboard update
eq "$code" 1 "exit code"
has "The new version is not healthy. The old version starts again."
has "1 of 1 run(s) are back."
eq "$(grep -c '^sleep 2$' "$FAKE_DOCKER/log")" 0 "the waits"

new_case "update: a bad new version while the daemon waits for its new container"
with_update "2 0 0 0 0" "2 0 2 1 1"
echo "2 0 2 2 0" > "$FAKE_DOCKER/old_numbers"
echo other > "$FAKE_DOCKER/agent_container_image"
echo w1 > "$FAKE_DOCKER/agent_wait"
onboard update
eq "$code" 1 "exit code"
called "rm -f groundcrew-agent-update"
grep -q "^run -d --name groundcrew-agent-update " "$FAKE_DOCKER/log" || fail "nobody waits for the daemon after the return"
eq "$(tail -n 1 "$FAKE_DOCKER/note")" '{"agent":"waiting"}' "the last note"

new_case "update: the new version does not find the runs"
with_update "2 0 0 0 0" "0 0 0 0 0"
echo 0 > "$FAKE_DOCKER/listed"
onboard update
eq "$code" 1 "exit code"
has "2 run(s) are active, but the new version does not find them in the data of this installation. No service was changed."
not_called "compose up"
called "$retag"

new_case "update: the only run ends during the checks"
with_update "1 0 0 0 0" "0 0 0 0 0"
echo 0 > "$FAKE_DOCKER/listed"
echo 'echo "0 0 0 0 0" > "$FAKE_DOCKER/numbers"' > "$FAKE_DOCKER/on_sleep"
onboard update
eq "$code" 0 "exit code"

new_case "update: the old version does not start at once"
with_update "1 0 0 0 0" "1 0 1 0 1"
echo "1 0 1 1 0" > "$FAKE_DOCKER/old_numbers"
echo 2 > "$FAKE_DOCKER/up_old_fails"
onboard update
eq "$code" 1 "exit code"
has "The old version runs again. 1 of 1 run(s) are back."
[ ! -e "$repo/.groundcrew/updating" ] || fail "the mark of the update is there"
echo unhealthy > "$FAKE_DOCKER/old_health"
echo unhealthy > "$FAKE_DOCKER/new_health"
echo healthy > "$FAKE_DOCKER/health"
onboard update
eq "$code" 1 "exit code with a bad old version"
has "To start the old version again: cd \"$repo\" && docker compose --project-directory . -f .groundcrew/running/1.yml up -d"

new_case "update: Ctrl-C does not reach docker compose in step 3"
with_update "1 0 0 0 0" "1 0 1 0 1"
echo "1 0 1 1 0" > "$FAKE_DOCKER/old_numbers"
onboard update
eq "$(sort -u "$FAKE_DOCKER/up_session" | grep -c .)" 2 "a session for each start"
! grep -qx "$(cut -d ' ' -f 6 /proc/$$/stat)" "$FAKE_DOCKER/up_session" || fail "a start is in the session of the script"

new_case "update: the last update stopped in step 3"
with_update "2 0 0 0 0" "2 0 2 2 0"
: > "$repo/.groundcrew/updating"
onboard update
eq "$code" 3 "exit code"
has "The last update stopped before its end."
has "2 of 2 active run(s) can be lost, because there is no copy of the old version to go back to."
not_called "tag sha256:aaaa000000000000 groundcrew-broker:previous"
onboard update --restart-now
eq "$code" 0 "exit code with --restart-now"
[ -f "$repo/.groundcrew/running/1.yml" ] && [ ! -e "$repo/.groundcrew/updating" ] || fail "no good copy after the update"

new_case "update: the folders of the new version cannot be made"
with_update "2 0 0 0 0" "2 0 2 2 0"
touch "$FAKE_DOCKER/folders_fail"
onboard update
eq "$code" 1 "exit code"
has "The folders of the new version cannot be made. No service was changed."
not_called "compose up"
called "$retag"
no_lock

new_case "update: the new version cannot read the data"
with_update "2 0 0 0 0" "2 0 2 2 0"
touch "$FAKE_DOCKER/check_fails"
onboard update
eq "$code" 1 "exit code"
has "The new version cannot read the data of this installation. No service was changed."
not_called "compose up"
called "$retag"
no_lock

new_case "update: the build fails"
with_update "2 0 0 0 0" "2 0 2 2 0"
touch "$FAKE_DOCKER/build_fails"
new="$(cat "$FAKE_DOCKER/image_opensandbox-execd_stdin-close")"
echo "sha256:0123old" > "$FAKE_DOCKER/previous_execd"
onboard update
eq "$code" 1 "exit code"
not_called "compose up"
called "$retag"
eq "$(grep '^rmi' "$FAKE_DOCKER/log")" "rmi $new" "the new images go away: a full disk can be the cause"

new_case "update: a run cannot continue"
with_update "4 1 0 0 0" "3 0 4 3 1"
echo "sha256:0123old" > "$FAKE_DOCKER/previous_execd"
onboard update
eq "$code" 3 "exit code"
not_called "rmi"
has "1 of 4 active run(s) cannot continue in the new version. They started with an older version, or the broker cannot write the list of the runs"
not_called "compose up"
called "$retag"
onboard update --restart-now
eq "$code" 0 "exit code with --restart-now"
note '{"result":"done","runs":0,"version":"dev"}'

new_case "update: the broker that runs does not know the numbers"
with_update "" ""
rm "$FAKE_DOCKER/numbers" "$FAKE_DOCKER/new_numbers"
echo 2 > "$FAKE_DOCKER/runs"
onboard update
eq "$code" 3 "exit code"
has "2 run(s) are active."
echo 0 > "$FAKE_DOCKER/runs"
onboard update
eq "$code" 0 "exit code with no run"

new_case "update: no copy of the old version"
with_update "2 0 0 0 0" "2 0 2 2 0"
rm -r "$repo/.groundcrew/running"
onboard update
eq "$code" 3 "exit code"
has "2 of 2 active run(s) can be lost, because there is no copy of the old version to go back to."
echo "0 0 0 0 0" > "$FAKE_DOCKER/numbers"
echo "0 0 0 0 0" > "$FAKE_DOCKER/new_numbers"
onboard update
eq "$code" 0 "exit code with no run"
[ -f "$repo/.groundcrew/running/1.yml" ] || fail "no copy of the version that runs"

new_case "update: the broker is the same"
with_update "2 0 0 0 0" ""
rm "$FAKE_DOCKER"/new_*
echo "sha256:bbbb000000000000" > "$FAKE_DOCKER/container_image"
onboard update
eq "$code" 0 "exit code"
has "The broker is the same."
has "The new version (dev) runs. The broker did not stop."
note '{"result":"done","runs":2,"version":"dev"}'

new_case "update: the broker does not run"
with_settings
with_images
onboard update
eq "$code" 1 "exit code"
has "Run: sh scripts/onboard.sh install"

new_case "update: a different update runs"
with_update "2 0 0 0 0" "2 0 2 2 0"
mkdir -p "$repo/.groundcrew/lock"
echo $$ > "$repo/.groundcrew/lock/pid"
onboard update
eq "$code" 1 "exit code"
has "A different install or update runs (process $$)."
[ -d "$repo/.groundcrew/lock" ] || fail "the lock of the other update is gone"
echo 999999 > "$repo/.groundcrew/lock/pid"
onboard update
eq "$code" 0 "exit code with the lock of a process that ended"

for changed in agent_container_hash agent_container_image; do
  new_case "update: a new version of the daemon waits ($changed)"
  with_update "1 0 0 0 0" "1 0 1 1 0"
  echo other > "$FAKE_DOCKER/$changed"
  onboard update
  eq "$code" 0 "exit code"
  grep -qx "compose up -d broker" "$FAKE_DOCKER/log" || fail "multica-agent did not stay"
  called "run -d --name groundcrew-agent-update --restart on-failure --network none"
  called "--entrypoint sh docker@sha256:cc8dfc3346c62e18fef4a763004e6a4a09edbe23c2796b5a531bc416fea27439 .groundcrew/running/agent-update.sh h-agent"
  has "The service multica-agent has a new version too. It starts by itself when no task is active."
  note '{"result":"done","runs":1,"version":"dev"}
{"agent":"waiting"}'
done

# Docker Compose of the container docker:cli gave a different hash.
new_case "update and install: the daemon that agent-update.sh started is current"
with_update "1 0 0 0 0" "1 0 1 1 0"
echo other > "$FAKE_DOCKER/agent_container_hash"
echo "a1 h-agent" > "$repo/.groundcrew/agent-start"
onboard update
eq "$code" 0 "exit code"
not_called "run -d --name groundcrew-agent-update"
echo "sha256:bbbb000000000000" > "$FAKE_DOCKER/container_image"
echo 1 > "$FAKE_DOCKER/runs"
onboard install
eq "$code" 0 "exit code of install"
! grep -qx "compose up -d" "$FAKE_DOCKER/log" || fail "multica-agent got a new start"

new_case "install: the wait for a moment with no task ends"
with_update "0 0 0 0 0" "0 0 0 0 0"
echo 0 > "$FAKE_DOCKER/runs"
echo other > "$FAKE_DOCKER/agent_container_image"
echo w1 > "$FAKE_DOCKER/agent_wait"
onboard install
eq "$code" 0 "exit code"
called "rm -f groundcrew-agent-update"
grep -qx "compose up -d" "$FAKE_DOCKER/log" || fail "multica-agent got no new start"
note '{"agent":"done"}'

new_case "install: 1 active run gives the hint for update"
with_update "1 0 0 0 0" "1 0 1 1 0"
echo 1 > "$FAKE_DOCKER/runs"
onboard install
eq "$code" 3 "exit code"
has "To update while they continue, run: sh $repo/scripts/groundcrew update"

# The OpenSandbox server reads its config at its start, and keeps execd in memory.
server_up="compose up -d --no-deps --force-recreate opensandbox-server"
with_server() {
  touch "$FAKE_DOCKER/server"
  echo t1 > "$FAKE_DOCKER/server_started"
  echo "s1 t1 sha256:eeee000000000000 $(cksum < "$repo/opensandbox/sandbox.toml.local" | tr ' ' '-')" > "$repo/.groundcrew/server-start"
}
new_case "update: the OpenSandbox server is current"
with_update "1 0 0 0 0" "1 0 1 1 0"
with_server
onboard update
eq "$code" 0 "exit code"
not_called "$server_up"

for change in config execd start none; do
  new_case "update: the OpenSandbox server gets a new start ($change)"
  with_update "1 0 0 0 0" "1 0 1 1 0"
  with_server
  case "$change" in
    config) echo "a new line" >> "$repo/opensandbox/sandbox.toml.local" ;;
    execd) echo sha256:ffff000000000000 > "$FAKE_DOCKER/image_opensandbox-execd_stdin-close" ;;
    start) echo t2 > "$FAKE_DOCKER/server_started" ;;
    none) rm "$repo/.groundcrew/server-start" ;;
  esac
  onboard update
  eq "$code" 0 "exit code"
  called "$server_up"
  : > "$FAKE_DOCKER/log"
  onboard update
  not_called "$server_up"
done

new_case "update: a return gives the OpenSandbox server its old execd"
with_update "1 0 0 0 0" "1 0 1 0 1"
echo "1 0 1 1 0" > "$FAKE_DOCKER/old_numbers"
with_server
echo sha256:ffff000000000000 > "$FAKE_DOCKER/image_opensandbox-execd_stdin-close"
echo sha256:eeee000000000000 > "$FAKE_DOCKER/previous_execd"
onboard update
eq "$code" 1 "exit code"
called "compose --project-directory . -f .groundcrew/running/1.yml up -d --no-deps --force-recreate opensandbox-server"

# agent_update runs agent-update.sh, as the container groundcrew-agent-update does.
agent_update() {
  out="$(cd "$repo" && sh .groundcrew/running/agent-update.sh h-new 2>"$tmp/err")"
  code=$?
}
quiet='{"active_task_count":0,"pending_terminal_report_count":0}'

new_case "agent-update.sh: waits until no task is active two times in a row"
with_update "" ""
echo a2 > "$FAKE_DOCKER/old_agent_container"
printf '0\n%s\n' '{"active_task_count":2,"pending_terminal_report_count":0}' > "$FAKE_DOCKER/health_answer"
# After 1 wait: no task. After 2: a new task. After 3: a result to report.
# After 4: no answer in time. After 5: a new task. After 6: no task.
cat > "$FAKE_DOCKER/on_sleep" <<END
case "\$(grep -c '^sleep 5' "$FAKE_DOCKER/log")" in
  1 | 6) printf '0\n%s\n' '$quiet' ;;
  2 | 5) printf '0\n%s\n' '{"active_task_count":1,"pending_terminal_report_count":0}' ;;
  3) printf '0\n%s\n' '{"active_task_count":0,"pending_terminal_report_count":1}' ;;
  4) printf '28\n\n' ;;
  *) exit 0 ;;
esac > "$FAKE_DOCKER/health_answer.new"
mv "$FAKE_DOCKER/health_answer.new" "$FAKE_DOCKER/health_answer"
END
agent_update
eq "$code" 0 "exit code"
eq "$(grep -c '^sleep 5$' "$FAKE_DOCKER/log")" 7 "the number of waits"
called "stop -t 40 a1"
called "compose --project-directory . -f .groundcrew/running/1.yml up -d --no-deps multica-agent"
eq "$(cat "$repo/.groundcrew/agent-start")" "a2 h-new" "the file agent-start"
note '{"agent":"done"}'

new_case "agent-update.sh: a container with no daemon has no task"
with_update "" ""
printf '7\n\n' > "$FAKE_DOCKER/health_answer"
agent_update
eq "$code" 0 "exit code"
eq "$(grep -c '^sleep 5$' "$FAKE_DOCKER/log")" 1 "the number of waits"

new_case "agent-update.sh: the new container does not start"
with_update "" ""
printf '7\n\n' > "$FAKE_DOCKER/health_answer"
touch "$FAKE_DOCKER/up_fails"
agent_update
eq "$code" 1 "exit code"
called "start a1"
note ""

new_case "status: after a return, the compose files are the ones of the repository"
with_update "1 0 0 0 0" ""
sed -i '/^COMPOSE_FILE=/d' "$repo/.env"
: > "$repo/compose.macos.yml"
printf '%s\n' "$repo/compose.yml" "$repo/compose.macos.yml" > "$repo/.groundcrew/running/files"
echo "$repo/.groundcrew/running/1.yml,$repo/.groundcrew/running/2.yml" > "$FAKE_DOCKER/config_files"
onboard status
eq "$code" 0 "exit code"
called "COMPOSE_FILE=$repo/compose.yml:$repo/compose.macos.yml for: compose ps -q broker"

# Root can search each folder. So this case runs the script as a different user.
new_case "status: the user cannot search secrets/"
with_settings
with_images
chmod 0755 "$tmp"
chmod -R a+rX "$repo"
chmod 0777 "$FAKE_DOCKER"
chmod 0666 "$FAKE_DOCKER/log"
chmod 0700 "$repo/secrets"
status_as_nobody() { out="$(su -s /bin/sh nobody -c "sh '$repo/scripts/onboard.sh' status" 2>"$tmp/err")"; }
status_as_nobody
json .next settings
called "run --rm --network none -v $repo:/gc:ro alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f sh -c test -s /gc/secrets/broker_token && test -s /gc/secrets/opensandbox.env"
touch "$FAKE_DOCKER/secrets_there"
status_as_nobody
json .next services

new_case "install: the build fails"
with_settings
with_images
touch "$FAKE_DOCKER/build_fails"
onboard install
eq "$code" 1 "exit code"
has "The build failed. The lines above tell the cause."
not_called "compose up"

new_case "install: the broker does not become healthy"
with_settings
with_images
echo starting > "$FAKE_DOCKER/health"
onboard install
eq "$code" 1 "exit code"
called "compose logs --no-color --tail 20 broker"
has "broker log line"
eq "$(grep -c '^sleep 2$' "$FAKE_DOCKER/log")" 60 "the number of waits of 2 seconds"

new_case "status and install: a space in the path of the repository" "$spaced/repo"
with_settings
with_images
with_broker
: > "$repo/compose.yml"
: > "$repo/compose.macos.yml"
echo "$repo/compose.yml,$repo/compose.macos.yml" > "$FAKE_DOCKER/config_files"
onboard status
eq "$code" 0 "exit code of status"
json '[.steps[0:3][].state] | unique | join(",")' "done"
onboard install
eq "$code" 0 "exit code of install"
called "run --rm --network bridge -v $repo:/gc -w /gc alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f sh scripts/setup.sh"
called "COMPOSE_FILE=$repo/compose.yml:$repo/compose.macos.yml for: compose up -d"
has "http://localhost:3200/#link=abc"

new_case "wait --minutes 0"
onboard wait --minutes 0
eq "$code" 0 "exit code"
json .next settings
not_called "sleep"

new_case "wait: ends when a step changes"
cat > "$FAKE_DOCKER/on_sleep" <<END
echo '{"next":"github","steps":[{"state":"done"}]}' > "$FAKE_DOCKER/answer"
END
with_settings
with_images
with_broker
echo '{"next":"sign_in","steps":[{"state":"todo"}]}' > "$FAKE_DOCKER/answer"
onboard wait
eq "$code" 0 "exit code"
json .next github
eq "$(grep -c '^sleep 5$' "$FAKE_DOCKER/log")" 1 "the number of waits"

# The questions of the optional parts come from the broker. A choice of the
# person changes only the state of a step, so "wait" must see it.
new_case "status and wait: the optional parts"
with_settings
with_images
with_broker
parts='{"next":"multica","steps":[{"id":"first_run","part":"core","state":"done"},{"id":"multica","part":"multica","who":"person","state":"ask","say":"This part can wait."},{"id":"macos","part":"macos","who":"person","state":"ask"}]}'
echo "$parts" > "$FAKE_DOCKER/answer"
onboard status
eq "$code" 0 "exit code"
eq "$out" "$parts" "the answer of the broker"
json '[.steps[].part] | join(",")' "core,multica,macos"
cat > "$FAKE_DOCKER/on_sleep" <<END
echo '{"next":"multica","steps":[{"id":"first_run","part":"core","state":"done"},{"id":"multica","part":"multica","state":"ask"},{"id":"macos","part":"macos","state":"skipped"}]}' > "$FAKE_DOCKER/answer"
END
onboard wait
eq "$code" 0 "exit code of wait"
json '.steps[2].state' skipped
eq "$(grep -c '^sleep 5$' "$FAKE_DOCKER/log")" 1 "the number of waits"

new_case "wait: ends after the time"
onboard wait --minutes 1
eq "$code" 0 "exit code"
json .next settings
eq "$(grep -c '^sleep 5$' "$FAKE_DOCKER/log")" 12 "the number of waits"

# The time of the status calls counts too: the limit is from the clock.
new_case "wait: a slow status counts in the time"
echo 25 > "$FAKE_DOCKER/status_takes"
onboard wait --minutes 1
eq "$code" 0 "exit code"
json .next settings
eq "$(grep -c '^sleep 5$' "$FAKE_DOCKER/log")" 2 "the number of waits"

new_case "wait --minutes with leading zeros"
echo 240 > "$FAKE_DOCKER/status_takes"
onboard wait --minutes 08
eq "$code" 0 "exit code of 08"
json .next settings
eq "$(grep -c '^sleep 5$' "$FAKE_DOCKER/log")" 1 "the number of waits of 08"
: > "$FAKE_DOCKER/log"
onboard wait --minutes 000
eq "$code" 0 "exit code of 000"
not_called "sleep"

new_case "wait --minutes: at most 60"
echo 3600 > "$FAKE_DOCKER/status_takes"
onboard wait --minutes 060
eq "$code" 0 "exit code of 060"
for n in 61 100 99999999999999999999; do
  : > "$FAKE_DOCKER/log"
  onboard wait --minutes "$n"
  eq "$code" 2 "exit code of $n"
  has "usage:"
  not_called "version"
done

new_case "portal-link"
with_settings
with_broker
onboard portal-link
eq "$code" 0 "exit code"
eq "$out" "http://localhost:3200/#link=abc" "the link"

new_case "portal-link: the broker does not run"
onboard portal-link
eq "$code" 1 "exit code"
has "The broker does not run."

new_case "mac-join"
with_settings
with_broker
command="curl -q --noproxy '*' -fsSk --pinnedpubkey 'sha256//x=' https://192.0.2.20:8093/join.sh | bash -s -- 2222-3333"
echo "$command" > "$FAKE_DOCKER/mac_join"
onboard mac-join mini-1
eq "$code" 0 "exit code"
eq "$out" "$command" "the join command"
called "compose exec -T broker /usr/local/bin/sandbox-broker mac-join mini-1"
rm "$FAKE_DOCKER/mac_join"
onboard mac-join mini-1
eq "$code" 1 "exit code when the broker refuses"
eq "$out" "" "no output"
: > "$FAKE_DOCKER/log"
for n in "" Mini "a b" "a;b" --url 12345678901234567890123456789012; do
  onboard mac-join "$n"
  eq "$code" 2 "exit code of the name \"$n\""
done
onboard mac-join
eq "$code" 2 "exit code with no name"
not_called "sandbox-broker mac-join"

new_case "mac-join: the broker does not run"
onboard mac-join mini-1
eq "$code" 1 "exit code"
has "The broker does not run."

new_case "install and update: the setup helper of the portal"
with_settings
with_images
with_broker
helper_run="run -d --name groundcrew-helper --hostname groundcrew-helper --label groundcrew.helper="
onboard install
eq "$code" 0 "exit code"
has "http://localhost:3200/#link=abc"
eq "$(grep -cF "$helper_run" "$FAKE_DOCKER/log")" 1 "the starts of the helper"
eq "$(sed -n 's/^run -d --name groundcrew-helper .*groundcrew.helper=[0-9-]* //p' "$FAKE_DOCKER/log")" \
  "--restart unless-stopped --init --stop-timeout 1 --network none -v /var/run/docker.sock:/var/run/docker.sock -v $repo:$repo -w $repo -e GC_FOLDER=$repo -e COMPOSE_PROJECT_NAME -e COMPOSE_PROFILES -e COMPOSE_ENV_FILES docker@sha256:cc8dfc3346c62e18fef4a763004e6a4a09edbe23c2796b5a531bc416fea27439 sh scripts/onboard.sh helper" "the helper"
onboard install
eq "$(grep -cF "$helper_run" "$FAKE_DOCKER/log")" 1 "the starts of the helper after a second install"
echo "# a new version" >> "$repo/scripts/lib-helper.sh"
echo "0 0 0 0 0" > "$FAKE_DOCKER/numbers"
onboard update
eq "$code" 0 "exit code of update"
eq "$(grep -cF "$helper_run" "$FAKE_DOCKER/log")" 2 "the starts of the helper after an update"

new_case "install: the setup helper does not start"
with_settings
with_images
with_broker
touch "$FAKE_DOCKER/helper_fails"
onboard install
eq "$code" 0 "exit code"
has "The setup helper did not start."
has "http://localhost:3200/#link=abc"

# lock_of puts a lock of the process $1 on the computer $2.
lock_of() { mkdir -p "$repo/.groundcrew/lock"; echo "$1${2:+ $2}" > "$repo/.groundcrew/lock/pid"; }
sleeper=""
new_case "the lock: who has it"
with_settings
with_images
with_broker
/bin/sleep 60 &
sleeper=$!
for lock in "$sleeper" "$sleeper $(uname -n)"; do
  # shellcheck disable=SC2086 # One word, or two.
  lock_of $lock
  onboard install
  eq "$code" 1 "exit code with a process that runs ($lock)"
  has "A different install or update runs (process $sleeper). Wait until it is done."
done
kill "$sleeper"
wait "$sleeper" 2>/dev/null
lock_of 99999 "$(uname -n)"
onboard install
eq "$code" 0 "exit code with a process that does not run"
no_lock
lock_of 99999 far-away
onboard install
eq "$code" 1 "exit code with the lock of a different computer"
has "delete the folder $repo/.groundcrew/lock"
lock_of 7 groundcrew-helper
echo "true x" > "$FAKE_DOCKER/helper_state"
onboard install
eq "$code" 1 "exit code while the helper works"
has "The setup helper of the portal works now."
rm "$FAKE_DOCKER/helper_state"
onboard install
eq "$code" 0 "exit code with a helper that does not run"

# the_command prints how the installation tells its command.
the_command() { sed -n 's/^GC_COMMAND=//p' "$repo/.env"; }
new_case "install: the texts have a command for each folder"
with_settings
with_images
with_broker
# In a POSIX shell, a value before the call of a function can stay after the call.
old_home="$HOME" HOME="$tmp/home"
export HOME
onboard install
eq "$code" 0 "exit code"
eq "$(the_command)" "sh $repo/scripts/groundcrew" "the command with a folder that is not in the home folder"
HOME="$tmp"
onboard install
eq "$(the_command)" "sh ~/${repo#"$tmp/"}/scripts/groundcrew" "the command in the home folder"
onboard platform remove multica
has "The adapter multica is not added."
echo "GC_COMMAND=my own way" >> "$repo/.env"
sed -i '/^GC_COMMAND=sh/d' "$repo/.env"
onboard install
eq "$(the_command)" "my own way" "a command that the person wrote"
HOME="$old_home"

new_case "install: the command of a folder with a space" "$spaced"
with_settings
with_images
with_broker
onboard install
eq "$code" 0 "exit code"
eq "$(the_command)" "sh \"$spaced/scripts/groundcrew\"" "the command"
HOME=/tmp
onboard install
eq "$(the_command)" 'sh ~/"gc test/scripts/groundcrew"' "the command in the home folder"
HOME="$old_home"
rm -rf "$spaced"

# shellcheck disable=SC2016 # The name of the folder has the character.
new_case "install: a folder that a command cannot have" "$tmp/a\$b"
with_settings
with_images
with_broker
onboard install
eq "$code" 0 "exit code"
eq "$(the_command)" "" "the command"

new_case "install in a container: the command has the ID of the container"
with_settings
with_images
with_broker
printf '#!/bin/sh\n[ "$*" = -n ] && cat "%s/id" || exec /bin/uname "$@"\n' "$tmp" > "$tmp/bin/uname"
chmod +x "$tmp/bin/uname"
echo 0123456789ab > "$tmp/id"
GC_CONTAINER_MARK="$tmp/mark"
touch "$tmp/mark"
onboard install
eq "$code" 0 "exit code"
eq "$(the_command)" "docker exec 0123456789ab groundcrew" "the command"
grep -qF "\"$repo/scripts/groundcrew\"" /usr/local/bin/groundcrew || fail "no command groundcrew in the container"
echo ba9876543210 > "$tmp/id"
onboard install
eq "$(the_command)" "docker exec ba9876543210 groundcrew" "the command after a new container"
echo my-name > "$tmp/id"
sed -i '/^GC_COMMAND=/d' "$repo/.env"
onboard install
eq "$(the_command)" "" "the command of a container that does not tell its ID"
rm -f "$tmp/bin/uname" /usr/local/bin/groundcrew

new_case "platform: add, list and remove"
with_settings
with_broker
with_adapter acme "Acme Issues"
with_adapter other "Other"
echo connected > "$FAKE_DOCKER/state_acme"
echo connected > "$FAKE_DOCKER/state_other"
mkdir "$repo/adapters/not-ready"
echo "GC_COMMAND=sh $repo/scripts/groundcrew" >> "$repo/.env"
before="$(cat "$repo/.env")"
onboard platform list
eq "$out" "$(printf 'acme\tAcme Issues\tnot added\nmultica\tMultica\tnot added\nother\tOther\tnot added')" "the list"
onboard platform add acme
eq "$code" 0 "exit code of add"
has "http://localhost:3200/#link=abc"
eq "$(env_files)" "compose.yml:adapters/acme/compose.yml" "COMPOSE_FILE"
eq "$(grep -v '^COMPOSE_FILE=' "$repo/.env")" "$before" "the other lines of .env"
called "run --rm --network bridge -v $repo:/gc -w /gc alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f sh scripts/setup.sh"
called "COMPOSE_FILE=compose.yml:adapters/acme/compose.yml for: compose build acme-adapter"
called "COMPOSE_FILE=compose.yml:adapters/acme/compose.yml for: compose up -d --no-deps acme-adapter"
no_lock
onboard platform add acme
eq "$code" 0 "exit code of a second add"
eq "$(env_files)" "compose.yml:adapters/acme/compose.yml" "COMPOSE_FILE after a second add"
onboard platform add other
eq "$(env_files)" "compose.yml:adapters/acme/compose.yml:adapters/other/compose.yml" "COMPOSE_FILE with two adapters"
onboard platform list
eq "$out" "$(printf 'acme\tAcme Issues\tadded\nmultica\tMultica\tnot added\nother\tOther\tadded')" "the list"
: > "$FAKE_DOCKER/log"
onboard platform remove acme
eq "$code" 0 "exit code of remove"
eq "$(env_files)" "compose.yml:adapters/other/compose.yml" "COMPOSE_FILE after remove"
eq "$(grep -nE 'rm -s|platform-off|rm -f /s' "$FAKE_DOCKER/log" | grep -v 'COMPOSE' | sed 's/^[0-9]*://' | tr '\n' ',')" \
  "compose rm -s -f acme-adapter,compose exec -T broker /usr/local/bin/sandbox-broker platform-off acme,run --rm --network none -v $repo/secrets:/s alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f rm -f /s/adapter_acme_token," "the order of remove"
onboard platform remove other
eq "$(cat "$repo/.env")" "$before" ".env with no adapter"
onboard platform remove other
eq "$code" 1 "exit code of a second remove"
has "The adapter other is not added."

new_case "platform: a build that fails changes nothing"
with_settings
with_broker
with_adapter acme "Acme Issues"
before="$(cat "$repo/.env")"
touch "$FAKE_DOCKER/adapter_build_fails"
onboard platform add acme
eq "$code" 1 "exit code"
eq "$(cat "$repo/.env")" "$before" ".env"
not_called "scripts/setup.sh"
not_called "compose up"
no_lock

new_case "platform: the new adapter does not connect"
with_settings
with_broker
with_adapter acme "Acme Issues"
onboard platform add acme
eq "$code" 1 "exit code"
has "The adapter acme runs, but it did not connect to the broker. Look at its log: sh $repo/scripts/groundcrew logs acme-adapter"

new_case "platform: remove can be run again after a failed token delete"
with_settings
with_broker
with_adapter acme "Acme Issues"
echo connected > "$FAKE_DOCKER/state_acme"
onboard platform add acme
eq "$code" 0 "exit code of add"
touch "$FAKE_DOCKER/rm_token_fails"
onboard platform remove acme
eq "$code" 1 "exit code when token delete fails"
has "The token of the adapter is there still"
rm "$FAKE_DOCKER/rm_token_fails"
: > "$FAKE_DOCKER/log"
onboard platform remove acme
eq "$code" 0 "exit code of the second remove"
called "run --rm --network none -v $repo/secrets:/s alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f rm -f /s/adapter_acme_token"
eq "$(env_files)" "" "COMPOSE_FILE after the second remove"

new_case "platform: remove drops an adapter saved in running/"
with_update "2 0 2 1 1" "2 0 2 1 1"
echo "2 0 2 2 0" > "$FAKE_DOCKER/old_numbers"
with_adapter acme "Acme Issues"
sed -i 's|^COMPOSE_FILE=.*|&:adapters/acme/compose.yml|' "$repo/.env"
cp "$repo/adapters/acme/compose.yml" "$repo/.groundcrew/running/2.yml"
printf '%s\n%s\n' "$repo/compose.yml" "$repo/adapters/acme/compose.yml" > "$repo/.groundcrew/running/files"
onboard platform remove acme
eq "$code" 0 "exit code of remove"
[ ! -e "$repo/.groundcrew/running/2.yml" ] || fail "the copy of the removed adapter stayed in running/"
! grep -q "adapters/acme/compose.yml" "$repo/.groundcrew/running/files" || fail "the removed adapter stayed in running/files"
onboard update
eq "$code" 1 "exit code of failed update"
called "compose --project-directory . -f .groundcrew/running/1.yml up -d broker"
not_called "-f .groundcrew/running/2.yml"

new_case "platform: an installation with the macOS module"
with_settings
with_broker
with_adapter acme "Acme Issues"
: > "$repo/compose.yml"
: > "$repo/compose.macos.yml"
echo "$repo/compose.yml,$repo/compose.macos.yml" > "$FAKE_DOCKER/config_files"
echo connected > "$FAKE_DOCKER/state_acme"
onboard platform add acme
eq "$code" 0 "exit code"
eq "$(env_files)" "compose.yml:compose.macos.yml:adapters/acme/compose.yml" "COMPOSE_FILE"

# with_two_adapters makes an installation with acme, which has an image, and with
# newer, which has no image yet.
with_two_adapters() {
  with_update "2 0 0 0 0" "$1"
  with_adapter acme "Acme Issues"
  with_adapter newer "Newer"
  with_adapter other "Other"
  sed -i 's|^COMPOSE_FILE=.*|&:adapters/acme/compose.yml:adapters/newer/compose.yml|' "$repo/.env"
  echo sha256:abcd000000000000 > "$FAKE_DOCKER/image_groundcrew-acme-adapter_dev"
}

new_case "platform: an update keeps the old images of the adapters"
with_two_adapters "2 0 2 2 0"
onboard update
eq "$code" 0 "exit code"
has "2 run(s) continued."
called "tag groundcrew-acme-adapter:dev groundcrew-acme-adapter:previous"
not_called "tag groundcrew-other-adapter:dev groundcrew-other-adapter:previous"
not_called "tag groundcrew-acme-adapter:previous groundcrew-acme-adapter:dev"

new_case "platform: a return gives the adapters their old images"
with_two_adapters "2 0 2 1 1"
echo "2 0 2 2 0" > "$FAKE_DOCKER/old_numbers"
onboard update
eq "$code" 1 "exit code"
has "The old version runs again. 2 of 2 run(s) are back."
called "tag groundcrew-acme-adapter:previous groundcrew-acme-adapter:dev"
not_called "tag groundcrew-newer-adapter:previous groundcrew-newer-adapter:dev"

new_case "platform: an adapter with a relay and with tasks inside"
with_settings
with_broker
with_images
echo multica-agent >> "$FAKE_DOCKER/services"
: > "$FAKE_DOCKER/agent_label"
mkdir -p "$repo/.groundcrew/running"
echo connected > "$FAKE_DOCKER/state_multica"
onboard platform add multica
eq "$code" 0 "exit code of add"
called "build -q -t groundcrew-multica-agent:dev"
called "compose build multica-adapter"
grep -qx "compose up -d --no-deps multica-adapter multica-relay multica-agent broker" "$FAKE_DOCKER/log" || fail "the services did not start"
[ -f "$repo/.groundcrew/running/platform-multica.yml" ] || fail "a return would not have the adapter"
echo a1 > "$FAKE_DOCKER/agent_container"
onboard platform add multica
grep -qx "compose up -d --no-deps multica-adapter multica-relay broker" "$FAKE_DOCKER/log" || fail "a second add ends the tasks inside"
printf '0\n%s\n' '{"active_task_count":1,"pending_terminal_report_count":0}' > "$FAKE_DOCKER/health_answer"
onboard platform remove multica
eq "$code" 1 "exit code of remove with an active task"
has "An agent of multica works on a task now. Run the command again when no task is active. Nothing was changed."
not_called "compose rm"
printf '0\n%s\n' "$quiet" > "$FAKE_DOCKER/health_answer"
: > "$FAKE_DOCKER/log"
onboard platform remove multica
eq "$code" 0 "exit code of remove"
called "compose rm -s -f multica-adapter multica-relay multica-agent"
grep -qx "compose up -d --no-deps broker" "$FAKE_DOCKER/log" || fail "the broker has the address of the relay still"
[ ! -e "$repo/.groundcrew/running/platform-multica.yml" ] || fail "a return would have the adapter"

# with_multica_inside makes an installation as with_update, with a version that has
# Multica inside the broker. After the update, the adapter is in state $3.
with_multica_inside() {
  with_update "$1" "$2"
  sed -i 's/^COMPOSE_FILE=.*/COMPOSE_FILE=compose.yml:compose.multica.yml/' "$repo/.env"
  : > "$repo/compose.multica.yml"
  echo "$repo/compose.yml,$repo/compose.multica.yml" > "$FAKE_DOCKER/config_files"
  printf '%s\n' "$repo/compose.yml" "$repo/compose.multica.yml" > "$repo/.groundcrew/running/files"
  echo a1 > "$FAKE_DOCKER/inside_agent"
  echo "Multica answers." > "$FAKE_DOCKER/check_old"
  echo "Multica answers." > "$FAKE_DOCKER/check_new"
  echo "$3" > "$FAKE_DOCKER/new_state_multica"
  # The new version of the daemon.
  echo other > "$FAKE_DOCKER/agent_container_hash"
}
inside_files=compose.yml:compose.multica.yml
# inside_again tells that the installation is as before the update.
inside_again() {
  eq "$(env_files)" "$inside_files" "COMPOSE_FILE"
  called "compose rm -s -f multica-adapter"
  called "run --rm --network none -v groundcrew-key-homes:/h alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f rm -rf /h/.adapters/multica"
  not_called "rm -f /h/.settings/multica.json"
  no_lock
}

new_case "from inside: an update adds the adapter for Multica"
with_multica_inside "2 0 0 0 0" "2 0 2 2 0" connected
onboard update
eq "$code" 0 "exit code"
eq "$(env_files)" "$inside_files:adapters/multica/compose.yml" "COMPOSE_FILE"
called "COMPOSE_FILE=$inside_files:adapters/multica/compose.yml:adapters/multica/import.yml for: compose run --rm --no-deps -T multica-import"
eq "$(grep -nE '^(run .*setup.sh|compose build|compose run|compose up|compose exec -T multica-adapter|run -d)' "$FAKE_DOCKER/log" | sed 's/^[0-9]*://; s/ --restart.*//; s|/usr/local/bin/multica-adapter ||')" \
"run --rm --network bridge -v $repo:/gc -w /gc alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f sh scripts/setup.sh
compose build
compose run --rm --no-deps -T work-init
compose run --rm --no-deps -T broker check-state
compose run --rm --no-deps -T multica-import
compose up -d --no-deps multica-adapter
compose exec -T multica-adapter check
compose exec -T multica-adapter check http://broker:8094
compose up -d broker
run -d --name groundcrew-agent-update
run -d --name groundcrew-helper --hostname groundcrew-helper --label groundcrew.helper=$(sed -n 's/^true //p' "$FAKE_DOCKER/helper_state")" "the order"
has "2 run(s) continued."
has "The service multica-agent has a new version too."
not_called "compose rm"
not_called "rm -f /h/.settings/multica.json"
called "tag groundcrew-multica-agent:dev groundcrew-multica-agent:previous"
# The next update deletes the copy of the old version.
echo "$repo/compose.yml,$repo/compose.multica.yml,$repo/adapters/multica/compose.yml" > "$FAKE_DOCKER/config_files"
: > "$FAKE_DOCKER/log"
onboard update
eq "$code" 0 "exit code of the next update"
not_called "multica-import"
called "alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f rm -f /h/.settings/multica.json /h/.settings/skills.json /l/secrets/multica_daemon_token /l/secrets/multica_broker_token"

new_case "from inside: no Multica settings"
with_multica_inside "1 0 0 0 0" "1 0 1 1 0" connected
echo "Groundcrew has no Multica settings." | tee "$FAKE_DOCKER/check_old" > "$FAKE_DOCKER/check_new"
onboard update
eq "$code" 0 "exit code"

for fault in copy other down; do
  new_case "from inside: the adapter is not as the broker ($fault)"
  with_multica_inside "2 0 0 0 0" "2 0 2 2 0" connected
  case "$fault" in
    copy) touch "$FAKE_DOCKER/import_fails"; text="The Multica settings of the broker cannot be copied to the adapter." ;;
    other) echo "Groundcrew has no Multica settings." > "$FAKE_DOCKER/check_new"; text="The adapter: Groundcrew has no Multica settings." ;;
    down) rm "$FAKE_DOCKER/check_old" "$FAKE_DOCKER/check_new"; text="Multica does not answer the version that runs" ;;
  esac
  onboard update
  eq "$code" 1 "exit code"
  has "$text"
  ! grep -q "^compose up -d broker" "$FAKE_DOCKER/log" || fail "the new version started"
  called "$retag"
  inside_again
done

new_case "from inside: the adapter does not connect to the new version"
with_multica_inside "2 0 0 0 0" "2 0 2 2 0" away
onboard update
eq "$code" 1 "exit code"
has "No connection of an adapter to the new version: multica. The old version starts again."
has "The old version runs again. 2 of 2 run(s) are back."
called "compose --project-directory . -f .groundcrew/running/1.yml up -d broker"
inside_again

new_case "from inside: no copy of the old version, and the adapter does not connect"
with_multica_inside "0 0 0 0 0" "0 0 0 0 0" away
rm -r "$repo/.groundcrew/running"
onboard update
eq "$code" 1 "exit code"
has "There is no copy of the old version."
eq "$(env_files)" "$inside_files:adapters/multica/compose.yml" "COMPOSE_FILE"
not_called "compose rm"

new_case "from inside: install, and platform add"
with_multica_inside "0 0 0 0 0" "0 0 0 0 0" connected
onboard platform add multica
eq "$code" 1 "exit code of platform add"
has "First run: sh scripts/onboard.sh update"
echo 0 > "$FAKE_DOCKER/runs"
onboard install
eq "$code" 0 "exit code"
eq "$(env_files)" "$inside_files:adapters/multica/compose.yml" "COMPOSE_FILE"
called "compose run --rm --no-deps -T multica-import"
grep -qx "compose up -d" "$FAKE_DOCKER/log" || fail "multica-agent got no new start"
not_called "compose rm"

new_case "platform: an adapter that had a connection does not get it again"
with_two_adapters "2 0 2 2 0"
echo connected > "$FAKE_DOCKER/state_acme"
echo away > "$FAKE_DOCKER/state_newer"
echo away > "$FAKE_DOCKER/new_state_acme"
onboard update
eq "$code" 1 "exit code"
has "No connection of an adapter to the new version: acme."

new_case "platform: only the adapters are new"
with_two_adapters "2 0 0 0 0"
rm "$FAKE_DOCKER/new_container"
echo "sha256:bbbb000000000000" > "$FAKE_DOCKER/container_image"
echo connected > "$FAKE_DOCKER/state_acme"
echo connected > "$FAKE_DOCKER/new_state_acme"
onboard update
eq "$code" 0 "exit code"
has "The broker is the same."
has "The new version (dev) runs. The broker did not stop."
note '{"result":"done","runs":2,"version":"dev"}'

new_case "platform: only the adapters are new, and one does not connect"
with_two_adapters "2 0 0 0 0"
rm "$FAKE_DOCKER/new_container" "$FAKE_DOCKER/old_container"
echo "sha256:bbbb000000000000" > "$FAKE_DOCKER/container_image"
echo connected > "$FAKE_DOCKER/state_acme"
echo away > "$FAKE_DOCKER/new_state_acme"
onboard update
eq "$code" 1 "exit code"
has "No connection of an adapter to the new version: acme. The old version starts again."
has "The old version runs again. The broker did not stop."
called "tag groundcrew-acme-adapter:previous groundcrew-acme-adapter:dev"
called "compose logs --no-color --tail 200 broker acme-adapter"
eq "$(jq -r '.result, .runs, .missing' "$FAKE_DOCKER/note" | tr '\n' ' ')" "returned 2 0 " "the note"

new_case "platform: with no broker, and a wrong use"
with_settings
with_adapter acme "Acme Issues"
onboard platform add acme
eq "$code" 1 "exit code"
has "The broker does not run."
onboard platform add missing
eq "$code" 1 "exit code of an unknown adapter"
has "The adapters: acme"
for args in "" "add" "list acme" "remove" "add acme acme" "x acme"; do
  # shellcheck disable=SC2086
  onboard platform $args
  eq "$code" 2 "exit code of \"platform $args\""
done
eq "$(env_files)" "" "COMPOSE_FILE"

new_case "update: removes legacy secrets/broker_admin_key after 4/4 succeeds"
with_settings
with_images
with_broker
echo "$admin_key" > "$repo/secrets/broker_admin_key"
echo "sha256:aaaa000000000000" > "$FAKE_DOCKER/container_image"
echo "0 0 0 0 0" > "$FAKE_DOCKER/numbers"
echo c2 > "$FAKE_DOCKER/new_container"
echo c1 > "$FAKE_DOCKER/old_container"
onboard update
eq "$code" 0 "exit code"
[ ! -e "$repo/secrets/broker_admin_key" ] || fail "broker_admin_key was not removed after successful update"

new_case "update: rollback keeps legacy secrets/broker_admin_key"
with_settings
with_images
with_broker
echo "$admin_key" > "$repo/secrets/broker_admin_key"
echo "sha256:aaaa000000000000" > "$FAKE_DOCKER/container_image"
echo "0 0 0 0 0" > "$FAKE_DOCKER/numbers"
echo c2 > "$FAKE_DOCKER/new_container"
echo c1 > "$FAKE_DOCKER/old_container"
echo unhealthy > "$FAKE_DOCKER/new_health"
echo healthy > "$FAKE_DOCKER/old_health"
onboard update
eq "$code" 1 "exit code"
[ -s "$repo/secrets/broker_admin_key" ] || fail "broker_admin_key was removed on failed update rollback"

new_case "network: open and close updates GC_BIND_ADDR and restarts only broker"
with_settings
with_images
with_broker
onboard network open
eq "$code" 0 "exit code of network open"
grep -qxF 'GC_BIND_ADDR=0.0.0.0' "$repo/.env" || fail "GC_BIND_ADDR not set to 0.0.0.0"
called "compose up -d --no-deps broker"
onboard network close
eq "$code" 0 "exit code of network close"
grep -qxF 'GC_BIND_ADDR=127.0.0.1' "$repo/.env" || fail "GC_BIND_ADDR not set to 127.0.0.1"
# Reverts .env when broker restart fails.
touch "$FAKE_DOCKER/up_fails"
onboard network open
eq "$code" 1 "exit code when restart fails"
grep -qxF 'GC_BIND_ADDR=127.0.0.1' "$repo/.env" || fail "GC_BIND_ADDR not reverted after failure"
onboard network 0.0.0.0
eq "$code" 2 "exit code of invalid network arg"

new_case "usage"
onboard
eq "$code" 2 "exit code with no command"
has "usage:"
onboard frobnicate
eq "$code" 2 "exit code of an unknown command"
onboard install --bad
eq "$code" 2 "exit code of an unknown option"
onboard wait --minutes x
eq "$code" 2 "exit code of a bad number"
not_called "compose"

if [ "$fails" -gt 0 ]; then
  echo "onboard_test: $fails check(s) failed in $cases cases"
  exit 1
fi
echo "onboard_test: all $cases cases passed"
