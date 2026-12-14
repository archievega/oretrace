package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"

	"oretrace/geo"
)

const version = "0.1.0-dev"

type settings struct {
	Xray         string `json:"xray"`
	SOCKSPort    int    `json:"socksPort"`
	ProbeURL     string `json:"probeURL"`
	Accent       string `json:"accent"`
	UserAgent    string `json:"userAgent"`
	ProxyHelper  string `json:"proxyHelper"`
	TunnelHelper string `json:"tunnelHelper"`
	MinecraftJar string `json:"minecraftJar"`
	profileDir   string
	requireOwner bool
	tunSwitch    <-chan profile
	split        splitRules
	geoDir       string
	systemProxy  bool
	tun          bool
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "internal-guard-version" {
		fmt.Print("guard-v1")
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "internal-guard-ready" {
		if !guardReady() {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "internal-split-version" {
		fmt.Print(geo.Version())
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "internal-utun-core" {
		os.Exit(runUTUNWorker())
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	if len(os.Args) == 2 && (os.Args[1] == "internal-tun-session-v1" || os.Args[1] == "internal-tun-session-v2" || os.Args[1] == "internal-tun-session-v3" || os.Args[1] == "internal-tun-check-v1") {
		os.Exit(ownerMain(ctx, os.Args[1] == "internal-tun-check-v1"))
	}
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "oretrace:", err)
		os.Exit(1)
	}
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
			"  history                 Local TUN startup and switch timings\n"+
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
		if len(args) != 0 {
			return errors.New("usage: oretrace history")
		}
		dir, err := sessionStateDirectory()
		if err != nil {
			return err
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
	cfg, err := readSettings(*configDir)
	if err != nil {
		return err
	}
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
	if err := cfg.validate(); err != nil {
		return err
	}
	switch command {
	case "tray":
		return trayCommand(ctx, cfg, *configDir, args, stdin, stdout)
	case "import":
		return importProfiles(ctx, cfg, *configDir, args, stdin, stdout, stderr)
	case "subscriptions":
		return listSubscriptions(*configDir, args, stdout)
	case "refresh":
		return refreshSubscriptions(ctx, *configDir, args, stdout)
	case "doctor":
		if len(args) != 0 {
			return errors.New("usage: oretrace doctor")
		}
		return doctor(cfg, *configDir, stdout)
	case "connect":
		return connectCommand(ctx, cfg, *configDir, args, stderr)
	}
	profiles, err := loadProfiles(*configDir)
	if err != nil {
		return err
	}
	if command == "list" {
		return listProfiles(profiles, args, stdout)
	}
	if len(args) != 0 {
		return errors.New("usage: oretrace tui")
	}
	return runTUI(ctx, cfg, *configDir, profiles, stdin, stdout)
}

func readSwitchIDs(ctx context.Context, in io.Reader, requests chan<- profile, cancel context.CancelFunc) {
	defer cancel()
	scan := bufio.NewScanner(in)
	scan.Buffer(make([]byte, 128), 256)
	for scan.Scan() {
		id := scan.Text()
		if id == "" || strings.ContainsAny(id, " \t\r\x00") {
			return
		}
		select {
		case requests <- profile{ID: id}:
		case <-ctx.Done():
			return
		default:
			return
		}
	}
}

func connectCommand(ctx context.Context, cfg settings, directory string, args []string, stderr io.Writer) error {
	if cfg.tun && os.Getenv("ORETRACE_TRAY_SWITCH") == "1" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		requests := make(chan profile, 1)
		cfg.tunSwitch = requests
		go readSwitchIDs(ctx, os.Stdin, requests, cancel)
	}
	if cfg.tun && os.Getenv("ORETRACE_REQUIRE_HELPER") == "1" {
		cfg.requireOwner = true
	}
	p, err := connectProfile(directory, args)
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "%s · %s\n", p.Name, p.Endpoint)
	remembered := false
	return runSession(ctx, cfg, p, func(event sessionEvent) {
		if event.State == tunSwitched {
			if next, err := loadProfileByID(directory, event.Detail); err == nil {
				p = next
				remembered = false
			}
		}
		if event.Detail == "" {
			fmt.Fprintln(stderr, cfg.sessionLabel(event.State))
		} else {
			fmt.Fprintf(stderr, "%s — %s\n", cfg.sessionLabel(event.State), event.Detail)
		}
		if event.State == online && !remembered {
			remembered = true
			if err := rememberProfile(directory, p); err != nil {
				fmt.Fprintln(stderr, "Could not remember the verified profile")
			}
		}
	})
}

func connectProfile(directory string, args []string) (profile, error) {
	if len(args) == 1 && args[0] != "--last" {
		return loadProfileByID(directory, args[0])
	}
	profiles, err := loadProfiles(directory)
	if err != nil {
		return profile{}, err
	}
	if len(args) != 1 {
		return profile{}, errors.New("usage: oretrace connect ID | --last")
	}
	index, err := recentProfile(directory, profiles)
	if errors.Is(err, os.ErrNotExist) {
		return profile{}, errors.New("there is no previously verified profile")
	}
	if err != nil {
		return profile{}, err
	}
	return profiles[index], nil
}

func readSettings(directory string) (settings, error) {
	cfg := settings{
		Xray: "xray", SOCKSPort: 11080, ProbeURL: defaultProbeURL,
		Accent: "#52E4B0", UserAgent: defaultSubscriptionUserAgent, ProxyHelper: "oretrace-macos-proxy",
		TunnelHelper: "oretrace-macos-tunnel",
	}
	file, err := os.Open(filepath.Join(directory, "settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	defer file.Close()
	d := json.NewDecoder(file)
	d.DisallowUnknownFields()
	if d.Decode(&cfg) != nil || d.Decode(new(any)) != io.EOF {
		return settings{}, errors.New("invalid settings.json")
	}
	return cfg, nil
}

func (s settings) validate() error {
	if s.Xray == "" || s.SOCKSPort < 1 || s.SOCKSPort > 65535 {
		return errors.New("configure an Xray executable and a SOCKS5 port between 1 and 65535")
	}
	if s.ProbeURL != "" {
		u, err := url.Parse(s.ProbeURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
			return errors.New("probeURL must be an HTTP(S) URL or an empty string")
		}
	}
	if s.Accent != "" && !hexColor.MatchString(s.Accent) {
		return errors.New("accent must be a #RRGGBB color or an empty string")
	}
	return nil
}

var (
	hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	deviceID = regexp.MustCompile(`^[a-zA-Z0-9=-]{10,64}$`)
)

func importProfiles(ctx context.Context, cfg settings, directory string, args []string, in io.Reader, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("oretrace import", flag.ContinueOnError)
	flags.SetOutput(stderr)
	name := flags.String("name", "", "collection name")
	filename := flags.String("file", "", "read input from a file")
	hwid := flags.String("hwid", "", "use and save this device ID for this subscription")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("pipe the subscription URL into oretrace import or use --file")
	}
	if *hwid != "" && !deviceID.MatchString(*hwid) {
		return errors.New("invalid Remnawave device ID")
	}
	group := cleanLabel(*name)
	source := ""
	if *filename != "" {
		f, err := os.Open(*filename)
		if err != nil {
			return errors.New("could not open import file")
		}
		defer f.Close()
		in = f
		source, _ = filepath.Abs(*filename)
		if group == "" {
			group = cleanLabel(filepath.Base(*filename))
		}
	}
	body, err := boundedRead(in)
	if err != nil {
		return err
	}
	text := strings.TrimSpace(string(body))
	if !strings.ContainsAny(text, "\r\n") && (strings.HasPrefix(text, "https://") || strings.HasPrefix(text, "http://")) {
		result, err := importSubscription(ctx, cfg, directory, text, group, *hwid, *name != "", false)
		if err != nil {
			return err
		}
		printImportResult(out, result)
		return nil
	}
	if group == "" {
		group = "Imported"
	}
	if *name != "" {
		source = "named:" + group
	} else if source == "" {
		source = "input:" + shortHash(string(body))
	}
	profiles, skipped, err := parseProfiles(body, group)
	if err != nil {
		return err
	}
	if err := saveProfiles(directory, source, profiles); err != nil {
		return err
	}
	printImportResult(out, importResult{group: group, imported: len(profiles), skipped: skipped})
	return nil
}

type importResult struct {
	group             string
	imported, skipped int
	unchanged         bool
	collectionID      string
}

func importSubscription(ctx context.Context, cfg settings, directory, address, group, hwid string, named, addOnly bool) (importResult, error) {
	u, err := subscriptionURL(address)
	if err != nil {
		return importResult{}, err
	}
	if group == "" {
		group = cleanLabel(u.Hostname())
	}
	source := (subscriptionSource{URL: address, Group: group, UserAgent: cfg.UserAgent, HWID: hwid}).withCurrentUserAgent()
	key := address
	if named {
		key = "named:" + group
	}
	if addOnly {
		if err := checkNewSubscription(ctx, directory, key, source); err != nil {
			return importResult{}, err
		}
	}
	response, err := fetchSubscription(ctx, address, source.headers(), "")
	if err != nil {
		return importResult{}, err
	}
	if !named && response.title != "" {
		group = response.title
	}
	profiles, skipped, err := parseProfiles(response.body, group)
	if err != nil {
		return importResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return importResult{}, err
	}
	if err := storeSubscription(ctx, directory, key, profiles, source, response.validator(), addOnly); err != nil {
		return importResult{}, err
	}
	return importResult{group: group, imported: len(profiles), skipped: skipped, collectionID: shortHash(key)}, nil
}

func printImportResult(out io.Writer, result importResult) {
	fmt.Fprintf(out, "Imported %d profile(s) into %s", result.imported, result.group)
	if result.skipped > 0 {
		fmt.Fprintf(out, " · skipped %d invalid or unsupported entries", result.skipped)
	}
	fmt.Fprintln(out)
}

func listSubscriptions(directory string, args []string, out io.Writer) error {
	if len(args) > 1 || (len(args) == 1 && args[0] != "--json") {
		return errors.New("usage: oretrace subscriptions [--json]")
	}
	subscriptions, err := loadSubscriptions(directory)
	if err != nil {
		return err
	}
	if len(args) == 1 {
		return json.NewEncoder(out).Encode(subscriptions)
	}
	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "ID\tCOLLECTION\tPROFILES\tLAST CONTENT UPDATE")
	for _, sub := range subscriptions {
		fmt.Fprintf(writer, "%s\t%s\t%d\t%s\n", sub.ID, sub.Group, sub.ProfileCount, sub.RefreshedAt.Format("2006-01-02 15:04 MST"))
	}
	return writer.Flush()
}

func refreshSubscriptions(ctx context.Context, directory string, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: oretrace refresh ID | --all")
	}
	subscriptions, err := loadSubscriptions(directory)
	if err != nil {
		return err
	}
	if args[0] != "--all" {
		subscriptions = slices.DeleteFunc(subscriptions, func(sub savedSubscription) bool { return sub.ID != args[0] })
	}
	if len(subscriptions) == 0 {
		return errors.New("no matching subscription; run oretrace subscriptions")
	}
	type outcome struct {
		subscriptionRefresh
		err       error
		attempted bool
	}
	results := make([]outcome, len(subscriptions))
	const maxConcurrentRefreshes = 4
	workers := min(maxConcurrentRefreshes, len(subscriptions))
	jobs := make(chan int, len(subscriptions))
	for i := range subscriptions {
		jobs <- i
	}
	close(jobs)
	var updates sync.WaitGroup
	for range workers {
		updates.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				result, err := refreshSubscription(ctx, directory, subscriptions[i].ID)
				results[i] = outcome{subscriptionRefresh: result, err: err, attempted: true}
			}
		})
	}
	updates.Wait()
	var failures []error
	for i, result := range results {
		sub := subscriptions[i]
		switch {
		case !result.attempted || ctx.Err() != nil && errors.Is(result.err, ctx.Err()):
			continue
		case result.err != nil:
			failures = append(failures, fmt.Errorf("%s: %w", sub.Group, result.err))
		case result.unchanged:
			fmt.Fprintf(out, "%s unchanged · %d saved profile(s)\n", sub.Group, result.profiles)
		default:
			printImportResult(out, importResult{group: result.group, imported: result.profiles, skipped: result.skipped})
		}
	}
	if err := ctx.Err(); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

