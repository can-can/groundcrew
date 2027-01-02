#!/bin/sh
# gh in a sandbox. When the broker keeps the GitHub token (the run has GC_GH_PROXY and
# GC_GH_CA), gh sends its requests through the GitHub proxy of the broker, and trusts the
# CA of that proxy. The user name of the proxy address is the repository of the command:
# the broker selects the GitHub account with it, when the request itself has no name.
if [ -n "${GC_GH_PROXY:-}" ] && [ -n "${GC_GH_CA:-}" ]; then
  repo=${GH_REPO:-} next= text=
  for a in "$@"; do
    if [ -n "$next" ]; then repo=$a next=; continue; fi
    if [ -n "$text" ]; then text=; continue; fi
    case $a in
      --) break ;;
      -R | --repo) next=1 ;;
      -t | --title | -b | --body) text=1 ;; # the next one is a text
      -R=* | --repo=*) repo=${a#*=} ;;
      -R?*) repo=${a#-R} ;;
    esac
  done
  [ -n "$repo" ] || repo=$(git remote get-url origin 2>/dev/null)
  repo=${repo%/} repo=${repo%.git}
  case $repo in
    git@github.com:*) repo=${repo#*:} ;;
    *://*) repo=${repo#*://} repo=${repo#*/} ;;
    github.com/*) repo=${repo#*/} ;;
  esac
  proxy=$GC_GH_PROXY
  case $repo in
    *[!A-Za-z0-9._/-]* | */*/* | /* | */) ;;
    */*) proxy=$(printf '%s' "$proxy" | sed "s|^\([a-z]*://\)[^:/@]*:|\1${repo%/*}%2F${repo#*/}:|") ;;
  esac
  export HTTPS_PROXY="$proxy" https_proxy="$proxy" SSL_CERT_FILE="$GC_GH_CA" NO_PROXY= no_proxy=
fi
# A GitHub token cannot read checks (a GitHub App can). For the commands that read them,
# gh-checks runs the real gh, and helps only when GitHub refuses the token.
case " $* " in
  *" pr checks "* | *" pr view "* | *" pr status "* | *statusCheckRollup* | *" api "*/check-runs* | *" api "*/check-suites*)
    exec "${GC_GH_CHECKS:-/usr/local/libexec/gh-checks}" "$@" ;;
esac
exec "${GC_GH_REAL:-/usr/local/libexec/gh}" "$@"
