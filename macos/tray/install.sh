#!/bin/sh
# Install only the menu bar and its terminal UI. Never replace the CLI
# whose signature is pinned by the privileged helper.
set -eu
cd "$(dirname "$0")/../.."
base="$HOME/.local/libexec"
name=oretrace-tray
if [ "${1:-}" = --bar ]; then
    name=oretrace-bar
    shift
fi
dest="$base/$name"
bin="$HOME/.local/bin"
[ -x "$base/oretrace/oretrace" ] || { echo "Install the Oretrace CLI first" >&2; exit 1; }
xray="${1:-$PWD/../lab-01/bin/xray}"
[ -x "$xray" ] || { echo "Pass the path to Xray" >&2; exit 1; }
case "$xray" in /*) ;; *) xray="$PWD/$xray" ;; esac
mkdir -p "$bin" "$dest"
work=$(mktemp -d "$dest/build.XXXXXXXX")
trap 'for f in oretrace-ui oretrace-menu oretrace-tray portal.png xray; do if [ -e "$work/$f" ] || [ -L "$work/$f" ]; then unlink "$work/$f"; fi; done; rmdir "$work"' EXIT
go build -mod=readonly -o "$work/oretrace-ui" .
cp art/portal.png "$work/portal.png"
swiftc -O -framework AppKit macos/guard/Policy.swift macos/tray/Guard.swift macos/tray/Panel.swift macos/tray/Split.swift macos/tray/WiFiLogin.swift macos/tray/main.swift -o "$work/oretrace-menu"
ln -s "$xray" "$work/xray"
cat > "$work/oretrace-tray" <<'LAUNCH'
#!/bin/sh
set -eu
dir="$HOME/.local/libexec/${0##*/}"
if [ "${0##*/}" = oretrace-bar ] && [ "$#" -eq 0 ]; then
    set -- panel
fi
exec "$dir/oretrace-ui" --xray "$dir/xray" tray "$@"
LAUNCH
chmod 755 "$work/oretrace-tray"
for f in oretrace-ui oretrace-menu portal.png xray; do
    mv -fh "$work/$f" "$dest/$f"
done
mv -fh "$work/oretrace-tray" "$bin/$name"
