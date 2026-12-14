//go:build !darwin

package main

import "errors"

func wifiDialer(wifiRequest) (wifiDial, error) {
	return nil, errors.New("Wi-Fi sign-in requires macOS")
}
