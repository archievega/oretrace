#ifndef ORETRACE_TUNNEL_BRIDGE_H
#define ORETRACE_TUNNEL_BRIDGE_H

#include <stddef.h>

// Returns 0 on success, 1 for an unsupported outbound, or 2 if Xray fails to start.
int OretraceCoreStart(int packet_fd, unsigned char *outbound, size_t byte_count, char *endpoint);
void OretraceCoreStop(void);
int OretraceCoreRunning(void);

#endif
