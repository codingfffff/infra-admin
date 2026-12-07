#!/bin/sh
set -eu

if [ "$(uname -s)" != Darwin ]; then
    printf '%s\n' 'Run this installer on macOS.' >&2
    exit 1
fi
if [ "$(id -u)" = 0 ]; then
    printf '%s\n' 'Run this installer from your regular macOS account without sudo.' >&2
    exit 1
fi

scripts=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
cd "$scripts/.."

bin="$HOME/.local/bin"
zsh_dir="${ZDOTDIR:-$HOME}"
zshrc="$zsh_dir/.zshrc"
mkdir -p "$bin" "$zsh_dir"
if [ -d "$bin/infra-admin" ]; then
    printf '%s\n' "Cannot install over a directory: $bin/infra-admin" >&2
    exit 1
fi
staging=$(mktemp -d "$bin/.infra-admin.XXXXXXXX")
trap 'rm -f "$staging/infra-admin"; rmdir "$staging"' EXIT

go build -o "$staging/infra-admin" .
chmod 0755 "$staging/infra-admin"
mv -f "$staging/infra-admin" "$bin/infra-admin"

path_entry='    *) export PATH="$HOME/.local/bin:$PATH" ;;'
if [ ! -f "$zshrc" ] || ! grep -Fqx "$path_entry" "$zshrc"; then
    printf '\n%s\n' '# Infra Console CLI' 'case ":$PATH:" in' \
        '    *":$HOME/.local/bin:"*) ;;' "$path_entry" 'esac' >> "$zshrc"
fi

printf '%s\n' "Installed $bin/infra-admin."
printf '%s\n' 'Open a new terminal or run: source "${ZDOTDIR:-$HOME}/.zshrc"'
