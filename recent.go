package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
)

const recentProfileFile = ".last-verified"

type verifiedProfile struct {
	ID, Collection, Name, Fingerprint string
}

func rememberProfile(directory string, p profile) error {
	dir, err := profileDirectory(directory, true)
	if err != nil {
		return err
	}
	fingerprint, err := outboundFingerprint(p)
	if err != nil {
		return err
	}
	return writePrivateJSON(dir, recentProfileFile, verifiedProfile{p.ID, p.CollectionID, p.Name, fingerprint})
}

func recentProfile(directory string, profiles []profile) (int, error) {
	dir, err := profileDirectory(directory, false)
	if err != nil {
		return -1, err
	}
	data, err := readCollectionFile(filepath.Join(dir, recentProfileFile))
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

func outboundFingerprint(p profile) (string, error) {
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
