#!/bin/sh
#
# groundcrew_test.sh: tests scripts/groundcrew and "onboard.sh cli" with a
# fake docker and real git repositories. It starts no container. Run it in a
# container, from the repository root:
#
#   docker run --rm --network bridge -v "$PWD":/gc:ro alpine:3 sh -c 'apk add -q git && sh /gc/scripts/test/groundcrew_test.sh'
#
# It copies the files that it needs to a temporary folder. It writes only to
# that folder, which is also the HOME of the cases, and to /usr/local/bin of
# the container.
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
# The case of /usr/local/bin writes and removes a file there.
if [ ! -f /.dockerenv ] && [ ! -f /run/.containerenv ]; then
  echo "groundcrew_test: run this script only in a container. The first lines of the file have the command." >&2
  exit 1
fi
if [ -e /usr/local/bin/groundcrew ]; then
  echo "groundcrew_test: /usr/local/bin/groundcrew is there already. Use a new container." >&2
  exit 1
fi
command -v git >/dev/null 2>&1 || { echo "git is not installed" >&2; exit 1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
cp "$src/scripts/test/fake-docker" "$tmp/bin/docker"
chmod +x "$tmp/bin/docker"
clean_path="$tmp/bin:$PATH"
PATH="$clean_path"
export PATH
GIT_CONFIG_GLOBAL="$tmp/gitconfig"
export GIT_CONFIG_GLOBAL
git config --global user.name test
git config --global user.email test@example.com
git config --global init.defaultBranch main

not_pushed="The last commit of this folder is not on GitHub. Push it first: the sandbox gets the code from GitHub, not from this computer. (Use --no-repo to run without a repository.)"
real="compose exec -T broker /usr/local/bin/groundcrew"

fails=0
cases=0
case_name=""

# new_case starts a case with a new copy of Groundcrew, an empty HOME and a
# broker that runs. $work is the folder of the person. $2 is the name of the
# folder of the copy, when the case needs a special name.
new_case() {
  case_name="$1"
  cases=$((cases + 1))
  case_dir="$tmp/case$cases"
  repo="$case_dir/${2:-ground crew}"
  work="$case_dir/work"
  HOME="$case_dir/home"
  FAKE_DOCKER="$case_dir/fake"
  PATH="$clean_path"
  export HOME FAKE_DOCKER PATH
  mkdir -p "$repo/scripts" "$repo/skills/groundcrew" "$work" "$HOME" "$FAKE_DOCKER"
  for f in onboard.sh lib.sh lib-host.sh lib-update.sh lib-unlock.sh lib-platform.sh lib-tunnel.sh lib-release.sh lib-programs.sh lib-helper.sh groundcrew; do
    cp "$src/scripts/$f" "$repo/scripts/" 2>/dev/null
  done
  cp "$src/skills/groundcrew/"* "$repo/skills/groundcrew/" 2>/dev/null
  mkdir -p "$repo/adapters"
  cp -R "$src/adapters/multica" "$repo/adapters/"
  : > "$FAKE_DOCKER/log"
  echo c1 > "$FAKE_DOCKER/container"
  unset COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES
  # The test is in a container, but the case is not.
  export GC_CONTAINER_MARK="$tmp/no-file"
}

# with_origin makes $work a git repository with one commit that is pushed to
# a local remote. Then it gives the remote the URL $1.
with_origin() {
  git init -q --bare "$case_dir/remote.git"
  git -C "$work" init -q
  echo one > "$work/file"
  git -C "$work" add file
  git -C "$work" commit -q -m one
  git -C "$work" remote add origin "$case_dir/remote.git"
  git -C "$work" push -q origin main
  git -C "$work" remote set-url origin "$1"
  head="$(git -C "$work" rev-parse HEAD)"
}

# in_work runs a script of the copy from the folder of the person. It sets
# $out (stdout), $code (exit code) and the file $tmp/err (stderr).
in_work() {
  script="$1"
  shift
  out="$(cd "$work" && sh "$repo/scripts/$script" "$@" 2>"$tmp/err")"
  code=$?
}
gc() { in_work groundcrew "$@"; }

fail() {
  fails=$((fails + 1))
  echo "FAIL $case_name: $1"
}
eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }
has() { printf '%s\n' "$out" | grep -qxF -- "$1" || fail "no line \"$1\" on stdout"; }
err_has() { grep -qF -- "$1" "$tmp/err" || fail "no text \"$1\" on stderr"; }
called() { grep -qxF -- "$1" "$FAKE_DOCKER/log" || fail "no call \"$1\""; }
not_called() { ! grep -qF -- "$1" "$FAKE_DOCKER/log" || fail "a call \"$1\""; }

