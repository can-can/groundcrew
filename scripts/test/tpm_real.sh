#!/bin/bash
#
# tpm_real.sh: checks the keys in a TPM 2 with real restarts: a virtual Debian machine
# (QEMU) with a TPM in software (swtpm). In the machine run the real systemd-creds, the
# real units, the real command groundcrew and the real host agent. A small program takes
# the place of Docker with the broker, and TestRealMachine is the broker for the host
# agent. It needs only bash and Docker, and it is slow with no /dev/kvm:
#
#   linux-run submit -C . --timeout 60m -- bash scripts/test/tpm_real.sh
#
# All keys are random, and this script prints none of them. It cannot tell how a TPM chip
# of a real computer behaves.
set -euo pipefail

if [ "${1:-}" != inside ]; then
  cd "$(dirname "$0")/../.."
  id="gc-tpm-${GC_JOB_ID:-$$}"
  t="$(mktemp -d)"
  trap 'docker rm -fv "$id" >/dev/null 2>&1 || true; docker run --rm -v "$t:/t" alpine:3 sh -c "rm -rf /t/*" || true; rm -rf "$t"' EXIT
  arch="$(docker version --format '{{.Server.Arch}}')"
  mkdir -p "$t/d/files"
  docker run --rm --init -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -v "$PWD":/r:ro -v "$t":/t -v gc-gomod:/go/pkg/mod -v gc-gocache:/root/.cache/go-build -w /r/sandbox \
    "$(sed -n 's/^IMAGE := //p' sandbox/Makefile)" sh -c "go build -o /t/d/files/gc-host-linux-$arch ./cmd/gc-host && go test -c -o /t/broker.test ./internal/broker"
  kvm=()
  [ ! -c /dev/kvm ] || kvm=(--device /dev/kvm)
  docker run --init --name "$id" ${kvm[@]+"${kvm[@]}"} -e "ARCH=$arch" -v "$PWD":/gc:ro -v "$t":/t \
    "$(sed -n 's/^FROM \(debian:bookworm-slim@[^ ]*\) AS gh$/\1/p' sandbox.Dockerfile)" bash /gc/scripts/test/tpm_real.sh inside
  exit
fi

begin="$(date +%s)"
ok() { echo "PASS $(($(date +%s) - begin)) s: $*"; }
fail() {
  echo "FAIL $(($(date +%s) - begin)) s: $*" >&2
  { cat /t/d/state; tail -n 5 /t/broker.log; tail -n 15 /t/console; vm 'cat /tmp/out; sudo journalctl --no-pager -n 40 -u "gc-host-token-*" -u "groundcrew-unlock-*" _SYSTEMD_USER_UNIT=gc-host.service + _COMM=systemd-creds'; } 2>&1 | sed 's/[0-9a-f]\{64\}/(a key)/g' >&2 || true
  exit 1
}
wait_for() { # WHAT COMMAND...
  local what="$1" stop=$(($(date +%s) + 420))
  shift
  until "$@" >/dev/null 2>&1; do
    [ "$(date +%s)" -lt "$stop" ] || fail "$what"
    sleep 2
  done
}
# A machine that goes off does not close the connection: ssh must see that by itself.
vm() { timeout 300 ssh -q -i /t/key -p 2222 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -o ServerAliveInterval=5 -o ServerAliveCountMax=3 runner@127.0.0.1 "$@"; }
is_off() { ! kill -0 "$qemu" 2>/dev/null; }
is() { grep -qx "$1" /t/d/state; }
boot_id() { vm cat /proc/sys/kernel/random/boot_id; }
other_boot() { local now; now="$(boot_id)" && [ -n "$now" ] && [ "$now" != "$1" ]; }
# start NAME starts the machine with the TPM of this name.
start() {
  mkdir -p "/t/tpm-$1"
  swtpm socket --tpm2 --tpmstate "dir=/t/tpm-$1" --ctrl "type=unixio,path=/t/tpm.sock" --daemon
  "${machine[@]}" -accel kvm -accel tcg -cpu max -smp 4 -m 2048 -display none -serial file:/t/console \
    -drive "if=pflash,format=raw,readonly=on,file=$code" -drive if=pflash,format=raw,file=/t/vars.fd \
    -drive file=/t/disk.qcow2,if=virtio -drive file=/t/seed.iso,if=virtio,format=raw,readonly=on \
    -netdev user,id=n,hostfwd=tcp:127.0.0.1:2222-:22 -device virtio-net-pci,netdev=n \
    -chardev socket,id=c,path=/t/tpm.sock -tpmdev emulator,id=tpm0,chardev=c -device "$tpm,tpmdev=tpm0" > /t/qemu.log 2>&1 &
  qemu=$!
}

