# Oretrace process and package boundaries

The module root builds the CLI with `go build .`. It connects terminal and menu commands to the session supervisor. The installed TUN owner uses its own versioned protocol. A change to the terminal or menu must keep the installed owner compatible.

## Ownership

| Component | State it owns |
| --- | --- |
| `internal/config` | Defaults, strict decoding and validation of `settings.json` |
| `runOptions` | One invocation's settings copy, mode, helper policy, paths, split rules and switch channel |
| `internal/library` | Profile IDs, parsing, imports, subscriptions, refresh and verified profile history |
| `internal/privatefile` | File permissions, locking and atomic JSON writes |
| `internal/cli` | Library command flags and text or JSON output |
| `internal/telemetry` | Local weekly TUN statistics and core resource samples |
| `internal/netwatch` | Route snapshots, sleep detection and network generations |
| `internal/wifilogin` | Captive portal detection and the temporary authenticated sign-in proxy |
| `internal/ipc` | The private event format between a connection process and the tray |
| `traySession` | Active and pending targets, pause, recovery and the child connection process |
| `trayMenu` | The Swift child process, its private pipes and bounded restart policy |

The terminal model composes `tuiLibrary`, `tuiSession` and `tuiViewport`. The selection belongs to each window. Moving the cursor has no effect on a connection. A confirmed switch gets a pending target. Only a matching switch result can replace the active target. A probe that spans a wake or a route change cannot verify the new network generation.

## Recovery and exit identity

Recovery retries the chosen profile. Future cross-profile failover must be optional and off by default. Some users need a specific public exit IP. A provider pool may change its exit within a single profile, so a strict IP policy would also need to verify the exit and block protected traffic when it cannot be confirmed.

## Tray lifecycle

1. An attached window receives a full snapshot on its private Unix socket. A single sender preserves command order and keeps room for Disconnect. Each window has its own outbound snapshot queue. A stalled window can detach without stalling the supervisor.
2. The supervisor starts a connection child with `ORETRACE_TRAY_SWITCH=1` and `ORETRACE_TRAY_EVENTS=1`. Switch IDs go to stdin. The child writes `oretrace-events/1` and one JSON event per line to stdout. Only switch results carry a profile ID. A missing latency and zero milliseconds are distinct.
3. Older clients still report progress on stderr. The new reader drains both streams before processing exit. Without opt-in, the CLI keeps the human-readable output expected by older trays. Keep raw errors, subscription URLs, outbound documents and credentials out of events.
4. Closing the terminal detaches it. A Swift crash ends the temporary Wi-Fi login and schedules a menu restart. The replacement receives the current snapshot and server library. Explicit Quit stops the connection and the supervisor.

## Local checks

Run the suite from the module root. The optional Xray and WebKit fixtures are disabled below.

```sh
unset ORETRACE_TEST_XRAY ORETRACE_WIFI_FIXTURE
go vet -mod=readonly ./...
go test -mod=readonly -count=1 ./...
go test -mod=readonly -race -count=1 ./...
go test -mod=readonly -run '^$' -bench '^Benchmark(TUI|PortalAnimation|PathCounterChurn)' -benchmem . ./internal/netwatch
```

The restart tests use a temporary Unix socket and simulated child processes. The rendering tests exercise four screens, multiple viewport sizes and monochrome mode. Live macOS route changes and privileged helper installation require separate verification.

The animation benchmark measures the model and view after one full loop. Terminal output and drawing happen separately. Only consecutive portal ticks reuse complete views, with a 1 MiB text limit per window. Other messages invalidate the loop.

The Darwin route benchmark replays 250 synthetic entries with changing traffic counters. It measures the comparison and parsing step. Every real sample still reads the routing table and checks the sleep clock.