for url in https://github.com/octo/app.git https://github.com/octo/app \
  https://someone@github.com/octo/app.git \
  git@github.com:octo/app.git git@github.com:octo/app \
  ssh://git@github.com/octo/app.git ssh://git@github.com/octo/app; do
  new_case "run: the origin $url"
  with_origin "$url"
  gc run "Fix it"
  eq "$code" 0 "exit code"
  eq "${#head}" 40 "the length of the commit"
  called "$real run --repo octo/app --ref $head Fix it"
  eq "$(cat "$tmp/err")" "" "stderr"
done

new_case "run: from a folder below the top of the work tree, with flags"
with_origin https://github.com/octo/app.git
mkdir "$work/sub"
work="$work/sub"
gc run --program codex --no-follow "Fix it"
called "$real run --repo octo/app --ref $head --program codex --no-follow Fix it"

new_case "run: the commit is not pushed"
with_origin https://github.com/octo/app.git
git -C "$work" commit -q --allow-empty -m two
gc run "Fix it"
eq "$code" 2 "exit code"
eq "$(cat "$tmp/err")" "$not_pushed" "stderr"
not_called "/usr/local/bin/groundcrew run"

new_case "run: the commit is only on a second remote"
with_origin https://github.com/octo/app.git
git -C "$work" commit -q --allow-empty -m two
git init -q --bare "$case_dir/second.git"
git -C "$work" remote add second "$case_dir/second.git"
git -C "$work" push -q second main
gc run "Fix it"
eq "$code" 2 "exit code"
eq "$(cat "$tmp/err")" "$not_pushed" "stderr"
not_called "/usr/local/bin/groundcrew run"

new_case "run: the repository has no commit"
git -C "$work" init -q
git -C "$work" remote add origin https://github.com/octo/app.git
gc run "Fix it"
eq "$code" 2 "exit code"
eq "$(cat "$tmp/err")" "$not_pushed" "stderr"
not_called "/usr/local/bin/groundcrew run"

new_case "run: changes that are not committed"
with_origin https://github.com/octo/app.git
echo two > "$work/file"
gc run "Fix it"
eq "$code" 0 "exit code"
eq "$(cat "$tmp/err")" "Note: changes that are not committed are not in the sandbox." "stderr"
called "$real run --repo octo/app --ref $head Fix it"

# The commit is not pushed in these cases: a check of the folder would stop.
new_case "run: the flags that say which repository"
with_origin https://github.com/octo/app.git
git -C "$work" commit -q --allow-empty -m two
gc run --no-repo "Fix it"
eq "$code" 0 "exit code of --no-repo"
called "$real run Fix it"
gc run --program codex --no-repo --no-follow "Fix it"
called "$real run --program codex --no-follow Fix it"
gc run --repo other/x "Fix it"
eq "$code" 0 "exit code of --repo"
called "$real run --repo other/x Fix it"
gc run --repo=other/y "Fix it"
called "$real run --repo=other/y Fix it"
gc run --task abc "Fix it"
eq "$code" 0 "exit code of --task"
called "$real run --task abc Fix it"
gc run --ref main "Fix it"
eq "$code" 0 "exit code of --ref"
called "$real run --repo octo/app --ref main Fix it"
gc run --direct --model m "Fix it"
called "$real run --direct --model m Fix it"
: > "$FAKE_DOCKER/log"
gc run --repo other/x --no-repo "Fix it"
eq "$code" 2 "exit code of --repo with --no-repo"
err_has "Use --repo or --no-repo, not the two."
not_called "/usr/local/bin/groundcrew run"

