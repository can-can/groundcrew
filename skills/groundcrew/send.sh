#!/bin/sh
#
# send.sh: sends the work of this folder as a job to a Mac or a Linux machine of
# Groundcrew. Run it in the folder of a GitHub repository.
#
#   send.sh test PLAN [--only NAME]... [--failed-of JOB] [--build-only]
#                     [--full-because TEXT] [--timeout MINUTES]
#   send.sh run [--artifact PATH]... [--timeout MINUTES] -- COMMAND     on a Mac
#   send.sh linux [--artifact PATH]... [--timeout MINUTES] -- COMMAND   on a Linux machine
#   send.sh wait JOB                 waits for the end of a job, and prints its result
#   send.sh files JOB [FOLDER]       downloads the log, the reports and the films
#
# A job has the newest commit of this branch that is on GitHub, and a patch with all
# that is new here: local commits, changes and new files. Files that git ignores do not
# go. This script changes no file, no index and no object of the repository.
#
# The ID of the job is on stdout. Exit codes: 1 the job failed or Groundcrew refused
# it, 2 wrong usage, 3 Groundcrew did not answer.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
api() { sh "$here/api.sh" "$@"; }
die() { echo "send.sh: $2" >&2; exit "$1"; }
usage() { sed -n '3,/^set/p' "$0" | sed '/^set/d; s/^# \{0,1\}//' >&2; exit 2; }

tmp="$(mktemp -d)" || exit 1
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

# json prints $1 as a text of JSON.
json() {
  printf '%s' "$1" | tr -d '\000-\010\013-\014\016-\037' | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e "s/$(printf '\t')/\\\\t/g" -e "s/$(printf '\r')/\\\\r/g" |
    awk 'BEGIN { printf "\"" } NR > 1 { printf "\\n" } { printf "%s", $0 } END { printf "\"" }'
}
# first prints the text of the first field $2 in the JSON of the file $1. A quote inside
# of a text has a backslash, so the text of a command cannot look like a field.
first() { grep -oE "[{,]\"$2\":\"([^\"\\\\]|\\\\.)*\"" "$1" | head -n 1 | sed -e "s/^.\"$2\":\"//" -e 's/"$//' -e 's/\\"/"/g' -e 's/\\n/ /g' -e 's/\\\\/\\/g'; }
job_id() { case "$1" in "" | *[!0-9a-f]*) die 2 "$1 is not the ID of a job" ;; esac; }

# ---- The patch ----

git_safe() { GIT_OPTIONAL_LOCKS=0 git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.splitIndex=false -c core.untrackedCache=false "$@"; }
# packed runs git with a copy of the index, and with a folder of its own for new objects.
packed() {
  GIT_INDEX_FILE="$tmp/index" GIT_OBJECT_DIRECTORY="$tmp/objects" \
    GIT_ALTERNATE_OBJECT_DIRECTORIES="$objects${GIT_ALTERNATE_OBJECT_DIRECTORIES:+:$GIT_ALTERNATE_OBJECT_DIRECTORIES}" git_safe -C "$top" "$@"
}

