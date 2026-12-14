package library

import (
	"context"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ImportOptions controls the collection identity and subscription request.
type ImportOptions struct {
	Group, UserAgent, HWID string
	Named                  bool // use the explicit group name as key, even when a provider sends a title
	AddOnly                bool // reject an existing collection with different source options
}

// Import reads a subscription URL, share links or Xray JSON. The source path
// gives otherwise unnamed files a stable identity across imports.
func Import(ctx context.Context, directory, source string, in io.Reader, opts ImportOptions) (ImportResult, error) {
	body, err := boundedRead(in)
	if err != nil {
		return ImportResult{}, err
	}
	text := strings.TrimSpace(string(body))
	if !strings.ContainsAny(text, "\r\n") && (strings.HasPrefix(text, "https://") || strings.HasPrefix(text, "http://")) {
		return ImportSubscription(ctx, directory, text, opts)
	}
	group := opts.Group
	if group == "" {
		group = "Imported"
	}
	if opts.Named {
		source = "named:" + group
	} else if source == "" {
		source = "input:" + shortHash(string(body))
	}
	profiles, skipped, err := ParseProfiles(body, group)
	if err != nil {
		return ImportResult{}, err
	}
	if err := SaveProfiles(directory, source, profiles); err != nil {
		return ImportResult{}, err
	}
	return ImportResult{Group: group, Profiles: len(profiles), Skipped: skipped}, nil
}

// ImportResult reports profile counts for both import and refresh. Only a
// subscription import sets CollectionID to request a new selection.
type ImportResult struct {
	Group             string
	Profiles, Skipped int
	Unchanged         bool
	CollectionID      string
}

// ImportSubscription downloads a URL and stores the source for later refresh.
func ImportSubscription(ctx context.Context, directory, address string, opts ImportOptions) (ImportResult, error) {
	u, err := SubscriptionURL(address)
	if err != nil {
		return ImportResult{}, err
	}
	group := opts.Group
	if group == "" {
		group = CleanLabel(u.Hostname())
	}
	source := (subscriptionSource{URL: address, Group: group, UserAgent: opts.UserAgent, HWID: opts.HWID}).withCurrentUserAgent()
	key := address
	if opts.Named {
		key = "named:" + group
	}
	if opts.AddOnly {
		if err := checkNewSubscription(ctx, directory, key, source); err != nil {
			return ImportResult{}, err
		}
	}
	response, err := fetchSubscription(ctx, address, source.headers(), "")
	if err != nil {
		return ImportResult{}, err
	}
	if !opts.Named && response.title != "" {
		group = response.title
	}
	profiles, skipped, err := ParseProfiles(response.body, group)
	if err != nil {
		return ImportResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ImportResult{}, err
	}
	if err := storeSubscription(ctx, directory, key, profiles, source, response.validator(), opts.AddOnly); err != nil {
		return ImportResult{}, err
	}
	return ImportResult{Group: group, Profiles: len(profiles), Skipped: skipped, CollectionID: shortHash(key)}, nil
}

const MaxLinkLength = 8192

// ImportManualVLESS returns the same scoped ID as a subsequent LoadProfiles.
func ImportManualVLESS(ctx context.Context, directory, address string) (Profile, error) {
	address = strings.TrimSpace(address)
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "vless" || u.User == nil || u.User.Username() == "" || u.Hostname() == "" ||
		strings.ContainsAny(address, "\r\n\t ") || utf8.RuneCountInString(address) > MaxLinkLength {
		return Profile{}, errors.New("Paste a single valid vless:// link")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return Profile{}, errors.New("VLESS link must have a port between 1 and 65535")
	}
	profiles, _, err := ParseProfiles([]byte(address), manualVLESSGroup)
	if err != nil || len(profiles) != 1 || profiles[0].Protocol != "vless" || profiles[0].Endpoint == "" {
		return Profile{}, errors.New("Could not read the VLESS profile. Check the link and port")
	}
	p := profiles[0]
	if err := saveManualVLESS(ctx, directory, p); err != nil {
		return p, err
	}
	p.CollectionID = shortHash(manualVLESSKey)
	p.ID = scopedID(p.CollectionID, p.ID)
	return p, nil
}

var deviceID = regexp.MustCompile(`^[a-zA-Z0-9=-]{10,64}$`)

func ValidDeviceID(id string) bool { return deviceID.MatchString(id) }
