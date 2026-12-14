# Offline routing data

The local build includes the supplied Loyalsoldier-Xray.zip snapshot from
2026-12-13. A generated catalog pairs SHA-256 digests with the actual Xray
GeoSite and GeoIP codes and record counts. To replace the snapshot, verify
its source and digests before running `go generate ./geo` and the routing tests.

Only the session owner prepares private Xray assets for a policy that needs
them. The worker receives the location via its own environment. The default
VPN path needs no extraction. Never use a subscription to select files.
Rules are scoped to the TUN inbound. After resolver and verification guards,
ad blocking runs first, then the selected preset or ordered custom rules.
Unmatched connections use the active VPN. A session keeps one snapshot,
including across switches, wake and recovery.

The menu reads and saves the local policy over the existing menu pipe using
an optimistic revision. Saving does not issue any VPN commands. Invalid
settings or missing required assets must fail before activation. Test using
real Xray parsing with local redirected exits and a disposable device.