new_case "run: a word of the prompt that looks like a flag stays"
gc run Explain --no-repo and --task
called "$real run Explain --no-repo and --task"
gc run --no-repo -- --no-repo "is a flag"
called "$real run -- --no-repo is a flag"

new_case "run: not a git work tree"
gc run "Fix it"
eq "$code" 0 "exit code"
called "$real run Fix it"
err_has "Note: this folder is not a git work tree. The task runs without a repository."

new_case "run: no remote origin"
git -C "$work" init -q
gc run "Fix it"
eq "$code" 0 "exit code"
called "$real run Fix it"
err_has "Note: this folder has no remote origin. The task runs without a repository."

for url in https://gitlab.com/o/n.git https://github.com/only-owner \
  'https://github.com/o/n;x' https://github.com/o/../n; do
  new_case "run: the origin $url is not a GitHub repository"
  with_origin "$url"
  gc run "Fix it"
  eq "$code" 0 "exit code"
  called "$real run Fix it"
  eq "$(cat "$tmp/err")" "Note: the remote origin is not on GitHub. The task runs without a repository." "stderr"
done

new_case "run: the prompt goes to the program with no change"
# shellcheck disable=SC2016 # the text must stay as it is
prompt='Fix "this" and
don'\''t change $HOME  `id` \n *'
gc run --no-repo "$prompt" ""
eq "$code" 0 "exit code"
eq "$(cat "$FAKE_DOCKER/args")" "<run>
<$prompt>
<>" "the arguments of the program"

new_case "the exit code and the output of the program"
echo 3 > "$FAKE_DOCKER/groundcrew_exit"
echo "a line of the task" > "$FAKE_DOCKER/groundcrew_out"
gc run --no-repo "Fix it"
eq "$code" 3 "exit code of run"
eq "$out" "a line of the task" "stdout"
gc status abc
eq "$code" 3 "exit code of status"

# A task must not take the input of a loop that calls the command.
new_case "run: stdin stays for the caller"
out="$(cd "$work" && printf 'a\nb\n' | { sh "$repo/scripts/groundcrew" run --no-repo x >/dev/null 2>&1; cat; })"
eq "$out" "a
b" "stdin after the command"

# An update replaces the broker container. The program ends with 137.
new_case "run: the display continues after an update"
printf 'one\ntwo\n' > "$FAKE_DOCKER/groundcrew_run_out"
printf 'task abc\n[... 5 lines are not shown ...]\n' > "$FAKE_DOCKER/groundcrew_run_err"
echo 137 > "$FAKE_DOCKER/groundcrew_run_exit"
echo "abc running claude - 9 s" > "$FAKE_DOCKER/groundcrew_status_out"
echo three > "$FAKE_DOCKER/groundcrew_follow_out"
echo 4 > "$FAKE_DOCKER/groundcrew_follow_exit"
gc run --no-repo "Fix it"
eq "$code" 4 "exit code"
eq "$out" "one
two
three" "stdout"
eq "$(cat "$FAKE_DOCKER/args")" "<follow>
<abc>
<7>" "the start of the rest"
grep -q "The task continues" "$tmp/err" || fail "no note"

new_case "run: a task that ends with 137"
echo "task abc" > "$FAKE_DOCKER/groundcrew_err"
echo 137 > "$FAKE_DOCKER/groundcrew_exit"
echo "abc failed claude - 9 s" > "$FAKE_DOCKER/groundcrew_status_out"
echo 0 > "$FAKE_DOCKER/groundcrew_status_exit"
gc run --no-repo "Fix it"
eq "$code" 137 "exit code"
eq "$(grep -c "groundcrew follow" "$FAKE_DOCKER/log")" 2 "the calls (two log lines for each)" 

new_case "follow: from a line, with an update"
echo 137 > "$FAKE_DOCKER/groundcrew_follow_exit"
echo four > "$FAKE_DOCKER/groundcrew_follow_out"
echo "abc done claude - 9 s" > "$FAKE_DOCKER/groundcrew_status_out"
gc follow abc 3
eq "$(cat "$FAKE_DOCKER/args")" "<follow>
<abc>
<4>" "the second call"

