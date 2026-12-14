//go:build !darwin || !cgo

package netwatch

func Subscribe() (<-chan struct{}, func()) {
	return nil, func() {}
}
