#!/bin/sh
set -eu

if [ "$(uname -s)" != Darwin ] || [ "$(id -u)" != 0 ]; then
    printf '%s\n' 'Run this macOS setup through install-macos.sh.' >&2
    exit 1
fi

hosts=/etc/hosts
name=infra-admin.com
service=com.infra-console.local-domain
target="/Library/LaunchDaemons/$service.plist"
if /bin/launchctl print "system/$service" >/dev/null 2>&1; then
    /bin/launchctl bootout "system/$service"
fi
if [ -f "$target" ]; then
    /bin/rm -f "$target"
fi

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

if [ "$mapping" = absent ]; then
    printf '\n127.0.0.1 %s\n' "$name" >> "$hosts"
fi
printf '%s\n' "Open http://$name:8788 after starting Infra Console."