# pack sets $repo, $base and $head, and writes $tmp/patch.
pack() {
  top="$(git rev-parse --show-toplevel 2>/dev/null)" || die 2 "this folder is not in a git repository"
  url="$(git remote get-url origin 2>/dev/null)" || die 2 "the repository has no remote origin"
  repo="$(printf '%s\n' "$url" | sed -n -E 's#^(https://([^@/]+@)?github\.com/|git@github\.com:|ssh://git@github\.com/)([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/?$#\3#p')"
  repo="${repo%.git}"
  [ -n "$repo" ] || die 2 "the remote origin is not a repository of github.com"
  head="$(git rev-parse --verify --quiet 'HEAD^{commit}')" || die 2 "the repository has no commit"
  # The newest commit of this branch that is on GitHub: the first parent of the oldest
  # one that is only here. After a merge, the other parent can be a different branch.
  oldest="$(git rev-list --first-parent HEAD --not --remotes=origin | tail -n 1)"
  base="$head"
  if [ -n "$oldest" ]; then
    base="$(git rev-parse --verify --quiet "$oldest^1")" ||
      die 2 "no commit of this branch is on GitHub. Ask the owner if you can push the branch first."
  fi
  objects="$(cd "$top" && cd "$(git rev-parse --git-path objects)" && pwd)" || exit 1
  index="$(cd "$top" && git rev-parse --git-path index)"
  case "$index" in /*) ;; *) index="$top/$index" ;; esac
  mkdir "$tmp/objects"
  if [ -f "$index" ]; then cp "$index" "$tmp/index"; else packed read-tree HEAD || exit 1; fi
  packed add -A || die 2 "git cannot read all files of the repository"
  dirty=true
  ! packed diff --cached --quiet --no-ext-diff HEAD || dirty=false
  packed diff --cached --binary --no-color --no-ext-diff --no-textconv --src-prefix=a/ --dst-prefix=b/ --submodule=short -U3 "$base" > "$tmp/patch" ||
    die 2 "git cannot make the patch"
  size="$(($(wc -c < "$tmp/patch")))"
  [ "$size" -le 67108864 ] || die 2 "the changes have $((size / 1048576)) MiB, and a job takes 64 MiB at most. Push the large files, or let git ignore them."
  git_safe -C "$top" ls-files --others --exclude-standard > "$tmp/new"
  echo "$repo at $(printf %.12s "$base"), with a patch of $size bytes" >&2
  if [ -s "$tmp/new" ]; then
    echo "The job also gets these files, which are not in git:" >&2
    head -n 20 "$tmp/new" | sed 's/^/  /' >&2
    [ "$(wc -l < "$tmp/new")" -le 20 ] || echo "  and $(($(wc -l < "$tmp/new") - 20)) more" >&2
  fi
}

# submit sends the job. $1 has the fields that come after the base.
submit() {
  printf '{"repo":%s,"base":"%s",%s}' "$(json "$repo")" "$base" "$1" > "$tmp/spec"
  set -- -F "spec=<$tmp/spec"
  [ ! -s "$tmp/patch" ] || set -- "$@" -F "patch=@$tmp/patch;type=application/octet-stream"
  api POST /v1/jobs "$@" > "$tmp/job" || exit $?
  id="$(first "$tmp/job" id)"
  echo "$id"
  echo "The job is sent. Wait for it in a background command: send.sh wait $id" >&2
}

minutes() { case "$1" in "" | *[!0-9]* | ?????*) die 2 "--timeout must be minutes" ;; esac; echo $(($1 * 60)); }

# ---- The commands ----

# command_job sends one command. $1 is the system: "" is macOS.
command_job() {
  os="$1" artifacts="" timeout=""
  shift
  while [ $# -gt 0 ]; do
    case "$1" in
      --artifact) [ $# -ge 2 ] || usage; artifacts="$artifacts${artifacts:+,}$(json "$2")"; shift 2 ;;
      --timeout) [ $# -ge 2 ] || usage; timeout="$(minutes "$2")" || exit 2; shift 2 ;;
      --) shift; break ;;
      *) usage ;;
    esac
  done
  [ $# -gt 0 ] || usage
  # One word is a line for the shell. More words are one command with its arguments.
  line="$1"
  if [ $# -gt 1 ]; then
    line=""
    for word in "$@"; do
      case "$word" in
        "" | *[!A-Za-z0-9_./:=@%+,-]*) word="'$(printf '%s' "$word" | sed "s/'/'\\\\''/g")'" ;;
      esac
      line="$line${line:+ }$word"
    done
  fi
  pack
  submit "${os:+\"os\":\"$os\",}\"cmd\":$(json "$line")${artifacts:+,\"artifacts\":[$artifacts]}${timeout:+,\"timeout_s\":$timeout}"
}

# plan_tests prints "name TAB test" for each test of a plan. It knows the two ways to
# write a test: fields on lines, and { a: b, c: d } on one line.
plan_tests() {
  awk '
    function clean(v) { sub(/^[ \t]+/, "", v); sub(/[ \t]+#.*$/, "", v); sub(/[ \t]+$/, "", v); if (v ~ /^".*"$/ || v ~ /^\047.*\047$/) v = substr(v, 2, length(v) - 2); return v }
    function put() { if (test != "") print (name != "" ? name : test) "\t" (kind == "xctest" ? test : ""); name = test = kind = "" }
    function one(f) {
      if (f ~ /^[ \t]*name:/) { sub(/^[ \t]*name:/, "", f); name = clean(f) }
      else if (f ~ /^[ \t]*(xctest|maestro):/) { kind = (f ~ /xctest:/) ? "xctest" : "maestro"; sub(/^[ \t]*(xctest|maestro):/, "", f); test = clean(f) }
    }
    /^[A-Za-z]/ { put(); inside = ($0 ~ /^tests:/); next }
    !inside { next }
    match($0, /^[ \t]*-[ \t]+/) {
      # A list in a test has its "-" at a different place.
      at = index($0, "-")
      if (dash == 0) dash = at
      if (at != dash) next
      put()
      column = RLENGTH
      $0 = sprintf("%" column "s", "") substr($0, column + 1)
    }
    match($0, /^[ \t]*/) && RLENGTH != column { next }
    {
      if ($0 ~ /^[ \t]*[{]/) { sub(/^[ \t]*[{]/, ""); sub(/[}][ \t]*(#.*)?$/, ""); n = split($0, part, ","); for (i = 1; i <= n; i++) one(part[i]) }
      else one($0)
    }
    END { put() }' "$1"
}

# select_test prints the JSON that selects the test $2 of the plan $1: a test of the plan,
# or one method of it.
select_test() {
  plan_tests "$1" > "$tmp/tests"
  want="${2%()}"
  entry="$(W="$want" awk -F '\t' '$1 == ENVIRON["W"] { print $1; exit }' "$tmp/tests")"
  if [ -n "$entry" ]; then
    printf '{"entry":%s}' "$(json "$entry")"
    return
  fi
  entry="$(W="$want" awk -F '\t' '$2 != "" && index(ENVIRON["W"], $2 "/") == 1 { print $1; exit }' "$tmp/tests")"
  [ -n "$entry" ] || { echo "send.sh: the plan has no test $2. Its tests:" >&2; cut -f 1 "$tmp/tests" | sed 's/^/  /' >&2; exit 2; }
  printf '{"entry":%s,"methods":[%s]}' "$(json "$entry")" "$(json "$want")"
}

test_job() {
  plan="" failed="" build="" because="" timeout=7200 selection=""
  : > "$tmp/only"
  while [ $# -gt 0 ]; do
    case "$1" in
      --build-only) build=true; shift; continue ;;
      --only | --failed-of | --full-because | --timeout) [ $# -ge 2 ] || usage ;;
      -*) usage ;;
      *) [ -z "$plan" ] || usage; plan="$1"; shift; continue ;;
    esac
    case "$1" in
      --only) printf '%s\n' "$2" >> "$tmp/only" ;;
      --failed-of) job_id "$2"; failed="$2" ;;
      --full-because) because="$2" ;;
      --timeout) timeout="$(minutes "$2")" || exit 2 ;;
    esac
    shift 2
  done
  [ -n "$plan" ] || usage
  n=0
  [ ! -s "$tmp/only" ] || n=1
  for x in "$failed" "$build" "$because"; do [ -z "$x" ] || n=$((n + 1)); done
  [ "$n" -le 1 ] || die 2 "use only one of --only, --failed-of, --build-only and --full-because"
  top="$(git rev-parse --show-toplevel 2>/dev/null)" || die 2 "this folder is not in a git repository"
  [ -f "$plan" ] || plan="$top/$plan"
  [ -f "$plan" ] || die 2 "there is no plan file ${plan#"$top/"}"
  plan="$(cd "$(dirname "$plan")" && pwd -P)/$(basename "$plan")"
  top="$(cd "$top" && pwd -P)"
  case "$plan" in "$top"/*) plan="${plan#"$top"/}" ;; *) die 2 "the plan is not in this repository" ;; esac
  ! git -C "$top" check-ignore -q -- "$plan" || die 2 "git ignores $plan, so the plan would not go to the Mac"
  while IFS= read -r name; do
    one="$(select_test "$top/$plan" "$name")" || exit 2
    selection="$selection${selection:+,}$one"
  done < "$tmp/only"
  pack
  [ "$dirty" = false ] && [ -z "$selection$failed$build" ] ||
    echo "Note: this run is not evidence for the owner (a part of the plan, or changes without a commit)." >&2
  submit "\"timeout_s\":$timeout,\"test\":{\"plan\":$(json "$plan"),\"commit\":\"$head\",\"dirty\":$dirty${selection:+,\"select\":[$selection]}${failed:+,\"failed_of\":\"$failed\"}${build:+,\"build_only\":true}${because:+,\"full_because\":$(json "$because")}}"
}

# wait_job asks again after each 300 seconds. During an update of Groundcrew the broker
# does not answer for a short time, and the job continues.
wait_job() {
  job_id "$1"
  lost=0
  while :; do
    code=0
    asked="$(date +%s)"
    api GET "/v1/jobs/$1?wait=300" > "$tmp/job" 2> "$tmp/err" || code=$?
    if [ "$code" = 3 ]; then
      [ "$lost" != 0 ] || lost="$asked"
      [ $(($(date +%s) - lost)) -lt "${GC_LOST:-900}" ] || { cat "$tmp/err" >&2; die 3 "Groundcrew did not answer for 15 minutes. The job can still run. Try again later: send.sh wait $1"; }
      sleep "${GC_POLL:-5}"
      continue
    fi
    lost=0
    [ "$code" = 0 ] || { cat "$tmp/err" >&2; exit "$code"; }
    state="$(first "$tmp/job" state)"
    case "$state" in
      queued | running) [ $(($(date +%s) - asked)) -ge 2 ] || sleep "${GC_POLL:-5}" ;; # the broker stops
      *) break ;;
    esac
  done
  echo "The job $1: $state"
  for name in error next; do
    text="$(first "$tmp/job" "$name")"
    [ -z "$text" ] || echo "$name: $text"
  done
  echo "The results: send.sh files $1"
  [ "$state" = passed ]
}

# files_job downloads each file of the job. The names come from the code of the job.
files_job() {
  job_id "$1"
  folder="${2:-${TMPDIR:-/tmp}/groundcrew/$1}"
  api GET "/v1/jobs/$1/files/" > "$tmp/list" || exit $?
  (umask 077 && mkdir -p "$folder") || exit 1
  code=0
  grep -o '{"path":"[^"\\]*","size":[0-9]*}' "$tmp/list" | sed 's/^{"path":"\(.*\)","size":[0-9]*}$/\1/' > "$tmp/names"
  while IFS= read -r name; do
    case "/$name/" in */../* | */./* | *//*) echo "send.sh: a file with a bad name stays in Groundcrew" >&2; continue ;; esac
    mkdir -p "$folder/$(dirname "$name")" || exit 1
    address="$(printf '%s' "$name" | od -An -v -tx1 | tr -d ' \n' | sed 's/../%&/g')"
    if api GET "/v1/jobs/$1/files/$address" -o "$folder/$name" < /dev/null; then echo "$folder/$name"; else code=1; fi
  done < "$tmp/names"
  all="$(grep -o '"path":' "$tmp/list" | wc -l)"
  [ "$((all))" -eq "$(($(wc -l < "$tmp/names")))" ] || echo "send.sh: some files have a name that this script cannot read" >&2
  case "$(cat "$tmp/list")" in *'"more":true'*) echo "send.sh: the job has more files than the list shows" >&2 ;; esac
  return "$code"
}

[ $# -gt 0 ] || usage
what="$1"
shift
case "$what" in
  test) test_job "$@" ;;
  run) command_job "" "$@" ;;
  linux) command_job linux "$@" ;;
  wait) [ $# -eq 1 ] || usage; wait_job "$1" ;;
  files) [ $# -eq 1 ] || [ $# -eq 2 ] || usage; files_job "$@" ;;
  *) usage ;;
esac
