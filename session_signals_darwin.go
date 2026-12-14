//go:build cgo

package main

/*
#cgo LDFLAGS: -framework CoreFoundation -framework SystemConfiguration -framework IOKit
#include <stdint.h>
typedef struct connectionWatch connectionWatch;
connectionWatch *startConnectionWatch(uintptr_t handle);
void stopConnectionWatch(connectionWatch *watch);
*/
import "C"

import "runtime/cgo"

func subscribeConnectionChanges() (<-chan struct{}, func()) {
	signals := make(chan struct{}, 1)
	handle := cgo.NewHandle(signals)
	watch := C.startConnectionWatch(C.uintptr_t(handle))
	return signals, func() {
		C.stopConnectionWatch(watch)
		handle.Delete()
	}
}

//export oretraceNetworkHint
func oretraceNetworkHint(handle C.uintptr_t) {
	signals := cgo.Handle(handle).Value().(chan struct{})
	select {
	case signals <- struct{}{}:
	default:
	}
}
