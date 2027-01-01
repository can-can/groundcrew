#!/bin/bash
#
# release_real.sh [WAY...]: makes a release of the last commit for this type of computer in
# a registry of its own, and runs install_real.sh with it, as the workflow Release does:
#
#   upgrade    from the newest release to this one, with a run, and with a broken version
#              that goes back by itself
#   direct     a new installation
#   container  the same, all in one container
#
# With no name, it runs all. All of it is in a container with its own Docker engine, so
# this computer can have a Groundcrew. It needs only bash, git and Docker:
#
#   linux-run submit -C . --timeout 90m -- bash scripts/test/release_real.sh
set -euo pipefail

cd "$(dirname "$0")/../.."
previous="${GC_REAL_RELEASE:-https://github.com/can-can/groundcrew/releases/latest/download}"
dind="$(sed -n 's/^FROM \(docker:29-dind@[^ ]*\) .*/\1/p' setup.Dockerfile)"
pc="gc-release-${GC_JOB_ID:-$$}"
trap 'docker rm -fv "$pc" >/dev/null 2>&1 || true' EXIT
[ $# -gt 0 ] || set -- upgrade direct container
failed=""

docker run -d --privileged --name "$pc" -e DOCKER_TLS_CERTDIR= "$dind" >/dev/null
for _ in $(seq 60); do ! docker exec "$pc" docker info >/dev/null 2>&1 || break; sleep 1; done
echo "The commit: $(git log -1 --format='%h %s')"
docker exec "$pc" apk add -q --no-cache bash git curl jq python3
git archive HEAD | docker exec -i "$pc" sh -c 'mkdir /repo && tar -x -C /repo'
docker exec "$pc" sh -euc 'cd /repo && git init -q && git add -A && git -c user.name=test -c user.email=test@localhost commit -q -m test
  docker run -d --name registry -p 127.0.0.1:5000:5000 registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373 >/dev/null'
arch="$(docker version --format '{{.Server.Arch}}')"
docker exec -w /repo -e GC_REGISTRY=localhost:5000/gc -e "GC_PLATFORMS=linux/$arch" "$pc" sh scripts/release.sh 99.1.0
# The computer of a person has no image of the build: an uninstall removes all of them.
docker exec "$pc" sh -c 'docker images -q "localhost:5000/gc/*" | sort -u | xargs docker rmi -f' >/dev/null
# give_registry: the engine in the container groundcrew gets its images from localhost:5000
# too, so a second registry with the same data runs in its network until they are there.
give_registry() {
  docker exec "$pc" sh -c 'until docker run -d --name registry-inside --network container:groundcrew --volumes-from registry:ro registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373; do docker rm -f registry-inside; sleep 1; done
    until docker exec groundcrew docker images | grep -q groundcrew-sandbox; do sleep 2; done
    docker rm -f registry-inside' >/dev/null 2>&1
}
# This container has the mark of a container, but here it is the computer of the person.
for way in "$@"; do
  begin="$(date +%s)"
  set -- release "$way"
  [ "$way" != upgrade ] || set -- "$@" "$previous"
  [ "$way" != container ] || give_registry &
  if docker exec -w /repo -e HOME=/root -e GC_CONTAINER_MARK=/none "$pc" sh scripts/test/install_real.sh "$@"; then
    echo "PASS $(($(date +%s) - begin)) s: install_real.sh $way"
  else
    echo "FAIL $(($(date +%s) - begin)) s: install_real.sh $way"
    failed="$failed $way"
  fi
done
[ -z "$failed" ] || { echo "release_real: failed:$failed" >&2; exit 1; }
echo "release_real: all ways passed"
