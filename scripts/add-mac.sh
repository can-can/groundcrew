#!/bin/sh
#
# add-mac.sh: the broker side of the macOS module. It adds one Mac to this
# Groundcrew, or removes it. Run it in a container, from the repository root:
#
#   docker run --rm -v "$PWD":/gc -w /gc alpine:3 sh scripts/add-mac.sh <name> [--broker host:port] [--new-token]
#   docker run --rm -v "$PWD":/gc -w /gc alpine:3 sh scripts/add-mac.sh --remove <name>
#   docker run --rm -v "$PWD":/gc -w /gc alpine:3 sh scripts/add-mac.sh --list
#
#   <name>       the name of the Mac at the broker: 1 to 31 characters of
#                a-z, 0-9 and "-". It is a label, not a network name.
#   --broker     the address of the broker as the Mac sees it, for example
#                docker-host.local:8093. Without it, give --broker to the
#                install script on the Mac.
#   --new-token  make a new token for a Mac that is in the table. Then do
#                the install on the Mac again.
#
# It writes, in secrets/ (not in git):
#   hosts_cert.pem, hosts_key.pem  the TLS certificate of the listener for the
#                                  Macs (made one time; each Mac pins it)
#   hosts_tokens                   one line "<name> <sha256 of the token>" for
#                                  each Mac. The broker reads only this file.
#   mac_<name>.join                the join file for the Mac: name, broker
#                                  address, certificate fingerprint and token.
# It also sets GC_MACOS_HOSTS in .env to the names in the token table.
# It prints no token. A second run with the same name changes nothing.
#
# The image needs openssl. With alpine the script installs it (this needs
# the network).
set -eu

# The owner of the files in secrets/: the broker runs as this user.
BROKER_UID=1000
BROKER_GID=1000
# Life of the certificate in days. The Macs pin its fingerprint, so a new
# certificate needs a new install on each Mac.
CERT_DAYS=3650
# The port for the Macs in compose.yml (only for the text at the end).
DEFAULT_PORT=8093

die() { echo "add-mac: $*" >&2; exit 1; }
usage() { sed -n '3,15p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }

[ -f compose.yml ] && [ -f compose.macos.yml ] || die "run this from the repository root (see the top of this file)"

sec=secrets
table="$sec/hosts_tokens"
cert="$sec/hosts_cert.pem"
key="$sec/hosts_key.pem"

mode=add; name=""; broker=""; new=0
while [ $# -gt 0 ]; do
  case "$1" in
    --remove) mode=remove ;;
    --list) mode=list ;;
    --new-token) new=1 ;;
    --broker) [ $# -ge 2 ] || usage; broker="$2"; shift ;;
    -h|--help) usage ;;
    -*) echo "add-mac: unknown option $1" >&2; usage ;;
    *) [ -z "$name" ] || usage; name="$1" ;;
  esac
  shift
done

# The names in the token table, in the order of the file.
names() { [ ! -f "$table" ] || awk '!/^#/ && NF == 2 { print $1 }' "$table"; }

if [ "$mode" = list ]; then
  names
  exit 0
fi

# The same form as HostNameRe in the broker code.
case "$name" in
  ""|-*|*[!a-z0-9-]*) usage ;;
esac
[ "${#name}" -le 31 ] || usage
if [ -n "$broker" ]; then
  case "$broker" in
    *[!A-Za-z0-9.:_-]*|*\[*) die "--broker must be host:port, with a host name or an IPv4 address" ;;
    *?:[0-9]*) ;;
    *) die "--broker must be host:port, for example docker-host.local:$DEFAULT_PORT" ;;
  esac
fi

umask 077
mkdir -p "$sec"
join="$sec/mac_$name.join"

# set_env_hosts writes GC_MACOS_HOSTS in .env: the names in the token table.
# The order stays the same: the broker gives the first Mac its own state
# folder, so a change of the order would hide the VMs of that Mac.
set_env_hosts() {
  list="$(names | paste -sd, -)"
  if [ -f .env ] && grep -q '^GC_MACOS_HOSTS=' .env; then
    sed -i "s/^GC_MACOS_HOSTS=.*/GC_MACOS_HOSTS=$list/" .env
  else
    # Start a new line if the last line of .env has no end.
    if [ -s .env ] && [ -n "$(tail -c 1 .env)" ]; then echo >> .env; fi
    echo "GC_MACOS_HOSTS=$list" >> .env
  fi
  # This container runs as root, and "docker compose" reads .env as the owner
  # of the repository folder.
  chown "$(stat -c %u:%g .)" .env
  echo "set      GC_MACOS_HOSTS=$list in .env"
}