# Ctrl-C ends the command on the Docker host, and the task continues. gc_ctrl_c
# gives the command its own process group, as a terminal does.
gc_ctrl_c() {
  : > "$FAKE_DOCKER/ctrl_c"
  mkdir -p "$case_dir/tmp"
  out="$(cd "$work" && TMPDIR="$case_dir/tmp" setsid sh "$repo/scripts/groundcrew" "$@" 2>"$tmp/err")"
  code=$?
}
continues() { echo "The task continues. \"groundcrew status\" shows it, and \"groundcrew stop $1\" stops it."; }

new_case "Ctrl-C: run tells that the task continues"
echo "a line of the task" > "$FAKE_DOCKER/groundcrew_out"
echo "task 3f9a1c22b7d0" > "$FAKE_DOCKER/groundcrew_err"
gc_ctrl_c run --no-repo "Fix it"
eq "$code" 130 "exit code"
eq "$out" "a line of the task" "stdout"
eq "$(cat "$tmp/err")" "task 3f9a1c22b7d0
$(continues 3f9a1c22b7d0)" "stderr"
eq "$(ls -A "$case_dir/tmp")" "" "temporary files"

new_case "Ctrl-C: no task was started"
printf 'groundcrew: stopped' > "$FAKE_DOCKER/groundcrew_err"
gc_ctrl_c run --no-repo "Fix it"
eq "$code" 130 "exit code"
eq "$(cat "$tmp/err")" "groundcrew: stopped" "stderr"
eq "$(ls -A "$case_dir/tmp")" "" "temporary files"

new_case "Ctrl-C: --no-follow and other commands stay as they are"
echo "task abc" > "$FAKE_DOCKER/groundcrew_err"
for args in "run --no-repo --no-follow x" "status abc" "stop abc"; do
  # shellcheck disable=SC2086 # the words are arguments
  gc_ctrl_c $args
  eq "$code" 130 "exit code of \"$args\""
  eq "$(cat "$tmp/err")" "task abc" "stderr of \"$args\""
done

new_case "run: exit code 130 with no Ctrl-C"
echo 130 > "$FAKE_DOCKER/groundcrew_exit"
echo "task abc" > "$FAKE_DOCKER/groundcrew_err"
gc run --no-repo "Fix it"
eq "$code" 130 "exit code"
eq "$(cat "$tmp/err")" "task abc" "stderr"

new_case "run: stdout and stderr come through at once and apart"
echo "a line of the task" > "$FAKE_DOCKER/groundcrew_out"
printf 'task abc\nno end of line' > "$FAKE_DOCKER/groundcrew_err"
: > "$FAKE_DOCKER/groundcrew_wait"
(cd "$work" && sh "$repo/scripts/groundcrew" run --no-repo x >"$case_dir/out" 2>"$case_dir/err") &
n=0
while [ "$n" -lt 10 ] && ! { grep -q "no end of line" "$case_dir/err" && grep -q "a line" "$case_dir/out"; } 2>/dev/null; do
  sleep 1
  n=$((n + 1))
done
[ "$n" -lt 10 ] || fail "the output did not come before the end of the program"
: > "$FAKE_DOCKER/groundcrew_go"
wait "$!"
eq "$?" 0 "exit code"
eq "$(cat "$case_dir/out")" "a line of the task" "stdout"
eq "$(cat "$case_dir/err")" "task abc
no end of line" "stderr"

new_case "status and help go to the program with no change"
with_origin https://github.com/octo/app.git
git -C "$work" commit -q --allow-empty -m two
gc status
called "$real status"
gc status abc
called "$real status abc"
gc help
eq "$code" 0 "exit code of help"
called "$real help"
err_has "groundcrew skill install | status | show"
err_has "run --no-repo"
for arg in -h --help; do
  gc "$arg"
  called "$real $arg"
  err_has "run --no-repo"
done
gc
err_has "run --no-repo"
echo 2 > "$FAKE_DOCKER/groundcrew_exit"
gc
eq "$code" 2 "exit code with no command"
rm "$FAKE_DOCKER/groundcrew_exit"
gc stop abc
eq "$code" 0 "exit code of stop"
called "$real stop abc"
gc run --help
eq "$code" 0 "exit code of run --help"
called "$real run --help"

