//go:build !darwin

package wifilogin

import "errors"

func wifiDialer(Request) (wifiDial, error) {
	return nil, errors.New("Wi-Fi sign-in requires macOS")
}
