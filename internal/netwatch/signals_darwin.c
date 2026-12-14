//go:build cgo

#include <IOKit/IOMessage.h>
#include <IOKit/pwr_mgt/IOPMLib.h>
#include <SystemConfiguration/SystemConfiguration.h>
#include <dispatch/dispatch.h>
#include <stdlib.h>
#include "_cgo_export.h"

struct connectionWatch {
    uintptr_t handle;
    dispatch_queue_t queue;
    SCDynamicStoreRef store;
    io_connect_t power;
    io_object_t notifier;
    IONotificationPortRef port;
};

// A late callback on the serial queue must not dereference a retired watch.
static const char watchKey;

static void powerChanged(void *info, io_service_t service, natural_t type, void *argument) {
    connectionWatch *watch = dispatch_get_specific(&watchKey);
    if (!watch) return;
    switch (type) {
    case kIOMessageCanSystemSleep:
    case kIOMessageSystemWillSleep:
        // Never wait on the Go runtime or a network request to allow sleep.
        IOAllowPowerChange(watch->power, (intptr_t)argument);
        break;
    case kIOMessageSystemWillPowerOn:
    case kIOMessageSystemHasPoweredOn:
        oretraceNetworkHint(watch->handle);
        break;
    }
}

static void networkChanged(SCDynamicStoreRef store, CFArrayRef keys, void *info) {
    connectionWatch *watch = dispatch_get_specific(&watchKey);
    if (watch) oretraceNetworkHint(watch->handle);
}

connectionWatch *startConnectionWatch(uintptr_t handle) {
    connectionWatch *watch = calloc(1, sizeof(*watch));
    if (!watch) return NULL;
    watch->handle = handle;
    watch->queue = dispatch_queue_create("local.oretrace.connection", DISPATCH_QUEUE_SERIAL);
    if (!watch->queue) {
        free(watch);
        return NULL;
    }
    dispatch_queue_set_specific(watch->queue, &watchKey, watch, NULL);
    // Both subscriptions are optional. The session keeps polling as a fallback.
    watch->power = IORegisterForSystemPower(NULL, &watch->port, powerChanged, &watch->notifier);
    if (watch->power) IONotificationPortSetDispatchQueue(watch->port, watch->queue);

    watch->store = SCDynamicStoreCreate(NULL, CFSTR("Oretrace"), networkChanged, NULL);
    if (watch->store) {
        const void *patterns[] = {
            CFSTR("State:/Network/Global/(IPv4|IPv6|DNS)$"),
            CFSTR("State:/Network/Interface/[^/]+/(IPv4|IPv6|Link)$")
        };
        CFArrayRef keys = CFArrayCreate(NULL, patterns, 2, &kCFTypeArrayCallBacks);
        if (keys) {
            if (SCDynamicStoreSetNotificationKeys(watch->store, NULL, keys))
                SCDynamicStoreSetDispatchQueue(watch->store, watch->queue);
            CFRelease(keys);
        }
    }
    return watch;
}

static void detach(void *info) {
    connectionWatch *watch = info;
    dispatch_queue_set_specific(watch->queue, &watchKey, NULL, NULL);
    if (watch->store) {
        SCDynamicStoreSetDispatchQueue(watch->store, NULL);
        CFRelease(watch->store);
    }
    if (watch->power) {
        IODeregisterForSystemPower(&watch->notifier);
        IONotificationPortDestroy(watch->port);
        IOServiceClose(watch->power);
    }
}

void stopConnectionWatch(connectionWatch *watch) {
    if (!watch) return;
    // Serialize teardown with callbacks before Go releases the handle.
    dispatch_sync_f(watch->queue, watch, detach);
    dispatch_release(watch->queue);
    free(watch);
}

// IOPMrootDomain metadata is optional. Do not retain raw wake reasons.
int readWakeKind(void) {
    // IOPM.h (XNU), excluded from the user-space enum in some SDKs.
    enum { cpu = 0x01, graphics = 0x02 };
    io_service_t root = IOServiceGetMatchingService(MACH_PORT_NULL,
                                                   IOServiceMatching("IOPMrootDomain"));
    if (!root) return 0;
    CFTypeRef caps = IORegistryEntryCreateCFProperty(root, CFSTR("System Capabilities"), NULL, 0);
    int flags = 0, kind = 0;
    if (caps && CFGetTypeID(caps) == CFNumberGetTypeID() &&
        CFNumberGetValue(caps, kCFNumberIntType, &flags) && (flags & cpu)) {
        kind = (flags & graphics) ? 2 : 1;
    }
    if (caps) CFRelease(caps);
    if (kind == 2) {
        CFTypeRef type = IORegistryEntryCreateCFProperty(root, CFSTR("Wake Type"), NULL, 0);
        CFTypeRef reason = IORegistryEntryCreateCFProperty(root, CFSTR("Wake Reason"), NULL, 0);
        if ((type && CFEqual(type, CFSTR("LidOpen"))) ||
            (reason && CFGetTypeID(reason) == CFStringGetTypeID() &&
             CFStringFind(reason, CFSTR(" lid "), kCFCompareCaseInsensitive).location != kCFNotFound))
            kind = 3;
        if (type) CFRelease(type);
        if (reason) CFRelease(reason);
    }
    IOObjectRelease(root);
    return kind;
}
