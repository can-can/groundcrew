#!/bin/sh
#
# release.sh VERSION [images | join]: builds the images of a version for the two types
# of computers, sends them to the registry, and writes the folder release/:
#
#   release.env   the version and the address of the setup image. An installation
#                 reads it, so this file makes the version the newest one
#   install.sh    the first command of a person
#   agent.md      the guide for a coding agent
#
# release.sh --checksums prints the input checksums of the reusable images (execd,
# relay, artifacts) for the current directory, without Docker.
#
# Nobody gets the version before you publish it: sign release.env, publish the
# release assets, and move the tag "latest" using the digest inside the signed
# release.env.
#
# The setup image has the addresses of all other images. The script builds from the
# last commit, and not from changed files. It needs git, and Docker with the
# containerd image store (new engines have it). First sign in to the registry:
# docker login ghcr.io
#
#   GC_REGISTRY        where the images go (default: ghcr.io/can-can)
#   GC_ADDRESS         the name of the registry in the addresses, when an installation
#                      reaches it with a different name (for tests)
#   GC_PLATFORMS       default: linux/amd64,linux/arm64
#   GC_BUILDER         a builder of "docker buildx", for example one with limits
#   GC_DIGESTS_DIR     folder for passing immutable digests between images and join
#   GC_PREV_IMAGES_ENV images.env from the previous verified signed setup image
#   GC_PREV_CHECKSUMS  input checksums from the previous verified signed commit
#   GC_RELEASE_NOTE    short release note for the portal (GC_NOTE)
#   GC_FIXED           first release that fixes a security issue (GC_FIXED)
#   GC_MANUAL_BELOW    versions below this require human decision (GC_MANUAL_BELOW)
#   GC_DECIDE_NOTE     short note explaining what to do before updating (GC_DECIDE_NOTE)
#
# A computer builds slowly for a different type of computer. So the workflow Release
# does it in two steps:
#
#   images   on a machine of each type, with GC_PLATFORMS=<its type>: builds the images of
#            this type, writes their digests into GC_DIGESTS_DIR, and stops
#   join     then on one machine: makes one address of those immutable digests, and does
#            all the rest
set -eu

cd "$(dirname "$0")/.."

