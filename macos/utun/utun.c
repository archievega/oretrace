// One authorized session. No provider data, configuration files, or arbitrary
// commands cross this boundary. The owner and Xray keep their normal user ID.
#include <CoreFoundation/CoreFoundation.h>
#include <SystemConfiguration/SystemConfiguration.h>
#include <Security/Security.h>
#include <launch.h>
#include <poll.h>
#include <net/if.h>
#include <net/if_utun.h>
#include <sys/ioctl.h>
#include <sys/kern_control.h>
#include <sys/socket.h>
#include <sys/sys_domain.h>
#include <sys/un.h>
#include <sys/wait.h>
#include <errno.h>
#include <fcntl.h>
#include <signal.h>
#include <stdlib.h>
#include <stdio.h>
#include <string.h>
#include <unistd.h>

static int configure(char *const args[]) {
    pid_t pid = fork();
    if (pid < 0) return -1;
    if (pid == 0) {
        char *const env[] = {"PATH=/usr/bin:/bin:/usr/sbin:/sbin", NULL};
        execve(args[0], args, env);
        _exit(127);
    }
    int status;
    while (waitpid(pid, &status, 0) < 0) if (errno != EINTR) return -1;
    return WIFEXITED(status) && WEXITSTATUS(status) == 0 ? 0 : -1;
}

static int new_device(char *name) {
    int fd = socket(PF_SYSTEM, SOCK_DGRAM, SYSPROTO_CONTROL);
    struct ctl_info info = {0};
    strlcpy(info.ctl_name, UTUN_CONTROL_NAME, sizeof(info.ctl_name));
    if (fd < 0 || fcntl(fd, F_SETFD, FD_CLOEXEC) < 0 || ioctl(fd, CTLIOCGINFO, &info) < 0) return -1;
    struct sockaddr_ctl addr = {.sc_len=sizeof(addr), .sc_family=AF_SYSTEM,
        .ss_sysaddr=AF_SYS_CONTROL, .sc_id=info.ctl_id, .sc_unit=0};
    socklen_t len = IFNAMSIZ;
    if (connect(fd, (struct sockaddr *)&addr, sizeof(addr)) < 0 ||
        getsockopt(fd, SYSPROTO_CONTROL, UTUN_OPT_IFNAME, name, &len) < 0) return -1;
    return fd;
}

static int pass_device(int control, int device) {
    char ready = 'F';
    struct iovec vec = {&ready, 1};
    union { struct cmsghdr align; char data[CMSG_SPACE(sizeof(int))]; } buf = {0};
    struct msghdr msg = {.msg_iov=&vec, .msg_iovlen=1,
        .msg_control=buf.data, .msg_controllen=sizeof(buf.data)};
    struct cmsghdr *c = CMSG_FIRSTHDR(&msg);
    c->cmsg_level = SOL_SOCKET;
    c->cmsg_type = SCM_RIGHTS;
    c->cmsg_len = CMSG_LEN(sizeof(int));
    memcpy(CMSG_DATA(c), &device, sizeof(device));
    return sendmsg(control, &msg, 0) == 1 ? 0 : -1;
}

