#!/bin/sh
# Runs the cluster test against temporary PostgreSQL and Redis containers.
set -eu
cd "$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)/.."
db=$(docker run -d --rm -e POSTGRES_PASSWORD=test -p 127.0.0.1::5432 postgres:18-alpine)
trap 'docker stop "$db" ${redis:-} >/dev/null' EXIT
redis=$(docker run -d --rm -p 127.0.0.1::6379 redis:8-alpine)
until docker exec "$db" pg_isready -q -h 127.0.0.1 -U postgres; do sleep 0.3; done
SSHM_TEST_DATABASE_URL="postgres://postgres:test@$(docker port "$db" 5432/tcp)/postgres" \
SSHM_TEST_REDIS_URL="redis://$(docker port "$redis" 6379/tcp)/0" \
    go test ./cmd/webgate -race -count=1 "$@"
