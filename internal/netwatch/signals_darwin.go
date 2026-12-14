//go:build cgo

package netwatch

/*
#cgo LDFLAGS: -framework CoreFoundation -framework SystemConfiguration -framework IOKit
#include <stdint.h>
int readWakeKind(void);
typedef struct connectionWatch connectionWatch;
connectionWatch *startConnectionWatch(uintptr_t handle);
void stopConnectionWatch(connectionWatch *watch);
*/
import "C"

import "runtime/cgo"

func Subscribe() (<-chan struct{}, func()) {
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

func systemWake() WakeKind {
	switch C.readWakeKind() {
	case 1:
		return WakeDark
	case 2:
		return WakeForeground
	case 3:
		return WakeLid
	}
	return WakeUnknown
}
