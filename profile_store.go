package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

const collectionVersion = 1
const manualVLESSKey = "oretrace:manual-vless"
const manualVLESSGroup = "Manual"

type profileCollection struct {
	Version     int                 `json:"version"`
	Source      *subscriptionSource `json:"source"`
	RefreshedAt time.Time           `json:"refreshedAt"`
	Validator   responseValidator   `json:"responseValidator,omitzero"`
	Profiles    []profile           `json:"profiles"`
}

type storedCollection struct {
	ID string
	profileCollection
}

func (c storedCollection) refreshable() bool {
	return c.Source != nil && isSubscriptionID(c.ID)
}

func profileDirectory(directory string, create bool) (string, error) {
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

func saveProfiles(directory, collection string, profiles []profile) error {
	dir, err := profileDirectory(directory, true)
	if err != nil {
		return err
	}
	return withProfileStoreLock(context.Background(), dir, func() error {
		return writeCollection(dir, shortHash(collection), profiles)
	})
}

func saveManualVLESS(ctx context.Context, directory string, p profile) error {
	dir, err := profileDirectory(directory, true)
	if err != nil {
		return err
	}
	id := shortHash(manualVLESSKey)
	return withProfileStoreLock(ctx, dir, func() error {
		var collection profileCollection
		data, err := readCollectionFile(filepath.Join(dir, id+".json"))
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

func withProfileStoreLock(ctx context.Context, dir string, update func() error) error {
	lock, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			if err := ctx.Err(); err != nil {
				return err
			}
			return update()
		case errors.Is(err, syscall.EINTR):
		case errors.Is(err, syscall.EWOULDBLOCK):
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(25 * time.Millisecond):
			}
		default:
			return err
		}
	}
}

func writeCollection(dir, id string, value any) error {
	return writePrivateJSON(dir, id+".json", value)
}

func writePrivateJSON(dir, name string, value any) error {
	file, err := os.CreateTemp(dir, ".oretrace-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := json.NewEncoder(file).Encode(value); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, name))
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

func readCollectionFile(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("profile store entry must be a regular file")
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) && info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("stored subscription must be private (mode 0600)")
	}
	return data, nil
}

func loadCollections(directory, matchID string) ([]storedCollection, error) {
	dir, err := profileDirectory(directory, false)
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
		data, err := readCollectionFile(filepath.Join(dir, file.Name()))
		if err != nil {
			return nil, err
		}
		collection, err := decodeCollection(data)
		if err != nil {
			return nil, fmt.Errorf("invalid profile store entry %s", cleanLabel(file.Name()))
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
		id := shortHash(c.ID + "\x00" + entry.ID)
		if seen[id] || (matchID != "" && matchID != id && matchID != entry.ID) {
			continue
		}
		p, ok := restoreProfile(*entry)
		if !ok {
			continue
		}
		seen[id] = true
		p.ID = id
		p.Name = cleanLabel(entry.Name)
		p.CollectionID, p.Refreshable = c.ID, refreshable
		valid = append(valid, p)
	}
	clear(c.Profiles[len(valid):])
	c.Profiles = valid
}

func loadProfiles(directory string) ([]profile, error) {
	return loadMatchingProfiles(directory, "")
}

func loadMatchingProfiles(directory, id string) ([]profile, error) {
	collections, err := loadCollections(directory, id)
	if err != nil {
		return nil, err
	}
	groups := make([][]profile, len(collections))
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
	errUnknownProfile   = errors.New("unknown profile ID; run oretrace list")
	errAmbiguousProfile = errors.New("legacy ID matches several collections; use the ID from oretrace list")
)

func loadProfileByID(directory, id string) (profile, error) {
	matches, err := loadMatchingProfiles(directory, id)
	if err != nil {
		return profile{}, err
	}
	if id == "" || len(matches) == 0 {
		return profile{}, errUnknownProfile
	}
	// The collection-scoped ID takes precedence over any legacy matches.
	for _, p := range matches {
		if p.ID == id {
			return p, nil
		}
	}
	if len(matches) > 1 {
		return profile{}, errAmbiguousProfile
	}
	return matches[0], nil
}
