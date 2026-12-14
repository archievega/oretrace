#!/bin/sh
# Build only. No installation, system preferences, or activation.
set -eu
cd "$(dirname "$0")/../.."
mkdir -p bin
signed=false
team=UNSIGNED
id=local.oretrace.guard
case "${1:---preview}" in
    --signed)
        : "${SIGN_IDENTITY:?Developer ID Application required}" "${TEAM_ID:?}" "${GUARD_BUNDLE_ID:?}" "${HOST_PROFILE:?}" "${FILTER_PROFILE:?}"
        [ -r "$HOST_PROFILE" ] && [ -r "$FILTER_PROFILE" ] || exit 1
        team=$TEAM_ID
        id=$GUARD_BUNDLE_ID
        case "$team" in *[!A-Z0-9]*) exit 1;; esac
        case "$id" in *[!a-zA-Z0-9.-]*) exit 1;; esac
        signed=true ;;
    --preview) ;;
    *) exit 2 ;;
esac
stage=$(mktemp -d bin/guard.XXXXXXXX)
app="$stage/OretraceGuard.app"
ext="$app/Contents/Library/SystemExtensions/$id.filter.systemextension"
mkdir -p "$ext/Contents/MacOS" "$app/Contents/MacOS"
export MACOSX_DEPLOYMENT_TARGET=14.0
swiftc -O -framework NetworkExtension -lbsm -import-objc-header macos/guard/Identity.h \
    macos/guard/Policy.swift macos/guard/GuardFilter.swift macos/tunnel/main.swift \
    -module-name OretraceGuardFilter -o "$ext/Contents/MacOS/OretraceGuardFilter"
swiftc -O -framework AppKit -framework NetworkExtension -framework SystemExtensions \
    macos/guard/Policy.swift macos/guard/Host.swift macos/host/TunnelActivation.swift \
    -o "$app/Contents/MacOS/OretraceGuard"

metadata() {
    cat <<EOF
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>$1</string>
<key>CFBundleName</key><string>$1</string>
<key>CFBundleIdentifier</key><string>$2</string>
<key>CFBundlePackageType</key><string>$3</string>
<key>CFBundleShortVersionString</key><string>1.0</string>
<key>CFBundleVersion</key><string>1</string>
<key>LSMinimumSystemVersion</key><string>14.0</string>
<key>NSSystemExtensionUsageDescription</key><string>Block selected apps when Oretrace TUN is unavailable.</string>
EOF
}
metadata OretraceGuard "$id" APPL > "$app/Contents/Info.plist"
cat >> "$app/Contents/Info.plist" <<EOF
<key>LSUIElement</key><true/>
<key>OretraceGuardDistribution</key><$signed/>
</dict></plist>
EOF
metadata OretraceGuardFilter "$id.filter" SYSX > "$ext/Contents/Info.plist"
cat >> "$ext/Contents/Info.plist" <<EOF
<key>NetworkExtension</key><dict>
<key>NEMachServiceName</key><string>$team.$id.filter</string>
<key>NEProviderClasses</key><dict>
<key>com.apple.networkextension.filter-data</key><string>OretraceGuardFilter.GuardFilter</string>
</dict></dict></dict></plist>
EOF
plutil -lint "$app/Contents/Info.plist" "$ext/Contents/Info.plist"
sign() {
    ent="$stage/$2.entitlements"
    cat > "$ent" <<EOF
<plist version="1.0"><dict>
<key>com.apple.application-identifier</key><string>$team.$2</string>
<key>com.apple.developer.team-identifier</key><string>$team</string>
<key>com.apple.developer.networking.networkextension</key>
<array><string>content-filter-provider-systemextension</string></array>
$4
</dict></plist>
EOF
    plutil -lint "$ent"
    cp "$3" "$1/Contents/embedded.provisionprofile"
    codesign --force --timestamp --options runtime --sign "$SIGN_IDENTITY" --entitlements "$ent" "$1"
    codesign --verify --strict "$1"
}
if [ "$signed" = true ]; then
    sign "$ext" "$id.filter" "$FILTER_PROFILE" ""
    sign "$app" "$id" "$HOST_PROFILE" '<key>com.apple.developer.system-extension.install</key><true/>'
else
    echo "Preview only. Cannot activate this build."
fi
echo "$app"
