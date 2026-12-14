package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"oretrace/internal/library"
	"oretrace/internal/privatefile"
)

// Only opaque IDs are persisted. A replacement profile with the same name
// never silently inherits a shortcut, even across subscription refreshes.
const trayPreferencesFile = ".tray-preferences"

type trayPreferences struct {
	Favorites []string
	Recent    []string
}

type trayEntry struct {
	ID, Name, Group, Endpoint string
}

type trayLibrary struct {
	trayPreferences
	Servers  []trayEntry
	Notice   string
	readOnly bool
	targets  map[string]trayProfile
	files    map[string]os.FileInfo
}

func (l *trayLibrary) load(directory string) {
	*l = trayLibrary{Servers: []trayEntry{}}
	l.files = profileFiles(directory)
	profiles, err := library.LoadProfiles(directory)
	if err != nil {
		l.files = nil
		l.readOnly = true
		l.Notice = "Cannot read profiles. Check the library in Ghostty."
		return
	}
	// Reuse the selector's stable suffixes for subscriptions with equal titles.
	groups := map[string]string{}
	for _, group := range serverCollections(profiles)[1:] {
		groups[group.id] = group.name + group.suffix
	}
	l.targets = make(map[string]trayProfile, len(profiles))
	for _, p := range profiles {
		name := profileDisplayName(p)
		l.targets[p.ID] = trayProfile{p.ID, name}
		l.Servers = append(l.Servers, trayEntry{p.ID, name, groups[p.CollectionID], p.Endpoint})
	}
	dir, err := library.Directory(directory, false)
	if err != nil {
		return
	}
	data, err := privatefile.Read(filepath.Join(dir, trayPreferencesFile))
	if !errors.Is(err, os.ErrNotExist) {
		if err != nil || json.Unmarshal(data, &l.trayPreferences) != nil {
			l.trayPreferences = trayPreferences{}
			l.readOnly = true
			l.Notice = "Cannot read saved shortcuts."
			return
		}
	}
	if len(l.Recent) == 0 {
		if i, err := library.RecentProfile(directory, profiles); err == nil {
			l.Recent = []string{profiles[i].ID}
		}
	}
}

func (l *trayLibrary) save(directory string, prefs trayPreferences) {
	if l.readOnly {
		return
	}
	dir, err := library.Directory(directory, false)
	if err != nil || privatefile.WriteJSON(dir, trayPreferencesFile, prefs) != nil {
		l.Notice = "Could not save shortcuts."
		return
	}
	l.trayPreferences = prefs
	l.Notice = ""
}

func (l *trayLibrary) verified(directory, id string) bool {
	if l.readOnly || id == "" || (len(l.Recent) > 0 && l.Recent[0] == id) {
		return false
	}
	prefs := l.trayPreferences
	prefs.Recent = []string{id}
	for _, previous := range l.Recent {
		if previous != id {
			prefs.Recent = append(prefs.Recent, previous)
		}
		if len(prefs.Recent) == 6 {
			break
		}
	}
	l.save(directory, prefs)
	return true
}

// Store writes replace files atomically. Use metadata only to reuse display
// names in the tray. Both the CLI and the owner validate the actual profile.
func profileFiles(directory string) map[string]os.FileInfo {
	dir, err := library.Directory(directory, false)
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	files := make(map[string]os.FileInfo)
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		files[entry.Name()] = info
	}
	return files
}

func (l *trayLibrary) current(directory string) bool {
	if l.files == nil {
		return false
	}
	files := profileFiles(directory)
	if files == nil || len(files) != len(l.files) {
		return false
	}
	for name, info := range files {
		old := l.files[name]
		if old == nil || !os.SameFile(old, info) || old.Mode() != info.Mode() ||
			old.Size() != info.Size() || !old.ModTime().Equal(info.ModTime()) {
			return false
		}
	}
	return true
}

func (l *trayLibrary) favorite(directory, id string) {
	if !slices.ContainsFunc(l.Servers, func(p trayEntry) bool { return p.ID == id }) {
		return
	}
	prefs := l.trayPreferences
	prefs.Favorites = slices.Clone(l.Favorites)
	if i := slices.Index(prefs.Favorites, id); i >= 0 {
		prefs.Favorites = slices.Delete(prefs.Favorites, i, i+1)
	} else {
		prefs.Favorites = append(prefs.Favorites, id)
	}
	l.save(directory, prefs)
}
