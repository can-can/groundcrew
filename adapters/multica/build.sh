#!/bin/sh
#
# build.sh: builds the image groundcrew-multica-agent:dev of the Multica
# daemon. A new container of the daemon ends the tasks of the agents, so it
# starts only while no task is active. For this reason the image has a label
# with a checksum of its inputs, and onboard.sh builds it only when they change.
# The shims are not an input: the daemon gets them from the adapter. With
# --checksum the script only prints that checksum. Run it from the repository
# root.
set -eu
# bash 3.2 (macOS) reads the text in "$(...)" in a simple way. So the pattern of
# "case" has its "(", and there is no comment in it.
inputs="$({ for f in adapters/multica/Dockerfile adapters/multica/codex.toml sandbox/cmd/multica-supervisor/*.go adapters/multica/build.sh; do
	case "$f" in (*_test.go) continue ;; esac
	echo "$f"
	cat "$f"
done
docker image inspect -f "{{.Id}}" groundcrew-sandbox:dev 2>/dev/null || true
} | cksum | tr ' ' '-')"
if [ "${1:-}" = --checksum ]; then
	echo "$inputs"
	exit 0
fi
docker build -q -t groundcrew-multica-agent:dev --label "groundcrew.agent-inputs=$inputs" -f - . <<'EOF'
FROM groundcrew-sandbox:dev
COPY --from=groundcrew-multica-adapter:dev /opt/agent/ /
USER 1000:1000
ENV HOME=/home/node
WORKDIR /home/node
CMD ["/usr/bin/tini", "--", "/usr/local/bin/multica-supervisor"]
EOF