func doctor(cfg settings, directory string, out io.Writer) error {
	fmt.Fprintf(out, "Oretrace %s · %s/%s\n", version, runtime.GOOS, runtime.GOARCH)
	collections, err := loadCollections(directory, "")
	if err != nil {
		return err
	}
	var profiles, subscriptions int
	for _, collection := range collections {
		profiles += len(collection.Profiles)
		if collection.refreshable() {
			subscriptions++
		}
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

func listProfiles(profiles []profile, args []string, out io.Writer) error {
	if len(args) > 1 || (len(args) == 1 && args[0] != "--json") {
		return errors.New("usage: oretrace list [--json]")
	}
	if len(args) == 1 {
		type summary struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Group     string `json:"group"`
			Protocol  string `json:"protocol"`
			Transport string `json:"transport"`
			Security  string `json:"security"`
			Endpoint  string `json:"endpoint"`
		}
		results := make([]summary, 0, len(profiles))
		for _, p := range profiles {
			results = append(results, summary{p.ID, p.Name, p.Group, p.Protocol, p.Transport, p.Security, p.Endpoint})
		}
		return json.NewEncoder(out).Encode(results)
	}
	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "ID\tNAME\tCOLLECTION\tPROTOCOL\tENDPOINT")
	for _, p := range profiles {
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", p.ID, p.Name, p.Group, p.Protocol, p.Endpoint)
	}
	return writer.Flush()
}
