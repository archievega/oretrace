#include <bsm/libbsm.h>
#include <libproc.h>
#include <stdint.h>
#include <string.h>

// Use kernel-supplied audit tokens including the PID version, never a bare PID.
static inline int oretrace_identity(const void *bytes, size_t count, unsigned int *uid, char *path, uint32_t size) {
    if (count != sizeof(audit_token_t)) return 0;
    audit_token_t token;
    memcpy(&token, bytes, sizeof(token));
    *uid = audit_token_to_euid(token);
    return proc_pidpath_audittoken(&token,path,size);
}