new_case "the broker does not run"
rm "$FAKE_DOCKER/container"
gc run --no-repo "Fix it"
eq "$code" 1 "exit code"
eq "$(cat "$tmp/err")" "Groundcrew does not run. Start it: sh \"$repo/scripts/onboard.sh\" install" "stderr"
not_called "/usr/local/bin/groundcrew"

new_case "the installation has a module"
: > "$repo/compose.yml"
: > "$repo/compose.macos.yml"
echo "$repo/compose.yml,$repo/compose.macos.yml" > "$FAKE_DOCKER/config_files"
gc status
called "COMPOSE_FILE=$repo/compose.yml:$repo/compose.macos.yml for: $real status"
eq "$(cat "$tmp/err")" "" "stderr"

new_case "the Compose settings of a different project do not count"
: > "$repo/compose.yml"
: > "$repo/compose.macos.yml"
echo "$repo/compose.yml,$repo/compose.macos.yml" > "$FAKE_DOCKER/config_files"
COMPOSE_FILE=other.yml COMPOSE_PROJECT_NAME=other COMPOSE_PROFILES=other COMPOSE_ENV_FILES=other.env
export COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES
gc status
gc skill install
unset COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES
called "COMPOSE_FILE=$repo/compose.yml:$repo/compose.macos.yml for: $real status"
called "COMPOSE_FILE=$repo/compose.yml:$repo/compose.macos.yml for: $real report-client --cli dev --skill 3 --skill-current 3"
not_called "=other"

new_case "a compose file of the broker is not there"
echo "$repo/compose.gone.yml" > "$FAKE_DOCKER/config_files"
gc status
eq "$code" 1 "exit code"
err_has "$repo/compose.gone.yml. Set COMPOSE_FILE in $repo/.env and run the command again."

claude_skill=.claude/skills/groundcrew/SKILL.md
codex_skill=.codex/skills/groundcrew/SKILL.md

new_case "skill: install, status and show for Claude Code"
gc skill status
eq "$code" 0 "exit code of status"
eq "$out" "Claude Code: not installed
Codex: not installed" "status before the install"
gc skill install
eq "$code" 0 "exit code of install"
eq "$out" "The skill groundcrew is installed: $HOME/$claude_skill" "the output of install"
cmp -s "$repo/skills/groundcrew/SKILL.md" "$HOME/$claude_skill" || fail "the installed file is different"
for name in api.sh send.sh; do
  cmp -s "$repo/skills/groundcrew/$name" "$HOME/.claude/skills/groundcrew/$name" || fail "the installed $name is different"
  [ -x "$HOME/.claude/skills/groundcrew/$name" ] || fail "$name does not start"
done
[ ! -e "$HOME/.codex" ] || fail "the install made .codex"
called "$real report-client --cli dev --skill 3 --skill-current 3"
gc skill status
eq "$out" "Claude Code: installed
Codex: not installed" "status after the install"
echo more >> "$HOME/$claude_skill"
gc skill status
eq "$out" "Claude Code: old
Codex: not installed" "status after a change"
gc skill install
gc skill status
eq "$out" "Claude Code: installed
Codex: not installed" "status after a second install"
echo more >> "$HOME/.claude/skills/groundcrew/send.sh"
gc skill status
eq "$out" "Claude Code: old
Codex: not installed" "status with an old script"
gc skill install
# The skill of a version before the scripts.
rm "$HOME/.claude/skills/groundcrew/api.sh"
gc skill status
eq "$out" "Claude Code: old
Codex: not installed" "status with no script"
gc skill show
eq "$out" "$(cat "$repo/skills/groundcrew/SKILL.md")" "show"

new_case "skill: install for Claude Code and Codex"
mkdir "$HOME/.codex"
gc skill install
eq "$out" "The skill groundcrew is installed: $HOME/$claude_skill
The skill groundcrew is installed: $HOME/$codex_skill" "the output of install"
cmp -s "$repo/skills/groundcrew/SKILL.md" "$HOME/$codex_skill" || fail "the installed file is different"
gc skill status
eq "$out" "Claude Code: installed
Codex: installed" "status"

