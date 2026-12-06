#!/bin/sh
set -eu

if [ "$(uname -s)" != Darwin ] || [ "$(id -u)" != 0 ]; then
    printf '%s\n' 'Run this macOS setup through install-macos.sh.' >&2
    exit 1
fi

hosts=/etc/hosts
name=infra-admin.com
mapping=$(/usr/bin/awk -v name="$name" '
    { sub(/#.*/, ""); for (i = 2; i <= NF; i++) {
        node = tolower($i); sub(/[.]$/, "", node)
        if (node == name) {
            if ($1 == "127.0.0.1") present = 1
            else conflict = 1
        }
    } }
    END { print (conflict ? "conflict" : (present ? "present" : "absent")) }' "$hosts")
if [ "$mapping" = conflict ]; then
    printf '%s\n' "$name already points to another address in $hosts." >&2
    exit 1
fi

scripts=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
service=com.infra-console.local-domain
source="$scripts/$service.plist"
target="/Library/LaunchDaemons/$service.plist"
if ! /bin/launchctl print "system/$service" >/dev/null 2>&1; then
    /usr/bin/plutil -lint "$source"
    /usr/bin/install -o root -g wheel -m 0644 "$source" "$target"
    /bin/launchctl bootstrap system "$target"
fi
if [ "$mapping" = absent ]; then
    printf '\n127.0.0.1 %s\n' "$name" >> "$hosts"
fi
printf '%s\n' "http://$name is mapped to 127.0.0.1 on this Mac."
