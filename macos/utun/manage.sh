# Embedded by the client. Only the explicit install/remove commands run this
# script via macOS authorization. No network configuration happens here.
set -eu
PATH=/usr/bin:/bin:/usr/sbin:/sbin
export PATH
cd /
umask 077
label=local.oretrace.utun
bin=/Library/PrivilegedHelperTools/$label
plist=/Library/LaunchDaemons/$label.plist
job=system/$label
[ "$(id -u)" = 0 ]
[ ! -L "$bin" ] && [ ! -L "$plist" ] || exit 1
[ ! -e "$bin" ] || [ -f "$bin" ] || exit 1
[ ! -e "$plist" ] || [ -f "$plist" ] || exit 1

loaded() { launchctl print "$job" >/dev/null 2>&1; }
case "$1" in
remove)
    if loaded; then launchctl bootout "$job"; fi
    if [ -f "$plist" ]; then unlink "$plist"; fi
    if [ -f "$bin" ]; then unlink "$bin"; fi
    exit 0 ;;
install) ;;
*) exit 1 ;;
esac

dir=$(mktemp -d /private/var/tmp/oretrace.XXXXXXXX)
cleanup() {
    for name in helper daemon.plist prior-helper prior.plist; do
        if [ -f "$dir/$name" ]; then unlink "$dir/$name"; fi
    done
    rmdir "$dir"
}
trap cleanup EXIT
printf %s "$2" | base64 -D > "$dir/helper"
printf %s "$3" | base64 -D > "$dir/daemon.plist"
chmod 755 "$dir/helper"
chmod 644 "$dir/daemon.plist"
chown root:wheel "$dir/helper" "$dir/daemon.plist"
codesign --verify --strict "$dir/helper"
plutil -lint "$dir/daemon.plist" >/dev/null
if [ -f "$bin" ]; then cp -p "$bin" "$dir/prior-helper"; fi
if [ -f "$plist" ]; then cp -p "$plist" "$dir/prior.plist"; fi
restart=no
if loaded; then
    launchctl bootout "$job"
    restart=yes
fi
rollback() {
    if loaded; then launchctl bootout "$job"; fi
    if [ -f "$dir/prior-helper" ]; then mv "$dir/prior-helper" "$bin"
    elif [ -f "$bin" ]; then unlink "$bin"; fi
    if [ -f "$dir/prior.plist" ]; then mv "$dir/prior.plist" "$plist"
    elif [ -f "$plist" ]; then unlink "$plist"; fi
    if [ "$restart" = yes ]; then launchctl bootstrap system "$plist"; fi
    cleanup
}
trap rollback EXIT
mv "$dir/helper" "$bin"
mv "$dir/daemon.plist" "$plist"
launchctl bootstrap system "$plist"
# The caller creates this receipt only after the new owner has been
# authenticated by launchd's service. Never write into a user directory.
attempt=0
while [ ! -f "$4" ]; do
    attempt=$((attempt + 1))
    [ "$attempt" -le 100 ] || exit 1
    sleep 0.2
done
trap cleanup EXIT
