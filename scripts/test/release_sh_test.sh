#!/bin/sh
#
# release_sh_test.sh: tests scripts/release.sh without Docker:
#   - --checksums prints input checksums of reusable images
#   - verified previous release reuse (GC_PREV_IMAGES_ENV + GC_PREV_CHECKSUMS)
#     uses exact digests without inspecting mutable inputs-* tags or calling
#     build-execd.sh --source
#   - two-step images + join passes immutable digests via GC_DIGESTS_DIR
#   - GC_MANUAL_BELOW, GC_DECIDE_NOTE, GC_RELEASE_NOTE, GC_FIXED are written
#     to release/release.env and validated
set -eu

src="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fails=0 cases=0 case_name=""
fail() { fails=$((fails + 1)); echo "FAIL $case_name: $1"; }
eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }
has() { grep -qF -- "$1" "$2" || fail "missing \"$1\" in $2"; }
has_not() { ! grep -qF -- "$1" "$2" || fail "unexpected \"$1\" in $2"; }

# Build a minimal git repo fixture containing scripts/release.sh and stub files.
repo="$tmp/repo"
mkdir -p "$repo/scripts" "$repo/opensandbox" "$repo/adapters/github-issues" "$repo/adapters/multica" "$repo/skills/groundcrew" "$repo/install"
cp "$src/scripts/release.sh" "$repo/scripts/"
for f in groundcrew onboard.sh lib.sh lib-host.sh lib-update.sh lib-unlock.sh lib-platform.sh lib-tunnel.sh lib-release.sh lib-programs.sh lib-helper.sh setup.sh programs.sh programs.txt tested-engines.txt; do
  echo "# stub $f" > "$repo/scripts/$f"
done
for s in execd relay artifacts; do
  cat > "$repo/scripts/build-$s.sh" <<END
#!/bin/sh
if [ "\${1:-}" = --checksum ]; then echo "sum-$s-v1"; exit 0; fi
if [ "\${1:-}" = --source ]; then
  echo "called build-$s --source" >> "\$FAKE_LOG"
  d="\$(mktemp -d)"
  mkdir -p "\$d/components/execd"
  echo "FROM scratch" > "\$d/components/execd/Dockerfile"
  : > "\$d/components/execd/Dockerfile.dockerignore"
  tar -c -C "\$d" .
  rm -rf "\$d"
  exit 0
fi
END
  chmod 0755 "$repo/scripts/build-$s.sh"
done
cat > "$repo/compose.yml" <<'END'
services:
  opensandbox-server:
    image: opensandbox/server@sha256:1111111111111111111111111111111111111111111111111111111111111111
END
cat > "$repo/compose.tunnel.yml" <<'END'
services:
  tunnel:
    image: cloudflare/cloudflared@sha256:3333333333333333333333333333333333333333333333333333333333333333
END
cat > "$repo/opensandbox/sandbox.toml" <<'END'
image = "opensandbox/egress@sha256:2222222222222222222222222222222222222222222222222222222222222222"
END
echo "stub" > "$repo/LICENSE"
echo "stub" > "$repo/NOTICE"
echo "stub" > "$repo/.dockerignore"
echo "stub" > "$repo/adapters/github-issues/compose.yml"
echo "{}" > "$repo/adapters/github-issues/manifest.json"
echo "stub" > "$repo/adapters/multica/compose.yml"
echo "{}" > "$repo/adapters/multica/manifest.json"
echo "stub" > "$repo/adapters/multica/update.sh"
echo "stub" > "$repo/skills/groundcrew/SKILL.md"
echo "#!/bin/sh" > "$repo/install/install.sh"
echo "# agent" > "$repo/install/agent.md"
(
  cd "$repo"
  git init -q -b main
  git config user.name test
  git config user.email test@example.com
  git add -A
  git commit -q -m init
)

