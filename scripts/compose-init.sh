#!/bin/sh
# Creates .env with random database passwords. An existing file is kept.
set -eu
cd "$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)/.."
if [ -e .env ]; then
    printf '%s\n' '.env already exists.'
    exit 0
fi
secret() { od -An -N24 -tx1 /dev/urandom | tr -d ' \n'; }
umask 077
cat > .env <<ENV
POSTGRES_PASSWORD=$(secret)
REDIS_PASSWORD=$(secret)
WEB_PORT=${WEB_PORT:-8788}
ENV
printf '%s\n' 'Created .env. Next: docker compose up -d --build'
