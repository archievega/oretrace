#!/bin/sh
# Build an offline update for a Mac that already has the CLI and oretrace-bar.
# No communication with the running client or helper.
set -eu
cd "$(dirname "$0")/../.."
umask 077
mkdir -p bin
work=$(mktemp -d bin/package.XXXXXXXX)
trap 'rm -f "$work"/oretrace "$work"/oretrace-menu "$work"/SHA256 "$work"/update; rmdir "$work"' EXIT
go build -mod=readonly -o "$work/oretrace" .
swiftc -O -framework AppKit macos/guard/Policy.swift macos/tray/Guard.swift macos/tray/Panel.swift macos/tray/Split.swift macos/tray/WiFiLogin.swift macos/tray/main.swift -o "$work/oretrace-menu"
for name in oretrace oretrace-menu; do
    /usr/bin/codesign --verify --strict "$work/$name"
done
(cd "$work"; /usr/bin/shasum -a 256 oretrace oretrace-menu > SHA256)
install -m 700 macos/utun/update.sh "$work/update"
for name in oretrace oretrace-menu SHA256 update; do
    mv -fh "$work/$name" "bin/$name"
done
echo 'Built. After quitting Oretrace, run ./bin/update.'
