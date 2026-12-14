# Oretrace user guide

[Back to Oretrace](../README.md) · [Install on macOS](../README.md#install-on-macos) · [Русский](README.ru.md)

Oretrace is a terminal Xray client. On macOS, `oretrace` opens the portal
with native TUN selected. Choose a profile and press Enter to connect.
Use `oretrace --socks` for local SOCKS5 or `oretrace --system-proxy`
for apps that follow the macOS proxy settings.

## macOS menu bar

Build with the macOS 14+ SDK, Swift and Go. Keep the approved CLI at
`~/.local/libexec/oretrace/oretrace`. Running `sh macos/tray/install.sh --bar "$(command -v xray)"`
adds `oretrace-bar` alongside the existing client. The installer accepts an
optional absolute Xray path after `--bar`. It leaves the approved CLI, helper
and original `oretrace-tray` installation alone.

Finish the old foreground session or quit the previous tray before switching.
Run `oretrace-bar` to open the panel. Nothing connects until you choose a
server. The panel and Ghostty control a single background TUN session.
The menu bar cannot take ownership of an existing foreground tunnel.

- Click, right-click or Control-click the shield to toggle the panel.
  Choose **Ghostty** or press ⌘O in the panel for the terminal.
- Search by name, address or subscription. Combine terms with spaces.
  Use the subscription picker for duplicate server names. Click a row to
  connect. During a switch the current profile keeps its checkmark and
  the candidate appears under **Checking**. See [TUN switching](#tun-switching).
- Star a server without connecting. Recent holds up to six verified servers.
  The shortcuts file contains local IDs only. Changed profiles may need to
  be starred again.
- The checkmark means the tunnel passed an HTTP check. The panel shows
  that verification's latency and the session time since first verification.
  It does not send extra probes.
- Pause for 5, 15 or 60 minutes. **Traffic goes directly while VPN is off.**
  The timer also runs with Ghostty closed. Waking after the deadline triggers
  a connection attempt with the same saved profile. Verify the shield after
  waking. If that profile disappeared, select another one manually.
  Resume now reconnects immediately. Keep VPN off cancels the timer.
- If a verified VPN process exits unexpectedly, the menu bar retries the
  same saved profile using the installed helper. Retries wait 1, 3, 8, 20,
  then 60 seconds between attempts. The same retry policy applies when
  resuming from a pause. Automatic retries require the installed helper.
  Sleep suspends retries until wake. The menu listens for macOS network
  notifications independently of the VPN process. While waiting it checks
  routes once per second as a fallback. With no default route it waits
  without spending retries. A newly available route skips the remaining delay.
  Stop cancels recovery. A fresh HTTP check is required for the checkmark.
- Close Ghostty or press Q to hide the controls. D disconnects or cancels
  a pause. The panel's ellipsis menu reloads the local list or quits Oretrace.
  Quitting ends the session and cancels any pending resume.

Use `oretrace-bar attach` in an existing terminal if Ghostty is unavailable.
The launcher also accepts `open`, `panel`, `status`, `disconnect` and `quit`.
It runs for this login without installing a login item. Building without
`--bar` installs the same code as `oretrace-tray` with Ghostty as the default view.

### Hotel and café Wi-Fi

The macOS menu bar checks Wi-Fi when connecting, changing networks,
waking with a session or encountering a connection problem. A redirect,
HTTP 511 or intercepted HTML opens **Wi-Fi sign-in** in a separate window.
If it stays closed, use **… → Wi-Fi sign-in…**. The second check on manual
launch covers networks that let Apple's check through before sign-in.

The check and **all web content in this temporary window** use the Wi-Fi
interface and its DNS directly, outside the VPN. The first HTTP check goes to
`captive.apple.com/hotspot-detect.html`. Manual sign-in can also check
`www.gstatic.com/generate_204` over HTTP. Check the displayed host and
HTTPS indicator before entering sensitive information. The window uses
an ephemeral WebKit store. Close it once finished. The direct connection
also ends on successful detection, sleep, detected network change, quitting
the menu or a ten-minute timeout.

This feature does not disconnect TUN, add system routes or change the
system proxy. It does not reroute Apple's own sign-in window, other
browsers or a standalone CLI session. If TUN is down, ordinary traffic
can still go directly. The menu retries an interrupted connection after
sign-in and waits for a separate tunnel GET before showing the checkmark.

## Run locally

Use Go 1.27.3 or later and an Xray executable. The local lab uses Xray v26.11.9.
Set `--xray` to an executable path if Xray is outside your `PATH`.

```sh
go build -o ./bin/oretrace .
./bin/oretrace doctor
./bin/oretrace import --name lab --file /path/to/links.txt
./bin/oretrace --xray "$(command -v xray)"
```

`oretrace import --name work` accepts a subscription URL on standard input.
End the input with Ctrl+D. Use `--hwid` when your Remnawave provider requires a
device ID. An explicit CLI import with the same `--name` replaces that
collection after a successful parse. The TUI Add form protects a collection
from being replaced by a different URL or device identity.

Use `oretrace subscriptions` to find the saved collection ID, then run
`oretrace refresh ID` or `oretrace refresh --all`. A successful refresh writes a
complete collection atomically when its payload changes. Refresh reuses the
provider's ETag when available and skips parsing an identical response.
`refresh --all` runs up to four subscription updates at once. Failed fetches
and parses leave the last stored profiles available. An active session keeps
its current configuration until you choose a saved profile. The TUI retains
the highlighted profile across an update if its identity is still unique.
The timestamp in `subscriptions` reports the last content update.

Subscription URLs and device IDs are kept in owner-only plaintext files in the
profile directory so they are available for refresh. The TUI shows the
subscription URL while you edit it and masks the device ID. Collection listings
omit both values. Keep this directory private.

The importer accepts plain and Base64 share links and standalone Xray outbounds
in JSON. From full Xray JSON it imports standalone profiles and their transport
settings. Profiles that depend on the provider's routing graph, chained
outbounds, or local runtime options require a separate importer.

## Keyboard shortcuts

| Key | Action |
|---|---|
| H or F1 | Return to the portal |
| M (macOS, disconnected) | Choose local SOCKS5 or the macOS proxy for this run. Enter connects the selected profile. |
| T (macOS, disconnected) | Toggle native TUN and local SOCKS5. Enter starts the selected mode. |
| F2 or B | Open the server library |
| ↑ / ↓ or j / k | Move through profiles |
| PgUp / PgDn | Move one page through servers or collections |
| Tab / Shift+Tab | Cycle through collections |
| C or ← | Browse collections directly |
| / | Filter by name, collection, endpoint, or protocol |
| i | Inspect the full server name, endpoint, transport and profile ID |
| p | Send an HTTP GET through each profile in the current results, or cancel the active batch |
| s | Toggle subscription order and ascending HTTP ping |
| Enter | Apply the search, leave collection navigation, or connect to the highlighted profile |
| n | Open subscription import |
| v | Add one VLESS profile to Manual |
| r | Refresh the selected profile’s subscription |
| Esc | Clear the search |
| d | Disconnect |
| q or Ctrl+C | Exit and stop a foreground session, or hide the menu bar UI |

Letter shortcuts also accept their equivalents on the Russian keyboard layout.

<details>
<summary>Compact terminal with NO_COLOR</summary>

![Single-column server list at 68 columns with text indicators for the active and selected rows](images/compact.png)

</details>

Paste a subscription URL or a `vless://` link in the TUI to open the
corresponding import form. Review the form and press Enter to save. Each URL
subscription gets its own collection, and single VLESS links go into Manual.
The collection list shows server counts and remembers the last highlighted
row in each collection during the current TUI run.
Search accepts the server ID from the details view. The address of the
highlighted server appears below the list and in the details view.

For Xray JSON subscriptions the library keeps provider order and uses the
profile remarks and subscription title, unless you set a custom group name.
A supported leastLoad pool appears as one profile. Oretrace builds its own
routing and checks pool members against the local probe URL. It does not
import provider listeners, DNS, direct routes or chained dialers. The HTTP
ping list and sessions with checks disabled use only the fallback route.
The packet tunnel requires a single endpoint.

P starts an HTTP ping by sending a GET through each profile in the currently filtered list, with
up to eight checks in parallel across two batches of up to 48 profiles each.
A slow request can finish while the next batch starts.
Select All servers and clear the filter to
check every saved profile. The time shown is the time to receive response
headers. Results are green below 90 ms, yellow from 90 ms, orange from
150 ms, and red from 300 ms or on failure. Press I for the latency or error. The target is the configured
`probeURL` (or `--probe-url`), which defaults to
`https://www.gstatic.com/generate_204`. `--no-probe` disables the checks.

S sorts successful measurements from lowest to highest, then shows unchecked
profiles and failures. Ties keep their subscription order. During P, rows
stay in their current order. A sort change requested during the check takes
effect when the batch ends. The selected profile stays selected.

## Terminal appearance

The screenshots use [Ghostty](https://ghostty.org/) and [Monocraft](https://github.com/IdreesInc/Monocraft) at 14 pt.
The portal is bundled with Oretrace. The optional dirt background and button
textures come from a local Minecraft Java 1.20.1 installation. Ghostty is
required for those textures. Oretrace looks for the
standard macOS Minecraft installation. Use `--minecraft-jar /path/to/1.20.1.jar`
or the `minecraftJar` setting for a different location. Other terminals and
`NO_COLOR` use the text controls.

## CLI sessions

Use `oretrace list --json` for script-readable profile summaries. Run
`oretrace connect ID` for a foreground session (TUN on macOS) or `oretrace connect --last`
for the last profile that passed traffic verification. The TUI preselects that
profile at startup. Saved profile IDs include their collection. Older IDs
still work when they identify a single profile.

In the ordinary TUI SOCKS5 mode, Enter tests a different profile on a private
Xray listener. The public SOCKS5 port keeps forwarding through the active
profile during the check and after a rejected switch. A successful check sends
new connections through the selected profile and closes the old profile's
TCP connections. With `--no-probe`, press D and then Enter to change profiles.

## TUN switching

The portal and menu bar can switch a verified native TUN session without
restarting Xray or replacing the interface. New app connections continue
using the old profile while the candidate passes an HTTP GET and DNS check
through a private SOCKS listener. The client then changes routing for new
connections and sends a fresh GET through the TUN. Failed verification or
a network change rolls new connections back to the previous profile.
Existing streams stay on their original server until they close, including
streams opened during that final check. Disconnect to end all streams.

The client needs a matching TUN owner for live switching and split rules.
The packaged macOS updater is described in [the installation notes](../macos/README.md#updating-the-local-cli).

## VPN Only for apps (experimental)

The **VPN Only** panel edits an independently installed macOS network filter.
Without a signed, approved Oretrace Guard the editor only previews a list.
Selected apps require native Oretrace TUN even after the tray quits. Restart
the apps after enabling. Direct split rules pause for all apps while using
a protected TUN. See [setup, limitations and verification](../macos/guard/README.md).

## Split tunneling

Click **Split** at the bottom of the menu bar panel (⌘,).
Select a preset and press **Save** (⌘S). Saved settings apply on the next
native TUN connection. Switching servers, waking or recovering inside a
running session keeps its current rules. Subscriptions cannot add exceptions.

| Preset | Direct traffic | VPN traffic |
| --- | --- | --- |
| Full VPN (default) | None | All remaining traffic |
| Russia Direct | GeoSite category-ru or GeoIP ru | All other destinations |
| Smart | Russian banks, government and e-commerce categories | YouTube, Discord, Instagram, OpenAI and all other destinations |
| Custom | Your ordered rules | Unmatched destinations |

<p align="center">
  <img src="images/presets.png" width="342" alt="Split tunneling presets with Smart and Block ads selected">
</p>

Under **Custom**, choose **Add rule**, select a category or enter a domain,
IP range or application and choose **Direct**, **VPN** or **Block**. Use
the row menu to reorder or remove a rule. The first matching rule wins.
**Use Custom** selects the list for activation. Viewing or saving an inactive
list leaves the current preset selected. Settings from older versions with
direct exceptions open as Custom. An optional **Block ads** toggle uses
GeoSite category-ads-all before user rules in every preset. Blocking works
at the connection level and cannot filter ads inside a shared website.

The [local snapshot](../geo/README.md) contains 1,568 GeoSite and 261 GeoIP
groups. GeoSite matches names, GeoIP matches destination addresses. A shared
IP or CDN may match more than one service. The client checks SHA-256 on
extraction. It does not download replacements or send rules to the provider.
The installed engine, CLI and tray must support the same database version.

```sh
oretrace split list
oretrace split preset smart
oretrace split ads on
oretrace split preset custom
oretrace split add geosite youtube vpn
oretrace split add geosite category-bank-ru direct
oretrace split add geoip ru direct
oretrace split add domain unwanted.example block
oretrace split add domain example.org
oretrace split add ip 192.0.2.0/24
oretrace split add app "/Applications/Example App.app"
oretrace split remove domain example.org
```

- A domain includes its subdomains. Xray reads HTTP Host or visible TLS/QUIC
  names for routing and preserves the original destination. Encrypted or
  unrecognized names cannot trigger a domain match. Hostnames are supplied
  by applications, so domain rules are a convenience rather than access controls.
- IP accepts a literal IPv4/IPv6 address or a canonical CIDR, excluding /0.
- App accepts an absolute executable path or an entire .app bundle including
  helpers inside it. Helpers outside the bundle need a separate rule. App
  matching depends on macOS identifying the process that owns the connection.
- Direct egress uses the physical network address. The configured probe host, port 53
  and port 853 take priority. Oretrace's own DNS stays inside the VPN.
  Application-specific HTTPS resolvers use ordinary HTTPS routing.

CLI additions default to Direct. With saved inactive rules, explicitly select
Custom before adding. To recover damaged settings, `oretrace split reset`
moves the previous file into a private backup and restores Full VPN for
the next connection.

## Connection health on macOS

Oretrace reports local SOCKS5 readiness and remote traffic verification
separately. The default probe expects HTTP 204 through the tunnel. A custom
probe accepts a 2xx response. TUN requires HTTP checks. Use `--socks --no-probe`
to disable them in local mode. A session with checks disabled leaves the last-verified
profile marker untouched.

On macOS, IOKit wake notifications and SystemConfiguration network changes
trigger a fresh sample of the sleep clock and default routes. A one-second
poll backs up these notifications. A changed sample cancels any in-flight
GET, including one used to approve a profile switch.
Without a default route, it checks the local SOCKS5 listener and still probes
HTTP at a lower rate, since a specific route can remain usable. It waits for a
readable default route before spending a transport restart. In SOCKS mode the TUI allows up
to 90 seconds to verify a candidate on the current network while retaining the
active profile. A temporary transport failure does not reject the candidate.

After wake or a route change, Oretrace immediately checks traffic. With a
route present, retries wait 250 ms, 500 ms, then one second between requests
for the first 15 seconds. GETs started in the first six seconds have a
2.5-second deadline. Normally, a restart needs three consecutive transport
failures, including one with the regular eight-second deadline. DNS failures
have a 15-second grace period.

After a wake, a previously verified TUN can skip the long confirmation once.
Three consecutive short GETs must time out on the same readable route, each
with successful DNS within 250 ms and no usable HTTP connection. The third
short probe can start up to one second beyond the normal fast window.
A fresh GET must still verify the replacement. The restart budget
follows the session through network changes and Xray replacements. Only a
successful HTTP response replenishes it. After the budget runs out, Oretrace
continues probing every five seconds after each completed probe while recovering.
A DNS or link notification can bring forward the next GET on an unchanged
route. It never approves a pending switch. Native TUN can also retry a
changed server address after the ordinary retries run out. See the
[endpoint DNS policy](../macos/README.md#endpoint-dns-during-recovery).
With `--no-probe`, recovery uses the local check alone.

A per-user port lock coordinates Oretrace instances using the same SOCKS5
port. `oretrace doctor` reads the local profile store and checks for an
executable without opening a connection.

## Native TUN, system proxy and packet tunnel on macOS

`oretrace` and `oretrace --tun` open the portal in native TUN mode. Choose a profile,
press Enter and approve the macOS prompt. To approve a local build once,
run `oretrace helper install`. Check it with `oretrace helper status` or revoke
it with `oretrace helper remove`. Use D to disconnect or Q to quit.
For a foreground session use `oretrace connect ID`. The CLI runs
without sudo. Build `macos/utun/build.sh` alongside the Go build when
installing locally. See [native TUN](../macos/README.md#native-tun) for
permissions, DNS, route exceptions and the current test scope.

`oretrace --system-proxy` opens the portal with macOS proxy mode selected.
Local mode (`--socks`) only serves apps configured to use Oretrace's SOCKS5
port. A successful HTTP check verifies that proxy, not the browser's route.
System proxy mode covers apps that use macOS proxy settings. It does not
capture all packets. After the SOCKS5 backend is
ready, Oretrace points eligible Wi-Fi and Ethernet services at a stable local
listener. It leaves the system proxy applied during Xray recovery and rejects
connections if no backend is ready. On a normal stop it restores the original
system settings before closing the listener and stopping the backend.
`oretrace proxy status` reads the recovery journal and `oretrace proxy restore`
retries an interrupted rollback.

`oretrace tunnel connect ID` uses the macOS packet tunnel provider. Add
`--kill-switch` to request macOS route protection while the tunnel is active.
Both modes require native helpers. The packet tunnel also requires an installed
and approved signed Network Extension. See the [macOS integration notes](../macos/README.md)
for packaging, recovery, and current verification limits.

## Settings

Add a `settings.json` in the Oretrace user configuration directory
(`~/Library/Application Support/oretrace` on macOS, or set `--config-dir`).
Fields can be omitted to use the defaults.

```json
{
  "xray": "xray",
  "socksPort": 11080,
  "probeURL": "https://www.gstatic.com/generate_204",
  "accent": "#52E4B0",
  "userAgent": "Happ/3.3.6"
}
```

Set `accent` to an empty string for terminal-default colors. Use `proxyHelper`
and `tunnelHelper` to supply optional native helper paths.
