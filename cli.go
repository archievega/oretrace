package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"oretrace/internal/cli"
	"oretrace/internal/config"
	"oretrace/internal/library"
	"oretrace/internal/telemetry"
)

type profile = library.Profile

// runOptions is copied per session. Mutating a copy cannot change the
// defaults loaded from disk or the next connection's network mode.
type runOptions struct {
	config.Settings
	profileDir   string
	requireOwner bool
	tunSwitch    <-chan profile
	split        splitRules
	geoDir       string
	systemProxy  bool
	tun          bool
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("oretrace", flag.ContinueOnError)
	flags.SetOutput(stderr)
	defaultDir, defaultDirErr := os.UserConfigDir()
	configDir := flags.String("config-dir", filepath.Join(defaultDir, "oretrace"), "configuration and profile directory")
	xray := flags.String("xray", "", "path to Xray (overrides settings.json)")
	port := flags.Int("socks-port", 0, "local SOCKS5 port (overrides settings.json)")
	probe := flags.String("probe-url", "", "HTTP URL used to verify traffic through the selected mode")
	noProbe := flags.Bool("no-probe", false, "start SOCKS5 without external HTTP checks")
	tun := flags.Bool("tun", runtime.GOOS == "darwin", "use native TUN for tui or connect on macOS (requires approval)")
	socks := flags.Bool("socks", false, "start only a local SOCKS5 listener")
	systemProxy := flags.Bool("system-proxy", false, "apply macOS system SOCKS5 while the session is running")
	proxyHelper := flags.String("proxy-helper", "", "path to the oretrace-macos-proxy helper")
	tunnelHelper := flags.String("tunnel-helper", "", "path to the signed oretrace-macos-tunnel host")
	minecraftJar := flags.String("minecraft-jar", "", "use the local Minecraft Java 1.20.1 menu textures in Ghostty")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Oretrace · Terminal client for Xray\n\n"+
			"Usage: oretrace [options] [tui | tray | list | import | subscriptions | refresh | connect | helper | proxy | tunnel | doctor | version]\n\n"+
			"  tui                     Open the profile selector\n"+
			"  tray                    Open the macOS menu bar client\n"+
			"  list [--json]           List saved profiles\n"+
			"  import [--name NAME]    Read a subscription URL, share links or Xray JSON from stdin\n"+
			"  import --file PATH      Import from a file\n"+
			"  subscriptions [--json] List refreshable subscriptions without their URLs\n"+
			"  refresh ID | --all      Refresh saved subscriptions on demand\n"+
			"  connect ID | --last     Run a saved profile in the foreground until Ctrl+C\n"+
			"  helper install | status | upgrade | remove  Manage the macOS TUN helper\n"+
			"  proxy status | restore  Inspect or recover the macOS proxy transaction\n"+
			"  tunnel install          Request activation of the signed Oretrace system extension\n"+
			"  tunnel status | stop    Read or stop an Oretrace Network Extension session\n"+
			"  tunnel connect ID       Use the signed macOS packet tunnel host\n"+
			"  doctor                  Check local configuration and Xray availability\n"+
			"  history [--week]        Local TUN timings or seven-day summary\n"+
			"  split list | preset full|russia|smart|custom | ads on|off | reset\n"+
			"  split add|remove <domain|ip|app|geosite|geoip> VALUE [direct|vpn|block]\n"+
			"  version                 Print the Oretrace version\n\nOptions:")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	args = flags.Args()
	command := "tui"
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	switch command {
	case "history":
		if len(args) > 1 || len(args) == 1 && args[0] != "--week" {
			return errors.New("usage: oretrace history [--week]")
		}
		dir, err := sessionStateDirectory()
		if err != nil {
			return err
		}
		if len(args) == 1 {
			return telemetry.Print(stdout, dir)
		}
		printTunHistory(stdout, dir)
		return nil
	case "helper":
		return serviceCommand(ctx, args, stdout)
	case "help":
		flags.Usage()
		return nil
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	case "tui", "tray", "list", "import", "subscriptions", "refresh", "connect", "proxy", "tunnel", "doctor", "split":
	default:
		return errors.New("unknown command; run oretrace --help")
	}
	if defaultDirErr != nil && *configDir == filepath.Join(defaultDir, "oretrace") {
		return errors.New("no user configuration directory; set --config-dir")
	}
	if command == "split" {
		if len(args) > 0 && args[0] != "list" && args[0] != "reset" && *configDir == filepath.Join(defaultDir, "oretrace") {
			if err := checkSplitSupport(ctx, ""); err != nil {
				return err
			}
		}
		return splitCommand(ctx, *configDir, args, stdout)
	}
	prefs, err := config.Load(*configDir, library.DefaultSubscriptionUserAgent)
	if err != nil {
		return err
	}
	cfg := runOptions{Settings: prefs}
	if *xray != "" {
		cfg.Xray = *xray
	}
	if *port != 0 {
		cfg.SOCKSPort = *port
	}
	// Only an explicit --tun conflicts with another mode. The macOS default
	// applies to sessions, never to library, diagnostic or recovery commands.
	explicitTUN := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "tun" {
			explicitTUN = *tun
		}
	})
	if (*socks && *systemProxy) || (explicitTUN && (*socks || *systemProxy)) {
		return errors.New("choose one of --tun, --socks or --system-proxy")
	}
	if command == "tui" || command == "connect" {
		cfg.profileDir = *configDir
		cfg.systemProxy = *systemProxy
		cfg.tun = *tun && !*socks && !*systemProxy
		if cfg.tun && *noProbe {
			return errors.New("TUN requires HTTP checks · use --socks --no-probe for local SOCKS5")
		}
	} else if explicitTUN || *socks || *systemProxy {
		return errors.New("network mode flags apply only to tui and connect")
	}
	if *proxyHelper != "" {
		cfg.ProxyHelper = *proxyHelper
	}
	if *tunnelHelper != "" {
		cfg.TunnelHelper = *tunnelHelper
	}
	if *minecraftJar != "" {
		cfg.MinecraftJar = *minecraftJar
	}
	if *probe != "" {
		cfg.ProbeURL = *probe
	}
	if *noProbe {
		if *probe != "" {
			return errors.New("choose --probe-url or --no-probe")
		}
		cfg.ProbeURL = ""
	}
	if command == "proxy" {
		return proxyCommand(ctx, cfg.ProxyHelper, args, stdout)
	}
	if command == "tunnel" {
		return tunnelCommand(ctx, cfg.TunnelHelper, *configDir, args, stdout, stderr)
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	switch command {
	case "tray":
		return trayCommand(ctx, cfg, *configDir, args, stdin, stdout)
	case "import":
		return cli.ImportProfiles(ctx, cfg.UserAgent, *configDir, args, stdin, stdout, stderr)
	case "subscriptions":
		return cli.ListSubscriptions(*configDir, args, stdout)
	case "refresh":
		return cli.RefreshSubscriptions(ctx, *configDir, args, stdout)
	case "doctor":
		if len(args) != 0 {
			return errors.New("usage: oretrace doctor")
		}
		return doctor(cfg, *configDir, stdout)
	case "connect":
		return connectCommand(ctx, cfg, *configDir, args, stdin, stdout, stderr)
	}
	profiles, err := library.LoadProfiles(*configDir)
	if err != nil {
		return err
	}
	if command == "list" {
		return cli.ListProfiles(profiles, args, stdout)
	}
	if len(args) != 0 {
		return errors.New("usage: oretrace tui")
	}
	return runTUI(ctx, cfg, *configDir, profiles, stdin, stdout)
}

func doctor(cfg runOptions, directory string, out io.Writer) error {
	fmt.Fprintf(out, "Oretrace %s · %s/%s\n", version, runtime.GOOS, runtime.GOARCH)
	profiles, subscriptions, err := library.Counts(directory)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Profiles: %d · refreshable subscriptions: %d\n", profiles, subscriptions)
	if runtime.GOOS == "darwin" {
		fmt.Fprintln(out, "Default mode: macOS TUN")
		if dir, err := sessionStateDirectory(); err == nil {
			printTUNReport(out, dir)
			printLastResume(out, dir)
		}
	} else {
		fmt.Fprintf(out, "Mode: loopback SOCKS5 · 127.0.0.1:%d\n", cfg.SOCKSPort)
	}
	if cfg.ProbeURL == "" {
		fmt.Fprintln(out, "External health probe: disabled")
	} else {
		fmt.Fprintln(out, "External health probe: configured")
	}
	if _, err := exec.LookPath(cfg.Xray); err != nil {
		return errors.New("Xray executable unavailable; set --xray or xray in settings.json")
	}
	fmt.Fprintln(out, "Xray: executable found")
	return nil
}
