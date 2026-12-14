#!/bin/sh
# Stage a local client for the existing oretrace launcher. No service access.
set -eu
cd "$(dirname "$0")/../.."
dest="$HOME/.local/libexec/oretrace"
[ -x "$dest/oretrace" ] || { echo "Install the local CLI first" >&2; exit 1; }
umask 077
work=$(mktemp -d "$dest/stage.XXXXXXXX")
trap 'if [ -f "$work/client" ]; then unlink "$work/client"; fi; rmdir "$work"' EXIT
go build -mod=readonly -o "$work/client" .
/usr/bin/codesign --verify --strict "$work/client"
[ -x "$work/client" ]
# Publish without overwriting an earlier, uninstalled update.
ln "$work/client" "$dest/oretrace-next"
echo "Staged. After disconnecting, run oretrace helper install."
