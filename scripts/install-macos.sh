#!/bin/sh
set -eu

if [ "$(uname -s)" != Darwin ]; then
    printf '%s\n' 'Run this installer on macOS.' >&2
    exit 1
fi

scripts=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
cd "$scripts/.."
npm ci
/bin/sh "$scripts/install-macos-cli.sh"
sudo /bin/sh "$scripts/enable-local-domain-macos.sh"
printf '%s\n' 'Start Infra Console with go run ./cmd/webgate, then open http://infra-admin.com:8788.'