# Fake docker binary that records calls and returns deterministic digests and layers.
mkdir "$tmp/bin"
cat > "$tmp/bin/docker" <<'END'
#!/bin/sh
set -eu
echo "docker $*" >> "$FAKE_LOG"
case "$1" in
  buildx)
    shift
    [ "${1:-}" != --builder ] || shift 2
    sub="$1"; shift
    case "$sub" in
      build)
        meta="" tag=""
        while [ $# -gt 0 ]; do
          case "$1" in
            --metadata-file) meta="$2"; shift 2 ;;
            -t) tag="$2"; shift 2 ;;
            *) shift ;;
          esac
        done
        if [ -n "$meta" ]; then
          d="sha256:$(printf '%s' "$tag" | sha256sum | cut -d ' ' -f 1)"
          printf '{"containerimage.digest": "%s"}\n' "$d" > "$meta"
        fi
        ;;
      imagetools)
        op="$1"; shift
        case "$op" in
          create)
            ;;
          inspect)
            raw=0
            target=""
            for a in "$@"; do
              case "$a" in
                --raw) raw=1 ;;
                --format | '{{.Manifest.Digest}}') ;;
                *) [ -n "$target" ] || target="$a" ;;
              esac
            done
            if [ "$raw" = 1 ]; then
              printf '{"layers":['
              i=1
              while [ "$i" -le 5 ]; do
                [ "$i" = 1 ] || printf ','
                printf '{"digest":"sha256:%012d%052d","size":100}' "$i" 0
                i=$((i + 1))
              done
              printf ']}\n'
            else
              case "$target" in
                *@sha256:*) printf 'sha256:%s\n' "${target##*@sha256:}" ;;
                *) printf 'sha256:%s\n' "$(printf '%s' "$target" | sha256sum | cut -d ' ' -f 1)" ;;
              esac
            fi
            ;;
        esac
        ;;
    esac
    ;;
  run)
    # Stub for jq_ inside release.sh: output 4 layer lines per call (x9 images = 36 > 20).
    for a in "$@"; do
      [ "$a" != "-e" ] || exit 1
    done
    i=1
    while [ "$i" -le 4 ]; do
      echo "amd64 registry/img 00000000000$i 100"
      i=$((i + 1))
    done
    ;;
esac
END
chmod 0755 "$tmp/bin/docker"
PATH="$tmp/bin:$PATH"
export PATH

FAKE_LOG="$tmp/fake.log"
export FAKE_LOG

# Case 1: --checksums
case_name="--checksums prints input checksums"
cases=$((cases + 1))
out="$(sh "$repo/scripts/release.sh" --checksums)"
printf '%s\n' "$out" > "$tmp/sums.env"
has "GC_INPUTS_EXECD=sum-execd-v1" "$tmp/sums.env"
has "GC_INPUTS_RELAY=sum-relay-v1" "$tmp/sums.env"
has "GC_INPUTS_ARTIFACTS=sum-artifacts-v1" "$tmp/sums.env"

# Case 2: verified previous release reuse + two-step images/join with GC_DIGESTS_DIR
case_name="verified prev reuse and immutable digest passing"
cases=$((cases + 1))
: > "$FAKE_LOG"
dig_execd="sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
dig_relay="sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
dig_art="sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
cat > "$tmp/prev-images.env" <<END
GC_VERSION=0.1.0
GC_IMAGE_EXECD=ghcr.io/can-can/groundcrew-execd@$dig_execd
GC_IMAGE_RELAY=ghcr.io/can-can/groundcrew-relay@$dig_relay
GC_IMAGE_ARTIFACTS=ghcr.io/can-can/groundcrew-artifacts@$dig_art
END
cat > "$tmp/prev-sums.env" <<'END'
GC_INPUTS_EXECD=sum-execd-v1
GC_INPUTS_RELAY=sum-relay-v1
GC_INPUTS_ARTIFACTS=sum-artifacts-v1
END
digests_dir="$tmp/digests"
GC_PLATFORMS=linux/amd64 GC_DIGESTS_DIR="$digests_dir" \
  GC_PREV_IMAGES_ENV="$tmp/prev-images.env" GC_PREV_CHECKSUMS="$tmp/prev-sums.env" \
  sh "$repo/scripts/release.sh" 0.2.0 images > "$tmp/img-amd64.out" 2>&1