// A session-owned supplemental resolver, removed by configd on process exit.
// Never overwrite Wi-Fi/Ethernet DNS or persistent network preferences.
static SCDynamicStoreRef publish_dns(const char *name) {
    SCDynamicStoreRef store = SCDynamicStoreCreate(NULL, CFSTR("Oretrace"), NULL, NULL);
    if (!store) return NULL;
    CFStringRef key = CFStringCreateWithFormat(NULL, NULL, CFSTR("State:/Network/Service/Oretrace-%s/DNS"), name);
    const void *ips[] = {CFSTR("1.1.1.1"), CFSTR("1.0.0.1")};
    const void *domains[] = {CFSTR("")};
    int priority = 1;
    CFNumberRef order = CFNumberCreate(NULL, kCFNumberIntType, &priority);
    CFArrayRef servers = CFArrayCreate(NULL, ips, 2, &kCFTypeArrayCallBacks);
    CFArrayRef matches = CFArrayCreate(NULL, domains, 1, &kCFTypeArrayCallBacks);
    const void *keys[] = {kSCPropNetDNSServerAddresses, kSCPropNetDNSSupplementalMatchDomains, kSCPropNetDNSSearchOrder};
    const void *values[] = {servers, matches, order};
    CFDictionaryRef dns = CFDictionaryCreate(NULL, keys, values, 3,
        &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    Boolean ok = SCDynamicStoreAddTemporaryValue(store, key, dns);
    CFRelease(dns); CFRelease(servers); CFRelease(matches); CFRelease(order); CFRelease(key);
    if (!ok) { CFRelease(store); return NULL; }
    return store;
}

// Darwin falls back to a lookup of 0.0.0.0 / :: for sockets bound to the
// physical interface. A lower half-default on utun shadows that lookup and
// breaks new outbound connections as soon as the tunnel is activated.
// Partition by first set bit, leaving only 0/8 and ::/16 outside the split.
// Include the second IPv6 octet so NAT64 addresses also go through the tunnel.
static int install_routes(char *name, int (*run)(char *const [])) {
    for (int family = 4; family <= 6; family += 2) {
        int bits = family == 4 ? 8 : 16;
        for (int len = 1; len <= bits; len++) {
            char prefix[32];
            unsigned first = 1u << (bits - len);
            if (family == 4)
                snprintf(prefix, sizeof(prefix), "%u.0.0.0/%d", first, len);
            else
                snprintf(prefix, sizeof(prefix), "%x::/%d", first, len);
            if (run((char *[]){"/sbin/route", "-qn", "add",
                family == 4 ? "-inet" : "-inet6", "-net", prefix, "-interface", name, NULL}))
                return -1;
        }
    }
    return 0;
}

static int fail(int control, char code) {
    (void)write(control, &code, 1);
    return 1;
}

// A local ad-hoc build has no Team ID. Pin the running client by its
// code directory hash and audit token, not a mutable path or reusable PID.
static int trusted_client(int ctl, uid_t owner, const char *hash) {
    uid_t uid; gid_t gid;
    audit_token_t token;
    socklen_t len = sizeof(token);
    if (!owner || getpeereid(ctl, &uid, &gid) || uid != owner ||
        strlen(hash) != 40 || strspn(hash, "0123456789abcdef") != 40 ||
        getsockopt(ctl, SOL_LOCAL, LOCAL_PEERTOKEN, &token, &len) || len != sizeof(token))
        return 0;
    CFDataRef audit = CFDataCreate(NULL, (const UInt8 *)&token, len);
    const void *keys[] = {kSecGuestAttributeAudit}, *values[] = {audit};
    CFDictionaryRef attributes = CFDictionaryCreate(NULL, keys, values, 1,
        &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    CFStringRef expr = CFStringCreateWithFormat(NULL, NULL, CFSTR("cdhash H\"%s\""), hash);
    SecCodeRef client = NULL;
    SecRequirementRef requirement = NULL;
    int ok = SecCodeCopyGuestWithAttributes(NULL, attributes, kSecCSDefaultFlags, &client) == errSecSuccess &&
        SecRequirementCreateWithString(expr, kSecCSDefaultFlags, &requirement) == errSecSuccess &&
        SecCodeCheckValidity(client, kSecCSDefaultFlags, requirement) == errSecSuccess;
    if (requirement) CFRelease(requirement);
    if (client) CFRelease(client);
    CFRelease(expr); CFRelease(attributes); CFRelease(audit);
    return ok;
}

// launchd owns the listening socket. One process serves one owner until EOF.
static int accept_owner(uid_t owner, const char *hash) {
    int *sockets = NULL;
    size_t count = 0;
    if (launch_activate_socket("Control", &sockets, &count) || count != 1) return -1;
    int listener = sockets[0];
    free(sockets);
    struct pollfd p = {.fd=listener, .events=POLLIN};
    if (poll(&p, 1, 5000) != 1) return -1;
    int ctl = accept(listener, NULL, NULL);
    close(listener);
    if (ctl < 0 || fcntl(ctl, F_SETFD, FD_CLOEXEC) < 0 ||
        fcntl(ctl, F_SETFL, 0) < 0) return -1;
    alarm(10);
    if (!trusted_client(ctl, owner, hash)) {
        fail(ctl, 'X');
        return -1;
    }
    char request;
    if (read(ctl, &request, 1) != 1) return -1;
    if (request == '?') {
        (void)write(ctl, "V", 1);
        exit(0);
    }
    if (request != 'O') return -1;
    alarm(0);
    return ctl;
}

static int connect_owner(char **argv) {
    struct sockaddr_un addr = {.sun_family=AF_UNIX, .sun_len=sizeof(addr)};
    if (strlcpy(addr.sun_path, argv[1], sizeof(addr.sun_path)) >= sizeof(addr.sun_path)) return -1;
    int ctl = socket(AF_UNIX, SOCK_STREAM, 0);
    if (ctl < 0 || fcntl(ctl, F_SETFD, FD_CLOEXEC) < 0 ||
        connect(ctl, (struct sockaddr *)&addr, sizeof(addr)) < 0) return -1;
    uid_t uid; gid_t gid; pid_t pid; socklen_t size = sizeof(pid);
    if (getpeereid(ctl, &uid, &gid) < 0 || uid == 0 || uid != strtoul(argv[2], NULL, 10) ||
        getsockopt(ctl, SOL_LOCAL, LOCAL_PEERPID, &pid, &size) < 0 || pid != atoi(argv[3])) return -1;
    return ctl;
}

int main(int argc, char **argv) {
    if (argc != 4 || geteuid() != 0) return 1;
    signal(SIGPIPE, SIG_IGN);
    int ctl = strcmp(argv[1], "--service") == 0 ?
        accept_owner((uid_t)strtoul(argv[2], NULL, 10), argv[3]) : connect_owner(argv);
    if (ctl < 0) return 1;
    char name[IFNAMSIZ] = {0};
    int device = new_device(name);
    if (device < 0) return fail(ctl, 'U');
    if (configure((char *[]){"/sbin/ifconfig",name,"inet","198.18.0.1","198.18.0.2","netmask","255.255.255.252","mtu","1280","up",NULL}) ||
        configure((char *[]){"/sbin/ifconfig",name,"inet6","fd74:6f72:6500::1","prefixlen","126","alias",NULL}))
        return fail(ctl, 'I');
    if (pass_device(ctl, device)) return 1;
    char request;
    // Do not redirect traffic until the unprivileged core is ready.
    alarm(60);
    if (read(ctl, &request, 1) != 1 || (request != 'A' && request != 'G')) return 1;
    unsigned char tag[10];
    if (request == 'G' && recv(ctl, tag, sizeof(tag), MSG_WAITALL) != sizeof(tag)) return 1;
    alarm(0);
    if (install_routes(name, configure)) return fail(ctl, 'R');
    SCDynamicStoreRef dns = publish_dns(name);
    if (!dns) return fail(ctl, 'D');
    // A fixed-prefix local alias binds this device to the approved app
    // policy. No paths, shell commands or arbitrary destinations are accepted.
    if (request == 'G') {
        char marker[48];
        snprintf(marker,sizeof(marker),"fd74:6f72:6755:%02x%02x:%02x%02x:%02x%02x:%02x%02x:%02x%02x",
                 tag[0],tag[1],tag[2],tag[3],tag[4],tag[5],tag[6],tag[7],tag[8],tag[9]);
        if (configure((char *[]){"/sbin/ifconfig",name,"inet6",marker,"prefixlen","128","alias",NULL}))
            return fail(ctl,'I');
    }
    if (write(ctl, "Y", 1) == 1) {
        while (read(ctl, &request, 1) < 0 && errno == EINTR) {}
    }
    CFRelease(dns);
    close(device);
    return 0;
}
