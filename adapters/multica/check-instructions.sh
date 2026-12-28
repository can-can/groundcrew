#!/bin/sh
#
# check-instructions.sh [IMAGE]: finds out if the sandbox instructions that this
# repository makes from the texts of Multica are still good for the version of Multica in
# IMAGE (default: groundcrew-multica-agent:dev, which build.sh makes). Run it from the
# repository root before you use a new version of Multica (README.md).
#
# It starts a Multica server of the same version for this check only, with no person, no
# agent program and no way to the internet. The real daemon gives its texts to a recorder,
# and the translator of this repository gets them. The exit code is 1 when an instruction
# names a command that a sandbox does not have. The records stay in a temporary folder;
# the containers go away when they stop. The network gc-check stays for the next check.
set -eu
image="${1:-groundcrew-multica-agent:dev}"
go_image="$(sed -n 's/^IMAGE := //p' sandbox/Makefile)"
name="gc-check-$$"

if ! docker image inspect "$image" >/dev/null 2>&1; then
	echo "There is no image $image. Make it with: sh adapters/multica/build.sh" >&2
	exit 1
fi
version="$(docker run --rm --entrypoint multica "$image" version | sed -n 's/^multica \([0-9.]*\).*/\1/p')"
[ -n "$version" ] || {
	echo "The image $image does not say its version of Multica." >&2
	exit 1
}

# shellcheck disable=SC2329 # the trap calls it
end() { docker stop -t 2 "$name-daemon" "$name-server" "$name-db" >/dev/null 2>&1 || :; }
trap end EXIT
trap 'exit 1' HUP INT TERM

echo "Check of the instructions of Multica $version (about 2 minutes)"
docker network inspect gc-check >/dev/null 2>&1 || docker network create --internal gc-check >/dev/null
docker run -d --rm --name "$name-db" --network gc-check --tmpfs /var/lib/postgresql/data \
	-e POSTGRES_DB=multica -e POSTGRES_USER=multica -e POSTGRES_PASSWORD=multica pgvector/pgvector:pg17 >/dev/null
sql() { docker exec -i "$name-db" psql -h 127.0.0.1 -U multica -qAt -v ON_ERROR_STOP=1; }
# wait_for WHAT COMMAND: waits for at most 90 seconds
wait_for() {
	tries=0
	until eval "$2" >/dev/null 2>&1; do
		tries=$((tries + 1))
		[ "$tries" -lt 90 ] || {
			echo "$1 does not start." >&2
			exit 1
		}
		sleep 1
	done
}
wait_for "The database" "echo 'select 1' | sql"
docker run -d --rm --name "$name-server" --network gc-check \
	-e DATABASE_URL="postgres://multica:multica@$name-db:5432/multica?sslmode=disable" -e PORT=8080 \
	-e JWT_SECRET=a-server-for-one-check-with-no-person-0001 -e APP_ENV=development -e ALLOW_SIGNUP=false \
	-e MULTICA_APP_URL=http://multica.example -e FRONTEND_ORIGIN=http://multica.example \
	-e DO_NOT_TRACK=1 -e ANALYTICS_DISABLED=true "ghcr.io/multica-ai/multica-backend:v$version" >/dev/null
# The server makes the tables, and only then it answers.
wait_for "The Multica server" "docker run --rm --network gc-check --entrypoint curl $image -fsS -m 3 http://$name-server:8080/health"

# The token is for this server only, which nobody can reach.
token="mul_$(head -c 20 /dev/urandom | od -An -tx1 | tr -d ' \n')"
sql <<SQL
with u as (insert into "user"(name, email, onboarded_at) values ('Tester', 'tester@example.com', now()) returning id)
insert into personal_access_token(user_id, name, token_hash, token_prefix)
select id, 'check', encode(sha256('$token'), 'hex'), left('$token', 12) from u;
SQL

out="$(mktemp -d)"
chmod 777 "$out"
docker run --rm -v "$PWD/sandbox":/src:ro -v "$out":/out -w /src -v gc-gomod:/go/pkg/mod -e CGO_ENABLED=0 "$go_image" \
	go build -trimpath -buildvcs=false -o /out/gc-brief-check ./cmd/gc-brief-check
code=0
echo "$token" | docker run -i --rm --init --name "$name-daemon" --network gc-check -v "$out":/records \
	-e DO_NOT_TRACK=1 -e MULTICA_SERVER_URL="http://$name-server:8080" -e MULTICA_APP_URL=http://multica.example \
	--entrypoint /records/gc-brief-check "$image" run || code=$?
if [ "$code" != 0 ]; then
	echo "The records and daemon.log are in $out. After a change, in the folder sandbox:" >&2
	echo "  go run ./cmd/gc-brief-check check $out" >&2
fi
exit "$code"
