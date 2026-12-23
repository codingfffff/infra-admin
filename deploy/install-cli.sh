#!/bin/sh
# Installs the infra-admin CLI that matches this server, then signs in.
# Usage: curl -fsSL <server>/cli/install.sh | sh -s -- <server>
set -eu

server=${1:-}
server=${server%/}
case "$server" in
    http://* | https://*) ;;
    *) printf '%s\n' '서버 주소를 입력하세요. 예: sh -s -- https://infra.example.com' >&2; exit 1 ;;
esac
case "$(uname -s)" in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) printf '%s\n' 'macOS와 Linux에서 사용할 수 있습니다.' >&2; exit 1 ;;
esac
case "$(uname -m)" in
    arm64 | aarch64) arch=arm64 ;;
    x86_64 | amd64) arch=amd64 ;;
    *) printf '%s\n' "지원하지 않는 CPU입니다: $(uname -m)" >&2; exit 1 ;;
esac

bin="$HOME/.local/bin"
mkdir -p "$bin"
if [ -d "$bin/infra-admin" ]; then
    printf '%s\n' "같은 이름의 폴더가 있어 설치할 수 없습니다: $bin/infra-admin" >&2
    exit 1
fi
staging=$(mktemp "$bin/.infra-admin.XXXXXXXX")
trap 'rm -f "$staging"' EXIT
curl -fsSL "$server/cli/infra-admin-$os-$arch" -o "$staging"
chmod 0755 "$staging"
mv -f "$staging" "$bin/infra-admin"
printf '%s\n' "$bin/infra-admin 설치 완료"

case ":$PATH:" in
    *":$bin:"*) ;;
    *) printf '%s\n' '' '새 터미널에서도 쓰려면 셸 설정 파일(~/.zshrc 또는 ~/.bashrc)에 다음 줄을 추가하세요.' \
        "  export PATH=\"\$HOME/.local/bin:\$PATH\"" ;;
esac
"$bin/infra-admin" login "$server"
printf '%s\n' '' 'infra-admin을 실행하면 VM 목록이 열립니다.'
