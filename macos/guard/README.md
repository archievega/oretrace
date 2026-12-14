# VPN Only on macOS 14+

Experimental until the signed build passes the device checks below. The preview
cannot be activated. The normal CLI update contains the TUN integration and the
menu editor only. Keep the existing installation running until a planned test.

## Build and installation

Run commands from the oretrace Go module. These checks build a preview without
changing the installed app, network preferences or filter configuration.

```sh
sh macos/guard/build.sh --preview
work=$(mktemp -d)
swiftc macos/guard/Policy.swift macos/guard/Tests.swift -o "$work/check"
"$work/check"
go test -run '^Test(VPNOnly|UTUNHandle)' .
```

For distribution, register a host App ID and a second App ID with the suffix
`.filter` under the same Apple developer team. Both Developer ID provisioning
profiles must authorize `content-filter-provider-systemextension`. The host
also needs the System Extension installation entitlement. Set these environment
variables before running `sh macos/guard/build.sh --signed`.

| Variable | Value |
|---|---|
| SIGN_IDENTITY | Developer ID Application signing identity |
| TEAM_ID | Apple team identifier |
| GUARD_BUNDLE_ID | Registered host bundle ID |
| HOST_PROFILE | Absolute path to the host provisioning profile |
| FILTER_PROFILE | Absolute path to the filter provisioning profile |

The script prints the staged app path. Check signed entitlements against both
embedded profiles, notarize and staple the complete app before distribution.
On a test Mac with Oretrace disconnected and the tray closed, install the
matching CLI, TUN helper and menu using `./bin/update` after packaging with
`sh macos/utun/package.sh`. Place the signed host at
`/Applications/OretraceGuard.app`. Start `oretrace-bar`. Select **VPN Only**,
**Add app…**, then **Enable VPN Only…**. Confirm the paths and approve the
system extension and network filter in macOS. Quit and reopen the selected
apps to close existing sockets. Test both offline and online before relying on
the feature. **Enabled in macOS** reports the saved preference only.

For rollback, disconnect and use **VPN Only → Turn Off…**. Confirm that macOS
reports the filter off before removing the host or downgrading the helper.
If the host is unavailable, inspect the filter in System Settings under
Network → VPN & Filters. Removing the host without disabling may strand apps
offline. Treat an OS-disabled or removed filter as loss of protection.

## Enforcement and boundaries

The macOS socket filter reads its configuration from NEFilterManager, outside
the tray and CLI lifetimes. Changes require user confirmation and a disconnected
network lease at commit. A revision check prevents overwriting another edit.
The list is per UID, independent of the current profile and split presets.
Turning it off retains the saved paths for later reactivation.

The native TUN owner reads the policy while holding that lease. A fixed-size
message gives the device helper the first 80 bits of the policy digest. Only
after route and DNS setup does it assign the matching local IPv6 alias. The
filter checks that alias, both tunnel addresses, interface state and socket
source before releasing outbound data. An unmarked interface, another VPN or
a stale policy does not qualify. This marker checks consistency and offers no
protection against a privileged process forging interfaces or disabling filters.

Process attribution inside Xray is best-effort. While VPN Only is enabled all
Direct split rules are omitted from native TUN plans, including staged server
switches. Block and VPN rules remain. The saved split policy is unchanged.
SOCKS and system proxy modes cannot satisfy VPN Only.

The filter uses the responsible app and actual process audit tokens. Matching
uses absolute bundle paths, including nested workers. Re-add moved apps.
A failed path lookup for a known matching user denies that flow, potentially
affecting other apps. Traffic without either token, services acting independently,
system DNS, existing sockets, and metadata before the first data verdict are
outside the guarantee. The filter cannot establish that the node is reachable.
Do not treat this as comprehensive leak prevention.

## Required signed-device tests

- Check approval, reboot, revocation, stale settings, user cancellation and
  helper upgrades. Verify the provider can resolve audit tokens and enumerate
  interface addresses in its actual sandbox.
- Compare a selected and an unselected app against controlled IPv4 and IPv6
  TCP and UDP endpoints. Check external egress and packet captures, including
  HTTPS, QUIC, DNS, subprocesses and background transfers.
- Repeat with no TUN, a working TUN, a failed node, a server switch, Direct
  exceptions, sleep, network changes, connect/disconnect, tray exit, process
  crashes, reboot and another VPN reusing the default local address.
- Keep a UDP socket open across disconnect. Verify no subsequent outbound
  payload leaves directly. Verify traffic through the selected apps resumes
  on reconnect and that an explicit Turn Off restores normal split behavior.
- Measure CPU, throughput and latency under load. The filter intentionally
  rechecks live interface state for outbound verdicts.

See [Apple deployment guidance](https://developer.apple.com/documentation/technotes/tn3134-network-extension-provider-deployment)
and [system extension installation](https://developer.apple.com/documentation/systemextensions/installing-system-extensions-and-drivers).