if [ "${1:-}" = --checksums ] && [ $# -eq 1 ]; then
  echo "GC_INPUTS_EXECD=$(sh scripts/build-execd.sh --checksum)"
  echo "GC_INPUTS_RELAY=$(sh scripts/build-relay.sh --checksum)"
  echo "GC_INPUTS_ARTIFACTS=$(sh scripts/build-artifacts.sh --checksum)"
  exit 0
fi

version="${1:-}" step="${2:-all}"
case "$step" in all | images | join) ;; *) version="" ;; esac
if [ $# -gt 2 ] || ! printf '%s\n' "$version" | grep -qxE '(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)'; then
  echo "usage: sh scripts/release.sh VERSION [images | join] (for example 0.1.0)" >&2
  exit 2
fi
registry="${GC_REGISTRY:-ghcr.io/can-can}"
address="${GC_ADDRESS:-$registry}"
platforms="${GC_PLATFORMS:-linux/amd64,linux/arm64}"
out="$PWD/release"

abs_path() {
  case "$1" in
    "") printf '' ;;
    /*) printf '%s' "$1" ;;
    *) printf '%s/%s' "$PWD" "$1" ;;
  esac
}
digests_dir="$(abs_path "${GC_DIGESTS_DIR:-}")"
prev_images="$(abs_path "${GC_PREV_IMAGES_ENV:-}")"
prev_checksums="$(abs_path "${GC_PREV_CHECKSUMS:-}")"
[ -z "$digests_dir" ] || mkdir -p "$digests_dir"

# suffix prints the end of the tags for the types of computers $1: -linux-arm64
suffix() { printf -- '-%s' "$1" | tr ',/' '--'; }
own=""
[ "$step" != images ] || own="$(suffix "$platforms")"
[ -z "$(git status --porcelain)" ] || echo "Changes that are not committed are not in this version." >&2

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
mkdir "$tmp/src" "$tmp/logs"
git archive HEAD | tar -x -C "$tmp/src"
cd "$tmp/src"

buildx() { command="$1"; shift; docker buildx "$command" ${GC_BUILDER:+--builder "$GC_BUILDER"} "$@"; }

valid_digest() { printf '%s\n' "$1" | grep -qxE 'sha256:[0-9a-f]{64}'; }

save_digest() {
  [ -n "$digests_dir" ] || return 0
  printf '%s\n' "$2" > "$digests_dir/$1"
}

# join gives the images of all types of computers the one address $1:$3. When
# GC_DIGESTS_DIR is set, each part is referenced by its immutable digest instead of
# a mutable tag.
join() {
  parts=""
  for p in $(echo "$platforms" | tr , ' '); do
    if [ -n "$digests_dir" ]; then
      dfile="$digests_dir/$1$(suffix "$p").digest"
      [ -f "$dfile" ] || { echo "release: missing digest file $dfile" >&2; return 1; }
      d="$(tr -d '\r\n' < "$dfile")"
      valid_digest "$d" || { echo "release: invalid digest in $dfile: $d" >&2; return 1; }
      parts="$parts $registry/$1@$d"
    else
      parts="$parts $registry/$1:$2$(suffix "$p")"
    fi
  done
  # shellcheck disable=SC2086
  buildx imagetools create -t "$registry/$1:$3" $parts
  echo "{\"containerimage.digest\": \"$(buildx imagetools inspect "$registry/$1:$3" --format '{{.Manifest.Digest}}')\"}" > "$tmp/$1.json"
}

digest() { sed -n 's/.*"containerimage.digest": *"\(sha256:[0-9a-f]*\)".*/\1/p' "$tmp/$1.json"; }

# publish builds the image $1 and sends it to the registry. The rest is for the
# build. The digest is in $tmp/$1.json.
publish() {
  name="$1"
  shift
  if [ "$step" = join ] && [ "$name" != groundcrew ]; then
    join "$name" "$version" "$version"
    return
  fi
  buildx build --platform "$platforms" --provenance=false --push --metadata-file "$tmp/$name.json" \
    -t "$registry/$name:$version$own" --label "org.opencontainers.image.version=$version" \
    --label org.opencontainers.image.source=https://github.com/can-can/groundcrew "$@"
  if [ "$step" = images ]; then
    d="$(digest "$name")"
    valid_digest "$d" || { echo "release: missing digest for $name" >&2; return 1; }
    save_digest "$name$own.digest" "$d"
  fi
}

# reused_digest prints the immutable digest of image $1 from the previous verified
# signed release when its input checksum ($2) matches the previous verified commit.
# It never inspects mutable registry tags.
reused_digest() {
  [ -n "$prev_images" ] && [ -f "$prev_images" ] && [ -n "$prev_checksums" ] && [ -f "$prev_checksums" ] || return 1
  key="$(printf '%s' "${1#groundcrew-}" | tr 'a-z-' 'A-Z_')"
  prev_sum="$(sed -n "s/^GC_INPUTS_${key}=//p" "$prev_checksums" | head -n 1)"
  [ -n "$prev_sum" ] && [ "$prev_sum" = "$2" ] || return 1
  prev_ref="$(sed -n "s/^GC_IMAGE_${key}=//p" "$prev_images" | head -n 1)"
  case "$prev_ref" in *@sha256:*) ;; *) return 1 ;; esac
  prev_dig="sha256:${prev_ref##*@sha256:}"
  valid_digest "$prev_dig" || return 1
  found="$(buildx imagetools inspect "$registry/$1@$prev_dig" --format '{{.Manifest.Digest}}' 2>/dev/null)" || return 1
  [ "$found" = "$prev_dig" ] || return 1
  printf '%s\n' "$prev_dig"
}

