//go:build !darwin || !cgo

package main

func subscribeConnectionChanges() (<-chan struct{}, func()) {
	return nil, func() {}
}