GC_PLATFORMS=linux/arm64 GC_DIGESTS_DIR="$digests_dir" \
  GC_PREV_IMAGES_ENV="$tmp/prev-images.env" GC_PREV_CHECKSUMS="$tmp/prev-sums.env" \
  sh "$repo/scripts/release.sh" 0.2.0 images > "$tmp/img-arm64.out" 2>&1

[ -f "$digests_dir/groundcrew-broker-linux-amd64.digest" ] || fail "missing broker amd64 digest file"
[ -f "$digests_dir/groundcrew-broker-linux-arm64.digest" ] || fail "missing broker arm64 digest file"
eq "$(cat "$digests_dir/groundcrew-execd.reused")" "$dig_execd" "reused execd digest"
has_not "inputs-" "$FAKE_LOG"
has_not "called build-execd --source" "$FAKE_LOG"

GC_PLATFORMS=linux/amd64,linux/arm64 GC_DIGESTS_DIR="$digests_dir" \
  GC_PREV_IMAGES_ENV="$tmp/prev-images.env" GC_PREV_CHECKSUMS="$tmp/prev-sums.env" \
  GC_RELEASE_NOTE="Updates Go libraries." GC_FIXED="0.2.0" \
  GC_MANUAL_BELOW="0.2.0" GC_DECIDE_NOTE="Check passkey before updating." \
  sh "$repo/scripts/release.sh" 0.2.0 join > "$tmp/join.out" 2>&1

has "GC_VERSION=0.2.0" "$repo/release/release.env"
has "GC_NOTE=Updates Go libraries." "$repo/release/release.env"
has "GC_FIXED=0.2.0" "$repo/release/release.env"
has "GC_MANUAL_BELOW=0.2.0" "$repo/release/release.env"
has "GC_DECIDE_NOTE=Check passkey before updating." "$repo/release/release.env"
has "GC_IMAGE_EXECD=ghcr.io/can-can/groundcrew-execd@$dig_execd" "$repo/release/tree/images.env"
has "GC_IMAGE_RELAY=ghcr.io/can-can/groundcrew-relay@$dig_relay" "$repo/release/tree/images.env"
has "GC_IMAGE_ARTIFACTS=ghcr.io/can-can/groundcrew-artifacts@$dig_art" "$repo/release/tree/images.env"
# The tunnel of the remote entry: its compose file, its script, and the size of its image.
[ -f "$repo/release/tree/compose.tunnel.yml" ] && [ -f "$repo/release/tree/scripts/lib-tunnel.sh" ] || fail "the files of the tunnel are not in the release"
has "imagetools inspect --raw cloudflare/cloudflared@sha256:3333333333333333333333333333333333333333333333333333333333333333" "$FAKE_LOG"
# join must pass immutable @sha256: references to imagetools create, never mutable :0.2.0-linux-* tags.
grep '^docker buildx imagetools create ' "$FAKE_LOG" > "$tmp/creates.log"
[ -s "$tmp/creates.log" ] || fail "no imagetools create calls recorded"
has_not ":0.2.0-linux-" "$tmp/creates.log"
has "@sha256:" "$tmp/creates.log"
# Final :latest hint must reference immutable digest, not :0.2.0 tag.
has "groundcrew:latest ghcr.io/can-can/groundcrew@sha256:" "$tmp/join.out"

# Case 3: invalid GC_MANUAL_BELOW fails
case_name="invalid GC_MANUAL_BELOW is rejected"
cases=$((cases + 1))
code=0
GC_PLATFORMS=linux/amd64,linux/arm64 GC_DIGESTS_DIR="$digests_dir" \
  GC_MANUAL_BELOW="not-a-version" \
  sh "$repo/scripts/release.sh" 0.2.0 join > /dev/null 2>&1 || code=$?
[ "$code" != 0 ] || fail "expected non-zero exit for invalid GC_MANUAL_BELOW"

echo "$cases cases, $fails failures"
[ "$fails" = 0 ]