apt-get update -qq
if [ "$ARCH" = arm64 ]; then
  packages="qemu-system-arm qemu-efi-aarch64" machine=(qemu-system-aarch64 -machine virt) tpm=tpm-tis-device
  code=/usr/share/AAVMF/AAVMF_CODE.fd vars=/usr/share/AAVMF/AAVMF_VARS.fd
else
  packages="qemu-system-x86 ovmf" machine=(qemu-system-x86_64 -machine q35) tpm=tpm-tis
  code=/usr/share/OVMF/OVMF_CODE_4M.fd vars=/usr/share/OVMF/OVMF_VARS_4M.fd
fi
# shellcheck disable=SC2086 # Two words.
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends $packages qemu-utils swtpm openssh-client genisoimage curl ca-certificates procps > /t/apt.log 2>&1 || { tail -n 20 /t/apt.log; exit 1; }
image="debian-13-generic-$ARCH.qcow2" site=https://cloud.debian.org/images/cloud/trixie/latest
curl -fsSL --retry 3 -o "/t/$image" "$site/$image"
(cd /t && curl -fsSL --retry 3 "$site/SHA512SUMS" | grep " $image\$" | sha512sum -c --quiet)
qemu-img create -q -f qcow2 -b "/t/$image" -F qcow2 /t/disk.qcow2 12G
cp "$vars" /t/vars.fd
ssh-keygen -q -t ed25519 -N '' -f /t/key
mkdir /t/seed
printf 'instance-id: gc-tpm\nlocal-hostname: test-1\n' > /t/seed/meta-data
cat > /t/seed/user-data <<Y
#cloud-config
users:
  - name: runner
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
    ssh_authorized_keys: ["$(cat /t/key.pub)"]
packages: [tpm2-tools, git, curl, jq]
Y
genisoimage -quiet -output /t/seed.iso -volid cidata -joliet -rock /t/seed/user-data /t/seed/meta-data
start one
cp /gc/linux/join.sh /t/d/files/join-linux.sh
(cd /gc/sandbox/internal/broker && GC_REAL_DIR=/t/d GC_REAL_ADDRESS=10.0.2.2 GC_REAL_OS=linux exec /t/broker.test -test.run '^TestRealMachine$' -test.timeout 60m) > /t/broker.log 2>&1 &
wait_for "the machine does not start" vm true
wait_for "the first start of the machine does not end" vm 'cloud-init status | grep -q done && command -v git jq tpm2'
echo "The machine runs after $(($(date +%s) - begin)) s: $(vm 'systemctl --version | head -n 1; ls /dev/tpm*' | tr '\n' ' ')"
vm 'systemd-creds has-tpm2' || fail "systemd does not see the TPM"

# ---- The key of Groundcrew on a Linux computer ----
tar -c -C /gc scripts compose.yml | vm 'sudo mkdir -p /opt/groundcrew /var/lib/fake && sudo chown runner /opt/groundcrew /var/lib/fake && tar -x -C /opt/groundcrew'
vm 'cat > /tmp/docker && chmod 755 /tmp/docker && sudo mv /tmp/docker /usr/local/bin/docker' <<'D'
#!/bin/sh
F=/var/lib/fake
umask 000
case "$*" in
  "version"*) echo 29.0.0 ;;
  "compose version"*) echo v2.40.0 ;;
  "compose ps -q broker"*) echo broker ;;
  *"sandbox-broker unlock-status"*) cat "$F/status" ;;
  *"sandbox-broker unlock-host-status"*) echo "$*" > "$F/host_status" ;;
  *"sandbox-broker unlock "*) cat > "$F/given" ;;