new_case "skill: the address of the installation"
mkdir "$HOME/.codex"
gc skill install
for program in .claude .codex; do
  eq "$(cat "$HOME/$program/skills/groundcrew/address")" "http://localhost:3200" "the address for $program with no setting"
done
echo GC_PAGE_PORT=3300 >> "$repo/.env"
gc skill status
eq "$out" "Claude Code: old
Codex: old" "status after a change of the port"
gc skill install
for program in .claude .codex; do
  eq "$(cat "$HOME/$program/skills/groundcrew/address")" "http://localhost:3300" "the address for $program"
done
gc skill status
eq "$out" "Claude Code: installed
Codex: installed" "status after a second install"
# The skill of a version before the address.
rm "$HOME/.codex/skills/groundcrew/address"
gc skill status
eq "$out" "Claude Code: installed
Codex: old" "status with no address"
[ ! -e "$repo/skills/groundcrew/address" ] || fail "the address is in the repository"

new_case "skill: the report has the version of the installed skill"
gc skill install
sed 's/^version: .*/version: 7/' "$src/skills/groundcrew/SKILL.md" > "$repo/skills/groundcrew/SKILL.md"
in_work onboard.sh cli
called "$real report-client --cli dev --skill 3 --skill-current 7"

new_case "skill: the broker does not answer the report"
echo 1 > "$FAKE_DOCKER/report_exit"
gc skill install
eq "$code" 0 "exit code of skill install"
eq "$(cat "$tmp/err")" "" "stderr of skill install"
called "$real report-client --cli dev --skill 3 --skill-current 3"
in_work onboard.sh cli
eq "$code" 0 "exit code of cli"
eq "$(cat "$tmp/err")" "" "stderr of cli"

new_case "skill: a wrong command"
for args in "skill" "skill frobnicate" "skill install more"; do
  # shellcheck disable=SC2086 # the words are arguments
  gc $args
  eq "$code" 2 "exit code of \"$args\""
  err_has "usage: groundcrew skill install | status | show"
done
[ ! -e "$HOME/.claude" ] || fail "a wrong command installed the skill"

new_case "skill: the front matter of the file"
eq "$(sed -n '1p;/^---$/=' "$repo/skills/groundcrew/SKILL.md" | head -n 2 | tr '\n' ' ')" "--- 1 " "the first line"
for line in "name: groundcrew" "description: " "version: 3"; do
  sed -n '2,/^---$/p' "$repo/skills/groundcrew/SKILL.md" | grep -q "^$line" || fail "no line \"$line\""
done

new_case "cli: \$HOME/.local/bin is in the PATH"
bin="$HOME/.local/bin"
mkdir -p "$bin" "$HOME/bin"
PATH="$HOME/bin:$bin:$PATH"
in_work onboard.sh cli
eq "$code" 0 "exit code"
eq "$out" "The command groundcrew is installed: $bin/groundcrew" "the output"
eq "$(stat -c %a "$bin/groundcrew")" 755 "the mode"
eq "$(cat "$bin/groundcrew")" "#!/bin/sh
exec sh \"$repo/scripts/groundcrew\" \"\$@\"" "the launcher"
called "$real report-client --cli dev --skill  --skill-current 3"
touch -d "2001-02-03 04:05:06" "$bin/groundcrew"
time_before="$(stat -c %Y "$bin/groundcrew")"
in_work onboard.sh cli
eq "$out" "The command groundcrew is installed: $bin/groundcrew" "the output of the second run"
eq "$(stat -c %Y "$bin/groundcrew")" "$time_before" "the file time after the second run"
# The launcher works from the folder of the person.
with_origin git@github.com:octo/app.git
(cd "$work" && groundcrew run "Fix it" 2>/dev/null)
called "$real run --repo octo/app --ref $head Fix it"

# shellcheck disable=SC2016 # the characters are a part of the name
new_case "cli: special characters in the path of Groundcrew" 'a "b" $HOME `id` \d'
mkdir -p "$HOME/bin"
PATH="$HOME/bin:$PATH"
in_work onboard.sh cli
eq "$code" 0 "exit code"
out="$(cd "$work" && groundcrew skill show 2>&1)"
eq "$out" "$(cat "$repo/skills/groundcrew/SKILL.md")" "the output through the launcher"

