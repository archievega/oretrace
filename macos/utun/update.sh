#!/bin/sh
# Packaged alongside oretrace and oretrace-menu by package.sh.
set -eu
umask 077
cd "$(dirname "$0")"
base="$HOME/.local/libexec"
cli="$base/oretrace"
bar="$base/oretrace-bar"
if [ -S "$HOME/.oretrace-session-locks/tray.sock" ]; then
    echo "Quit Oretrace in the menu bar first." >&2
    exit 1
fi
for file in "$cli/oretrace" "$bar/oretrace-ui" "$bar/oretrace-menu"; do
    [ -x "$file" ] && [ ! -L "$file" ] || { echo "Missing local installation at $file" >&2; exit 1; }
done
/usr/bin/shasum -a 256 -c SHA256
work=$(mktemp -d "$cli/update.XXXXXXXX")
trap 'rm -f "$work"/oretrace "$work"/oretrace-ui "$work"/oretrace-menu; rmdir "$work"' EXIT
install -m 700 oretrace "$work/oretrace"
install -m 700 oretrace-menu "$work/oretrace-menu"
for name in oretrace oretrace-menu; do
    cmp "$name" "$work/$name"
    /usr/bin/codesign --verify --strict "$work/$name"
done
cp -p "$work/oretrace" "$work/oretrace-ui"
backup=$(mktemp -d "$cli/previous.XXXXXXXX")
cp -p "$cli/oretrace" "$bar/oretrace-ui" "$bar/oretrace-menu" "$backup/"
echo "Backup: $backup"
# The installer locks macOS networking before requesting authorization.
# On refusal it leaves the previous registration and all launchers in place.
"$work/oretrace" helper upgrade
# The legacy launcher can otherwise promote an older build on helper install.
if [ -f "$cli/oretrace-next" ]; then
    mv "$cli/oretrace-next" "$backup/oretrace-next"
fi
mv -f "$work/oretrace" "$cli/oretrace"
mv -f "$work/oretrace-ui" "$bar/oretrace-ui"
mv -f "$work/oretrace-menu" "$bar/oretrace-menu"
echo "Updated. Start the menu with oretrace-bar."
