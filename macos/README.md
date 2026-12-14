# Oretrace on macOS

For a first installation with the menu bar, follow the [macOS quick start](../README.md#install-on-macos).
The notes below cover standalone builds, permissions and troubleshooting.

## Native TUN

From the Go module directory on macOS with Command Line Tools installed, run

```sh
macos/utun/build.sh
mkdir -p bin
go build -o bin/oretrace .
cp oretrace-utun bin/
./bin/oretrace
```

TUN is the default for the portal and `oretrace connect` on macOS.
Keep the two executables together in a trusted directory. Disconnect other
VPNs first. By default, Enter requests session authorization. The helper creates
one utun and passes its descriptor to an unprivileged process over a private
Unix socket. This mode uses the embedded Xray version pinned in go.mod.
Provider credentials stay outside the administrator process.

### Approve a local build once

Run the client from outside Desktop, Documents and Downloads. macOS
privacy controls can deny the daemon access to a protected copy during
signature verification. For a local CLI install, keep the launcher on PATH
pointing to the installed copy. For a first installation only, from the module directory:

```sh
dest="$HOME/.local/libexec/oretrace"
mkdir -p "$dest"
macos/utun/build.sh
install -m 755 oretrace-utun "$dest/oretrace-utun"
go build -o "$dest/oretrace" .
```

Run `oretrace helper install` as the normal account when disconnected.
The initial installation or migration prompts for administrator approval.
The root-owned launchd job and its socket keep the UID and live CDHash
check. That CDHash now identifies a separate unprivileged session owner
in `~/.oretrace-session-locks/owner-<cdhash>`. The privileged helper
never launches the client, the session owner, or Xray.

### Updating the local CLI

For an existing local CLI and `oretrace-bar` installation, build a matching
package with `sh macos/utun/package.sh` from the module directory. This step
leaves the running session and installed files alone. After quitting the
menu bar client and any foreground session, run `./bin/update` and then
`oretrace-bar`. The update backs up the old executables, requests administrator
authorization to upgrade the TUN owner and archives any previously staged
`oretrace-next` in the backup directory. If authorization fails, the current
client remains installed.

**Legacy launcher only.** Skip this paragraph for the symlink installed by
the quick start. Some development installations use a wrapper at
`~/.local/bin/oretrace` that promotes
`oretrace-next` only after a successful `helper install`. Stage a build with
`sh macos/utun/stage.sh`. After disconnecting, run `oretrace helper install`.
For an ordinary update it checks the approved owner and keeps both it and
the system job unchanged. A failed check blocks promotion. Never build
directly over an active client. The project path `oretrace` may be a symlink.

The session owner handles TUN startup, recovery and the embedded Xray.
Updating the CLI alone does not replace these components. To intentionally
upgrade those components, first promote the CLI, then explicitly run
`oretrace helper upgrade` with that installed CLI. This operation requires
administrator authorization. The installer retains the previous job until
the candidate passes its control handshake. `oretrace helper status` checks
the installed owner without opening a device. `oretrace helper remove`
unregisters the system job. All service changes require the network lease.

### Session behavior

Node addresses are resolved before setup. Balanced profiles keep usable
members and their TLS names. Up to eight lookups run in parallel. After
the first usable member is ready, the client waits up to 250 ms for the
others. If a partial pool fails the transport or DNS check before activation,
it tries a wider two-second window once and repeats preflight only when
another endpoint is available. A private SOCKS GET and a DNS query through
Xray's DNS-over-HTTPS path run in parallel. For a pool of multiple usable
servers, a GET still pending after one second triggers one fresh GET in
the same core. The balancer may have found a better route by then.
An accepted response cancels the outstanding request. A single server
gets a retry only after a transport failure.
A rejected HTTP response or certificate failure ends the attempt immediately.
The retry never selects another profile. A failed concurrent DNS check gets
one retry after a successful GET. Both must pass before the helper adds IPv4 and IPv6 routes
and a temporary supplemental resolver (1.1.1.1 and 1.0.0.1).
The routes leave the all-zero destination keys available to macOS when
Xray binds a new socket to the physical interface. They cover IPv4 outside
`0.0.0.0/8` and IPv6 outside `::/16`, including the NAT64 well-known prefix.
Xray handles DNS requests to those two addresses on port 53 before any
pool routing rule. It resolves A and AAAA records over HTTPS through the
VPN and returns empty answers for other types. The portal waits for a new GET with the
tunnel's source address. The initial verification deadline is 25 seconds.
After the first successful GET, the same interface stays open across wake,
network changes and Xray replacements. The helper holds temporary DNS state only for the session.
Closing the last device descriptor releases the interface and its routes.

### Endpoint DNS during recovery

After repeated transport failures on wake or network change, the TUN owner
may need a new IP for the same VPN server. The system resolver itself uses
the stalled tunnel. For this lookup only, Oretrace sends VPN server names
over HTTPS to Cloudflare (1.1.1.1 or 2606:4700:4700::1111) on the default
interface outside TUN. Cloudflare can see the server name and source IP.
Application DNS stays on the tunnel. Literal addresses, single-label names
and common local suffixes such as `.local` skip public lookup.

The lookup has a two-second deadline. A stale network generation invalidates
the result. After the ordinary restart budget runs out, Oretrace checks at
most once a minute and restarts only for a new address. A fresh HTTP GET
through TUN is still required to verify the session.

### Traffic coverage

TUN covers ordinary Internet TCP and UDP traffic. More specific routes,
local networks and apps bound to other interfaces can take precedence.
There is no kill switch in this mode. Stopping, changing profiles or
losing the session can restore direct connectivity. D and Q stop the
foreground session. The separate `tunnel` commands below manage the
signed Network Extension only.

Run `oretrace doctor` to see the last recorded TUN stage and result. Only
the latest event is retained in `~/.oretrace-session-locks/last-tun.json`
with mode 0600. Startup events distinguish core launch, initial GET,
retry and DNS verification. The HTTP failure message includes a category
or response status. Startup timings are milliseconds. Parallel HTTP and DNS durations
overlap. Total runs from endpoint resolution to the first successful GET over
the active TUN. It excludes UI startup. No profile names, destinations or credentials are recorded.

`oretrace history` prints up to 32 local starts and switches from
`~/.oretrace-session-locks/tun-history.json` (0600), followed by the last
recovery summary. For each preflight GET, +ms is its offset from the operation
start. TCP, TLS start, TLS ready, request sent and first byte are cumulative
milliseconds from that GET's start. A value of -1 means no event was seen.
TCP measures the local SOCKS socket. The interval before TLS start includes
SOCKS negotiation. The Xray node handshake is internal to the core and
may overlap the TLS wait. HTTP 0 means no response status was available.

`oretrace doctor` also reports the last recorded recovery. The private file
`~/.oretrace-session-locks/last-resume.json` holds up to eight episodes from
the latest session with a recovery. Each episode keeps up to 48 steps.
`atMs` measures time since Oretrace detected wake or a path change.
`getMs`, `dnsDoneMs` and `tlsDoneMs` measure from the start of each probe.
Only a fresh, accepted HTTP result records `verified`.

A background wake and a subsequent user wake each require fresh traffic
verification. Power metadata is best effort. A lid event needs an explicit
lid indication. Other wakes with graphics enabled appear as foreground.
Unavailable power metadata appears as unknown.

### Seven-day TUN statistics

Run `oretrace history --week` after [updating the TUN owner](../README.md#update).
The owner saves daily aggregates for today and the previous six UTC dates in
`~/.oretrace-session-locks/tun-week.json` (0600). It uses existing checks and
local counters. It sends nothing and records no addresses, profile names,
device identifiers, error text or packet contents. Ordinary samples are saved
about every five minutes. Changes in verification, switches and clean shutdown
also trigger writes. A crash can lose the latest samples.

- GET statistics cover health checks, including repeated successes. Connect
  and switch durations are separate. Averages and maxima use successful checks.
- Recovery duration runs from detection until a fresh GET. A new wake or
  shutdown interrupts the current episode. Unverified time starts at a missing
  route, worker retry or failed check after a verified connection. It is an
  estimate. Time without a default route may overlap it. Durations are
  assigned to the UTC date of the sample that ends each interval.
- CPU is the sampled core process's usage relative to one logical CPU. RSS
  is the highest sampled resident size. Byte counts are interface deltas
  including protocol overhead. Missing counters are omitted.

Automated tests use local socket pairs, UDP echo and a loopback HTTP/2
DNS server.
Real authorization, macOS routing, DNS and teardown need a live Mac test.

## System SOCKS5 proxy

The helper target `oretrace-macos-proxy` includes the Swift files in
`macos/proxy` and uses SystemConfiguration, CoreFoundation and Security.
Supply its executable with `--proxy-helper`, `proxyHelper` in settings, or
`PATH`.

```sh
swiftc -O macos/proxy/*.swift -o "$HOME/.local/bin/oretrace-macos-proxy"
oretrace --system-proxy
oretrace --system-proxy connect PROFILE_ID
oretrace proxy status
oretrace proxy restore
```

Apps that honor macOS SOCKS settings use Oretrace's loopback listener. The helper
targets enabled physical Wi-Fi and Ethernet services in the current network
location. It declines to apply when those services already use a manual proxy,
PAC or automatic proxy discovery. macOS may request authorization on apply and
restore separately. Oretrace checks that macOS publishes the expected SOCKS
host and port before reporting activation. If that times out, it attempts to
restore the prior settings.

The journal records the previous SOCKS settings before any preference mutation.
Oretrace keeps that listener and journal in place across Xray restarts. It
rejects connections while there is no verified backend. Normal shutdown
restores the original settings before stopping the listener and Xray.
Recovery compares the
current values with the values Oretrace wrote and leaves conflicting edits in
place. A pending journal survives an interruption and blocks another managed
session. `proxy status` reports journal state. A successful restore reports
that SystemConfiguration accepted the commit and apply request. [Apple SCPreferences](https://developer.apple.com/documentation/systemconfiguration/scpreferences)

## Packet tunnel and session kill switch

Use the signed host executable inside `Oretrace.app` as `--tunnel-helper` or
`tunnelHelper`. `tunnel install` requests activation explicitly.

```sh
oretrace tunnel install
oretrace tunnel status
oretrace tunnel connect PROFILE_ID --kill-switch
oretrace tunnel stop
```

The provider installs IPv4 and IPv6 routes and tunnel DNS, then gives packets
to the embedded Xray core. `--endpoint IP` can pin the dial address for a
hostname-based profile. Otherwise the CLI resolves it before starting the
tunnel. `--dns IP,IP` sets up to four DNS servers routed through the tunnel.
The default is `1.1.1.1` and `1.0.0.1`. Provider readiness reports local
startup. Verify egress separately. [Apple VPN routing](https://developer.apple.com/documentation/networkextension/routing-your-vpn-network-traffic)

The kill switch uses Apple's `includeAllNetworks` for the lifetime of the VPN
session. When the provider detects a forwarding failure in strict mode, it
keeps route capture in place while the provider remains active. Apple retains
mandatory exceptions. Behavior after a provider crash or OS teardown, and
coexistence with other VPNs, still require live verification. An explicit
`tunnel stop` releases Oretrace's tunnel. [Apple VPN routing](https://developer.apple.com/documentation/networkextension/routing-your-vpn-network-traffic)

The helpers share a per-user session lease. A remaining recovery file in
`~/.oretrace-session-locks` blocks a conflicting managed session. Use
`oretrace proxy restore` for an interrupted proxy transaction and
`oretrace tunnel stop` to clean up an interrupted tunnel.

### Package the Network Extension

- Create the macOS host app target from the Swift files in `macos/host`. Use the
  host plist template with the registered provider bundle identifier. Configure
  NetworkExtension and SystemExtensions and the matching Developer ID
  entitlements.
- Create the system extension target with the plist and entitlements under
  `macos/tunnel`. Link the C archive and Swift provider as described in the
  [provider integration notes](tunnel/README.md). Embed the result under
  `Oretrace.app/Contents/Library/SystemExtensions`.
- Use matching team IDs, provision the app and extension, sign and notarize the
  distribution, and install the app in `/Applications`. Activation and the
  first tunnel connection may require system approval. [Apple Network Extension deployment](https://developer.apple.com/documentation/technotes/tn3134-network-extension-provider-deployment) · [Apple system extension installation](https://developer.apple.com/documentation/systemextensions/installing-system-extensions-and-drivers)