# publish_changed is publish for an image that stays in an update when its inputs are
# the same. A relay with a new address would start again, and it holds the requests of
# the agents in an update. $2 is the script that knows the checksum of the inputs.
publish_changed() {
  name="$1"
  checksum="$(sh "$2" --checksum)"
  shift 2
  if [ "$step" = join ] && [ -n "$digests_dir" ] && [ -f "$digests_dir/$name.reused" ]; then
    prev_dig="$(tr -d '\r\n' < "$digests_dir/$name.reused")"
    valid_digest "$prev_dig" || { echo "release: invalid reused digest for $name" >&2; return 1; }
    echo "{\"containerimage.digest\": \"$prev_dig\"}" > "$tmp/$name.json"
    echo "The inputs are unchanged; reusing verified digest $prev_dig."
    return
  fi
  if prev_dig="$(reused_digest "$name" "$checksum")"; then
    echo "{\"containerimage.digest\": \"$prev_dig\"}" > "$tmp/$name.json"
    if [ "$step" = images ]; then save_digest "$name.reused" "$prev_dig"; fi
    echo "The inputs are unchanged; reusing verified digest $prev_dig."
    return
  fi
  if [ "$step" = join ]; then
    join "$name" "$version" "$version"
    return
  fi
  buildx build --platform "$platforms" --provenance=false --push --metadata-file "$tmp/$name.json" \
    -t "$registry/$name:$version$own" --label "org.opencontainers.image.version=$version" \
    --label org.opencontainers.image.source=https://github.com/can-can/groundcrew "$@"
  if [ "$step" = images ]; then
    d="$(digest "$name")"
    valid_digest "$d" || { echo "release: missing digest for $name" >&2; return 1; }
    save_digest "$name$own.digest" "$d"
  fi
}

# part runs the command $1 for the image $2 in the background, with its own log.
part() { ("$@" > "$tmp/logs/$2" 2>&1 && echo "$2: $(($(date +%s) - begin)) s" || touch "$tmp/logs/$2.failed") & }
begin="$(date +%s)"

echo "== The images of $version for $platforms =="
if [ "$step" != join ] && ! reused_digest groundcrew-execd "$(sh scripts/build-execd.sh --checksum)" >/dev/null; then
  mkdir "$tmp/execd"
  sh scripts/build-execd.sh --source > "$tmp/execd.tar"
  tar -x -C "$tmp/execd" -f "$tmp/execd.tar"
  # build-execd.sh gives the same source to Docker as a tar stream, and Docker does not
  # read this file then. It keeps the license files out of the build.
  rm "$tmp/execd/components/execd/Dockerfile.dockerignore"
fi
part publish_changed groundcrew-execd scripts/build-execd.sh -f "$tmp/execd/components/execd/Dockerfile" "$tmp/execd"
part publish_changed groundcrew-relay scripts/build-relay.sh -f relay.Dockerfile .
part publish groundcrew-broker --build-arg "BROKER_VERSION=$version" -f broker.Dockerfile .
part publish_changed groundcrew-artifacts scripts/build-artifacts.sh -f artifacts.Dockerfile .
part publish groundcrew-github-issues -f adapters/github-issues/Dockerfile .
part publish groundcrew-multica -f adapters/multica/Dockerfile .
part publish groundcrew-sandbox --target public -f sandbox.Dockerfile .
wait
for log in "$tmp"/logs/*.failed; do
  [ -f "$log" ] || continue
  log="${log%.failed}"
  echo "release: the build of ${log##*/} failed:" >&2
  tail -n 30 "$log" >&2
  failed=1
done
[ -z "${failed:-}" ] || exit 1
[ "$step" != images ] || exit 0

echo "== The setup image =="
{
  echo "GC_VERSION=$version"
  for name in broker relay artifacts execd sandbox github-issues multica; do
    printf 'GC_IMAGE_%s=%s\n' "$(printf %s "$name" | tr 'a-z-' 'A-Z_')" "$address/groundcrew-$name@$(digest "groundcrew-$name")"
  done
} > images.env

buildx build --target engine --load -q -t groundcrew-release-tools -f setup.Dockerfile . >/dev/null
jq_() { docker run --rm -i --network none --entrypoint jq groundcrew-release-tools "$@"; }