own() { chown "$BROKER_UID:$BROKER_GID" "$@"; chmod 0600 "$@"; }

if [ "$mode" = remove ]; then
  if names | grep -qx "$name"; then
    awk -v n="$name" '$1 != n' "$table" > "$table.new"
    mv "$table.new" "$table"
    own "$table"
    echo "removed  the Mac $name from the token table"
  else
    echo "kept     the token table (it has no Mac $name)"
  fi
  rm -f "$join"
  set_env_hosts
  cat <<EOF

Next:
  1. Start the broker again when no run and no job is active. Until then the
     old token is still good:
       docker compose -f compose.yml -f compose.macos.yml up -d --force-recreate broker
     If no Mac stays, use only compose.yml:
       docker compose up -d
  2. On the Mac: bash macos/install-host-agent.sh --uninstall
EOF
  exit 0
fi

if ! command -v openssl >/dev/null 2>&1; then
  command -v apk >/dev/null 2>&1 || die "this image has no openssl program; use alpine:3"
  apk add --no-cache --quiet openssl >/dev/null || die "cannot install openssl (no network?)"
fi

if [ ! -s "$cert" ] || [ ! -s "$key" ]; then
  if ! err="$(openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days "$CERT_DAYS" \
    -subj "/CN=groundcrew-broker" -keyout "$key.new" -out "$cert.new" 2>&1)"; then
    die "openssl cannot make the certificate: $err"
  fi
  mv "$key.new" "$key"
  mv "$cert.new" "$cert"
  echo "made     the certificate of the listener for the Macs"
else
  echo "kept     the certificate of the listener for the Macs"
fi
own "$cert" "$key"
fp="$(openssl x509 -in "$cert" -noout -fingerprint -sha256 | cut -d= -f2 | tr -d ':' | tr 'A-F' 'a-f')"
[ "${#fp}" -eq 64 ] || die "cannot read the fingerprint of $cert"

# The token of a Mac is only in its join file. Keep it when the file is
# there and the Mac is in the table, so a second run changes nothing.
token=""
if [ "$new" = 0 ] && [ -s "$join" ] && names | grep -qx "$name"; then
  token="$(sed -n 's/^token=//p' "$join" | head -n 1)"
fi
# Keep the broker address of an older run when this run gives none.
if [ -z "$broker" ] && [ -s "$join" ]; then
  broker="$(sed -n 's/^broker=//p' "$join" | head -n 1)"
  case "$broker" in
    *[!A-Za-z0-9.:_-]*) broker="" ;;
  esac
fi
case "$token" in
  *[!0-9a-f]*) token="" ;;
esac
if [ "${#token}" -ne 64 ]; then
  if names | grep -qx "$name" && [ "$new" = 0 ]; then
    die "the Mac $name is in the token table, but $join is gone. To make a new token: add --new-token (then install on the Mac again)"
  fi
  token="$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  [ "${#token}" -eq 64 ] || die "cannot make a random token"
  echo "made     a token for the Mac $name"
else
  echo "kept     the token of the Mac $name"
fi
hash="$(printf '%s' "$token" | sha256sum | cut -d' ' -f1)"

# Put the line of this Mac in its old place, or at the end for a new Mac.
[ -f "$table" ] || : > "$table"
awk -v n="$name" -v h="$hash" '
  $1 == n { print n " " h; done = 1; next }
  { print }
  END { if (!done) print n " " h }
' "$table" > "$table.new"
mv "$table.new" "$table"

{
  echo "# Groundcrew join file for the Mac $name. It has a token: keep it"
  echo "# private, and delete the copy on the Mac after the install."
  echo "name=$name"
  echo "broker=$broker"
  echo "cert_sha256=$fp"
  echo "token=$token"
} > "$join.new"
mv "$join.new" "$join"
own "$table" "$join"
set_env_hosts

opt=""
[ -n "$broker" ] || opt=" --broker <address of the Docker host>:$DEFAULT_PORT"
cat <<EOF
certificate fingerprint (SHA-256): $fp

Next:
  1. Start the broker with the macOS module, when no run and no job is
     active. The broker reads the token table only at its start:
       docker compose -f compose.yml -f compose.macos.yml up -d --force-recreate broker
  2. Copy the file $join to the Mac (it has the token of this Mac).
     If the Mac is this computer, no copy is necessary.
  3. On the Mac, in a copy of this repository:
       bash macos/install-host-agent.sh /path/to/mac_$name.join$opt
     The Mac must have Tart and the VM image (docs/macos.md).
EOF
