package library

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"

	"oretrace/internal/privatefile"
)

const recentProfileFile = ".last-verified"

type verifiedProfile struct {
	ID, Collection, Name, Fingerprint string
}

func RememberProfile(directory string, p Profile) error {
	dir, err := Directory(directory, true)
	if err != nil {
		return err
	}
	fingerprint, err := outboundFingerprint(p)
	if err != nil {
		return err
	}
	return privatefile.WriteJSON(dir, recentProfileFile, verifiedProfile{p.ID, p.CollectionID, p.Name, fingerprint})
}

// RecentProfile returns the index of the last verified profile if its configuration still matches.
func RecentProfile(directory string, profiles []Profile) (int, error) {
	dir, err := Directory(directory, false)
	if err != nil {
		return -1, err
	}
	data, err := privatefile.Read(filepath.Join(dir, recentProfileFile))
	if err != nil {
		return -1, err
	}
	var marker verifiedProfile
	if json.Unmarshal(data, &marker) != nil || marker.ID == "" || marker.Fingerprint == "" {
		return -1, errors.New("invalid last-verified profile marker")
	}
	index := -1
	ambiguous := false
	for i, p := range profiles {
		if p.CollectionID != marker.Collection || p.Name != marker.Name {
			continue
		}
		fingerprint, err := outboundFingerprint(p)
		if err != nil || fingerprint != marker.Fingerprint {
			continue
		}
		if p.ID == marker.ID {
			return i, nil
		}
		if index >= 0 {
			ambiguous = true
		}
		index = i
	}
	if ambiguous {
		return -1, errors.New("several saved profiles match the last verified configuration; choose one")
	}
	if index >= 0 {
		return index, nil
	}
	return -1, errors.New("last verified profile changed or was removed; choose it again")
}

func outboundFingerprint(p Profile) (string, error) {
	data, err := p.identityJSON()
	if err != nil {
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var outbound any
	if err := decoder.Decode(&outbound); err != nil {
		return "", err
	}
	canonical, err := json.Marshal(outbound)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

// A profile can retain focus after a rename or a change to its configuration.
// Require a unique match in the library before considering the visible rows.
func MatchProfile(profiles []Profile, selected Profile) int {
	if selected.ID == "" {
		return -1
	}
	if index := slices.IndexFunc(profiles, func(p Profile) bool { return p.ID == selected.ID }); index >= 0 {
		return index
	}
	previous, _ := outboundFingerprint(selected)
	sameConfig, sameEndpoint := -1, -1
	configMatches, endpointMatches := 0, 0
	for i, p := range profiles {
		if p.CollectionID != selected.CollectionID || p.Protocol != selected.Protocol || p.Endpoint != selected.Endpoint {
			continue
		}
		if fingerprint, err := outboundFingerprint(p); err == nil && fingerprint == previous {
			configMatches++
			sameConfig = i
		}
		if p.Name == selected.Name && p.Endpoint != "" && p.Transport == selected.Transport && p.Security == selected.Security {
			endpointMatches++
			sameEndpoint = i
		}
	}
	if configMatches == 1 {
		return sameConfig
	}
	if endpointMatches == 1 {
		return sameEndpoint
	}
	return -1
}