# layers prints "ARCH ADDRESS LAYER BYTES" for each layer of the image $1, which
# has the address $2 in an installation. The download shows its progress with it.
layers() {
  raw="$(buildx imagetools inspect --raw "$1")"
  if printf '%s' "$raw" | jq_ -e .manifests >/dev/null; then
    printf '%s' "$raw" | jq_ -r '.manifests[] | select(.platform.os == "linux" and (.platform.architecture == "amd64" or .platform.architecture == "arm64")) | .platform.architecture + " " + .digest' |
      while read -r arch digest; do
        buildx imagetools inspect --raw "${1%@*}@$digest" </dev/null | jq_ -r --arg a "$arch" --arg i "$2" '.layers[] | "\($a) \($i) \(.digest[7:19]) \(.size)"'
      done
  else
    printf '%s' "$raw" | jq_ -r --arg a "${platforms##*/}" --arg i "$2" '.layers[] | "\($a) \($i) \(.digest[7:19]) \(.size)"'
  fi
}
{
  sed -n 's/^GC_IMAGE_[A-Z_]*=//p' images.env | while IFS= read -r image; do
    layers "$registry/${image##*/}" "$image" </dev/null
  done
  # The official images of the other services.
  sed -n 's/.*image[: =]*"*\([a-z0-9./-]*@sha256:[0-9a-f]*\).*/\1/p' compose.yml compose.tunnel.yml opensandbox/sandbox.toml | sort -u | while IFS= read -r image; do
    layers "$image" "$image" </dev/null
  done
} > layers.txt
[ "$(grep -c . layers.txt)" -gt 20 ] || { echo "release: the list of the layers is not complete" >&2; exit 1; }

mkdir -p tree/scripts tree/opensandbox tree/adapters/github-issues tree/adapters/multica tree/skills
mv images.env layers.txt tree/
cp compose.yml compose.tunnel.yml LICENSE NOTICE tree/
cp opensandbox/sandbox.toml tree/opensandbox/
cp adapters/github-issues/compose.yml adapters/github-issues/manifest.json tree/adapters/github-issues/
cp adapters/multica/compose.yml adapters/multica/manifest.json adapters/multica/update.sh tree/adapters/multica/
cp -R skills/groundcrew tree/skills/
for f in groundcrew onboard.sh lib.sh lib-host.sh lib-update.sh lib-unlock.sh lib-platform.sh lib-tunnel.sh lib-release.sh lib-programs.sh lib-helper.sh setup.sh programs.sh programs.txt tested-engines.txt; do
  cp "scripts/$f" tree/scripts/
done
rm .dockerignore
publish groundcrew --label groundcrew.setup=1 -f setup.Dockerfile . > "$tmp/logs/groundcrew" 2>&1 ||
  { tail -n 30 "$tmp/logs/groundcrew" >&2; echo "release: the build of the setup image failed" >&2; exit 1; }

setup_digest="$(digest groundcrew)"
rm -rf "$out"
mkdir -p "$out"
printf 'GC_VERSION=%s\nGC_SETUP_IMAGE=%s\n' "$version" "$address/groundcrew@$setup_digest" > "$out/release.env"
cp install/install.sh install/agent.md "$out/"
cp -R tree "$out/tree"
echo "Version $version is in the registry. The files for the website: $out"
if [ -n "${GC_RELEASE_NOTE:-}" ]; then printf 'GC_NOTE=%s\n' "$(printf %s "$GC_RELEASE_NOTE" | tr '\r\n' ' ' | cut -c 1-160)" >> "$out/release.env"; fi
if [ -n "${GC_FIXED:-}" ]; then
  printf '%s\n' "$GC_FIXED" | grep -qxE '(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)' || exit 1
  echo "GC_FIXED=$GC_FIXED" >> "$out/release.env"
fi
if [ -n "${GC_MANUAL_BELOW:-}" ]; then
  printf '%s\n' "$GC_MANUAL_BELOW" | grep -qxE '(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)' || exit 1
  echo "GC_MANUAL_BELOW=$GC_MANUAL_BELOW" >> "$out/release.env"
fi
if [ -n "${GC_DECIDE_NOTE:-}" ]; then printf 'GC_DECIDE_NOTE=%s\n' "$(printf %s "$GC_DECIDE_NOTE" | tr '\r\n' ' ' | cut -c 1-160)" >> "$out/release.env"; fi
echo "To make it the newest one, publish the files, and run: docker buildx imagetools create -t $registry/groundcrew:latest $registry/groundcrew@$setup_digest"
