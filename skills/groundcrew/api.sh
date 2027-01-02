#!/bin/sh
#
# api.sh: calls the HTTP API of Groundcrew on this computer, with the token of this agent.
#
#   api.sh connect [NAME]              asks the owner for a connection (NAME: Claude Code)
#   api.sh METHOD PATH [-d JSON | -d @FILE | -T FILE | -F FIELD...] [-o FILE]
#
#   api.sh GET /v1/me
#   api.sh POST /v1/connector/v1/actions/linear.list_issues -d '{"input":{}}'
#   api.sh GET /v1/jobs/ID/files/log.txt -o log.txt
#   api.sh PUT /v1/artifacts/files/proof/iphone.mp4 -T iphone.mp4
#
# The token is only in the keychain of macOS. It goes to the other programs on their
# stdin: it is in no argument, no file and no output of this script.
#
# Settings: GC_URL (the address of Groundcrew; the default is the one in the file "address"
# of this folder, from "groundcrew skill install", or http://localhost:3200), GC_TASK (the
# name of the task; the default is the repository and the branch of this folder).
#
# Exit codes: 1 Groundcrew refused the request, 2 wrong usage, 3 Groundcrew did not answer.
{ set +x; } 2>/dev/null # no trace with the token
set -u

die() { echo "api.sh: $2" >&2; exit "$1"; }
usage() { sed -n '3,/^$/p' "$0" | sed '/^set\|^{/,$d; s/^# \{0,1\}//' >&2; exit 2; }

saved="$(dirname "$0")/address"
wrong="GC_URL must be http://localhost:PORT"
port_hint="If Groundcrew uses a different port, run: groundcrew skill install. Or set GC_URL=http://localhost:PORT."
if [ -n "${GC_URL:-}" ]; then
  base="$GC_URL"
  port_hint="The address is from GC_URL. If Groundcrew uses a different port, correct GC_URL."
elif [ -e "$saved" ]; then
  base="$(cat "$saved")"
  wrong="the address in $saved must be http://localhost:PORT. To correct it, run: groundcrew skill install"
else
  base=http://localhost:3200
fi
base="${base%/}"
# The token goes only to this computer.
port="${base##*:}"
case "$base" in
  "http://localhost:$port" | "http://127.0.0.1:$port") case "$port" in "" | *[!0-9]*) die 2 "$wrong" ;; esac ;;
  *) die 2 "$wrong" ;;
esac
no_answer() { die 3 "Groundcrew does not answer at $base. Start it, then try again. $port_hint"; }

# ---- The keychain ----

service=groundcrew-own-agent
# GC_KEYCHAIN is for the tests: a keychain file that is not the one of the person.
need_keychain() {
  command -v security >/dev/null 2>&1 || die 2 "this computer has no keychain of macOS. Only a Mac can keep the token now."
}
read_token() { security find-generic-password -a "$base" -s "$service" -w ${GC_KEYCHAIN:+"$GC_KEYCHAIN"} 2>/dev/null; }
# security reads the command from its stdin, so the token is not in an argument.
store_token() {
  printf 'add-generic-password -U -a "%s" -s "%s" -l "Groundcrew: access of your coding agent" -w "%s"%s\n' \
    "$base" "$service" "$1" "${GC_KEYCHAIN:+ \"$GC_KEYCHAIN\"}" | security -i >/dev/null 2>&1
  [ "$(read_token)" = "$1" ]
}

# ---- The requests ----

# No file with settings and no proxy of the person gets the token.
call() { curl -q -sS --noproxy '*' --connect-timeout 5 "$@"; }
# with_token runs call with the token in a config on stdin.
with_token() { printf 'header = "Authorization: Bearer %s"\n' "$token" | call -K - "$@"; }

# task_name is the name of the task: the repository and the branch.
task_name() {
  if [ -n "${GC_TASK:-}" ]; then
    name="$GC_TASK"
  else
    repo="$(git remote get-url origin 2>/dev/null)" || repo=""
    repo="$(printf '%s\n' "${repo%.git}" | sed -n 's|.*[/:]\([^/:]*/[^/:]*\)$|\1|p')"
    [ -n "$repo" ] || repo="$(basename "$(git rev-parse --show-toplevel 2>/dev/null || pwd)")"
    branch="$(git symbolic-ref --quiet --short HEAD 2>/dev/null)" || branch="$(git rev-parse --short HEAD 2>/dev/null)" || branch=""
    name="$repo${branch:+ $branch}"
  fi
  printf '%s' "$name" | tr '\000-\037\177' ' '
}

# field prints the text of the field $2 of the JSON object $1. It is only for the simple
# answers of /v1/access.
field() { printf '%s\n' "$1" | sed -n "s/.*\"$2\":\"\\([^\"]*\\)\".*/\\1/p"; }