esac
exit 0
D
vm 'echo "{\"locked\":true,\"needs_setup\":true,\"mode\":\"needs_setup\"}" > /var/lib/fake/status; cd /opt/groundcrew && sh scripts/groundcrew unlock --setup > /tmp/out 2>&1' || fail "the setup does not end"
vm 'grep -qxE "[0-9a-f]{64}" /var/lib/fake/given && cp /var/lib/fake/given /dev/shm/key && rm /var/lib/fake/given' || fail "the broker got no key"
vm 'sudo test -s "$(sudo sh -c "ls /etc/groundcrew/store-key-*.cred")" && ! sudo grep -rqF -f /dev/shm/key /etc /opt/groundcrew /var/log' || fail "the key is on the disk, or its encrypted form is not there"
vm cat /dev/shm/key > /t/store_key
ok "the setup puts the key into the TPM, the broker gets it, and no file has it"

# ---- The token of a Linux machine with a TPM ----
join() { rm -f /t/d/command; touch /t/d/want-command; wait_for "the broker side does not answer" test -s /t/d/command; vm 'bash -s > /tmp/out 2>&1' < /t/d/command; }
join || fail "the join does not work"
wait_for "the machine does not connect" is "connected=true disk=false asks=0"
vm 'grep -q "This machine\|this machine has a TPM" /tmp/out && grep -q "\"token_store\": \"tpm\"" ~/.config/gc-host/config.json' || fail "the join did not use the TPM"
vm 'sudo grep -oxE "[0-9a-f]{64}" "/run/gc-host-$(id -u)/token"' > /t/token
[ -s /t/token ] || fail "the token is not in memory"
no_file() { vm 'cat > /dev/shm/look; ! sudo grep -rqF -f /dev/shm/look /etc /home /opt /var /root /tmp' < "$1"; }
no_file /t/token || fail "the token is in a file on the disk"
ok "a machine with a TPM joins, and its token is only in memory and encrypted for the TPM"

# ---- A restart ----
vm 'echo "{\"locked\":true,\"mode\":\"linux_tpm\"}" > /var/lib/fake/status'
before="$(boot_id)"
vm sudo systemctl reboot || true
wait_for "the machine does not start again" other_boot "$before"
wait_for "the unlock service gives no key after the restart" vm 'test -s /var/lib/fake/given'
vm cat /var/lib/fake/given | cmp -s - /t/store_key || fail "the unlock service gave a different key"
vm 'rm /var/lib/fake/given; echo "{\"locked\":false,\"mode\":\"linux_tpm\"}" > /var/lib/fake/status'
ok "after a restart, the unlock service reads the key from the TPM, and nobody types a thing"
wait_for "the machine does not connect after the restart" vm "journalctl -b --no-pager _SYSTEMD_USER_UNIT=gc-host.service | grep -q 'connected to the broker'"
wait_for "the machine is not connected" is "connected=true disk=false asks=0"
[ "$(vm 'sudo cat "/run/gc-host-$(id -u)/token"')" = "$(cat /t/token)" ] || fail "the token is a different one"
no_file /t/token || fail "the token is in a file on the disk"
ok "after a restart, the machine connects by itself with the token from the TPM"

# ---- A copy of the disk in a different computer ----
vm 'echo "{\"locked\":true,\"mode\":\"linux_tpm\"}" > /var/lib/fake/status; sync' || true
vm sudo systemctl poweroff || true
wait_for "the machine does not go off" is_off
start two
wait_for "the machine does not start with a different TPM" other_boot "$before"
wait_for "the broker does not know the fault of the TPM" vm 'grep -q tpm_failed /var/lib/fake/host_status'
! vm 'test -s /var/lib/fake/given' || fail "a different TPM opens the key"
wait_for "the machine does not ask" is "connected=false disk=false asks=1"
! vm 'sudo test -s "/run/gc-host-$(id -u)/token"' || fail "a different TPM opens the token"
ok "a copy of the disk with a different TPM: no key and no token; the portal can say it, and the machine asks for permission"
touch /t/d/want-allow
wait_for "the machine does not connect after Allow" is "connected=true disk=false asks=0"
ok "after Allow in the portal, this machine works with a new token"

touch /t/d/stop
vm 'bash ~/.config/gc-host/join.sh --uninstall > /tmp/out 2>&1; ! sudo sh -c "ls /etc/groundcrew/host-token-* /etc/systemd/system/gc-host-token-*" 2>/dev/null' || fail "the uninstall leaves the token"
ok "the uninstall removes the token and its service"
echo "tpm_real: all checks passed in $(($(date +%s) - begin)) s"
