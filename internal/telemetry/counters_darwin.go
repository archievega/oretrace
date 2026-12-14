//go:build cgo

package telemetry

/*
#include <libproc.h>
#include <mach/mach_time.h>
#include <stdlib.h>
#include <sys/sysctl.h>
#include <net/if.h>
#include <net/if_var.h>
#include <net/route.h>

static int readProcess(int pid, int64_t *cpu, int64_t *rss) {
    struct rusage_info_v0 usage;
    mach_timebase_info_data_t base;
    if (proc_pid_rusage(pid, RUSAGE_INFO_V0, (rusage_info_t *)&usage) ||
        mach_timebase_info(&base) != KERN_SUCCESS || !base.denom) return 0;
    *cpu = (__uint128_t)(usage.ri_user_time + usage.ri_system_time) * base.numer / base.denom;
    *rss = usage.ri_resident_size;
    return 1;
}

// Request only this utun's 64-bit counters. Ignore truncated snapshots.
static int readInterface(const char *name, int64_t *rx, int64_t *tx) {
    unsigned int index = if_nametoindex(name);
    if (!index) return 0;
    int mib[] = {CTL_NET, PF_ROUTE, 0, 0, NET_RT_IFLIST2, (int)index};
    union { struct if_msghdr2 header; char buf[4096]; } data;
    size_t size = sizeof(data);
    if (sysctl(mib, 6, &data, &size, NULL, 0) || size < sizeof(data.header) ||
        data.header.ifm_type != RTM_IFINFO2 || data.header.ifm_index != index) return 0;
    *rx = data.header.ifm_data.ifi_ibytes;
    *tx = data.header.ifm_data.ifi_obytes;
    return 1;
}
*/
import "C"

import "unsafe"

func readCounters(pid int, device string) counters {
	name := C.CString(device)
	defer C.free(unsafe.Pointer(name))
	var cpu, rss, rx, tx C.int64_t
	processOK := C.readProcess(C.int(pid), &cpu, &rss) != 0
	trafficOK := C.readInterface(name, &rx, &tx) != 0
	return counters{int64(cpu), int64(rss), int64(rx), int64(tx), processOK, trafficOK}
}
