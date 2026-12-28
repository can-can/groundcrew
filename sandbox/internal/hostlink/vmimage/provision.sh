#!/bin/bash
#
# provision.sh: runs INSIDE the build VM of the image. build-image.sh sends it
# through "tart exec", two times, with a VM restart between them. Do not run
# it on the Mac itself.
#
#   provision.sh provision <formulae> <maestro version> <maestro sha256> <platforms>
#   provision.sh check     <formulae> <maestro version>
#
# An argument "-" is an empty value. The versions are in config.env.
#
# It adds what a macOS job needs on top of the source image: git and gh (a
# job gets its repository with the GitHub token of that job), the build and
# test tools, and a shell environment with no update checks and no telemetry.
# It puts no key and no token in the image.
set -euo pipefail
PHASE="${1:-}"
val() { if [ "${1:--}" = - ]; then printf ''; else printf '%s' "$1"; fi; }
FORMULAE="$(val "${2:-}")"
MAESTRO_VERSION="$(val "${3:-}")"
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
export HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_ANALYTICS=1
ENVFILE="$HOME/.groundcrew-env"

# The program names of the formulae that do not have the name of the formula.
prog() {
  case "$1" in
    ripgrep) echo rg ;;
    openjdk*) echo java ;;
    node@*) echo node ;;
    *) echo "$1" ;;
  esac
}

if [ "$PHASE" = provision ]; then
  MAESTRO_SHA256="$(val "${4:-}")"
  PLATFORMS="$(val "${5:-}")"
  sudo -n true || { echo "error: the user in the VM cannot use sudo with no password" >&2; exit 1; }
  command -v brew >/dev/null 2>&1 || { echo "error: the source image has no Homebrew" >&2; exit 1; }
  xcodebuild -version >/dev/null 2>&1 || { echo "error: the source image has no Xcode" >&2; exit 1; }
  TMP="$(mktemp -d)"
  trap 'rm -rf "$TMP"' EXIT

  if [ -n "$FORMULAE" ]; then
    echo "== Homebrew formulae: $FORMULAE"
    # FORMULAE is a list of words.
    # shellcheck disable=SC2086
    brew install --quiet $FORMULAE
  fi

  if [ -n "$MAESTRO_VERSION" ]; then
    echo "== Maestro $MAESTRO_VERSION"
    curl -fsSL -o "$TMP/maestro.zip" "https://github.com/mobile-dev-inc/Maestro/releases/download/cli-${MAESTRO_VERSION}/maestro.zip"
    if [ -n "$MAESTRO_SHA256" ]; then
      echo "${MAESTRO_SHA256}  $TMP/maestro.zip" | shasum -a 256 -c -
    else
      echo "   NOTE: no MAESTRO_SHA256, so the file is not checked"
    fi
    rm -rf "$HOME/.maestro"
    mkdir -p "$HOME/.maestro"
    unzip -q "$TMP/maestro.zip" -d "$TMP/unzip"
    # The archive has one top folder "maestro" with bin/ and lib/.
    cp -R "$TMP/unzip/maestro/." "$HOME/.maestro/"
    [ -x "$HOME/.maestro/bin/maestro" ] || { echo "error: the Maestro archive has no bin/maestro" >&2; exit 1; }
  fi

  for p in $PLATFORMS; do
    echo "== Simulator runtime: $p"
    xcodebuild -downloadPlatform "$p"
  done

  echo "== git uses gh (the GH_TOKEN of the job) for github.com"
  gh="$(command -v gh)" || { echo "error: no gh program; keep gh in BREW_FORMULAE" >&2; exit 1; }
  git config --global --replace-all credential.https://github.com.helper ''
  git config --global --add credential.https://github.com.helper "!$gh auth git-credential"

  echo "== shell environment"
  # A job runs its command with "bash -lc"; zsh is the shell of a person.
  # The two shells read the same file.
  cat > "$ENVFILE" <<'ENV'
# Groundcrew: environment of the macOS jobs (made by provision.sh of the VM image).
export PATH="/opt/homebrew/bin:/opt/homebrew/sbin:$HOME/.maestro/bin:/usr/local/bin:$PATH"
export HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_ANALYTICS=1
export GH_TELEMETRY=false GH_NO_UPDATE_NOTIFIER=1 NPM_CONFIG_UPDATE_NOTIFIER=false
export DO_NOT_TRACK=1 MAESTRO_CLI_NO_ANALYTICS=1
ENV
  # Homebrew does not put a JDK with a version in the PATH.
  for j in /opt/homebrew/opt/openjdk*/libexec/openjdk.jdk/Contents/Home; do
    [ -x "$j/bin/java" ] || continue
    # shellcheck disable=SC2016
    printf 'export JAVA_HOME="%s"\nexport PATH="$JAVA_HOME/bin:$PATH"\n' "$j" >> "$ENVFILE"
    break
  done
  # shellcheck disable=SC2016
  line='[ -f "$HOME/.groundcrew-env" ] && . "$HOME/.groundcrew-env"'
  rcs="$HOME/.zshenv $HOME/.profile"
  # bash reads .bash_profile and not .profile when the first one is there.
  [ ! -f "$HOME/.bash_profile" ] || rcs="$rcs $HOME/.bash_profile"
  for rc in $rcs; do
    grep -qF '.groundcrew-env' "$rc" 2>/dev/null || printf '%s\n' "$line" >> "$rc"
  done

  echo "== clean up"
  brew cleanup --prune=all >/dev/null 2>&1 || true
  echo "== provision done; build-image.sh starts the VM again and runs the checks"
  exit 0
fi

[ "$PHASE" = check ] || { echo "usage: provision.sh provision|check ... (see the top of the file)" >&2; exit 2; }
echo "== checks (in the shell of a job: bash -lc)"
fail=""
tools="git gh xcodebuild xcrun"
for f in $FORMULAE; do tools="$tools $(prog "$f")"; done
[ -z "$MAESTRO_VERSION" ] || tools="$tools maestro"
for t in $tools; do
  start=:
  # The java of macOS is there also with no JDK, and it only prints a message.
  case "$t" in java) start="java -version" ;; maestro) start="maestro --version" ;; esac
  if p="$(/bin/bash -lc "command -v $t && $start >/dev/null 2>&1" 2>/dev/null)" && [ -n "$p" ]; then
    printf '  %-12s %s\n' "$t" "$p"
  else
    printf '  %-12s %s\n' "$t" MISSING
    fail="$fail $t"
  fi
done
sw_vers | sed 's/^/  /'
xcodebuild -version | sed 's/^/  /'
echo "  Simulator runtimes:"
xcrun simctl list runtimes | sed 's/^/    /'
helper="$(git config --global --get-all credential.https://github.com.helper || true)"
case "$helper" in
  *"auth git-credential"*) ;;
  *) echo "error: git has no gh credential helper" >&2; fail="$fail git-helper" ;;
esac
df -h "$HOME" | tail -1 | sed 's/^/  disk: /'
[ -z "$fail" ] || { echo "error: a check failed:$fail" >&2; exit 1; }
echo "== checks done"
