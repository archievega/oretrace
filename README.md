<h1 align="center">
  <img src="docs/images/oretrace.svg" width="428" alt="Oretrace">
</h1>

<p align="center">
  <strong>An Xray VPN client for macOS, in your terminal and menu bar.</strong><br>
  Native TUN · Split tunneling · HTTP latency checks · Wake recovery
</p>

<p align="center">
  <a href="#install-on-macos">Install</a> ·
  <a href="#first-connection">First connection</a> ·
  <a href="#server-library">Shortcuts</a> ·
  <a href="docs/guide.md">User guide</a> ·
  <a href="docs/README.ru.md">По-русски</a>
</p>

![Oretrace in Ghostty. Frankfurt is connected, Helsinki is selected, and the purple portal is lit.](docs/images/portal.png)

**Frankfurt is active. Helsinki is selected.** Press <kbd>Enter</kbd> and Oretrace checks Helsinki over HTTP and DNS. If the checks fail, Frankfurt stays active. On success, new connections move to Helsinki. Existing streams can finish on Frankfurt. [How switching works](docs/guide.md#tun-switching)

## Install on macOS

Build from source on **macOS 14+** with [Homebrew](https://brew.sh/), Go 1.27.3 or later and the Apple Command Line Tools. You’ll need your own subscription or `vless://` link. Already installed? [Update instead](#update).

**1. Get the tools and source.** If the [Command Line Tools](https://developer.apple.com/documentation/xcode/installing-the-command-line-tools/) are missing, run `xcode-select --install` and finish the installer first.

```sh
brew install go xray
git clone https://github.com/archievega/oretrace.git
cd oretrace
```

[Ghostty](https://ghostty.org/) is optional. Install it with `brew install --cask ghostty` to open the terminal from the menu bar. Other terminals can attach to the same session.

**2. Build the client and menu bar.** Run this once from the cloned directory as your regular user.

```sh
export PATH="$HOME/.local/bin:$PATH"
dest="$HOME/.local/libexec/oretrace"
mkdir -p "$dest" "$HOME/.local/bin"

sh macos/utun/build.sh
install -m 755 oretrace-utun "$dest/oretrace-utun"
go build -mod=readonly -o "$dest/oretrace" .
ln -s "$dest/oretrace" "$HOME/.local/bin/oretrace"
sh macos/tray/install.sh --bar "$(command -v xray)"
oretrace doctor
```

Look for **Xray: executable found**. Zero profiles is normal on a fresh install. To keep the commands available in new zsh windows, add `export PATH="$HOME/.local/bin:$PATH"` to `~/.zshrc` if needed.

**3. Enable native TUN.** Disconnect other VPNs first. Run these commands without `sudo`. macOS will ask for administrator approval to install the network helper. Starting the menu bar alone leaves your VPN disconnected.

```sh
oretrace helper install
oretrace helper status
oretrace-bar
```

<details>
<summary>Prefer a local SOCKS5 proxy without administrator access?</summary>

Skip step 3. Run `oretrace --socks`, import a profile and connect. Point your app at `127.0.0.1:11080` using SOCKS5. Only apps configured to use that proxy go through it. Keep the terminal open for this mode.

For apps that follow the macOS proxy settings, see [system proxy setup](macos/README.md#system-socks5-proxy).

</details>

## First connection

1. Click the **shield** in the menu bar, then **Ghostty**. Or run `oretrace-bar attach` in your preferred terminal.
2. Press <kbd>N</kbd> for a subscription or <kbd>V</kbd> for a single VLESS link. Paste it and press <kbd>Enter</kbd> to import.
3. Press <kbd>B</kbd> to browse servers. Choose one with the arrow keys, press <kbd>Enter</kbd> and wait for **TUN verified**.
4. Press <kbd>Q</kbd> to hide the attached terminal. The menu bar keeps the VPN running. Press <kbd>D</kbd> in the terminal to disconnect.

> Running `oretrace` on its own starts a foreground session. Closing that terminal stops the VPN. Use `oretrace-bar` when you want the connection to outlive the window.

## Menu bar and split tunneling

<p align="center">
  <img src="docs/images/menu.png" width="44%" alt="Connected menu with latency, favorites, recent servers and a pause button">
  &nbsp;
  <img src="docs/images/rules.png" width="44%" alt="Ordered rules routing an app through the VPN, sending a category directly and blocking a domain">
</p>

- **Keep a shortlist.** Star servers, revisit recent connections and pause for 5, 15 or 60 minutes. Traffic can go directly while paused.
- **Resume after sleep.** Oretrace waits for a route after a Wi-Fi change and runs a fresh HTTP check before showing the checkmark. The menu can reconnect a previously verified session after an unexpected exit.
- **Choose a route.** Open **Split** for Full VPN, Russia Direct, Smart or Custom. Send an app, domain, IP range or GeoSite/GeoIP group through the VPN, allow it directly or block it. Save and reconnect to apply. [Presets and rule order](docs/guide.md#split-tunneling)
- **Sign in to hotel Wi-Fi.** Open **… → Wi-Fi sign-in**. Only the sign-in checks and that temporary window use the Wi-Fi connection directly for this feature. [How sign-in works](docs/guide.md#hotel-and-café-wi-fi)

> [!IMPORTANT]
> A split rule set to **VPN** applies while TUN is running. It cannot block an app after disconnect. **VPN Only** is experimental and requires a separately signed and approved [Oretrace Guard](macos/guard/README.md). The build above includes only its editor and TUN integration.

## Server library

![Server collections in Ghostty, sorted by HTTP latency with the active server marked LIVE](docs/images/servers.png)

Each subscription has its own collection. Import plain or Base64 lists of share links, or [supported Xray JSON profiles](docs/guide.md#run-locally). Individual VLESS links go into **Manual**.

Press <kbd>P</kbd> to time an HTTP GET through each server in the current results. Press <kbd>S</kbd> during a check and the list sorts when the batch finishes, keeping your selection.

| Keys | Action |
| --- | --- |
| <kbd>H</kbd> / <kbd>B</kbd> | Switch between the portal and library |
| <kbd>Tab</kbd> / <kbd>Shift</kbd> + <kbd>Tab</kbd> | Cycle through subscriptions |
| <kbd>/</kbd> / <kbd>I</kbd> | Search or inspect the full name, address and transport |
| <kbd>P</kbd> / <kbd>S</kbd> | Check HTTP latency or sort by it |
| <kbd>R</kbd> | Refresh the selected subscription |
| <kbd>Enter</kbd> / <kbd>D</kbd> | Connect or disconnect |

Letter [shortcuts](docs/guide.md#keyboard-shortcuts) also work with the Russian keyboard layout. Screenshots use demo profiles and timings. The terminal views use Ghostty, Monocraft and optional [local menu textures](docs/guide.md#terminal-appearance). The text controls also work with `NO_COLOR=1`.

## Update

Quit Oretrace from the shield menu and stop any foreground session. In your existing checkout, run the following. The updater backs up the old binaries and requests approval for the new TUN engine.

```sh
git pull --ff-only
sh macos/utun/package.sh
./bin/update
oretrace-bar
```

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| `oretrace` is missing in a new shell | Check that `~/.local/bin` is on your `PATH`. |
| Ghostty does not open | Run `oretrace-bar attach` in Terminal while the menu is running. |
| A server is missing after import | Choose **… → Reload server list** and check the subscription filter. |
| Recovery takes too long after sleep | Run `oretrace history --week` to compare [wake timings, failed checks and core restarts](macos/README.md#seven-day-tun-statistics). |
| The VPN takes a long time to connect | Run `oretrace doctor` and `oretrace history` to inspect startup and recovery timings. |
| You want to remove the privileged helper | Disconnect and quit the menu, then run `oretrace helper remove`. |

**Keep your subscription private.** Oretrace displays the URL during import. It stores subscription URLs, device IDs and profiles in owner-only plaintext files under `~/Library/Application Support/oretrace`. Keep that directory out of screenshots and bug reports.

[CLI and settings](docs/guide.md) · [macOS permissions and recovery](macos/README.md) · [Offline routing data](geo/README.md) · [Roadmap](ROADMAP.md)