new_case "cli: the report has the commit of Groundcrew"
git -C "$repo" init -q
git -C "$repo" commit -q --allow-empty -m one
in_work onboard.sh cli
called "$real report-client --cli $(git -C "$repo" rev-parse --short HEAD) --skill  --skill-current 3"

new_case "cli: only \$HOME/bin is in the PATH"
mkdir -p "$HOME/.local/bin" "$HOME/bin"
PATH="$HOME/bin:$PATH"
in_work onboard.sh cli
eq "$out" "The command groundcrew is installed: $HOME/bin/groundcrew" "the output"

# /usr/local/bin is in the PATH of the container, and root can write there.
new_case "cli: /usr/local/bin"
in_work onboard.sh cli
eq "$out" "The command groundcrew is installed: /usr/local/bin/groundcrew" "the output"
rm -f /usr/local/bin/groundcrew

new_case "cli: no folder fits"
PATH="$tmp/bin:/usr/bin:/bin"
in_work onboard.sh cli
eq "$code" 0 "exit code"
eq "$out" "The folder of the command is not in your PATH. Run this line, and add it to the start file of your shell:
export PATH=\"\$HOME/.local/bin:\$PATH\"
The command groundcrew is installed: $HOME/.local/bin/groundcrew" "the output"
[ -x "$HOME/.local/bin/groundcrew" ] || fail "no launcher"

new_case "cli: \$HOME/.local/bin is in the PATH and is not there"
PATH="$tmp/bin:/usr/bin:/bin:$HOME/.local/bin"
in_work onboard.sh cli
eq "$out" "The command groundcrew is installed: $HOME/.local/bin/groundcrew" "the output"

new_case "cli: a different program with the name groundcrew"
mkdir -p "$HOME/bin"
PATH="$HOME/bin:$PATH"
echo "a different program" > "$HOME/bin/groundcrew"
in_work onboard.sh cli
eq "$code" 1 "exit code"
err_has "$HOME/bin/groundcrew is a different program."
eq "$(cat "$HOME/bin/groundcrew")" "a different program" "the file"

new_case "cli: a launcher of a different copy of Groundcrew"
mkdir -p "$HOME/bin"
PATH="$HOME/bin:$PATH"
printf '#!/bin/sh\nexec sh "/old/scripts/groundcrew" "$@"\n' > "$HOME/bin/groundcrew"
in_work onboard.sh cli
eq "$code" 0 "exit code"
grep -qF "$repo/scripts/groundcrew" "$HOME/bin/groundcrew" || fail "the old launcher stays"

new_case "cli: usage"
in_work onboard.sh cli more
eq "$code" 2 "exit code"

new_case "the installation of a repository: the commands work from each folder"
echo "http://localhost:3200/#link=abc" > "$FAKE_DOCKER/link"
gc open
eq "$code" 0 "exit code of open"
eq "$out" "http://localhost:3200/#link=abc" "the output of open"
gc platform list
eq "$code" 0 "exit code of platform list"
eq "$out" "multica	Multica	not added" "the output of platform list"
gc logs multica-agent
eq "$code" 0 "exit code of logs"
eq "$out" "broker log line" "the output of logs"
called "compose logs --no-color --tail 200 multica-agent"
gc logs
called "compose logs --no-color --tail 200 broker"
gc mac-join Bad_Name
eq "$code" 2 "exit code of a wrong mac-join"
for word in install update wait cli; do
  gc "$word" --wrong
  eq "$code" 2 "exit code of a wrong $word"
  err_has "usage: sh scripts/onboard.sh install"
done
gc help
err_has "groundcrew open "
err_has "groundcrew platform list"

new_case "open: the broker does not run"
rm "$FAKE_DOCKER/container"
gc open
eq "$code" 1 "exit code"
err_has "Groundcrew does not run."

if [ "$fails" -gt 0 ]; then
  echo "groundcrew_test: $fails check(s) failed in $cases cases"
  exit 1
fi
echo "groundcrew_test: all $cases cases passed"
