package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type subscriptionSource struct {
	URL       string `json:"url"`
	Group     string `json:"group"`
	UserAgent string `json:"userAgent,omitempty"`
	HWID      string `json:"hwid,omitempty"`
}

const defaultSubscriptionUserAgent = "Happ/3.3.6"

func (s subscriptionSource) withCurrentUserAgent() subscriptionSource {
	if s.UserAgent == "Oretrace/0.1.0-dev" {
		s.UserAgent = defaultSubscriptionUserAgent
	}
	return s
}

type savedSubscription struct {
	ID           string    `json:"id"`
	Group        string    `json:"group"`
	ProfileCount int       `json:"profileCount"`
	RefreshedAt  time.Time `json:"refreshedAt"`
}

func (s subscriptionSource) headers() http.Header {
	headers := make(http.Header)
	if s.UserAgent != "" {
		headers.Set("User-Agent", s.UserAgent)
	}
	if s.HWID != "" {
		headers.Set("X-Hwid", s.HWID)
	}
	return headers
}

func checkNewSubscription(ctx context.Context, directory, key string, source subscriptionSource) error {
	dir, err := profileDirectory(directory, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return withProfileStoreLock(ctx, dir, func() error {
		return checkSubscriptionSource(dir, shortHash(key), source)
	})
}

func checkSubscriptionSource(dir, id string, source subscriptionSource) error {
	data, err := readCollectionFile(filepath.Join(dir, id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	current, err := decodeCollection(data)
	if err != nil || current.Source == nil || current.Source.withCurrentUserAgent() != source.withCurrentUserAgent() {
		return errors.New("collection already exists with a different source or options; choose another name or refresh the existing subscription")
	}
	return nil
}

func storeSubscription(ctx context.Context, directory, key string, profiles []profile, source subscriptionSource, validator responseValidator, addOnly bool) error {
	if _, err := subscriptionURL(source.URL); err != nil {
		return err
	}
	if len(profiles) == 0 {
		return errors.New("subscription has no profiles to save")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := profileDirectory(directory, true)
	if err != nil {
		return err
	}
	id := shortHash(key)
	return withProfileStoreLock(ctx, dir, func() error {
		if addOnly {
			if err := checkSubscriptionSource(dir, id, source); err != nil {
				return err
			}
		}
		return writeCollection(dir, id, profileCollection{
			Version:     collectionVersion,
			Source:      &source,
			RefreshedAt: time.Now().UTC(),
			Validator:   validator,
			Profiles:    profiles,
		})
	})
}

func loadSubscriptions(directory string) ([]savedSubscription, error) {
	collections, err := loadCollections(directory, "")
	if err != nil {
		return nil, err
	}
	subscriptions := make([]savedSubscription, 0, len(collections))
	for _, collection := range collections {
		if !collection.refreshable() {
			continue
		}
		subscriptions = append(subscriptions, savedSubscription{
			ID: collection.ID, Group: collection.displayGroup(),
			ProfileCount: len(collection.Profiles), RefreshedAt: collection.RefreshedAt,
		})
	}
	sort.SliceStable(subscriptions, func(i, j int) bool {
		return subscriptions[i].Group < subscriptions[j].Group
	})
	return subscriptions, nil
}

// Increment when the profile parser or libxray's share-link converter changes.
const subscriptionParserVersion = 2

func subscriptionTitle(raw string) string {
	title := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(title), "base64:") {
		data, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(strings.TrimSpace(title[7:]), "="))
		if err != nil {
			return ""
		}
		title = string(data)
	}
	if len(title) > 512 || !utf8.ValidString(title) {
		return ""
	}
	return cleanLabel(title)
}

func (c profileCollection) displayGroup() string {
	if len(c.Profiles) > 0 && c.Profiles[0].Group != "" {
		return cleanLabel(c.Profiles[0].Group)
	}
	return cleanLabel(c.Source.Group)
}

type responseValidator struct {
	ETag   string `json:"etag,omitempty"`
	Digest string `json:"sha256,omitempty"`
	Parser int    `json:"parser,omitempty"`
}

func (r subscriptionResponse) validator() responseValidator {
	digest := sha256.Sum256(r.body)
	return responseValidator{ETag: r.etag, Digest: hex.EncodeToString(digest[:]), Parser: subscriptionParserVersion}
}

type subscriptionRefresh struct {
	group             string
	profiles, skipped int
	unchanged         bool
}

func refreshSubscription(ctx context.Context, directory, id string) (subscriptionRefresh, error) {
	var result subscriptionRefresh
	if !isSubscriptionID(id) {
		return result, errors.New("invalid subscription ID; run oretrace subscriptions")
	}
	dir, err := profileDirectory(directory, false)
	if errors.Is(err, os.ErrNotExist) {
		return result, errors.New("unknown subscription ID; run oretrace subscriptions")
	}
	if err != nil {
		return result, err
	}
	path := filepath.Join(dir, id+".json")
	before, err := readCollectionFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return result, errors.New("unknown subscription ID; run oretrace subscriptions")
	}
	if err != nil {
		return result, err
	}
	collection, err := decodeCollection(before)
	if err != nil {
		return result, err
	}
	if collection.Source == nil {
		return result, errors.New("collection has no subscription URL to refresh")
	}
	previous := collection.Validator
	if len(collection.Profiles) == 0 || previous.Parser != subscriptionParserVersion {
		previous = responseValidator{}
	}
	source := collection.Source.withCurrentUserAgent()
	userAgentChanged := source.UserAgent != collection.Source.UserAgent
	etag := previous.ETag
	if userAgentChanged {
		etag = ""
	}
	response, err := fetchSubscription(ctx, source.URL, source.headers(), etag)
	if err != nil {
		return result, err
	}
	result.unchanged = response.notModified
	if !response.notModified {
		collection.Validator = response.validator()
		group := cleanLabel(source.Group)
		if id == shortHash(source.URL) {
			group = collection.displayGroup()
			if response.title != "" {
				group = response.title
			}
		}
		result.unchanged = collection.Validator.Digest == previous.Digest && group == collection.displayGroup()
		if !result.unchanged {
			collection.Profiles, result.skipped, err = parseProfiles(response.body, group)
			if err != nil {
				return result, err
			}
			collection.RefreshedAt = time.Now().UTC()
		}
	}
	result.group = collection.displayGroup()
	result.profiles = len(collection.Profiles)
	collection.Source = &source
	err = withProfileStoreLock(ctx, dir, func() error {
		current, err := readCollectionFile(path)
		if errors.Is(err, os.ErrNotExist) || (err == nil && !bytes.Equal(current, before)) {
			return errors.New("subscription changed while refreshing; try again")
		}
		if err != nil {
			return err
		}
		if !userAgentChanged && result.unchanged && collection.Validator == previous {
			return nil
		}
		return writeCollection(dir, id, collection)
	})
	return result, err
}

func isSubscriptionID(id string) bool {
	if len(id) != 16 || id != strings.ToLower(id) {
		return false
	}
	var decoded [8]byte
	_, err := hex.Decode(decoded[:], []byte(id))
	return err == nil
}
