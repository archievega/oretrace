package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"oretrace/internal/privatefile"
)

const collectionVersion = 1
const manualVLESSKey = "oretrace:manual-vless"
const manualVLESSGroup = "Manual"

type profileCollection struct {
	Version     int                 `json:"version"`
	Source      *subscriptionSource `json:"source"`
	RefreshedAt time.Time           `json:"refreshedAt"`
	Validator   responseValidator   `json:"responseValidator,omitzero"`
	Profiles    []Profile           `json:"profiles"`
}

type storedCollection struct {
	ID string
	profileCollection
}

func (c storedCollection) refreshable() bool {
	return c.Source != nil && isSubscriptionID(c.ID)
}

func Directory(directory string, create bool) (string, error) {
	dir := filepath.Join(directory, "profiles")
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("profile store must be a private directory (mode 0700)")
	}
	return dir, nil
}

// SaveProfiles replaces a static collection using the original, unscoped profile IDs.
func SaveProfiles(directory, collection string, profiles []Profile) error {
	dir, err := Directory(directory, true)
	if err != nil {
		return err
	}
	return privatefile.WithLock(context.Background(), dir, func() error {
		return writeCollection(dir, shortHash(collection), profiles)
	})
}

func saveManualVLESS(ctx context.Context, directory string, p Profile) error {
	dir, err := Directory(directory, true)
	if err != nil {
		return err
	}
	id := shortHash(manualVLESSKey)
	return privatefile.WithLock(ctx, dir, func() error {
		var collection profileCollection
		data, err := privatefile.Read(filepath.Join(dir, id+".json"))
		if err == nil {
			collection, err = decodeCollection(data)
			if err != nil || collection.Source != nil {
				return errors.New("could not read the Manual collection")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, existing := range collection.Profiles {
			if existing.ID == p.ID {
				return nil
			}
		}
		return writeCollection(dir, id, append(collection.Profiles, p))
	})
}

func writeCollection(dir, id string, value any) error {
	return privatefile.WriteJSON(dir, id+".json", value)
}

func decodeCollection(data []byte) (profileCollection, error) {
	data = bytes.TrimSpace(data)
	var collection profileCollection
	if bytes.HasPrefix(data, []byte("[")) || bytes.Equal(data, []byte("null")) {
		err := json.Unmarshal(data, &collection.Profiles)
		return collection, err
	}
	if json.Unmarshal(data, &collection) != nil || collection.Version != collectionVersion || collection.Source == nil {
		return profileCollection{}, errors.New("invalid subscription collection format")
	}
	return collection, nil
}

func loadCollections(directory, matchID string) ([]storedCollection, error) {
	dir, err := Directory(directory, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var collections []storedCollection
	for _, file := range files {
		if !file.Type().IsRegular() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		data, err := privatefile.Read(filepath.Join(dir, file.Name()))
		if err != nil {
			return nil, err
		}
		collection, err := decodeCollection(data)
		if err != nil {
			return nil, fmt.Errorf("invalid profile store entry %s", CleanLabel(file.Name()))
		}
		stored := storedCollection{ID: strings.TrimSuffix(file.Name(), ".json"), profileCollection: collection}
		stored.validateProfiles(matchID)
		collections = append(collections, stored)
	}
	return collections, nil
}

// Check both ID formats before decoding outbound settings. A matching ID
// only selects candidates, never replaces validation of the profile or pool.
func (c *storedCollection) validateProfiles(matchID string) {
	refreshable := c.refreshable()
	seen := make(map[string]bool)
	valid := c.Profiles[:0]
	for i := range c.Profiles {
		entry := &c.Profiles[i]
		if entry.ID == "" {
			continue
		}
		id := scopedID(c.ID, entry.ID)
		if seen[id] || (matchID != "" && matchID != id && matchID != entry.ID) {
			continue
		}
		p, ok := restoreProfile(*entry)
		if !ok {
			continue
		}
		seen[id] = true
		p.ID = id
		p.Name = CleanLabel(entry.Name)
		p.CollectionID, p.Refreshable = c.ID, refreshable
		valid = append(valid, p)
	}
	clear(c.Profiles[len(valid):])
	c.Profiles = valid
}

// LoadProfiles revalidates the store and returns profiles with collection-scoped IDs.
func LoadProfiles(directory string) ([]Profile, error) {
	return loadMatchingProfiles(directory, "")
}

func loadMatchingProfiles(directory, id string) ([]Profile, error) {
	collections, err := loadCollections(directory, id)
	if err != nil {
		return nil, err
	}
	groups := make([][]Profile, len(collections))
	for i := range collections {
		groups[i] = collections[i].Profiles
	}
	profiles := slices.Concat(groups...)
	sort.SliceStable(profiles, func(i, j int) bool {
		// Keep the provider's order inside each subscription.
		return profiles[i].Group < profiles[j].Group
	})
	return profiles, nil
}

var (
	ErrUnknownProfile   = errors.New("unknown profile ID; run oretrace list")
	ErrAmbiguousProfile = errors.New("legacy ID matches several collections; use the ID from oretrace list")
)

// LoadProfileByID accepts legacy IDs only when they identify a unique profile.
func LoadProfileByID(directory, id string) (Profile, error) {
	matches, err := loadMatchingProfiles(directory, id)
	if err != nil {
		return Profile{}, err
	}
	if id == "" || len(matches) == 0 {
		return Profile{}, ErrUnknownProfile
	}
	// The collection-scoped ID takes precedence over any legacy matches.
	for _, p := range matches {
		if p.ID == id {
			return p, nil
		}
	}
	if len(matches) > 1 {
		return Profile{}, ErrAmbiguousProfile
	}
	return matches[0], nil
}

// Counts returns validated profile and refreshable subscription counts in one pass.
func Counts(directory string) (int, int, error) {
	collections, err := loadCollections(directory, "")
	if err != nil {
		return 0, 0, err
	}
	var profiles, subscriptions int
	for _, collection := range collections {
		profiles += len(collection.Profiles)
		if collection.refreshable() {
			subscriptions++
		}
	}
	return profiles, subscriptions, nil
}

func scopedID(collectionID, profileID string) string {
	return shortHash(collectionID + "\x00" + profileID)
}