# access sends the JSON of its stdin, which can have the secret, and prints the answer.
access() {
  reply="$(call -X POST -H 'Content-Type: application/json' --data-binary @- -w '\n%{http_code}' "$base/v1/access" 2>/dev/null)" || return 3
  printf '%s\n' "${reply%
*}"
  case "${reply##*
}" in 2*) ;; 5*) return 3 ;; *) return 1 ;; esac
}

connect() {
  need_keychain
  agent="$(printf '%s' "${1:-Claude Code}" | tr -d '"\\\000-\037\177')"
  token="$(read_token)" || token=""
  if [ -n "$token" ]; then
    status="$(with_token -o /dev/null -w '%{http_code}' -H "X-Groundcrew-Task: connect" "$base/v1/me")" || no_answer
    case "$status" in
      200) echo "$agent is connected already. What it can use: api.sh GET /v1/me"; return ;;
      403) echo "$agent is connected already, but the owner permitted nothing. The owner can turn things on at $base/#tools and $base/#machines"; return ;;
    esac
  fi
  code=0
  answer="$(printf '{"agent":"%s"}' "$agent" | access)" || code=$?
  case "$code" in
    0) ;;
    3) no_answer ;;
    *) die 1 "Groundcrew refused the request: $(field "$answer" error)" ;;
  esac
  secret="$(field "$answer" secret)"
  [ -n "$secret" ] || die 1 "this Groundcrew cannot connect agents on this computer. Update it: groundcrew update"
  echo "Open this page:  $(field "$answer" page)"
  echo "The code there must be:  $(field "$answer" code)"
  echo "Select what $agent can use, and click Allow. This command waits for 5 minutes."
  end=$(($(date +%s) + 310))
  while [ "$(date +%s)" -lt "$end" ]; do
    sleep "${GC_POLL:-2}"
    code=0
    answer="$(printf '{"secret":"%s"}' "$secret" | access)" || code=$?
    [ "$code" != 3 ] || continue # the broker can start again
    [ "$code" = 0 ] || die 1 "Groundcrew refused the request: $(field "$answer" error)"
    case "$(field "$answer" state)" in
      waiting) ;;
      allowed)
        token="$(field "$answer" token)"
        answer=""
        [ -n "$token" ] || die 1 "Groundcrew gave no token. Try again."
        store_token "$token" || die 1 "the keychain did not take the token, so this agent is not connected. Unlock the keychain, remove the agent on the page $base/#tools, and try again."
        echo "$agent is connected. What it can use: api.sh GET /v1/me"
        return ;;
      refused) die 1 "the owner refused. $agent is not connected to Groundcrew." ;;
      *) break ;;
    esac
  done
  die 1 "the owner did not answer in 5 minutes. $agent is not connected to Groundcrew."
}

case "${1:-}" in
  connect) [ $# -le 2 ] || usage; shift; connect "$@"; exit 0 ;;
  GET | POST | PUT) method="$1" ;;
  *) usage ;;
esac
path="${2:-}"
case "$path" in /v1/*) ;; *) usage ;; esac
case "$path" in *[[:space:]]*) die 2 "write a space in the path as %20" ;; esac
shift 2

tmp="$(mktemp -d)" || exit 1
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
# The options of curl, one file for each kind of body.
out="" body=""
n=$#
while [ "$n" -gt 0 ]; do
  [ "$n" -ge 2 ] || usage
  option="$1" value="$2"
  shift 2
  n=$((n - 2))
  case "$option" in
    -d)
      body=json
      case "$value" in @*) set -- "$@" --data-binary "$value" ;; *) set -- "$@" --data-raw "$value" ;; esac ;;
    -T) body="file"; set -- "$@" -T "$value" ;;
    -F) body=form; set -- "$@" -F "$value" ;;
    -o) out="$value" ;;
    *) usage ;;
  esac
done
case "$body" in
  json) set -- "$@" -H 'Content-Type: application/json' ;;
  "") [ "$method" = GET ] || set -- "$@" -H 'Content-Type: application/json' --data-raw '' ;;
esac

need_keychain
token="$(read_token)" || token=""
[ -n "$token" ] || die 1 "this agent is not connected to Groundcrew at $base. Ask the owner, then run: api.sh connect. $port_hint"
# A file that is half there must not look complete.
to="$tmp/body"
[ -z "$out" ] || to="$out.part"
status="$(with_token -g -X "$method" -H "X-Groundcrew-Task: $(task_name)" -o "$to" -w '%{http_code}' "$@" "$base$path")" || {
  [ -z "$out" ] || rm -f "$to"
  no_answer
}
case "$status" in
  2*) if [ -n "$out" ]; then mv "$to" "$out"; else cat "$to" 2>/dev/null; fi ;;
  *)
    echo "api.sh: $method $path: status $status" >&2
    head -c 4000 "$to" >&2 2>/dev/null
    [ -z "$out" ] || rm -f "$to"
    case "$status" in 502 | 504) exit 3 ;; esac
    exit 1 ;;
esac
